package wifi

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Padomart/osmo-sync/internal/debuglog"
)

var quiet Say = func(string, ...any) {}

// Every backend satisfies Backend.
var _ = []Backend{&Mac{}, &NetworkManager{}, &Netsh{}}

func TestSplitTerse(t *testing.T) {
	got := splitTerse(`wlan0:wifi:connected:Cafe\: 2nd floor`)
	if len(got) != 4 || got[3] != "Cafe: 2nd floor" {
		t.Fatalf("%q", got)
	}
}

func TestParseNMDevices(t *testing.T) {
	out := "enp3s0:ethernet:unavailable:--\nwlp2s0:wifi:connected:Home Net\nlo:loopback:unmanaged:--\n"
	if dev, conn, ok := ParseNMDevices(out); !ok || dev != "wlp2s0" || conn != "Home Net" {
		t.Fatalf("%q %q %v", dev, conn, ok)
	}
	if _, conn, _ := ParseNMDevices("wlan0:wifi:disconnected:--\n"); conn != "" {
		t.Fatalf("connection %q on a disconnected device", conn)
	}
	if _, _, ok := ParseNMDevices("eth0:ethernet:connected:Wired\n"); ok {
		t.Fatal("found Wi-Fi where there is none")
	}
}

// fakeNM answers nmcli like NetworkManager on a laptop connected to "HomeSecretNet".
// For `connection up ... passwd-file F` it records F's path and content in secrets.
func fakeNM(t *testing.T, ip *string, calls *[]string) *NetworkManager {
	return fakeNMSecrets(t, ip, calls, map[string]string{})
}

// unixModes: Windows has no Unix permission bits; os.Stat reports 0666 or 0444 there.
var unixModes = runtime.GOOS != "windows"

func fakeNMSecrets(t *testing.T, ip *string, calls *[]string, secrets map[string]string) *NetworkManager {
	return &NetworkManager{
		IP: func(string) string { return *ip },
		Run: func(_ context.Context, name string, args ...string) (string, error) {
			c := strings.Join(args, " ")
			*calls = append(*calls, c)
			if len(args) > 1 && args[len(args)-2] == "passwd-file" {
				path := args[len(args)-1]
				b, err := os.ReadFile(path)
				if err != nil {
					t.Errorf("passwd-file: %v", err)
				}
				if st, err := os.Stat(path); err == nil && unixModes && st.Mode().Perm() != 0o600 {
					t.Errorf("passwd-file mode %v", st.Mode())
				}
				secrets[path] = string(b)
			}
			switch {
			case strings.HasPrefix(c, "-t -f DEVICE"):
				return "wlp2s0:wifi:connected:HomeSecretNet\n", nil
			case c == "-t radio wifi":
				return "enabled\n", nil
			case strings.HasPrefix(c, "-t -f NAME"):
				return "HomeSecretNet\nCafeSecretNet\n", nil
			case strings.HasPrefix(c, "--wait 20 connection up id OsmoAction"):
				*ip = "192.168.2.20"
			case strings.HasPrefix(c, "connection up id HomeSecretNet"):
				*ip = "10.0.0.5"
			}
			return "", nil
		},
	}
}

func TestNetworkManagerRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	var calls []string
	ip := "10.0.0.5"
	secrets := map[string]string{}
	n := fakeNMSecrets(t, &ip, &calls, secrets)
	n.Log = debuglog.New(&buf)
	ctx := context.Background()
	if err := n.Prepare(ctx); err != nil || n.Interface() != "wlp2s0" {
		t.Fatalf("prepare: %v %q", err, n.Interface())
	}
	addr, err := n.Connect(ctx, "OsmoAction", "hunter2pass!", time.Second, quiet)
	if err != nil || addr != "192.168.2.20" {
		t.Fatalf("connect: %q %v", addr, err)
	}
	if err := n.Restore("OsmoAction", "", quiet); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(calls, "\n")
	for _, want := range []string{
		"connection add type wifi con-name OsmoAction ifname wlp2s0 ssid OsmoAction wifi-sec.key-mgmt wpa-psk wifi-sec.psk-flags 2 connection.autoconnect no",
		"--wait 20 connection up id OsmoAction ifname wlp2s0 passwd-file ",
		"connection delete id OsmoAction",
		"connection up id HomeSecretNet ifname wlp2s0",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in:\n%s", want, joined)
		}
	}
	// The password goes only through the passwd-file, which is gone afterwards.
	if strings.Contains(joined, "hunter2pass!") {
		t.Errorf("password on the command line:\n%s", joined)
	}
	if len(secrets) != 1 {
		t.Fatalf("passwd-file used %d times", len(secrets))
	}
	for path, content := range secrets {
		if content != "802-11-wireless-security.psk:hunter2pass!\n" {
			t.Errorf("passwd-file content %q", content)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("passwd-file %s left behind", path)
		}
	}
	for _, secret := range []string{"hunter2pass!", "SecretNet"} {
		if strings.Contains(buf.String(), secret) {
			t.Errorf("%q in the log:\n%s", secret, buf.String())
		}
	}
}

