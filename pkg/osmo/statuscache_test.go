package osmo_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/Padomart/osmo-sync/pkg/osmo"
	"github.com/Padomart/osmo-sync/pkg/osmo/osmotest"
)

const fakeID = "00000000-0000-0000-0000-0000000000a5"

func cachePath() string {
	return filepath.Join(os.Getenv("OSMO_SYNC_CONFIG_DIR"), "status", fakeID+".json")
}

// cached reads the status cache file of the fake camera.
func cached(t *testing.T) (osmo.CameraStatus, time.Time) {
	t.Helper()
	b, err := os.ReadFile(cachePath())
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Status osmo.CameraStatus `json:"status"`
		Seen   time.Time         `json:"seen"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	return f.Status, f.Seen
}

// writeCache writes a status cache file as another process would.
func writeCache(t *testing.T, st osmo.CameraStatus, seen time.Time) {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"status": st, "seen": seen})
	if err := os.MkdirAll(filepath.Dir(cachePath()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cachePath(), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func newClientHere(t *testing.T, ft *osmotest.Transport) (*osmo.Client, *recorder) {
	t.Helper()
	rec := record(nil)
	c, err := osmo.New(osmo.Options{Transport: ft, Events: rec.ch})
	if err != nil {
		t.Fatal(err)
	}
	return c, rec
}

// The last status outlives the link and the process: a new client shows it, not
// live, with when it was seen.
func TestStatusCached(t *testing.T) {
	c, ft, rec := newClient(t, fast(osmotest.Camera{}), nil)
	st, err := c.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rec.stop()
	if s := c.State().Status; s == nil || s.Live || s.Battery != st.Battery {
		t.Errorf("after the link: %+v", s)
	}
	if runtime.GOOS != "windows" {
		if fi, err := os.Stat(cachePath()); err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("cache file %v %v", fi, err)
		}
	}
	c2, rec2 := newClientHere(t, ft)
	defer rec2.stop()
	s := c2.State()
	if s.Status == nil || s.Status.Live || s.Status.Mode != st.Mode || s.Status.Battery != st.Battery ||
		time.Since(s.Status.Seen) > time.Minute || s.Camera == nil || s.Camera.ID != fakeID {
		t.Errorf("new client: %+v", s.Status)
	}
	if len(ft.RemoteConnections()) != 1 {
		t.Error("State used the camera")
	}
}

// Statuses that differ only in battery or space are written at most every 30 s,
// and when the link closes; a change of mode or recording at once.
func TestStatusCacheThrottled(t *testing.T) {
	c, ft, rec := newClient(t, fast(osmotest.Camera{}), nil)
	defer rec.stop()
	k, err := c.OpenControl(ctx)
	if err != nil {
		t.Fatal(err)
	}
	first, _ := cached(t)
	st := ft.CameraStatus()
	st.Battery = first.Battery - 3
	ft.SetStatus(st)
	for k.Status().Battery != st.Battery {
		time.Sleep(5 * time.Millisecond)
	}
	if got, _ := cached(t); got.Battery != first.Battery {
		t.Errorf("battery written at once: %d", got.Battery)
	}
	if s := c.State().Status; s.Battery != st.Battery || !s.Live {
		t.Errorf("state %+v", s)
	}
	if _, err := k.Record(ctx, osmo.RecordStart); err != nil {
		t.Fatal(err)
	}
	if got, _ := cached(t); !got.Recording {
		t.Error("recording not written at once")
	}
	if _, err := k.Record(ctx, osmo.RecordStop); err != nil {
		t.Fatal(err)
	}
	st = ft.CameraStatus()
	st.Battery -= 2
	ft.SetStatus(st)
	for k.Status().Battery != st.Battery {
		time.Sleep(5 * time.Millisecond)
	}
	k.Close()
	if got, _ := cached(t); got.Battery != st.Battery || got.Recording {
		t.Errorf("after close: %+v", got)
	}
}

// A status another process saw shows up in State; a recording it saw less than a
// minute ago refuses a media operation, an older one does not.
func TestStatusCacheOtherProcess(t *testing.T) {
	defer osmo.ShortenCacheStat()()
	c, ft, rec := newClient(t, osmotest.Camera{}, nil)
	defer rec.stop()
	if _, err := c.Pair(ctx); err != nil {
		t.Fatal(err)
	}
	if c.State().Status != nil {
		t.Fatal("status out of nowhere")
	}
	rec1 := ft.CameraStatus()
	rec1.Recording, rec1.State, rec1.RecordTime = true, osmo.StateCapturing, 42*time.Second
	writeCache(t, rec1, time.Now().Add(-10*time.Second))
	if s := c.State().Status; s == nil || !s.Recording || s.Live {
		t.Fatalf("other process's status: %+v", s)
	}
	if _, err := c.List(ctx, osmo.ListOptions{}); !errors.Is(err, osmo.ErrCameraBusy) || ft.Joins() != 0 {
		t.Errorf("list while another process saw a recording: %v", err)
	}
	writeCache(t, rec1, time.Now().Add(-2*time.Minute))
	if _, err := c.List(ctx, osmo.ListOptions{}); err != nil {
		t.Errorf("list with an old status: %v", err)
	}
	// A cache older than what this client saw itself does not replace it.
	if _, err := c.Status(ctx); err != nil {
		t.Fatal(err)
	}
	writeCache(t, rec1, time.Now().Add(-time.Hour))
	if s := c.State().Status; s.Recording {
		t.Errorf("older cache won: %+v", s)
	}
}

// A broken cache file is ignored.
func TestStatusCacheBroken(t *testing.T) {
	c, _, rec := newClient(t, osmotest.Camera{}, nil)
	defer rec.stop()
	if err := os.MkdirAll(filepath.Dir(cachePath()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cachePath(), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Pair(ctx); err != nil {
		t.Fatal(err)
	}
	if s := c.State(); s.Status != nil {
		t.Errorf("%+v", s.Status)
	}
}

// A status seen "in the future" (the clock was set back, or the file edited) does not
// refuse a media operation.
func TestStatusCacheFromTheFuture(t *testing.T) {
	defer osmo.ShortenCacheStat()()
	c, _, rec := newClient(t, osmotest.Camera{}, nil)
	defer rec.stop()
	if _, err := c.Pair(ctx); err != nil {
		t.Fatal(err)
	}
	st := osmo.CameraStatus{Mode: osmo.ModeVideo, State: osmo.StateCapturing, Recording: true}
	writeCache(t, st, time.Now().Add(time.Hour))
	if _, err := c.List(ctx, osmo.ListOptions{}); err != nil {
		t.Errorf("list: %v", err)
	}
}
