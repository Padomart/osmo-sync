package wifi

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/Padomart/osmo-sync/internal/debuglog"
)

// Shape of `networksetup -listallhardwareports` on macOS 26.7.2 (addresses zeroed).
const ports = `Hardware Port: Ethernet Adapter (en4)
Device: en4
Ethernet Address: 00:00:00:00:00:00

Hardware Port: Thunderbolt Bridge
Device: bridge0
Ethernet Address: 00:00:00:00:00:00

Hardware Port: Wi-Fi
Device: en0
Ethernet Address: 00:00:00:00:00:00

Hardware Port: Thunderbolt 1
Device: en1
Ethernet Address: 00:00:00:00:00:00

VLAN Configurations
===================
`

func TestParseHardwarePorts(t *testing.T) {
	if dev, ok := ParseHardwarePorts(ports); !ok || dev != "en0" {
		t.Fatalf("got %q %v", dev, ok)
	}
	if _, ok := ParseHardwarePorts("Hardware Port: Ethernet\nDevice: en5\n"); ok {
		t.Fatal("found Wi-Fi where there is none")
	}
}

func TestParsePreferredAndSummary(t *testing.T) {
	p := ParsePreferred("Preferred networks on en0:\n\tHome Net\n\tCafe\n")
	if len(p) != 2 || p[0] != "Home Net" || p[1] != "Cafe" {
		t.Fatalf("preferred %q", p)
	}
	red := "<dictionary> {\n  BSSID : <redacted>\n  SSID : <redacted>\n}"
	if s := ParseSummarySSID(red); s != "" {
		t.Fatalf("redacted SSID parsed as %q", s)
	}
	if s := ParseSummarySSID("  SSID : OsmoAction\n"); s != "OsmoAction" {
		t.Fatalf("ssid %q", s)
	}
}

func TestJoinNeverLogsPassword(t *testing.T) {
	var buf bytes.Buffer
	var calls []string
	m := &Mac{Log: debuglog.New(&buf), Run: func(_ context.Context, name string, args ...string) (string, error) {
		calls = append(calls, name+" "+strings.Join(args, " "))
		if name == "ipconfig" {
			return "192.168.2.20\n", nil
		}
		return "", nil
	}}
	addr, err := m.Join(context.Background(), Snapshot{Iface: "en0", PowerOn: true}, "OsmoAction", "hunter2pass!", 0, func(string, ...any) {})
	if err != nil || addr != "192.168.2.20" {
		t.Fatalf("addr=%q err=%v", addr, err)
	}
	if !strings.Contains(calls[0], "-setairportnetwork en0 OsmoAction hunter2pass!") {
		t.Fatalf("networksetup not called with the password: %v", calls)
	}
	if strings.Contains(buf.String(), "hunter2pass!") {
		t.Fatalf("password in log:\n%s", buf.String())
	}
}

func TestRestoreRemovesAddedCameraNetworkAndPowerCycles(t *testing.T) {
	var calls []string
	ip := "192.168.2.20"
	m := &Mac{Run: func(_ context.Context, name string, args ...string) (string, error) {
		c := name + " " + strings.Join(args, " ")
		calls = append(calls, c)
		if strings.Contains(c, "-setairportpower en0 on") {
			ip = "10.0.0.5"
		}
		if name == "ipconfig" {
			return ip + "\n", nil
		}
		return "", nil
	}}
	snap := Snapshot{Iface: "en0", PowerOn: true, Address: "10.0.0.5", Preferred: []string{"Home"}}
	if err := m.restore(snap, "OsmoAction", "", func(string, ...any) {}); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(calls, "\n")
	for _, want := range []string{"-removepreferredwirelessnetwork en0 OsmoAction", "-setairportpower en0 off", "-setairportpower en0 on"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in:\n%s", want, joined)
		}
	}
}

func TestRestoreKeepsPreexistingCameraNetwork(t *testing.T) {
	var calls []string
	m := &Mac{Run: func(_ context.Context, name string, args ...string) (string, error) {
		calls = append(calls, name+" "+strings.Join(args, " "))
		if name == "ipconfig" {
			return "10.0.0.5\n", nil
		}
		return "", nil
	}}
	snap := Snapshot{Iface: "en0", PowerOn: true, Address: "10.0.0.5", Preferred: []string{"OsmoAction"}}
	if err := m.restore(snap, "OsmoAction", "Home", func(string, ...any) {}); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(calls, "\n")
	if strings.Contains(joined, "removepreferred") || !strings.Contains(joined, "-setairportnetwork en0 Home") {
		t.Fatalf("calls:\n%s", joined)
	}
}

func TestSnapshotNeverLogsNetworkNames(t *testing.T) {
	var buf bytes.Buffer
	m := &Mac{Log: debuglog.New(&buf), Run: func(_ context.Context, name string, args ...string) (string, error) {
		switch {
		case name == "ipconfig" && args[0] == "getsummary":
			return "  SSID : HomeSecretNet\n", nil
		case len(args) > 0 && args[0] == "-listpreferredwirelessnetworks":
			return "Preferred networks on en0:\n\tHomeSecretNet\n\tCafeSecretNet\n", nil
		case len(args) > 0 && args[0] == "-getairportpower":
			return "Wi-Fi Power (en0): On\n", nil
		}
		return "10.0.0.5\n", nil
	}}
	snap, err := m.Take(context.Background(), "en0")
	if err != nil || snap.SSID != "HomeSecretNet" || len(snap.Preferred) != 2 {
		t.Fatalf("%+v %v", snap, err)
	}
	if strings.Contains(buf.String(), "SecretNet") {
		t.Fatalf("network name in log:\n%s", buf.String())
	}
}
