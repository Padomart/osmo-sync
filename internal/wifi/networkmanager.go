package wifi

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/Padomart/osmo-sync/internal/debuglog"
)

// NetworkManager is the Linux backend, built on nmcli(1). Implemented, not yet tested
// against a camera.
//
// Connect adds a connection profile named after the SSID whose password is not
// stored (wifi-sec.psk-flags 2), then activates it with `nmcli connection up ...
// passwd-file FILE`: the password goes through a 0600 temporary file that is removed
// as soon as nmcli returns, never through the command line. Restore deletes that
// profile if it did not exist before, then reactivates the connection that was up
// before (or --home-wifi), or lets NetworkManager pick one.
type NetworkManager struct {
	Log *debuglog.Logger
	Run Runner              // nil: os/exec
	IP  func(string) string // nil: the interface's IPv4 from the net package

	iface    string
	radioOn  bool
	previous string   // active connection on iface before we started, "" if none
	profiles []string // saved connection names (never logged)
	address  string
}

func (n *NetworkManager) run(ctx context.Context, red redact, args ...string) (string, error) {
	return run(ctx, n.Log, n.Run, red, "nmcli", args...)
}

func (n *NetworkManager) ip() string {
	if n.IP != nil {
		return n.IP(n.iface)
	}
	return interfaceIPv4(n.iface)
}

// splitTerse splits one line of `nmcli -t` output on unescaped colons.
func splitTerse(line string) []string {
	var out []string
	var cur strings.Builder
	for i := 0; i < len(line); i++ {
		switch {
		case line[i] == '\\' && i+1 < len(line):
			i++
			cur.WriteByte(line[i])
		case line[i] == ':':
			out = append(out, cur.String())
			cur.Reset()
		default:
			cur.WriteByte(line[i])
		}
	}
	return append(out, cur.String())
}

// ParseNMDevices finds the first Wi-Fi device in `nmcli -t -f DEVICE,TYPE,STATE,CONNECTION
// device` and returns its name and active connection ("" if none).
func ParseNMDevices(out string) (dev, connection string, ok bool) {
	for _, line := range strings.Split(out, "\n") {
		f := splitTerse(strings.TrimSpace(line))
		if len(f) == 4 && f[1] == "wifi" {
			if f[2] != "connected" || f[3] == "--" {
				f[3] = ""
			}
			return f[0], f[3], true
		}
	}
	return "", "", false
}

// ParseNMNames parses `nmcli -t -f NAME connection show`.
func ParseNMNames(out string) []string {
	var names []string
	for _, line := range strings.Split(out, "\n") {
		if line = strings.TrimRight(line, "\r"); line != "" {
			names = append(names, splitTerse(line)[0])
		}
	}
	return names
}

// Prepare finds the Wi-Fi device and records the radio state, the active connection
// and the saved connection names.
func (n *NetworkManager) Prepare(ctx context.Context) error {
	out, err := n.run(ctx, redact{secret: -1, output: true}, "-t", "-f", "DEVICE,TYPE,STATE,CONNECTION", "device")
	if err != nil {
		return fmt.Errorf("nmcli: %v (is NetworkManager running?)", err)
	}
	dev, conn, ok := ParseNMDevices(out)
	if !ok {
		return fmt.Errorf("no Wi-Fi device in `nmcli device`")
	}
	n.iface, n.previous = dev, conn
	out, err = n.run(ctx, logAll, "-t", "radio", "wifi")
	n.radioOn = err == nil && strings.TrimSpace(out) == "enabled"
	if out, err := n.run(ctx, redact{secret: -1, output: true}, "-t", "-f", "NAME", "connection", "show"); err == nil {
		n.profiles = ParseNMNames(out)
	}
	n.address = n.ip()
	n.Log.Eventf("wifi: snapshot iface=%s radio=%v addr=%q previous-known=%v profiles=%d",
		n.iface, n.radioOn, n.address, n.previous != "", len(n.profiles))
	return nil
}

// Interface is the Wi-Fi device found by Prepare.
func (n *NetworkManager) Interface() string { return n.iface }

