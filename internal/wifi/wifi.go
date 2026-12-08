// Package wifi moves this computer onto the camera's access point and back.
//
// Each OS has its own backend behind Backend: networksetup(8) on macOS, nmcli(1)
// (NetworkManager) on Linux and `netsh wlan` on Windows. New picks the one for the
// running OS; on any other OS it returns ErrUnsupported. The backends shell out to
// the system tools and never log the camera password or the names of the user's
// networks.
package wifi

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/Padomart/osmo-sync/internal/debuglog"
)

// CameraSubnet is the prefix of the addresses the camera's DHCP server hands out
// (the camera itself is 192.168.2.1).
const CameraSubnet = "192.168.2."

// ErrUnsupported is returned by New on an OS without a Wi-Fi backend.
var ErrUnsupported = errors.New("automatic Wi-Fi switching is not implemented on this OS")

// Say prints a progress line for the user.
type Say func(format string, a ...any)

// Backend joins the camera's access point and puts Wi-Fi back afterwards.
type Backend interface {
	// Prepare finds the Wi-Fi adapter and records the state Restore returns to.
	Prepare(ctx context.Context) error
	// Interface names the Wi-Fi adapter (after Prepare).
	Interface() string
	// Connect joins the camera network, retrying while its access point comes up,
	// and returns this computer's address on it (192.168.2.x).
	Connect(ctx context.Context, ssid, password string, timeout time.Duration, say Say) (string, error)
	// Restore leaves the camera network and returns to the state recorded by
	// Prepare, or joins homeSSID if it is set. It uses its own context, so it
	// still runs after Ctrl-C.
	Restore(cameraSSID, homeSSID string, say Say) error
}

// OnCamera reports whether addr is on the camera's subnet.
func OnCamera(addr string) bool { return strings.HasPrefix(addr, CameraSubnet) }

// Runner runs an external command and returns its combined output. Tests replace it.
type Runner func(ctx context.Context, name string, args ...string) (string, error)

func execRunner(ctx context.Context, name string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	return string(out), err
}

// redact says what of a command may go to the debug log.
type redact struct {
	secret  int   // index of the argument holding a password, -1 for none
	private []int // indexes of arguments naming the user's networks
	output  bool  // the output names the user's networks: log only its size
}

var logAll = redact{secret: -1}

// run executes a command through r (or os/exec) and logs it with r's redactions.
func run(ctx context.Context, log *debuglog.Logger, r Runner, red redact, name string, args ...string) (string, error) {
	shown := make([]string, len(args))
	for i, a := range args {
		shown[i] = a
		if i == red.secret {
			shown[i] = "<password>"
		}
		for _, p := range red.private {
			if i == p {
				shown[i] = "<network>"
			}
		}
	}
	if r == nil {
		r = execRunner
	}
	out, err := r(ctx, name, args...)
	if red.output {
		log.Eventf("exec: %s %s -> err=%v (%d bytes of output, not logged: network names)", name, strings.Join(shown, " "), err, len(out))
	} else {
		log.Eventf("exec: %s %s -> err=%v out=%q", name, strings.Join(shown, " "), err, strings.TrimSpace(out))
	}
	return out, err
}

// interfaceIPv4 returns the first IPv4 address of the named interface, "" if none.
func interfaceIPv4(name string) string {
	ifc, err := net.InterfaceByName(name)
	if err != nil {
		return ""
	}
	addrs, err := ifc.Addrs()
	if err != nil {
		return ""
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil {
			return n.IP.String()
		}
	}
	return ""
}

// waitFor polls addr until ok accepts it or d passes.
func waitFor(ctx context.Context, addr func() string, ok func(string) bool, d time.Duration, what string) (string, error) {
	end := time.Now().Add(d)
	for {
		if a := addr(); a != "" && ok(a) {
			return a, nil
		}
		if time.Now().After(end) {
			return "", fmt.Errorf("timeout waiting for %s", what)
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// retryJoin calls join until it succeeds or the deadline passes, pausing 3 s between
// attempts while the camera's access point comes up.
func retryJoin(ctx context.Context, ssid string, timeout time.Duration, say Say, join func() (string, string)) (string, error) {
	deadline := time.Now().Add(timeout)
	for attempt := 1; ; attempt++ {
		addr, msg := join()
		if msg == "" {
			return addr, nil
		}
		if time.Now().After(deadline) {
			return "", fmt.Errorf("could not join %q: %s", ssid, msg)
		}
		say("join attempt %d: %s; retrying (the camera's access point may still be starting)", attempt, firstLine(msg))
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
}

// withSecretFile writes content to name in a fresh private temp directory (file mode
// 0600), calls fn with the directory and the file's full path, and removes both when
// fn returns, so a password never stays on disk longer than the command that reads it.
func withSecretFile(name string, content []byte, fn func(dir, path string) error) error {
	dir, err := os.MkdirTemp("", "osmo-sync-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, content, 0o600); err != nil {
		return err
	}
	return fn(dir, path)
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
