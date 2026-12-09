package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Padomart/osmo-sync/pkg/osmo"
	"github.com/Padomart/osmo-sync/pkg/osmo/osmotest"
)

func fakeCamera(t *testing.T) *osmotest.Transport {
	t.Helper()
	t.Setenv("OSMO_SYNC_CONFIG_DIR", t.TempDir())
	files, raw, err := osmotest.LoadDump("../../internal/manifest/testdata/a5p_series_41.bin")
	if err != nil {
		t.Fatal(err)
	}
	ft := osmotest.New(osmotest.Camera{Files: files, Dump: raw})
	t.Cleanup(ft.Close)
	return ft
}

func runCLI(t *testing.T, ft *osmotest.Transport, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	var out, errOut bytes.Buffer
	code = run(args, env{stdout: &out, stderr: &errOut, transport: ft})
	return out.String(), errOut.String(), code
}

// The text output keeps the lines and their order from before the core existed.
func TestListText(t *testing.T) {
	ft := fakeCamera(t)
	dump := filepath.Join(t.TempDir(), "d.bin")
	out, errOut, code := runCLI(t, ft, "list", "--dump-manifest", dump)
	if code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, out, errOut)
	}
	wantOrder := []string{
		"looking for the camera (up to 10s)...",
		"found OsmoAction  rssi -50  model OsmoAction5Pro  id 00000000-0000-0000-0000-0000000000a5",
		"waking the camera over BLE (own identifier)...",
		`joining the camera's Wi-Fi "OsmoAction" on fake0...`,
		"  on the camera network as 192.168.2.20",
		"opening the datalink...",
		"saving raw list frames to " + dump,
		"listing media...",
		"expanding 1 series...",
		"  camera storage (active store): 100.0 GiB free of 128.0 GiB",
		"restoring Wi-Fi...",
		"STORE     TAKEN                SIZE",
		"internal  2026-12-08 21:12:42  2.7 MiB           DCIM/DJI_001/DJI_20261208211242_0135_D_001.JPG",
		"49 files: SD 0 (0 B), internal 49 (18.5 GiB), 2 without a size in the manifest",
	}
	at := 0
	for _, w := range wantOrder {
		i := strings.Index(out[at:], w)
		if i < 0 {
			t.Fatalf("missing (or out of order) %q in:\n%s", w, out)
		}
		at += i + len(w)
	}
	if b, _ := os.ReadFile(dump); len(b) == 0 {
		t.Error("empty dump")
	}
	if ft.OnCameraNetwork() {
		t.Error("left on the camera network")
	}
}

func TestSyncAndJSON(t *testing.T) {
	ft := fakeCamera(t)
	dest := t.TempDir()
	// Only the 13 files of 2026-12-08 are small enough to fetch in a test; older ones
	// are made to look downloaded already.
	files, _, _ := osmotest.LoadDump("../../internal/manifest/testdata/a5p_series_41.bin")
	for _, f := range files {
		if f.Date() != "2026-12-08" {
			// Sparse, of the right size: 18 GiB of these must not take the disk (NTFS).
			if err := osmotest.Placeholder(filepath.Join(dest, f.Date(), f.Name), max(f.Size, f.SizeHint)); err != nil {
				t.Fatal(err)
			}
		}
	}
	// The first sync has no history to start from: an error with a hint, before Wi-Fi.
	out, errOut, code := runCLI(t, ft, "sync", "--dest", dest)
	if code != 1 || !strings.Contains(errOut, "error: no earlier sync with OsmoAction is recorded") ||
		!strings.Contains(errOut, "hint: this is the first sync with this camera: pass --since YYYY-MM-DD") || ft.Joins() != 0 {
		t.Fatalf("first sync: exit %d, joins %d\n%s\n%s", code, ft.Joins(), out, errOut)
	}
	if _, errOut, code := runCLI(t, ft, "sync", "--all", "--since", "2026-12-01", "--dest", dest); code != 1 || !strings.Contains(errOut, "exclude each other") {
		t.Fatalf("--all --since: exit %d\n%s", code, errOut)
	}

	out, errOut, code = runCLI(t, ft, "--json", "sync", "--all", "--dest", dest)
	if code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, out, errOut)
	}
	types := map[string]int{}
	sc := bufio.NewScanner(strings.NewReader(out))
	var last, lastState map[string]any
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("not JSON: %q", sc.Text())
		}
		if _, ok := m["time"].(string); !ok {
			t.Fatalf("no time: %q", sc.Text())
		}
		types[m["type"].(string)]++
		if m["type"] == "file_done" && (m["op_kind"] != "sync" || m["op_id"] == nil) {
			t.Fatalf("no operation: %q", sc.Text())
		}
		if m["type"] == "state_changed" {
			lastState = m["state"].(map[string]any)
			continue
		}
		last = m
	}
	if types["file_done"] != 13 || types["file_skipped"] != 36 || types["wifi_restored"] != 1 || types["cli_line"] != 0 || types["state_changed"] == 0 {
		t.Fatalf("event counts %v", types)
	}
	if last["type"] != "disconnected" {
		t.Errorf("last event %v", last)
	}
	// The last state: idle, back on the usual network, the sync recorded.
	if lastState["op"] != nil || lastState["link"] != "none" || lastState["wifi"] != "usual" ||
		lastState["camera"].(map[string]any)["last_sync"] == nil {
		t.Errorf("last state %v", lastState)
	}
	sum := 0
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, `"type":"pull_done"`) && strings.Contains(line, `"saved":13`) {
			sum++
		}
	}
	if sum != 1 {
		t.Errorf("pull_done with 13 saved: %d", sum)
	}

	// The next sync takes what was shot from the newest file of the last one on.
	out, errOut, code = runCLI(t, ft, "sync", "--dest", dest)
	if code != 0 || !strings.Contains(out, "sync: files taken from 2026-12-08 21:16:11 on (camera clock) or numbered after it, new since the last sync at ") ||
		!strings.Contains(out, "49 files on the camera, 1 to consider") || !strings.Contains(out, "saved 0 (0 B), already there 1") {
		t.Fatalf("second sync: exit %d\n%s\n%s", code, out, errOut)
	}
	if ft.OnCameraNetwork() {
		t.Error("left on the camera network")
	}
}

