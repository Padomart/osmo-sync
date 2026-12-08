package wifi

import (
	"bufio"
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/Padomart/osmo-sync/internal/debuglog"
)

// Mac is the macOS backend, built on networksetup(8) and ipconfig(8).
//
// macOS 14+ hides the current SSID from processes without Location access:
// `networksetup -getairportnetwork` claims "not associated" and `ipconfig getsummary`
// prints <redacted> (seen on macOS 26.7.2). The previous network cannot be read back
// by name, so Restore (1) joins --home-wifi if given, else (2) removes the camera
// network from the preferred list if we added it and power-cycles Wi-Fi, so macOS
// rejoins its usual network on its own.
type Mac struct {
	Log *debuglog.Logger
	Run Runner // nil: os/exec

	snap Snapshot
}

// Snapshot is the Wi-Fi state before we touched it.
type Snapshot struct {
	Iface     string
	PowerOn   bool
	Address   string   // IPv4 before joining ("" if none)
	SSID      string   // "" when macOS redacts it
	Preferred []string // preferred networks (names never logged)
}

func (m *Mac) run(ctx context.Context, red redact, name string, args ...string) (string, error) {
	return run(ctx, m.Log, m.Run, red, name, args...)
}

// Prepare finds the Wi-Fi device and records its state.
func (m *Mac) Prepare(ctx context.Context) error {
	iface, err := m.Device(ctx)
	if err != nil {
		return err
	}
	m.snap, err = m.Take(ctx, iface)
	return err
}

// Interface is the Wi-Fi device found by Prepare (en0 on most Macs).
func (m *Mac) Interface() string { return m.snap.Iface }

// Connect joins the camera network on the prepared device.
func (m *Mac) Connect(ctx context.Context, ssid, password string, timeout time.Duration, say Say) (string, error) {
	return m.Join(ctx, m.snap, ssid, password, timeout, say)
}

// Restore returns to the state recorded by Prepare.
func (m *Mac) Restore(cameraSSID, homeSSID string, say Say) error {
	return m.restore(m.snap, cameraSSID, homeSSID, say)
}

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

// Device finds the Wi-Fi device.
func (m *Mac) Device(ctx context.Context) (string, error) {
	out, err := m.run(ctx, logAll, "networksetup", "-listallhardwareports")
	if err != nil {
		return "", err
	}
	if dev, ok := ParseHardwarePorts(out); ok {
		return dev, nil
	}
	return "", fmt.Errorf("no Wi-Fi hardware port in networksetup -listallhardwareports")
}

// IP returns the interface's IPv4 address, "" if none.
func (m *Mac) IP(ctx context.Context, iface string) string {
	out, err := m.run(ctx, logAll, "ipconfig", "getifaddr", iface)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// Take records the current state of iface.
func (m *Mac) Take(ctx context.Context, iface string) (Snapshot, error) {
	s := Snapshot{Iface: iface}
	out, err := m.run(ctx, logAll, "networksetup", "-getairportpower", iface)
	if err != nil {
		return s, err
	}
	s.PowerOn = strings.HasSuffix(strings.TrimSpace(out), "On")
	s.Address = m.IP(ctx, iface)
	if out, err := m.run(ctx, redact{secret: -1, output: true}, "ipconfig", "getsummary", iface); err == nil {
		s.SSID = ParseSummarySSID(out)
	}
	if out, err := m.run(ctx, redact{secret: -1, output: true}, "networksetup", "-listpreferredwirelessnetworks", iface); err == nil {
		s.Preferred = ParsePreferred(out)
	}
	m.Log.Eventf("wifi: snapshot iface=%s power=%v addr=%q ssid-known=%v preferred=%d networks",
		iface, s.PowerOn, s.Address, s.SSID != "", len(s.Preferred))
	return s, nil
}

// Join connects snap.Iface to the camera's access point and waits for a DHCP address
// in the camera subnet, which it returns.
func (m *Mac) Join(ctx context.Context, snap Snapshot, ssid, password string, timeout time.Duration, say Say) (string, error) {
	if !snap.PowerOn {
		if _, err := m.run(ctx, logAll, "networksetup", "-setairportpower", snap.Iface, "on"); err != nil {
			return "", err
		}
	}
	return retryJoin(ctx, ssid, timeout, say, func() (string, string) {
		// networksetup exits 0 even on failure and reports it on stdout.
		out, err := m.run(ctx, redact{secret: 3}, "networksetup", "-setairportnetwork", snap.Iface, ssid, password)
		msg := strings.TrimSpace(out)
		if err == nil && msg == "" {
			say("joined %q, waiting for an address...", ssid)
			if addr, err := m.waitAddr(ctx, snap.Iface, OnCamera, 20*time.Second); err == nil {
				return addr, ""
			}
			return "", "no 192.168.2.x address from the camera's DHCP"
		}
		if msg == "" {
			msg = err.Error()
		}
		return "", msg
	})
}

func (m *Mac) waitAddr(ctx context.Context, iface string, ok func(string) bool, d time.Duration) (string, error) {
	return waitFor(ctx, func() string { return m.IP(ctx, iface) }, ok, d, "an address on "+iface)
}

func (m *Mac) restore(snap Snapshot, cameraSSID, homeSSID string, say Say) error {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	if !contains(snap.Preferred, cameraSSID) {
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
		out, err := m.run(ctx, redact{secret: -1, private: []int{2}}, "networksetup", "-setairportnetwork", snap.Iface, target)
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
