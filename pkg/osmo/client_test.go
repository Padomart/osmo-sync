package osmo_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Padomart/osmo-sync/pkg/osmo"
	"github.com/Padomart/osmo-sync/pkg/osmo/osmotest"
)

// recorder collects a client's events.
type recorder struct {
	ch   chan osmo.Event
	mu   sync.Mutex
	evs  []osmo.Event
	done chan struct{}
	on   func(osmo.Event)
}

func record(on func(osmo.Event)) *recorder {
	r := &recorder{ch: make(chan osmo.Event), done: make(chan struct{}), on: on}
	go func() {
		defer close(r.done)
		for e := range r.ch {
			r.mu.Lock()
			r.evs = append(r.evs, e)
			r.mu.Unlock()
			if r.on != nil {
				r.on(e)
			}
		}
	}()
	return r
}

// stop ends recording and returns the event types in order, without the
// state_changed ones (see states).
func (r *recorder) stop() []string {
	close(r.ch)
	<-r.done
	var types []string
	for _, e := range r.evs {
		if _, ok := e.(osmo.StateChanged); !ok {
			types = append(types, e.Type())
		}
	}
	return types
}

// events returns the events recorded so far.
func (r *recorder) events() []osmo.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]osmo.Event(nil), r.evs...)
}

// states returns the StateChanged snapshots recorded so far.
func (r *recorder) states() []osmo.State {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []osmo.State
	for _, e := range r.evs {
		if sc, ok := e.(osmo.StateChanged); ok {
			out = append(out, sc.State)
		}
	}
	return out
}

func newClient(t *testing.T, cam osmotest.Camera, on func(osmo.Event)) (*osmo.Client, *osmotest.Transport, *recorder) {
	t.Helper()
	t.Setenv("OSMO_SYNC_CONFIG_DIR", t.TempDir())
	ft := osmotest.New(cam)
	t.Cleanup(ft.Close)
	rec := record(on)
	c, err := osmo.New(osmo.Options{Transport: ft, Events: rec.ch})
	if err != nil {
		t.Fatal(err)
	}
	return c, ft, rec
}

func a5pFiles(t *testing.T) ([]osmo.File, []byte) {
	t.Helper()
	files, raw, err := osmotest.LoadDump("../../internal/manifest/testdata/a5p_series_41.bin")
	if err != nil {
		t.Fatal(err)
	}
	return files, raw
}

func countSeries(files []osmo.File, series string) int {
	n := 0
	for _, f := range files {
		if f.Series == series {
			n++
		}
	}
	return n
}

func TestListRealDump(t *testing.T) {
	files, raw := a5pFiles(t)
	c, ft, rec := newClient(t, osmotest.Camera{Files: files, Dump: raw}, nil)
	var dump bytes.Buffer
	got, err := c.List(context.Background(), osmo.ListOptions{Dump: &dump})
	types := rec.stop()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 49 || countSeries(got, "DJI_20261208211242_0135_D") != 9 {
		t.Fatalf("%d files, %d in the burst", len(got), countSeries(got, "DJI_20261208211242_0135_D"))
	}
	if !bytes.Equal(dump.Bytes(), raw) {
		t.Error("dump not written")
	}
	want := "scan_started camera_found pairing_started note note paired wifi_connecting wifi_connected datalink_opening connected " +
		"list_started list_page series_expanding listed wifi_restoring note wifi_restored disconnected"
	if strings.Join(types, " ") != want {
		t.Errorf("events:\n%s", strings.Join(types, " "))
	}
	if ft.OnCameraNetwork() || ft.Restores() != 1 || ft.OpenSessions() != 0 {
		t.Errorf("not cleaned up: on camera %v, restores %d, open %d", ft.OnCameraNetwork(), ft.Restores(), ft.OpenSessions())
	}
}

