// Package wifi joins the camera's access point with networksetup(8) and puts the
// Mac back on its previous network afterwards.
//
// macOS 14+ hides the current SSID from processes without Location access:
// `networksetup -getairportnetwork` claims "not associated" and `ipconfig getsummary`
// prints <redacted> (seen on macOS 26.7.2). So the previous network cannot be read
// back by name. Restoring therefore works by (1) joining --home-wifi if given, else
// (2) removing the camera network from the preferred list if we added it, and
// power-cycling Wi-Fi so macOS auto-joins its usual network.
package wifi

import (
	"bufio"
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"osmo-sync/internal/debuglog"
)

// CameraSubnet is the prefix of addresses the camera's DHCP hands out (camera at
// 192.168.2.1). PM:145-147.
const CameraSubnet = "192.168.2."

// ParseHardwarePorts finds the Wi-Fi device in `networksetup -listallhardwareports`.
func ParseHardwarePorts(out string) (string, bool) {
	sc := bufio.NewScanner(strings.NewReader(out))
	wifi := false
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case strings.HasPrefix(line, "Hardware Port:"):
			port := strings.TrimSpace(strings.TrimPrefix(line, "Hardware Port:"))
			wifi = port == "Wi-Fi" || port == "AirPort"
		case wifi && strings.HasPrefix(line, "Device:"):
			return strings.TrimSpace(strings.TrimPrefix(line, "Device:")), true
		}
	}
	return "", false
}

// ParsePreferred parses `networksetup -listpreferredwirelessnetworks <if>`.
func ParsePreferred(out string) []string {
	var nets []string
	for i, line := range strings.Split(out, "\n") {
		if i == 0 || !strings.HasPrefix(line, "\t") {
			continue
		}
		nets = append(nets, strings.TrimPrefix(line, "\t"))
	}
	return nets
}

// ParseSummarySSID returns the SSID from `ipconfig getsummary`, "" if absent or redacted.
func ParseSummarySSID(out string) string {
	for _, line := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), " : ")
		if ok && k == "SSID" && v != "<redacted>" {
			return v
		}
	}
	return ""
}

// Mac drives networksetup. Run is replaceable in tests.
type Mac struct {
	Log *debuglog.Logger
	Run func(ctx context.Context, name string, args ...string) (string, error)
}

// Logging modes for run.
const (
	logAll       = iota
	hidePassword // last argument is a password
	hideOutput   // output names the user's networks: log only its size
)

func (m *Mac) run(ctx context.Context, mode int, name string, args ...string) (string, error) {
	shown := strings.Join(args, " ")
	if mode == hidePassword && len(args) > 0 {
		shown = strings.Join(append(append([]string{}, args[:len(args)-1]...), "<password>"), " ")
	}
	run := m.Run
	if run == nil {
		run = func(ctx context.Context, name string, args ...string) (string, error) {
			out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
			return string(out), err
		}
	}
	out, err := run(ctx, name, args...)
	if mode == hideOutput {
		m.Log.Eventf("exec: %s %s -> err=%v (%d bytes of output, not logged: network names)", name, shown, err, len(out))
	} else {
		m.Log.Eventf("exec: %s %s -> err=%v out=%q", name, shown, err, strings.TrimSpace(out))
	}
	return out, err
}

// Interface finds the Wi-Fi device (en0 on most Macs).
func (m *Mac) Interface(ctx context.Context) (string, error) {
	out, err := m.run(ctx, logAll, "networksetup", "-listallhardwareports")
	if err != nil {
		return "", err
	}
	if dev, ok := ParseHardwarePorts(out); ok {
		return dev, nil
	}
	return "", fmt.Errorf("no Wi-Fi hardware port in networksetup -listallhardwareports")
}

// Snapshot is the Wi-Fi state before we touched it.
type Snapshot struct {
	Iface     string
	PowerOn   bool
	Address   string   // IPv4 before joining ("" if none)
	SSID      string   // "" when macOS redacts it
	Preferred []string // preferred networks (names never logged)
}