func TestErrorWithHint(t *testing.T) {
	ft := fakeCamera(t)
	out, errOut, code := runCLI(t, ft, "--camera", "Pocket", "list")
	if code != 1 || !strings.Contains(errOut, `error: no camera matching "Pocket" found`) || !strings.Contains(errOut, "hint: ") {
		t.Fatalf("exit %d\n%s\n%s", code, out, errOut)
	}
	out, _, _ = runCLI(t, ft, "--json", "--camera", "Pocket", "list")
	if !strings.Contains(out, `"type":"error"`) || !strings.Contains(out, `"kind":"camera_not_found"`) {
		t.Fatalf("json:\n%s", out)
	}
}

func TestHelpExitsZero(t *testing.T) {
	if _, _, code := runCLI(t, nil, "--help"); code != 0 {
		t.Fatalf("exit %d", code)
	}
}

// The binary carries its license and the third-party ones, as plain text.
func TestLicenses(t *testing.T) {
	out, errOut, code := runCLI(t, nil, "licenses")
	if code != 0 || errOut != "" {
		t.Fatalf("exit %d\n%s", code, errOut)
	}
	for _, want := range []string{
		"\nLICENSE\n", "MIT License", "Artur Dzhankulanov",
		"\nTHIRD_PARTY_LICENSES\n", "dji-remote",
		"\nTHIRD_PARTY_LICENSES_GO\n", "Copyright 2009 The Go Authors", "charm.land/bubbletea/v2", "tinygo.org/x/bluetooth",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in the output", want)
		}
	}
	if strings.Contains(out, "\x1b") || strings.Contains(out, "\r") {
		t.Error("not plain text")
	}
	if _, _, code := runCLI(t, nil, "licenses", "x"); code != 2 {
		t.Errorf("licenses x: exit %d", code)
	}
}

func TestShowPullText(t *testing.T) {
	if os.Getenv("SHOW") == "" {
		t.Skip()
	}
	ft := fakeCamera(t)
	out, errOut, _ := runCLI(t, ft, "pull", "--since", "2026-12-08", "--dest", t.TempDir())
	t.Log("\n" + out + errOut)
}