func TestPullNewSinceThenSkip(t *testing.T) {
	files, _ := a5pFiles(t)
	c, ft, rec := newClient(t, osmotest.Camera{Files: files}, nil)
	dest := t.TempDir()
	since := time.Date(2026, 12, 8, 0, 0, 0, 0, time.Local)
	sum, err := c.Pull(context.Background(), osmo.PullOptions{Dest: dest, Since: since})
	rec.stop()
	if err != nil {
		t.Fatal(err)
	}
	if sum.Saved != 13 || sum.Skipped != 0 {
		t.Fatalf("%+v", sum)
	}
	p := filepath.Join(dest, "2026-12-08", "DJI_20261208211242_0135_D_005.JPG")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if f.Name == "DJI_20261208211242_0135_D_005.JPG" && !bytes.Equal(b, osmotest.Content(f.Path, f.Size)) {
			t.Fatal("content differs")
		}
	}
	for _, r := range ft.Requests() {
		if !strings.HasPrefix(r, "GET ") && !strings.HasPrefix(r, "HEAD ") {
			t.Fatalf("non-read request %q", r)
		}
	}

	c2, _, rec2 := newClient(t, osmotest.Camera{Files: files}, nil)
	t.Setenv("OSMO_SYNC_CONFIG_DIR", t.TempDir())
	sum, err = c2.Pull(context.Background(), osmo.PullOptions{Dest: dest, Since: since})
	types := rec2.stop()
	if err != nil || sum.Saved != 0 || sum.Skipped != 13 {
		t.Fatalf("second pull %+v %v", sum, err)
	}
	if n := strings.Count(strings.Join(types, " "), "file_skipped"); n != 13 {
		t.Errorf("%d file_skipped events", n)
	}
}

func TestCancelDuringDownloadRestoresWiFi(t *testing.T) {
	big := osmo.File{Name: "DJI_20261208164403_0133_D.MP4", Path: "DCIM/DJI_001/DJI_20261208164403_0133_D.MP4", Ext: "MP4",
		Kind: osmo.KindVideo, Storage: osmo.StorageInternal, Size: 8 << 20, Taken: time.Date(2026, 12, 8, 16, 44, 3, 0, time.Local)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c, ft, rec := newClient(t, osmotest.Camera{Files: []osmo.File{big}, ChunkDelay: 20 * time.Millisecond}, func(e osmo.Event) {
		if p, ok := e.(osmo.FileProgress); ok && p.Done > 0 {
			cancel()
		}
	})
	dest := t.TempDir()
	_, err := c.Pull(ctx, osmo.PullOptions{Dest: dest})
	rec.stop()
	if !errors.Is(err, context.Canceled) || osmo.ErrorKind(err) != "canceled" {
		t.Fatalf("err %v (%s)", err, osmo.ErrorKind(err))
	}
	if ft.OnCameraNetwork() || ft.Restores() != 1 || ft.OpenSessions() != 0 {
		t.Errorf("not cleaned up: on camera %v, restores %d, open %d", ft.OnCameraNetwork(), ft.Restores(), ft.OpenSessions())
	}
	part := filepath.Join(dest, "2026-12-08", big.Name+".part")
	if st, err := os.Stat(part); err != nil || st.Size() == 0 {
		t.Fatalf("partial file: %v", err)
	}
}

func TestTypedErrors(t *testing.T) {
	cases := []struct {
		name string
		cam  osmotest.Camera
		opts osmo.Options
		want error
	}{
		{"join", osmotest.Camera{JoinErr: errors.New(`could not join "OsmoAction": timeout`)}, osmo.Options{}, osmo.ErrWiFiJoin},
		{"rejected", osmotest.Camera{WakeErr: osmo.ErrPairingRejected}, osmo.Options{}, osmo.ErrPairingRejected},
		{"no match", osmotest.Camera{}, osmo.Options{Camera: "Pocket"}, osmo.ErrCameraNotFound},
		{"list", osmotest.Camera{ListErr: osmo.ErrSessionExpired}, osmo.Options{}, osmo.ErrSessionExpired},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("OSMO_SYNC_CONFIG_DIR", t.TempDir())
			ft := osmotest.New(tc.cam)
			defer ft.Close()
			rec := record(nil)
			tc.opts.Transport, tc.opts.Events = ft, rec.ch
			c, err := osmo.New(tc.opts)
			if err != nil {
				t.Fatal(err)
			}
			_, err = c.List(context.Background(), osmo.ListOptions{})
			types := rec.stop()
			if !errors.Is(err, tc.want) {
				t.Fatalf("err %v, want %v", err, tc.want)
			}
			if osmo.Hint(err) == "" {
				t.Errorf("no hint for %v", err)
			}
			if types[len(types)-1] != "error" {
				t.Errorf("last event %s", types[len(types)-1])
			}
			if ft.OnCameraNetwork() {
				t.Error("left on the camera network")
			}
		})
	}
}