func TestNetworkManagerKeepsPreexistingCameraProfile(t *testing.T) {
	var calls []string
	ip := "10.0.0.5"
	n := fakeNM(t, &ip, &calls)
	ctx := context.Background()
	if err := n.Prepare(ctx); err != nil {
		t.Fatal(err)
	}
	n.profiles = append(n.profiles, "OsmoAction")
	if err := n.Restore("OsmoAction", "", quiet); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(calls, "\n"), "connection delete") {
		t.Fatalf("deleted a profile the user had: %v", calls)
	}
}

const netshInterfaces = `
There is 1 interface on the system:

    Name                   : Wi-Fi
    Description            : Intel(R) Wi-Fi 6 AX201 160MHz
    GUID                   : 00000000-0000-0000-0000-000000000000
    Physical address       : 00:00:00:00:00:00
    State                  : connected
    SSID                   : HomeSecretNet
    BSSID                  : 00:00:00:00:00:00
    Network type           : Infrastructure
    Profile                : HomeSecretNet
`

const netshProfiles = `
Profiles on interface Wi-Fi:

Group policy profiles (read only)
---------------------------------
    <None>

User profiles
-------------
    All User Profile     : HomeSecretNet
    All User Profile     : CafeSecretNet
`

func TestParseNetsh(t *testing.T) {
	list := ParseNetshInterfaces(netshInterfaces)
	if len(list) != 1 || list[0].Name != "Wi-Fi" || list[0].State != "connected" || list[0].Profile != "HomeSecretNet" {
		t.Fatalf("%+v", list)
	}
	if p := ParseNetshProfiles(netshProfiles); len(p) != 2 || p[1] != "CafeSecretNet" {
		t.Fatalf("%q", p)
	}
}

func TestProfileXMLEscapes(t *testing.T) {
	x := string(ProfileXML("Cam<1>", `p&ss"w`))
	if !strings.Contains(x, "<name>Cam&lt;1&gt;</name>") || !strings.Contains(x, "<keyMaterial>p&amp;ss&#34;w</keyMaterial>") ||
		!strings.Contains(x, "<connectionMode>manual</connectionMode>") {
		t.Fatal(x)
	}
}

func TestNetshRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	var calls []string
	ip := "10.0.0.5"
	var profileFile, profileDir string
	w := &Netsh{
		Log: debuglog.New(&buf),
		IP:  func(string) string { return ip },
		Run: func(_ context.Context, name string, args ...string) (string, error) {
			c := strings.Join(args, " ")
			calls = append(calls, c)
			switch {
			case c == "wlan show interfaces":
				return netshInterfaces, nil
			case c == "wlan show profiles":
				return netshProfiles, nil
			case strings.HasPrefix(c, "wlan connect name=OsmoAction"):
				ip = "192.168.2.20"
			case strings.HasPrefix(c, "wlan connect name=HomeSecretNet"):
				ip = "10.0.0.5"
			}
			return "", nil
		},
		RunIn: func(_ context.Context, dir, name string, args ...string) (string, error) {
			calls = append(calls, strings.Join(args, " "))
			profileDir = dir
			b, err := os.ReadFile(filepath.Join(dir, "camera-profile.xml"))
			profileFile = string(b)
			return "", err
		},
	}
	ctx := context.Background()
	if err := w.Prepare(ctx); err != nil || w.Interface() != "Wi-Fi" {
		t.Fatalf("prepare: %v %q", err, w.Interface())
	}
	addr, err := w.Connect(ctx, "OsmoAction", "hunter2pass!", time.Second, quiet)
	if err != nil || addr != "192.168.2.20" {
		t.Fatalf("connect: %q %v", addr, err)
	}
	if _, err := os.Stat(profileDir); !os.IsNotExist(err) {
		t.Errorf("profile directory %s left behind", profileDir)
	}
	if !strings.Contains(profileFile, "<keyMaterial>hunter2pass!</keyMaterial>") {
		t.Fatalf("profile:\n%s", profileFile)
	}
	if err := w.Restore("OsmoAction", "", quiet); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(calls, "\n")
	for _, want := range []string{
		"wlan add profile filename=camera-profile.xml interface=Wi-Fi user=current",
		"wlan connect name=OsmoAction ssid=OsmoAction interface=Wi-Fi",
		"wlan delete profile name=OsmoAction interface=Wi-Fi",
		"wlan connect name=HomeSecretNet interface=Wi-Fi",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in:\n%s", want, joined)
		}
	}
	for _, secret := range []string{"hunter2pass!", "SecretNet"} {
		if strings.Contains(buf.String(), secret) {
			t.Errorf("%q in the log:\n%s", secret, buf.String())
		}
	}
}

func TestMacRestoreNeverLogsHomeNetwork(t *testing.T) {
	var buf bytes.Buffer
	m := &Mac{Log: debuglog.New(&buf), Run: func(_ context.Context, name string, args ...string) (string, error) {
		if name == "ipconfig" {
			return "10.0.0.5\n", nil
		}
		return "", nil
	}}
	snap := Snapshot{Iface: "en0", PowerOn: true, Address: "10.0.0.5", Preferred: []string{"OsmoAction"}}
	if err := m.restore(snap, "OsmoAction", "HomeSecretNet", quiet); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), "SecretNet") {
		t.Fatalf("home network in the log:\n%s", buf.String())
	}
}
