package osmo_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"osmo-sync/pkg/osmo"
	"osmo-sync/pkg/osmo/osmotest"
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

// stop ends recording and returns the event types in order.
func (r *recorder) stop() []string {
	close(r.ch)
	<-r.done
	var types []string
	for _, e := range r.evs {
		types = append(types, e.Type())
	}
	return types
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
	if st, ok := c.Status(); !ok || st.Battery == nil || st.Battery.Percent != 87 {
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