// --debug writes a new log in the user cache directory, keeps the last 20 there and
// prints its path at the start and at exit; --log writes where it is told.
func TestDebugLogLocation(t *testing.T) {
	cache := t.TempDir()
	t.Setenv("HOME", cache)                                    // macOS: ~/Library/Caches
	t.Setenv("XDG_CACHE_HOME", filepath.Join(cache, ".cache")) // Linux
	t.Setenv("LocalAppData", filepath.Join(cache, "AppData"))  // Windows
	dir, err := osmo.LogDir()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(dir, cache) || filepath.Base(dir) != "logs" {
		t.Fatalf("log dir %s, want under %s", dir, cache)
	}
	fixture := "../../internal/manifest/testdata/a5p_series_41.bin"
	ft := fakeCamera(t)
	for range osmo.KeepLogs + 3 {
		if _, errOut, code := runCLI(t, ft, "--debug", "list", "--replay", fixture); code != 0 {
			t.Fatalf("exit %d: %s", code, errOut)
		}
	}
	_, errOut, _ := runCLI(t, ft, "list", "--replay", fixture, "--debug")
	logs, _ := filepath.Glob(filepath.Join(dir, "osmo-sync-*.log"))
	if len(logs) != osmo.KeepLogs {
		t.Errorf("%d logs in %s, want %d", len(logs), dir, osmo.KeepLogs)
	}
	lines := strings.Split(strings.TrimSpace(errOut), "\n")
	last := lines[len(lines)-1]
	path := strings.TrimPrefix(last, "debug log: ")
	if !strings.HasPrefix(last, "debug log: ") || filepath.Dir(path) != dir || !strings.HasPrefix(lines[0], last) {
		t.Errorf("stderr does not start and end with the log path in %s:\n%s", dir, errOut)
	}
	if fi, err := os.Stat(path); err != nil || (runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600) {
		t.Errorf("log %s: %v %v", path, fi, err)
	}

	explicit := filepath.Join(t.TempDir(), "mine.log")
	_, errOut, _ = runCLI(t, ft, "--log", explicit, "list", "--replay", fixture)
	if !strings.Contains(errOut, "debug log: "+explicit) {
		t.Errorf("--log: %s", errOut)
	}
	if b, err := os.ReadFile(explicit); err != nil || !strings.Contains(string(b), "osmo-sync debug log") {
		t.Errorf("--log file: %v", err)
	}
	if after, _ := filepath.Glob(filepath.Join(dir, "osmo-sync-*.log")); len(after) != osmo.KeepLogs {
		t.Errorf("--log touched the log directory: %d logs", len(after))
	}
}

// --demo runs a command against the simulated camera in a temporary folder, which is
// gone afterwards; it refuses --dest, and the help does not list it.
func TestDemo(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp) // os.MkdirTemp on Unix
	t.Setenv("TMP", tmp)    // and on Windows
	t.Setenv("OSMO_SYNC_CONFIG_DIR", filepath.Join(t.TempDir(), "user-config"))
	var out, errOut bytes.Buffer
	code := run([]string{"--demo", "sync", "--json"}, env{stdout: &out, stderr: &errOut, demoScale: 0.01})
	if code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, out.String(), errOut.String())
	}
	var saved int
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var ev struct {
			Type    string `json:"type"`
			Summary struct {
				Saved int `json:"saved"`
			} `json:"summary"`
		}
		if json.Unmarshal([]byte(line), &ev) == nil && ev.Type == "pull_done" {
			saved = ev.Summary.Saved
		}
	}
	if saved != osmotest.DemoFresh+8 { // the newest 5 items, one a 9-frame burst
		t.Errorf("saved %d\n%s", saved, out.String())
	}
	if !strings.Contains(errOut.String(), "demo: a simulated camera") {
		t.Errorf("no demo notice: %s", errOut.String())
	}
	if left, _ := os.ReadDir(tmp); len(left) != 0 {
		t.Errorf("demo folder left behind: %v", left)
	}
	if _, err := os.Stat(filepath.Join(os.Getenv("OSMO_SYNC_CONFIG_DIR"), "config.json")); err == nil {
		t.Error("the demo wrote the user's config")
	}

	errOut.Reset()
	if code := run([]string{"--demo", "pull", "--dest", t.TempDir()}, env{stdout: &out, stderr: &errOut}); code != 2 ||
		!strings.Contains(errOut.String(), "--dest cannot be used with --demo") {
		t.Errorf("--demo --dest: exit %d, %s", code, errOut.String())
	}

	var help bytes.Buffer
	fs := flag.NewFlagSet("x", flag.ContinueOnError)
	fs.SetOutput(&help)
	(&globals{}).register(fs)
	printFlags(fs)
	if strings.Contains(help.String(), "demo") || !strings.Contains(help.String(), "-json") {
		t.Errorf("help:\n%s", help.String())
	}
}

// status reads the camera's status over the remote link, in text and JSON.
func TestStatus(t *testing.T) {
	ft := fakeCamera(t)
	out, errOut, code := runCLI(t, ft, "status")
	if code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, out, errOut)
	}
	for _, w := range []string{
		"connecting to the camera as a remote (first time: it asks for confirmation)...",
		">>> Confirm on the camera screen: it shows the code ",
		"mode:      video (4K 60fps)",
		"state:     idle",
		"battery:   87%",
		"storage:   98000 MB free, 3:00:00 of video left",
	} {
		if !strings.Contains(out, w) {
			t.Errorf("missing %q in:\n%s", w, out)
		}
	}
	out, errOut, code = runCLI(t, ft, "--json", "status")
	if code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, out, errOut)
	}
	var types []string
	var result map[string]any
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		var ev map[string]any
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			t.Fatalf("not JSON: %s", sc.Text())
		}
		types = append(types, ev["type"].(string))
		if ev["type"] == "result" {
			result = ev["result"].(map[string]any)
		}
	}
	if strings.Contains(strings.Join(types, " "), "pairing_approval_needed") {
		t.Errorf("paired again: %v", types)
	}
	if result == nil || result["mode"] != "video" || result["state"] != "idle" || result["battery_percent"] != 87.0 {
		t.Errorf("result %v (events %v)", result, types)
	}
}

