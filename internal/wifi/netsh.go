package wifi

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"osmo-sync/internal/debuglog"
)

// Netsh is the Windows backend, built on `netsh wlan`. Implemented, not yet tested
// against a camera.
//
// netsh connects only through a saved profile, so Connect adds a WPA2-PSK profile for
// the camera (manual connection mode, so Windows does not auto-join it later) and
// Restore deletes it again if it did not exist before. netsh prints localized text;
// the parsers expect the English field names.
type Netsh struct {
	Log *debuglog.Logger
	Run Runner              // nil: os/exec
	IP  func(string) string // nil: the interface's IPv4 from the net package
	// RunIn runs a command in a directory (used to add the profile file by a
	// relative name, so spaces in the temp path never reach netsh). nil: os/exec.
	RunIn func(ctx context.Context, dir, name string, args ...string) (string, error)

	iface    string
	previous string   // profile connected before we started, "" if none
	profiles []string // saved profile names (never logged)
	address  string
}

func (w *Netsh) run(ctx context.Context, red redact, args ...string) (string, error) {
	return run(ctx, w.Log, w.Run, red, "netsh", args...)
}

func (w *Netsh) ip() string {
	if w.IP != nil {
		return w.IP(w.iface)
	}
	return interfaceIPv4(w.iface)
}

// NetshInterface is one block of `netsh wlan show interfaces`.
type NetshInterface struct {
	Name, State, SSID, Profile string
}

// fields splits "    Key      : value" lines into (key, value).
func fields(out string, each func(k, v string)) {
	for _, line := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), ":")
		if ok {
			each(strings.TrimSpace(k), strings.TrimSpace(v))
		}
	}
}

// ParseNetshInterfaces parses `netsh wlan show interfaces` (English output).
func ParseNetshInterfaces(out string) []NetshInterface {
	var list []NetshInterface
	fields(out, func(k, v string) {
		switch k {
		case "Name":
			list = append(list, NetshInterface{Name: v})
		case "State", "SSID", "Profile":
			if len(list) == 0 {
				return
			}
			c := &list[len(list)-1]
			switch k {
			case "State":
				c.State = v
			case "SSID":
				c.SSID = v
			case "Profile":
				c.Profile = v
			}
		}
	})
	return list
}

// ParseNetshProfiles parses `netsh wlan show profiles` (English output).
func ParseNetshProfiles(out string) []string {
	var names []string
	fields(out, func(k, v string) {
		if (k == "All User Profile" || k == "Current User Profile") && v != "" {
			names = append(names, v)
		}
	})
	return names
}

// ProfileXML is a WPA2-PSK profile for ssid in manual connection mode.
func ProfileXML(ssid, password string) []byte {
	esc := func(s string) string {
		var b bytes.Buffer
		xml.EscapeText(&b, []byte(s))
		return b.String()
	}
	return []byte(`<?xml version="1.0"?>
<WLANProfile xmlns="http://www.microsoft.com/networking/WLAN/profile/v1">
	<name>` + esc(ssid) + `</name>
	<SSIDConfig><SSID><name>` + esc(ssid) + `</name></SSID></SSIDConfig>
	<connectionType>ESS</connectionType>
	<connectionMode>manual</connectionMode>
	<MSM><security>
		<authEncryption><authentication>WPA2PSK</authentication><encryption>AES</encryption><useOneX>false</useOneX></authEncryption>
		<sharedKey><keyType>passPhrase</keyType><protected>false</protected><keyMaterial>` + esc(password) + `</keyMaterial></sharedKey>
	</security></MSM>
</WLANProfile>
`)
}

// Prepare finds the Wi-Fi interface and records the connected profile and the
// saved profile names.
func (w *Netsh) Prepare(ctx context.Context) error {
	out, err := w.run(ctx, redact{secret: -1, output: true}, "wlan", "show", "interfaces")
	if err != nil {
		return fmt.Errorf("netsh wlan show interfaces: %v (is the WLAN AutoConfig service running?)", err)
	}
	list := ParseNetshInterfaces(out)
	if len(list) == 0 {
		return fmt.Errorf("no Wi-Fi interface in `netsh wlan show interfaces`")
	}
	w.iface = list[0].Name
	if list[0].State == "connected" {
		w.previous = list[0].Profile
	}
	if out, err := w.run(ctx, redact{secret: -1, output: true}, "wlan", "show", "profiles"); err == nil {
		w.profiles = ParseNetshProfiles(out)
	}
	w.address = w.ip()
	w.Log.Eventf("wifi: snapshot iface=%s addr=%q previous-known=%v profiles=%d",
		w.iface, w.address, w.previous != "", len(w.profiles))
	return nil
}

