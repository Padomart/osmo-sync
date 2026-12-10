package tui

import (
	"bytes"
	"context"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/exp/teatest/v2"
	"github.com/charmbracelet/x/vt"

	"github.com/Padomart/osmo-sync/pkg/osmo"
	"github.com/Padomart/osmo-sync/pkg/osmo/osmotest"
)

// cameraFiles: a burst of three photos, a photo and two videos, small enough to fetch.
func cameraFiles() []osmo.File {
	day := time.Date(2026, 12, 8, 21, 0, 0, 0, time.Local)
	mk := func(n int, at time.Duration, ext string, size int64, series string, idx int) osmo.File {
		taken := day.Add(at)
		name := fmt.Sprintf("DJI_%s_%04d_D.%s", taken.Format("20060102150405"), n, ext)
		if series != "" {
			name = fmt.Sprintf("%s_%03d.%s", series, idx, ext)
		}
		f := osmo.File{Name: name, Path: "DCIM/DJI_001/" + name, Ext: ext, Kind: osmo.KindPhoto,
			Storage: osmo.StorageInternal, Size: size, Taken: taken, Series: series, SeriesIndex: idx}
		if ext == "MP4" {
			f.Kind, f.Duration, f.Resolution, f.FPS = osmo.KindVideo, 75*time.Second, "2688x1512", 120
		}
		return f
	}
	burst := "DJI_20261208211242_0135_D"
	return []osmo.File{
		mk(133, 0, "MP4", 3<<20, "", 0),
		mk(134, 10*time.Minute, "JPG", 300<<10, "", 0),
		mk(135, 12*time.Minute+42*time.Second, "JPG", 200<<10, burst, 1),
		mk(135, 12*time.Minute+42*time.Second, "JPG", 200<<10, burst, 2),
		mk(135, 12*time.Minute+42*time.Second, "JPG", 200<<10, burst, 3),
		mk(137, 16*time.Minute, "MP4", 2<<20, "", 0),
	}
}

type fixture struct {
	m    *Model
	ft   *osmotest.Transport
	dest string
	dir  string
}

