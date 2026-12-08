package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"osmo-sync/pkg/osmo/osmotest"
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
			p := filepath.Join(dest, f.Date(), f.Name)
			os.MkdirAll(filepath.Dir(p), 0o755)
			fh, err := os.Create(p) // sparse, of the right size
			if err != nil {
				t.Fatal(err)
			}
			fh.Truncate(max(f.Size, f.SizeHint))
			fh.Close()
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
	var last map[string]any
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("not JSON: %q", sc.Text())
		}
		if _, ok := m["time"].(string); !ok {
			t.Fatalf("no time: %q", sc.Text())
		}
		types[m["type"].(string)]++
		last = m
	}
	if types["file_done"] != 13 || types["file_skipped"] != 36 || types["wifi_restored"] != 1 || types["cli_line"] != 0 {
		t.Fatalf("event counts %v", types)
	}
	if last["type"] != "disconnected" {
		t.Errorf("last event %v", last)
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

func TestShowPullText(t *testing.T) {
	if os.Getenv("SHOW") == "" {
		t.Skip()
	}
	ft := fakeCamera(t)
	out, errOut, _ := runCLI(t, ft, "pull", "--since", "2026-12-08", "--dest", t.TempDir())
	t.Log("\n" + out + errOut)
}