// Interface is the Wi-Fi interface found by Prepare.
func (w *Netsh) Interface() string { return w.iface }

func (w *Netsh) addProfile(ctx context.Context, ssid, password string) error {
	dir, err := os.MkdirTemp("", "osmo-sync-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir) // the file holds the camera password
	const file = "camera-profile.xml"
	if err := os.WriteFile(filepath.Join(dir, file), ProfileXML(ssid, password), 0o600); err != nil {
		return err
	}
	runIn := w.RunIn
	if runIn == nil {
		runIn = func(ctx context.Context, dir, name string, args ...string) (string, error) {
			cmd := exec.CommandContext(ctx, name, args...)
			cmd.Dir = dir
			out, err := cmd.CombinedOutput()
			return string(out), err
		}
	}
	r := func(ctx context.Context, name string, args ...string) (string, error) {
		return runIn(ctx, dir, name, args...)
	}
	out, err := run(ctx, w.Log, r, logAll, "netsh", "wlan", "add", "profile", "filename="+file, "interface="+w.iface, "user=current")
	if err != nil {
		return fmt.Errorf("netsh wlan add profile: %s", firstLine(strings.TrimSpace(out)))
	}
	return nil
}

// Connect adds a profile for the camera, connects and waits for a 192.168.2.x address.
func (w *Netsh) Connect(ctx context.Context, ssid, password string, timeout time.Duration, say Say) (string, error) {
	if err := w.addProfile(ctx, ssid, password); err != nil {
		return "", err
	}
	return retryJoin(ctx, ssid, timeout, say, func() (string, string) {
		out, err := w.run(ctx, logAll, "wlan", "connect", "name="+ssid, "ssid="+ssid, "interface="+w.iface)
		if err != nil {
			return "", strings.TrimSpace(out) + " (" + err.Error() + ")"
		}
		say("joined %q, waiting for an address...", ssid)
		if addr, err := waitFor(ctx, w.ip, OnCamera, 20*time.Second, "an address on "+w.iface); err == nil {
			return addr, ""
		}
		return "", "no 192.168.2.x address from the camera's DHCP"
	})
}

// Restore deletes the camera profile we added and reconnects the previous profile.
func (w *Netsh) Restore(cameraSSID, homeSSID string, say Say) error {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	if !contains(w.profiles, cameraSSID) {
		if out, err := w.run(ctx, logAll, "wlan", "delete", "profile", "name="+cameraSSID, "interface="+w.iface); err != nil {
			say("could not delete the %q profile (%s)", cameraSSID, firstLine(strings.TrimSpace(out)))
		}
	}
	target := homeSSID
	if target == "" {
		target = w.previous
	}
	if target == "" {
		_, err := w.run(ctx, logAll, "wlan", "disconnect", "interface="+w.iface)
		if w.address == "" {
			say("left the camera network")
			return err
		}
		return fmt.Errorf("the previous network is unknown; pick one manually (or use --home-wifi)")
	}
	say("rejoining %q...", target)
	out, err := w.run(ctx, redact{secret: -1, private: []int{2}}, "wlan", "connect", "name="+target, "interface="+w.iface)
	if err != nil {
		return fmt.Errorf("rejoining %q failed (%s); pick a network manually", target, firstLine(strings.TrimSpace(out)))
	}
	a, err := waitFor(ctx, w.ip, func(a string) bool { return a != "" && !OnCamera(a) }, 30*time.Second, "an address on "+w.iface)
	if err != nil {
		return fmt.Errorf("Wi-Fi did not rejoin %q within 30 s; pick a network manually", target)
	}
	say("back on %q (%s)", target, a)
	return nil
}