func newFixture(t *testing.T, cam osmotest.Camera) fixture {
	t.Helper()
	if cam.Files == nil {
		cam.Files = cameraFiles()
	}
	ft := osmotest.New(cam)
	t.Cleanup(ft.Close)
	dir, dest := t.TempDir(), t.TempDir()
	m, err := New(Options{Client: func(ev chan<- osmo.Event, debug bool) (*osmo.Client, string, func(), error) {
		c, err := osmo.New(osmo.Options{Transport: ft, Events: ev, ConfigDir: dir})
		if !debug {
			return c, "", nil, err
		}
		return c, filepath.Join(dir, "debug.log"), func() {}, err
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.client.SaveSettings(osmo.Settings{Dest: dest}); err != nil {
		t.Fatal(err)
	}
	m.settings = m.client.Settings()
	return fixture{m: m, ft: ft, dest: dest, dir: dir}
}

func (f fixture) start(t *testing.T) *teatest.TestModel {
	return teatest.NewTestModel(t, f.m, teatest.WithInitialTermSize(80, 24))
}

// screens replays each test program's output on a virtual 80x24 terminal: Bubble Tea
// v2 redraws only the cells that change, so the text on screen is only found there.
var screens sync.Map // *teatest.TestModel -> *vt.Emulator

func screenOf(t *testing.T, tm *teatest.TestModel) *vt.Emulator {
	if e, ok := screens.Load(tm); ok {
		return e.(*vt.Emulator)
	}
	e := vt.NewEmulator(80, 24)
	go io.Copy(io.Discard, e) // the terminal's answers to queries
	screens.Store(tm, e)
	t.Cleanup(func() { e.Close(); screens.Delete(tm) })
	return e
}

// waitUntil feeds the program's output to its screen until ok accepts the screen text.
func waitUntil(t *testing.T, tm *teatest.TestModel, what string, ok func(screen string) bool) {
	t.Helper()
	e := screenOf(t, tm)
	buf := make([]byte, 64<<10)
	for deadline := time.Now().Add(10 * time.Second); ; {
		for {
			n, _ := tm.Output().Read(buf)
			if n == 0 {
				break
			}
			e.Write(bytes.ReplaceAll(buf[:n], []byte("\n"), []byte("\r\n"))) // a tty's ONLCR
		}
		if ok(e.String()) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("no %s on the screen after 10s:\n%s", what, e.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// waitFor waits until every text is on the screen at once.
func waitFor(t *testing.T, tm *teatest.TestModel, texts ...string) {
	t.Helper()
	waitUntil(t, tm, fmt.Sprintf("%q", texts), func(screen string) bool {
		for _, s := range texts {
			if !strings.Contains(screen, s) {
				return false
			}
		}
		return true
	})
}

func press(tm *teatest.TestModel, keys ...string) {
	for _, k := range keys {
		switch k {
		case "enter":
			tm.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
		case "esc":
			tm.Send(tea.KeyPressMsg{Code: tea.KeyEscape})
		case "tab":
			tm.Send(tea.KeyPressMsg{Code: tea.KeyTab})
		case "down":
			tm.Send(tea.KeyPressMsg{Code: tea.KeyDown})
		case "right":
			tm.Send(tea.KeyPressMsg{Code: tea.KeyRight})
		case "space":
			tm.Send(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
		case "ctrl+c":
			tm.Send(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
		case "ctrl+s":
			tm.Send(tea.KeyPressMsg{Code: 's', Mod: tea.ModCtrl})
		case "ctrl+u":
			tm.Send(tea.KeyPressMsg{Code: 'u', Mod: tea.ModCtrl})
		default:
			for _, r := range k {
				tm.Send(tea.KeyPressMsg{Code: r, Text: string(r)})
			}
		}
	}
}

func finish(t *testing.T, tm *teatest.TestModel) *Model {
	t.Helper()
	return tm.FinalModel(t, teatest.WithFinalTimeout(10*time.Second)).(*Model)
}

// The first sync asks where to start; "everything" downloads all, then the status bar
// shows the sync and Wi-Fi is back.
func TestFirstSyncThenEverything(t *testing.T) {
	f := newFixture(t, osmotest.Camera{})
	tm := f.start(t)
	waitFor(t, tm, "Sync new files", "Wi-Fi: usual", "no internet")
	press(tm, "enter")
	waitFor(t, tm, "This is the first sync with", "everything on the camera")
	if f.ft.Joins() != 0 {
		t.Error("joined the camera's Wi-Fi before knowing where to start")
	}
	press(tm, "a")
	waitFor(t, tm, "Saved 6", "Done.", "OsmoAction · last sync ")
	press(tm, "enter")
	waitFor(t, tm, "Sync new files")
	press(tm, "q")
	finish(t, tm)
	for _, file := range cameraFiles() {
		if !osmo.Downloaded(f.dest, file) {
			t.Errorf("%s not downloaded", file.Name)
		}
	}
	if f.ft.OnCameraNetwork() {
		t.Error("left on the camera network")
	}
}

// The first sync from a date: the date is typed, q goes into the field.
func TestFirstSyncFromDate(t *testing.T) {
	f := newFixture(t, osmotest.Camera{})
	tm := f.start(t)
	press(tm, "enter")
	waitFor(t, tm, "This is the first sync with")
	press(tm, "d", "q")
	waitFor(t, tm, "Start date:")
	press(tm, "esc", "d", "2026-13-01", "enter")
	waitFor(t, tm, "is not a date")
	press(tm, "esc", "d", "2026-12-08", "enter")
	waitFor(t, tm, "Sync: files from 2026-12-08 on", "Done.")
	press(tm, "q")
	finish(t, tm)
}

// Browse: series as one row, expandable; select, download, see ✓, leave: Wi-Fi back.
func TestBrowseSelectDownloadLeave(t *testing.T) {
	f := newFixture(t, osmotest.Camera{})
	tm := f.start(t)
	press(tm, "2")
	waitFor(t, tm, "Camera files", "▸ DJI_20261208211242_0135_D ×3", "series", "2688x1512 120", "1:15", "Wi-Fi: CAMERA")
	press(tm, "down", "right")
	waitFor(t, tm, "▾ DJI_20261208211242_0135_D ×3", "…_0135_D_002.JPG")
	press(tm, "space")
	waitFor(t, tm, "3 selected")
	press(tm, "enter")
	waitFor(t, tm, "Download 3 selected file(s)", "Done.")
	press(tm, "enter")
	waitFor(t, tm, "Camera files")
	press(tm, "esc")
	waitFor(t, tm, "Sync new files", "Wi-Fi: usual")
	if f.ft.OnCameraNetwork() {
		t.Error("left on the camera network")
	}
	press(tm, "q")
	m := finish(t, tm)
	if m.client.Connected() {
		t.Error("still connected")
	}
	n := 0
	for _, file := range cameraFiles() {
		if osmo.Downloaded(f.dest, file) {
			n++
		}
	}
	if n != 3 {
		t.Errorf("%d files downloaded, want the 3 of the burst", n)
	}
}

// Filter and storage switch narrow the table.
func TestBrowseFilterAndStorage(t *testing.T) {
	f := newFixture(t, osmotest.Camera{})
	tm := f.start(t)
	press(tm, "2")
	waitFor(t, tm, "Camera files", "4 shown")
	press(tm, "/", "0134")
	waitFor(t, tm, "1 shown")
	press(tm, "esc")
	waitFor(t, tm, "4 shown")
	press(tm, "tab")
	waitFor(t, tm, "SD card", "no files here")
	press(tm, "tab")
	waitFor(t, tm, "internal storage", "4 shown")
	press(tm, "ctrl+c")
	finish(t, tm)
	if f.ft.OnCameraNetwork() {
		t.Error("left on the camera network")
	}
}

// q while downloading: cancel, restore Wi-Fi, then quit; the partial file stays.
func TestQuitWhileDownloadingRestoresWiFi(t *testing.T) {
	files := cameraFiles()
	files[0].Size = 64 << 20
	// Restoring Wi-Fi takes a while, as on the camera, so the quitting state is drawn.
	f := newFixture(t, osmotest.Camera{Files: files, ChunkDelay: 20 * time.Millisecond, RestoreDelay: 300 * time.Millisecond})
	tm := f.start(t)
	press(tm, "enter")
	waitFor(t, tm, "This is the first sync with")
	press(tm, "a")
	waitFor(t, tm, "File 1/6")
	press(tm, "q")
	waitFor(t, tm, "Quitting when Wi-Fi is back")
	m := finish(t, tm)
	if f.ft.OnCameraNetwork() || f.ft.Restores() == 0 {
		t.Errorf("on camera network %v, restores %d", f.ft.OnCameraNetwork(), f.ft.Restores())
	}
	if m.op != nil || m.client.Connected() {
		t.Error("still running or connected after quitting")
	}
	if _, err := os.Stat(osmo.LocalPath(f.dest, files[0]) + ".part"); err != nil {
		t.Errorf("no .part kept: %v", err)
	}
	if h := m.client.History("00000000-0000-0000-0000-0000000000a5"); !h.LastSync.IsZero() {
		t.Error("a cancelled sync was recorded")
	}
}

// Esc cancels a download and keeps the UI.
func TestEscCancelsDownload(t *testing.T) {
	files := cameraFiles()
	files[0].Size = 64 << 20
	f := newFixture(t, osmotest.Camera{Files: files, ChunkDelay: 20 * time.Millisecond})
	tm := f.start(t)
	press(tm, "enter")
	waitFor(t, tm, "first sync")
	press(tm, "a")
	waitFor(t, tm, "File 1/6")
	press(tm, "esc")
	waitFor(t, tm, "Cancelled.")
	if f.ft.OnCameraNetwork() {
		t.Error("left on the camera network")
	}
	press(tm, "esc")
	waitFor(t, tm, "Sync new files")
	press(tm, "q")
	finish(t, tm)
}

// A signal (SIGTERM, SIGHUP) while browsing quits the same way.
func TestSignalWhileBrowsing(t *testing.T) {
	f := newFixture(t, osmotest.Camera{})
	tm := f.start(t)
	press(tm, "2")
	waitFor(t, tm, "Wi-Fi: CAMERA")
	tm.Send(quitRequestMsg{})
	finish(t, tm)
	if f.ft.OnCameraNetwork() {
		t.Error("left on the camera network")
	}
}

// Cleanup after the program ends any other way still restores Wi-Fi.
func TestCleanupDisconnects(t *testing.T) {
	f := newFixture(t, osmotest.Camera{})
	if err := f.m.client.Connect(t.Context()); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	f.m.Cleanup(&out)
	if f.ft.OnCameraNetwork() || !strings.Contains(out.String(), "restoring Wi-Fi") {
		t.Errorf("on camera network %v, output %q", f.ft.OnCameraNetwork(), out.String())
	}
}

// Settings are saved to the config file; the debug toggle reopens the client.
func TestSettingsSaved(t *testing.T) {
	f := newFixture(t, osmotest.Camera{})
	tm := f.start(t)
	press(tm, "5")
	waitFor(t, tm, "Settings", "Destination")
	other := filepath.Join(f.dir, "Osmo-q") // q types into the field
	press(tm, "ctrl+u")
	press(tm, other, "tab", "space", "tab", "space", "ctrl+s")
	waitFor(t, tm, "Settings saved to", "debug log on", "Debug log:", "debug.log")
	press(tm, "q")
	m := finish(t, tm)
	got := m.client.Settings()
	if got.Dest != other || got.Storage != "sd" || !got.Debug {
		t.Fatalf("settings %+v", got)
	}
	c, err := osmo.New(osmo.Options{Transport: f.ft, ConfigDir: f.dir})
	if err != nil {
		t.Fatal(err)
	}
	if c.Settings() != got {
		t.Fatalf("on disk %+v", c.Settings())
	}
}

// The status bar shows the camera's battery as last seen, by another osmo-sync too,
// with its age when no link is open.
func TestCachedBattery(t *testing.T) {
	defer func(d time.Duration) { refreshEvery = d }(refreshEvery)
	refreshEvery = 100 * time.Millisecond
	f := newFixture(t, osmotest.Camera{Pair: osmo.Approved})
	tm := f.start(t)
	press(tm, "4")
	waitFor(t, tm, "Paired with OsmoAction", "OsmoAction · never synced")
	other, err := osmo.New(osmo.Options{Transport: f.ft, ConfigDir: f.dir}) // `osmo-sync status` in another window
	if err != nil {
		t.Fatal(err)
	}
	st, err := other.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, tm, fmt.Sprintf("never synced · battery %d%% (just now)", st.Battery))
	press(tm, "enter")
	press(tm, "q")
	finish(t, tm)
}

// Pairing waits for the confirmation on the camera, with its timeout shown.
func TestPairingApproval(t *testing.T) {
	f := newFixture(t, osmotest.Camera{Pair: osmo.Approved, ApprovalDelay: 300 * time.Millisecond})
	tm := f.start(t)
	press(tm, "4")
	waitFor(t, tm, "Confirm the pairing request on the camera screen", "accept it on its screen")
	waitFor(t, tm, "Paired with OsmoAction", "approved on the camera", "OsmoAction · never synced")
	press(tm, "enter")
	waitFor(t, tm, "Sync new files")
	press(tm, "q")
	finish(t, tm)
}

// Errors are shown in place with a hint; the UI carries on.
func TestErrorWithHint(t *testing.T) {
	f := newFixture(t, osmotest.Camera{JoinErr: fmt.Errorf("the network did not come up")})
	tm := f.start(t)
	press(tm, "2")
	waitFor(t, tm, "✗", "the network did not come up", "Hint:")
	if f.ft.OnCameraNetwork() {
		t.Error("left on the camera network")
	}
	press(tm, "esc")
	waitFor(t, tm, "Sync new files")
	press(tm, "q")
	finish(t, tm)
}

// Diagnostics shows the camera's frames.
func TestProbe(t *testing.T) {
	f := newFixture(t, osmotest.Camera{})
	tm := f.start(t)
	press(tm, "6")
	waitFor(t, tm, "Diagnostics (probe)", "fff4", "Done")
	press(tm, "q")
	finish(t, tm)
}

// Every screen fits 80x24 and other sizes, and follows a resize.
func TestLayoutFits(t *testing.T) {
	f := newFixture(t, osmotest.Camera{})
	m := f.m
	m.browse = browseModel{listed: true, files: cameraFiles(), expanded: map[string]bool{"DJI_20261208211242_0135_D": true},
		selected: map[string]bool{}, downloaded: map[string]bool{}}
	m.browse.refresh(m)
	m.dl = newDownloads("Sync: new files", f.dest, scrHome)
	m.dl.event(osmo.FileProgress{Index: 2, Count: 6, Name: cameraFiles()[5].Name, Done: 1 << 20, Size: 2 << 20,
		BytesPerSec: 80 << 20, AllDone: 3 << 20, AllTotal: 9 << 20})
	m.err = fmt.Errorf("could not join the camera's Wi-Fi: a rather long explanation that has to wrap somewhere: %w", osmo.ErrWiFiJoin)
	m.control = controlModel{k: &osmo.Control{}, modes: osmo.SwitchableModes(), picking: true, have: true,
		st: osmo.CameraStatus{Mode: osmo.ModeVideo, ModeParams: "4K 60fps", State: osmo.StateCapturing, Recording: true,
			RecordTime: 65 * time.Second, Battery: 87, StorageFreeMB: 12658, TimeLeft: 21 * time.Minute, Overheat: 1},
		warning: "the camera accepted the photo command, but its status did not show a capture; check the camera"}
	for _, size := range [][2]int{{80, 24}, {120, 40}, {60, 20}, {80, 24}} {
		m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		for _, s := range []screen{scrHome, scrBrowse, scrDownloads, scrSettings, scrPair, scrProbe, scrControl} {
			m.screen = s
			if s == scrSettings {
				m.settingsForm = newSettings(m.settings, m.opts.Demo)
			}
			v := m.render()
			lines := strings.Split(v, "\n")
			if len(lines) > size[1] {
				t.Errorf("%dx%d screen %d: %d lines", size[0], size[1], s, len(lines))
			}
			for _, l := range lines {
				if w := lipgloss.Width(l); w > size[0] {
					t.Errorf("%dx%d screen %d: line of %d columns: %q", size[0], size[1], s, w, l)
				}
			}
			if s == scrBrowse && size[0] == 80 && (!strings.Contains(v, cameraFiles()[5].Name) || !strings.Contains(v, "…_0135_D_002.JPG")) {
				t.Errorf("80 columns: file name cut:\n%s", v)
			}
		}
	}
}

func TestNoColor(t *testing.T) {
	env := func(v string) func(string) string { return func(string) string { return v } }
	if colorProfile(env("1"), colorprofile.TrueColor) != colorprofile.Ascii {
		t.Error("NO_COLOR set: colours kept")
	}
	if colorProfile(env(""), colorprofile.TrueColor) != colorprofile.TrueColor {
		t.Error("NO_COLOR unset: colours dropped")
	}
}

// The UI reaches the camera only through pkg/osmo.
func TestImportsOnlyThePublicCore(t *testing.T) {
	paths, _ := filepath.Glob("*.go")
	for _, p := range paths {
		f, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range f.Imports {
			if strings.HasPrefix(imp.Path.Value, `"github.com/Padomart/osmo-sync/internal/`) {
				t.Errorf("%s imports %s", p, imp.Path.Value)
			}
		}
	}
}