// IP returns the interface's IPv4 address, "" if none.
func (m *Mac) IP(ctx context.Context, iface string) string {
	out, err := m.run(ctx, logAll, "ipconfig", "getifaddr", iface)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// Take records the current state.
func (m *Mac) Take(ctx context.Context, iface string) (Snapshot, error) {
	s := Snapshot{Iface: iface}
	out, err := m.run(ctx, logAll, "networksetup", "-getairportpower", iface)
	if err != nil {
		return s, err
	}
	s.PowerOn = strings.HasSuffix(strings.TrimSpace(out), "On")
	s.Address = m.IP(ctx, iface)
	if out, err := m.run(ctx, hideOutput, "ipconfig", "getsummary", iface); err == nil {
		s.SSID = ParseSummarySSID(out)
	}
	if out, err := m.run(ctx, hideOutput, "networksetup", "-listpreferredwirelessnetworks", iface); err == nil {
		s.Preferred = ParsePreferred(out)
	}
	m.Log.Eventf("wifi: snapshot iface=%s power=%v addr=%q ssid-known=%v preferred=%d networks",
		iface, s.PowerOn, s.Address, s.SSID != "", len(s.Preferred))
	return s, nil
}

func (s Snapshot) hadPreferred(ssid string) bool {
	for _, n := range s.Preferred {
		if n == ssid {
			return true
		}
	}
	return false
}

// OnCamera reports whether addr is on the camera's AP subnet.
func OnCamera(addr string) bool { return strings.HasPrefix(addr, CameraSubnet) }

// Join connects iface to the camera AP, retrying while the AP comes up, and waits
// for a DHCP address in the camera subnet. It returns that address.
func (m *Mac) Join(ctx context.Context, snap Snapshot, ssid, password string, timeout time.Duration, say func(string, ...any)) (string, error) {
	if !snap.PowerOn {
		if _, err := m.run(ctx, logAll, "networksetup", "-setairportpower", snap.Iface, "on"); err != nil {
			return "", err
		}
	}
	deadline := time.Now().Add(timeout)
	for attempt := 1; ; attempt++ {
		// networksetup exits 0 even on failure and reports it on stdout.
		out, err := m.run(ctx, hidePassword, "networksetup", "-setairportnetwork", snap.Iface, ssid, password)
		msg := strings.TrimSpace(out)
		if err == nil && msg == "" {
			say("joined %q, waiting for an address...", ssid)
			if addr, err := m.waitAddr(ctx, snap.Iface, OnCamera, 20*time.Second); err == nil {
				return addr, nil
			}
			msg = "no 192.168.2.x address from the camera's DHCP"
		} else if err != nil && msg == "" {
			msg = err.Error()
		}
		if time.Now().After(deadline) {
			return "", fmt.Errorf("could not join %q: %s", ssid, msg)
		}
		say("join attempt %d: %s; retrying (the camera AP may still be starting)", attempt, firstLine(msg))
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
}

func (m *Mac) waitAddr(ctx context.Context, iface string, ok func(string) bool, d time.Duration) (string, error) {
	end := time.Now().Add(d)
	for {
		if a := m.IP(ctx, iface); a != "" && ok(a) {
			return a, nil
		}
		if time.Now().After(end) {
			return "", fmt.Errorf("timeout waiting for an address on %s", iface)
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// Restore puts Wi-Fi back as it was before Join. It uses a fresh context so it still
// runs after Ctrl-C.
func (m *Mac) Restore(snap Snapshot, cameraSSID, homeSSID string, say func(string, ...any)) error {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	if !snap.hadPreferred(cameraSSID) {
		out, err := m.run(ctx, logAll, "networksetup", "-removepreferredwirelessnetwork", snap.Iface, cameraSSID)
		if err != nil || strings.Contains(strings.ToLower(out), "error") {
			say("could not remove %q from preferred networks (%s); macOS may auto-join it later", cameraSSID, firstLine(strings.TrimSpace(out)))
		}
	}
	if !snap.PowerOn {
		_, err := m.run(ctx, logAll, "networksetup", "-setairportpower", snap.Iface, "off")
		say("Wi-Fi turned back off")
		return err
	}
	target := homeSSID
	if target == "" {
		target = snap.SSID
	}
	notCamera := func(a string) bool { return !OnCamera(a) }
	if target != "" {
		say("rejoining %q...", target)
		out, err := m.run(ctx, logAll, "networksetup", "-setairportnetwork", snap.Iface, target)
		if err == nil && strings.TrimSpace(out) == "" {
			if a, err := m.waitAddr(ctx, snap.Iface, notCamera, 20*time.Second); err == nil {
				say("back on %q (%s)", target, a)
				return nil
			}
		}
		say("rejoining %q failed (%s); power-cycling Wi-Fi instead", target, firstLine(strings.TrimSpace(out)))
	}
	if snap.Address == "" {
		// We were not on any network: just leave the camera's.
		_, err := m.run(ctx, logAll, "networksetup", "-setairportpower", snap.Iface, "off")
		if err == nil {
			_, err = m.run(ctx, logAll, "networksetup", "-setairportpower", snap.Iface, "on")
		}
		say("left the camera network")
		return err
	}
	say("power-cycling Wi-Fi so macOS rejoins its usual network...")
	if _, err := m.run(ctx, logAll, "networksetup", "-setairportpower", snap.Iface, "off"); err != nil {
		return err
	}
	time.Sleep(time.Second)
	if _, err := m.run(ctx, logAll, "networksetup", "-setairportpower", snap.Iface, "on"); err != nil {
		return err
	}
	a, err := m.waitAddr(ctx, snap.Iface, func(a string) bool { return a != "" && !OnCamera(a) }, 30*time.Second)
	if err != nil {
		return fmt.Errorf("Wi-Fi did not rejoin a network within 30 s; pick one manually (or use --home-wifi)")
	}
	say("back on the previous network (%s)", a)
	return nil
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}