func TestControlCommands(t *testing.T) {
	ft := fakeCamera(t)
	run := func(args ...string) (string, string, int) { return runCLI(t, ft, args...) }

	out, errOut, code := run("photo")
	if code != 1 || !strings.Contains(errOut, "camera is not in photo mode") {
		t.Errorf("photo in video mode: exit %d\n%s\n%s", code, out, errOut)
	}
	out, errOut, code = run("record", "start")
	if code != 0 || !strings.Contains(out, "recording (") || !strings.Contains(out, "keeps recording after osmo-sync exits") {
		t.Errorf("record start: exit %d\n%s\n%s", code, out, errOut)
	}
	out, errOut, code = run("record", "start")
	if code != 1 || !strings.Contains(errOut, "already recording") || !strings.Contains(out, "keeps recording") {
		t.Errorf("record start again: exit %d\n%s\n%s", code, out, errOut)
	}
	out, errOut, code = run("--json", "record", "stop")
	if code != 0 || !strings.Contains(out, `"type":"control_acked"`) || !strings.Contains(out, `"command":"record"`) || strings.Contains(out, "keeps recording") {
		t.Errorf("record stop: exit %d\n%s\n%s", code, out, errOut)
	}
	for _, args := range [][]string{{"mode", "live"}, {"mode", "uvc"}, {"mode"}, {"record"}, {"record", "pause"}, {"photo", "now"}} {
		if _, errOut, code := run(args...); code != 1 || !strings.Contains(errOut, "error:") {
			t.Errorf("%v: exit %d %s", args, code, errOut)
		}
	}
	if out, _, code := run("mode", "photo"); code != 0 || !strings.Contains(out, "mode: photo") {
		t.Errorf("mode photo: exit %d\n%s", code, out)
	}
	if out, errOut, code := run("photo"); code != 0 || !strings.Contains(out, "photo taken") {
		t.Errorf("photo: exit %d\n%s\n%s", code, out, errOut)
	}
	if got := strings.Join(ft.Commands(), ", "); got != "record start, record stop, mode photo, record start" {
		t.Errorf("commands sent: %s", got)
	}
	if out, _, code := run("mode", "--list"); code != 0 || !strings.Contains(out, "slow_motion") || strings.Contains(out, "live") {
		t.Errorf("mode --list: %s", out)
	}
}

// shutter does what the camera's button does in the current mode.
func TestShutterCommand(t *testing.T) {
	ft := fakeCamera(t)
	for _, want := range []string{"recording (", "stopped: "} {
		out, errOut, code := runCLI(t, ft, "shutter")
		if code != 0 || !strings.Contains(out, want) {
			t.Fatalf("want %q: exit %d\n%s\n%s", want, code, out, errOut)
		}
	}
	if _, _, code := runCLI(t, ft, "mode", "photo"); code != 0 {
		t.Fatal("mode photo")
	}
	out, errOut, code := runCLI(t, ft, "--json", "shutter")
	if code != 0 || !strings.Contains(out, `"command":"shutter"`) || !strings.Contains(out, `"action":"take_photo"`) {
		t.Fatalf("photo: exit %d\n%s\n%s", code, out, errOut)
	}
	if got := strings.Join(ft.Commands(), ", "); got != "record start, record stop, mode photo, record start" {
		t.Errorf("commands sent: %s", got)
	}
}

// While another osmo-sync uses the camera, a command says so and sends nothing.
func TestCameraBusyElsewhere(t *testing.T) {
	ft := fakeCamera(t)
	other := osmotest.New(osmotest.Camera{})
	t.Cleanup(other.Close)
	c, err := osmo.New(osmo.Options{Transport: other}) // the same config directory
	if err != nil {
		t.Fatal(err)
	}
	k, err := c.OpenControl(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	out, errOut, code := runCLI(t, ft, "shutter")
	if code != 1 || !strings.Contains(errOut, "camera is busy: another osmo-sync (PID") || !strings.Contains(errOut, "hint: Another osmo-sync") {
		t.Errorf("exit %d\n%s\n%s", code, out, errOut)
	}
	if len(ft.Commands()) != 0 || len(ft.RemoteConnections()) != 0 {
		t.Errorf("the camera was used: %v %v", ft.Commands(), ft.RemoteConnections())
	}
}