// PasswdFile is the content of an nmcli passwd-file supplying a WPA-PSK password.
func PasswdFile(password string) []byte {
	return []byte("802-11-wireless-security.psk:" + password + "\n")
}

// Connect joins the camera network and waits for a 192.168.2.x address.
func (n *NetworkManager) Connect(ctx context.Context, ssid, password string, timeout time.Duration, say Say) (string, error) {
	if !n.radioOn {
		if _, err := n.run(ctx, logAll, "radio", "wifi", "on"); err != nil {
			return "", err
		}
	}
	if !contains(n.profiles, ssid) {
		out, err := n.run(ctx, logAll, "connection", "add", "type", "wifi", "con-name", ssid, "ifname", n.iface,
			"ssid", ssid, "wifi-sec.key-mgmt", "wpa-psk", "wifi-sec.psk-flags", "2", "connection.autoconnect", "no")
		if err != nil {
			return "", fmt.Errorf("nmcli connection add: %s", firstLine(strings.TrimSpace(out)))
		}
	}
	return retryJoin(ctx, ssid, timeout, say, func() (string, string) {
		n.run(ctx, logAll, "device", "wifi", "rescan", "ifname", n.iface) // best-effort
		var out string
		err := withSecretFile("psk", PasswdFile(password), func(_, path string) error {
			var err error
			out, err = n.run(ctx, logAll, "--wait", "20", "connection", "up", "id", ssid, "ifname", n.iface, "passwd-file", path)
			return err
		})
		if err != nil {
			if msg := strings.TrimSpace(out); msg != "" {
				return "", msg
			}
			return "", err.Error()
		}
		say("joined %q, waiting for an address...", ssid)
		if addr, err := waitFor(ctx, n.ip, OnCamera, 20*time.Second, "an address on "+n.iface); err == nil {
			return addr, ""
		}
		return "", "no 192.168.2.x address from the camera's DHCP"
	})
}

// Restore deletes the camera profile we created and returns to the previous state.
func (n *NetworkManager) Restore(cameraSSID, homeSSID string, say Say) error {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	if !contains(n.profiles, cameraSSID) {
		if out, err := n.run(ctx, logAll, "connection", "delete", "id", cameraSSID); err != nil {
			say("could not delete the %q connection (%s); NetworkManager may auto-join it later", cameraSSID, firstLine(strings.TrimSpace(out)))
		}
	}
	if !n.radioOn {
		_, err := n.run(ctx, logAll, "radio", "wifi", "off")
		say("Wi-Fi turned back off")
		return err
	}
	notCamera := func(a string) bool { return !OnCamera(a) }
	target := homeSSID
	if target == "" {
		target = n.previous
	}
	if target != "" {
		say("rejoining %q...", target)
		out, err := n.run(ctx, redact{secret: -1, private: []int{3}}, "connection", "up", "id", target, "ifname", n.iface)
		if err == nil {
			if a, err := waitFor(ctx, n.ip, notCamera, 20*time.Second, "an address on "+n.iface); err == nil {
				say("back on %q (%s)", target, a)
				return nil
			}
		}
		say("rejoining %q failed (%s); letting NetworkManager choose", target, firstLine(strings.TrimSpace(out)))
	}
	if n.address == "" {
		_, err := n.run(ctx, logAll, "device", "disconnect", n.iface)
		say("left the camera network")
		return err
	}
	n.run(ctx, logAll, "device", "disconnect", n.iface)
	if _, err := n.run(ctx, logAll, "device", "connect", n.iface); err != nil {
		return fmt.Errorf("NetworkManager did not reconnect %s; pick a network manually (or use --home-wifi)", n.iface)
	}
	a, err := waitFor(ctx, n.ip, func(a string) bool { return a != "" && !OnCamera(a) }, 30*time.Second, "an address on "+n.iface)
	if err != nil {
		return fmt.Errorf("Wi-Fi did not rejoin a network within 30 s; pick one manually (or use --home-wifi)")
	}
	say("back on the previous network (%s)", a)
	return nil
}