func TestConnectedSessionIsReused(t *testing.T) {
	files, _ := a5pFiles(t)
	c, ft, rec := newClient(t, osmotest.Camera{Files: files}, nil)
	defer rec.stop()
	ctx := context.Background()
	if err := c.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	if st, ok := c.SessionStatus(); !ok || st.Battery == nil || st.Battery.Percent != 87 {
		t.Fatalf("status %+v %v", st, ok)
	}
	got, err := c.List(ctx, osmo.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var pick []osmo.File
	for _, f := range got {
		if f.Series == "DJI_20261208211242_0135_D" {
			pick = append(pick, f)
		}
	}
	sum, err := c.Pull(ctx, osmo.PullOptions{Dest: t.TempDir(), Files: pick})
	if err != nil || sum.Saved != 9 {
		t.Fatalf("%+v %v", sum, err)
	}
	if !ft.OnCameraNetwork() || ft.Joins() != 1 {
		t.Fatalf("joins %d", ft.Joins())
	}
	if err := c.Disconnect(); err != nil {
		t.Fatal(err)
	}
	if ft.OnCameraNetwork() || ft.OpenSessions() != 0 || c.Connected() {
		t.Fatal("not disconnected")
	}
}

func TestBusy(t *testing.T) {
	c, _, rec := newClient(t, osmotest.Camera{ListDelay: 300 * time.Millisecond}, nil)
	defer rec.stop()
	errc := make(chan error, 1)
	go func() { _, err := c.List(context.Background(), osmo.ListOptions{}); errc <- err }()
	time.Sleep(100 * time.Millisecond)
	if _, err := c.Pair(context.Background()); !errors.Is(err, osmo.ErrBusy) {
		t.Fatalf("second operation: %v", err)
	}
	if err := <-errc; err != nil {
		t.Fatal(err)
	}
}

func TestPairWithApproval(t *testing.T) {
	c, _, rec := newClient(t, osmotest.Camera{Pair: osmo.Approved}, nil)
	res, err := c.Pair(context.Background())
	types := rec.stop()
	if err != nil || res.State != osmo.Approved || res.SSID != "OsmoAction" || res.PasswordLength != len("fake-password") {
		t.Fatalf("%+v %v", res, err)
	}
	if !strings.Contains(strings.Join(types, " "), "pairing_approval_needed") {
		t.Errorf("events %v", types)
	}
	b, _ := os.ReadFile(c.ConfigPath())
	if !strings.Contains(string(b), `"ssid": "OsmoAction"`) {
		t.Errorf("config: %s", b)
	}
}

// Sync starts where the last successful one ended, by the camera's clock; without a
// history it refuses before touching Wi-Fi.
func TestSyncHistory(t *testing.T) {
	day := time.Date(2026, 12, 8, 0, 0, 0, 0, time.Local)
	photo := func(n int, taken time.Time) osmo.File { // the capture time is in the name
		name := fmt.Sprintf("DJI_%s_%04d_D.JPG", taken.Format("20060102150405"), n)
		return osmo.File{Name: name, Path: "DCIM/DJI_001/" + name, Ext: "JPG", Kind: osmo.KindPhoto,
			Storage: osmo.StorageInternal, Size: 1000, Taken: taken}
	}
	a := photo(1, day.Add(10*time.Hour))
	b := photo(2, day.Add(11*time.Hour))
	var since []osmo.SyncSince
	c, ft, rec := newClient(t, osmotest.Camera{Files: []osmo.File{a, b}}, func(e osmo.Event) {
		if s, ok := e.(osmo.SyncSince); ok {
			since = append(since, s)
		}
	})
	defer rec.stop()
	ctx := context.Background()
	dest := t.TempDir()
	id := "00000000-0000-0000-0000-0000000000a5"

	// 1. No history: refused before joining the camera's Wi-Fi.
	_, err := c.Sync(ctx, osmo.SyncOptions{Dest: dest})
	if !errors.Is(err, osmo.ErrNoSyncHistory) || osmo.ErrorKind(err) != "no_sync_history" || ft.Joins() != 0 {
		t.Fatalf("first sync: %v (kind %s), joins %d", err, osmo.ErrorKind(err), ft.Joins())
	}
	// 2. A dry run records nothing.
	if _, err := c.Sync(ctx, osmo.SyncOptions{Dest: dest, All: true, DryRun: true}); err != nil {
		t.Fatal(err)
	}
	if h := c.History(id); !h.Through.IsZero() {
		t.Fatalf("dry run recorded %+v", h)
	}
	// 3. --all: everything; the newest capture time is recorded.
	before := time.Now()
	sum, err := c.Sync(ctx, osmo.SyncOptions{Dest: dest, All: true})
	if err != nil || sum.Saved != 2 {
		t.Fatalf("all: %+v %v", sum, err)
	}
	h := c.History(id)
	if !h.Through.Equal(b.Taken) || h.LastSync.Before(before) {
		t.Fatalf("history %+v", h)
	}
	// 4. A file shot later is new; the newest old one is reconsidered and skipped as
	// already there.
	cNew := photo(3, day.Add(12*time.Hour))
	ft.SetFiles([]osmo.File{a, b, cNew})
	sum, err = c.Sync(ctx, osmo.SyncOptions{Dest: dest})
	if err != nil || sum.Saved != 1 || sum.Skipped != 1 {
		t.Fatalf("incremental: %+v %v", sum, err)
	}
	if _, err := os.Stat(filepath.Join(dest, "2026-12-08", cNew.Name)); err != nil {
		t.Fatal(err)
	}
	if h := c.History(id); !h.Through.Equal(cNew.Taken) || h.Numbers["internal:DCIM/DJI_001"] != 3 {
		t.Fatalf("history %+v", h)
	}
	// 5. An explicit --since overrides the history.
	sum, err = c.Sync(ctx, osmo.SyncOptions{Dest: dest, Since: day})
	if err != nil || sum.Saved != 0 || sum.Skipped != 3 {
		t.Fatalf("since: %+v %v", sum, err)
	}
	if len(since) != 4 || !since[0].Since.IsZero() || !since[2].Since.Equal(b.Taken) || !since[3].Since.Equal(day) {
		t.Fatalf("sync_since events %+v", since)
	}
	if ft.OnCameraNetwork() {
		t.Error("left on the camera network")
	}
}

// A sync that does not finish keeps the previous history.
func TestSyncIncompleteKeepsHistory(t *testing.T) {
	files, _ := a5pFiles(t)
	c, ft, rec := newClient(t, osmotest.Camera{Files: files[:1], ChunkDelay: 50 * time.Millisecond}, nil)
	defer rec.stop()
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	_, err := c.Sync(ctx, osmo.SyncOptions{Dest: t.TempDir(), All: true})
	if err == nil {
		t.Fatal("no error")
	}
	if h := c.History("00000000-0000-0000-0000-0000000000a5"); !h.Through.IsZero() {
		t.Fatalf("recorded %+v after %v", h, err)
	}
	if ft.OnCameraNetwork() {
		t.Error("left on the camera network")
	}
}

// syncFixture is a client whose camera holds files, already synced once with --all.
func syncFixture(t *testing.T, files ...osmo.File) (*osmo.Client, *osmotest.Transport, string, *[]string) {
	t.Helper()
	var warnings []string
	var mu sync.Mutex
	c, ft, rec := newClient(t, osmotest.Camera{Files: files}, func(e osmo.Event) {
		if w, ok := e.(osmo.Warning); ok {
			mu.Lock()
			warnings = append(warnings, w.Message)
			mu.Unlock()
		}
	})
	t.Cleanup(func() { rec.stop() })
	dest := t.TempDir()
	if _, err := c.Sync(context.Background(), osmo.SyncOptions{Dest: dest, All: true}); err != nil {
		t.Fatal(err)
	}
	return c, ft, dest, &warnings
}

func numberedPhoto(n int, taken time.Time) osmo.File {
	name := fmt.Sprintf("DJI_%s_%04d_D.JPG", taken.Format("20060102150405"), n)
	return osmo.File{Name: name, Path: "DCIM/DJI_001/" + name, Ext: "JPG", Kind: osmo.KindPhoto,
		Storage: osmo.StorageInternal, Size: 1000, Taken: taken}
}

// After the camera clock went backwards (a reset clock stamps new files with an old
// date), the file number still says what is new: those files are taken, with a warning.
func TestSyncClockWentBackwards(t *testing.T) {
	day := time.Date(2026, 12, 8, 0, 0, 0, 0, time.Local)
	a := numberedPhoto(136, day.Add(10*time.Hour))
	b := numberedPhoto(137, day.Add(11*time.Hour))
	c, ft, dest, warnings := syncFixture(t, a, b)

	reset := time.Date(2024, 1, 1, 0, 3, 0, 0, time.Local)
	r1, r2 := numberedPhoto(138, reset), numberedPhoto(139, reset.Add(time.Minute))
	ft.SetFiles([]osmo.File{a, b, r1, r2})
	sum, err := c.Sync(context.Background(), osmo.SyncOptions{Dest: dest})
	if err != nil || sum.Saved != 2 || sum.Skipped != 1 {
		t.Fatalf("sync: %+v %v", sum, err)
	}
	if len(*warnings) != 1 || !strings.HasPrefix((*warnings)[0], "camera clock went backwards? 2 file(s) numbered after the last sync") ||
		!strings.Contains((*warnings)[0], r1.Name) {
		t.Fatalf("warnings %q", *warnings)
	}
	if _, err := os.Stat(filepath.Join(dest, "2024-01-01", r2.Name)); err != nil {
		t.Fatal(err)
	}
	h := c.History("00000000-0000-0000-0000-0000000000a5")
	if !h.Through.Equal(b.Taken) || h.Numbers["internal:DCIM/DJI_001"] != 139 {
		t.Fatalf("history %+v", h)
	}
	// Next time the same files are not new any more.
	*warnings = nil
	sum, err = c.Sync(context.Background(), osmo.SyncOptions{Dest: dest})
	if err != nil || sum.Saved != 0 || sum.Skipped != 1 || len(*warnings) != 0 {
		t.Fatalf("again: %+v %v %q", sum, err, *warnings)
	}
}

// The newest file on the camera is older than the last sync: with file numbers, nothing
// numbered after it means files were deleted; without, every file not downloaded yet
// is considered.
func TestSyncNewestOlderThanHistory(t *testing.T) {
	day := time.Date(2026, 12, 8, 0, 0, 0, 0, time.Local)
	t.Run("numbers", func(t *testing.T) {
		a, b := numberedPhoto(1, day.Add(10*time.Hour)), numberedPhoto(2, day.Add(11*time.Hour))
		c, ft, dest, warnings := syncFixture(t, a, b)
		ft.SetFiles([]osmo.File{a}) // b deleted on the camera
		sum, err := c.Sync(context.Background(), osmo.SyncOptions{Dest: dest})
		if err != nil || sum.Saved+sum.Skipped != 0 {
			t.Fatalf("sync: %+v %v", sum, err)
		}
		if len(*warnings) != 1 || !strings.Contains((*warnings)[0], "files were deleted from the camera, or its clock went backwards") {
			t.Fatalf("warnings %q", *warnings)
		}
	})
	t.Run("no numbers", func(t *testing.T) {
		file := func(name string, taken time.Time) osmo.File {
			return osmo.File{Name: name, Path: "DCIM/100MEDIA/" + name, Ext: "JPG", Kind: osmo.KindPhoto,
				Storage: osmo.StorageSD, Size: 1000, Taken: taken, Modified: taken}
		}
		a := file("PIC_A.JPG", day.Add(10*time.Hour))
		c, ft, dest, warnings := syncFixture(t, a)
		old := file("PIC_B.JPG", time.Date(2024, 1, 1, 0, 3, 0, 0, time.Local))
		ft.SetFiles([]osmo.File{old})
		sum, err := c.Sync(context.Background(), osmo.SyncOptions{Dest: dest})
		if err != nil || sum.Saved != 1 {
			t.Fatalf("sync: %+v %v", sum, err)
		}
		if len(*warnings) != 1 || !strings.Contains((*warnings)[0], "carry no numbers to go by; considering every file not downloaded yet") {
			t.Fatalf("warnings %q", *warnings)
		}
	})
}

// One osmo-sync at a time: a second client on the same config directory (as a second
// process would be) gets "camera is busy" while the first is connected or controls
// the camera, and the camera once it is done.
func TestCameraLockedAcrossClients(t *testing.T) {
	files, _ := a5pFiles(t)
	c1, _, rec := newClient(t, osmotest.Camera{Files: files}, nil)
	ft2 := osmotest.New(osmotest.Camera{})
	t.Cleanup(ft2.Close)
	c2, err := osmo.New(osmo.Options{Transport: ft2})
	if err != nil {
		t.Fatal(err)
	}
	busy := func(what string) {
		t.Helper()
		_, err := c2.Status(context.Background())
		if !errors.Is(err, osmo.ErrInUse) || osmo.ErrorKind(err) != "in_use" ||
			!strings.Contains(err.Error(), "camera is busy") || !strings.Contains(err.Error(), fmt.Sprint(os.Getpid())) {
			t.Errorf("%s: %v", what, err)
		}
	}
	if err := c1.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	busy("while connected")
	if _, err := c1.List(context.Background(), osmo.ListOptions{}); err != nil { // the same client goes on
		t.Fatal(err)
	}
	busy("after a list, still connected")
	c1.Disconnect()
	if _, err := c2.Status(context.Background()); err != nil {
		t.Errorf("after disconnect: %v", err)
	}
	k, err := c1.OpenControl(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	busy("while controlling")
	k.Close()
	if _, err := c2.Status(context.Background()); err != nil {
		t.Errorf("after close: %v", err)
	}
	rec.stop()
}

// While Disconnect restores Wi-Fi, the camera stays locked: another osmo-sync starts
// only once this computer is back on its own network.
func TestCameraLockedDuringTeardown(t *testing.T) {
	files, _ := a5pFiles(t)
	c1, _, rec := newClient(t, osmotest.Camera{Files: files, RestoreDelay: 300 * time.Millisecond}, nil)
	ft2 := osmotest.New(osmotest.Camera{})
	t.Cleanup(ft2.Close)
	c2, err := osmo.New(osmo.Options{Transport: ft2})
	if err != nil {
		t.Fatal(err)
	}
	if err := c1.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { c1.Disconnect(); close(done) }()
	time.Sleep(100 * time.Millisecond)
	if _, err := c2.Status(context.Background()); !errors.Is(err, osmo.ErrInUse) {
		t.Errorf("during teardown: %v", err)
	}
	<-done
	if _, err := c2.Status(context.Background()); err != nil {
		t.Errorf("after teardown: %v", err)
	}
	rec.stop()
}

// PullPlanned counts the files that will be downloaded, as FileStarted.Count does:
// the files already there are skipped first (FileSkipped, before PullPlanned). It
// once counted every candidate, so a GUI showed "14" next to "[1/13]".
func TestPullPlannedCountsDownloads(t *testing.T) {
	files, _ := a5pFiles(t)
	since := time.Date(2026, 12, 8, 0, 0, 0, 0, time.Local)
	dest := t.TempDir()
	c, _, rec := newClient(t, osmotest.Camera{Files: files}, nil)
	if _, err := c.Pull(context.Background(), osmo.PullOptions{Dest: dest, Since: since}); err != nil {
		t.Fatal(err)
	}
	rec.stop()
	// Remove three of the 13: those are downloaded again, the other 10 skipped.
	var gone []osmo.File
	for _, f := range files {
		if !f.Taken.Before(since) && len(gone) < 3 {
			if err := os.Remove(filepath.Join(dest, f.Taken.Format("2006-01-02"), f.Name)); err == nil {
				gone = append(gone, f)
			}
		}
	}
	if len(gone) != 3 {
		t.Fatalf("removed %d", len(gone))
	}
	var want int64
	for _, f := range gone {
		want += f.Size
	}
	var evs []osmo.Event
	c2, _, rec2 := newClient(t, osmotest.Camera{Files: files}, func(e osmo.Event) { evs = append(evs, e) })
	sum, err := c2.Pull(context.Background(), osmo.PullOptions{Dest: dest, Since: since})
	rec2.stop()
	if err != nil || sum.Saved != 3 || sum.Skipped != 10 {
		t.Fatalf("%+v %v", sum, err)
	}
	var plan *osmo.PullPlanned
	skippedBefore, started := 0, 0
	for _, e := range evs {
		switch e := e.(type) {
		case osmo.FileSkipped:
			if plan == nil {
				skippedBefore++
			}
		case osmo.PullPlanned:
			plan = &e
		case osmo.FileStarted:
			started++
			if plan == nil || e.Count != plan.ToDownload {
				t.Errorf("file_started count %d, planned %+v", e.Count, plan)
			}
		}
	}
	if plan == nil || plan.Considered != 13 || plan.ToDownload != 3 || plan.TotalBytes != want || skippedBefore != 10 || started != 3 {
		t.Errorf("plan %+v (want 13 considered, 3 to download, %d bytes), %d skipped before it, %d started", plan, want, skippedBefore, started)
	}
}
