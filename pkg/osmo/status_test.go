package osmo_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Padomart/osmo-sync/pkg/osmo"
	"github.com/Padomart/osmo-sync/pkg/osmo/osmotest"
)

// The first Status pairs the remote (confirmed on the camera), later ones reconnect;
// the identity is minted once and kept in the config.
func TestStatusPairsOnceThenReconnects(t *testing.T) {
	c, ft, rec := newClient(t, osmotest.Camera{}, nil)
	st, err := c.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode != osmo.ModeVideo || st.ModeName != "VIDEO" || st.Battery != 87 || st.Recording {
		t.Errorf("status %+v", st)
	}
	if _, err := c.Status(context.Background()); err != nil {
		t.Fatal(err)
	}
	types := rec.stop()
	want := []string{"scan_started", "camera_found", "remote_connecting", "pairing_approval_needed", "note", "remote_connected", "camera_status", "remote_disconnected",
		"scan_started", "camera_found", "remote_connecting", "note", "remote_connected", "camera_status", "remote_disconnected"}
	if strings.Join(types, " ") != strings.Join(want, " ") {
		t.Errorf("events\n got %v\nwant %v", types, want)
	}
	if got := ft.RemoteConnections(); len(got) != 2 || !got[0] || got[1] {
		t.Errorf("remote connections (pair?) %v", got)
	}
	if ft.RemotesOpen() != 0 {
		t.Error("remote link left open")
	}
	b, err := os.ReadFile(filepath.Join(os.Getenv("OSMO_SYNC_CONFIG_DIR"), "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Remote *struct {
			DeviceID uint32 `json:"device_id"`
		}
		Cameras map[string]struct {
			RemoteApprovedAt time.Time `json:"remote_approved_at"`
		}
	}
	if err := json.Unmarshal(b, &cfg); err != nil || cfg.Remote == nil || cfg.Remote.DeviceID == 0 ||
		cfg.Cameras["00000000-0000-0000-0000-0000000000a5"].RemoteApprovedAt.IsZero() {
		t.Errorf("config %s, %v", b, err)
	}
}

// A camera that forgot the remote refuses the reconnection: the client pairs again.
func TestStatusPairsAgainWhenForgotten(t *testing.T) {
	c, ft, rec := newClient(t, osmotest.Camera{}, nil)
	if _, err := c.Status(context.Background()); err != nil {
		t.Fatal(err)
	}
	ft2 := osmotest.New(osmotest.Camera{RemoteRejectReconnect: true})
	t.Cleanup(ft2.Close)
	c2, err := osmo.New(osmo.Options{Transport: ft2})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c2.Status(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := ft2.RemoteConnections(); len(got) != 1 || !got[0] {
		t.Errorf("remote connections %v", got)
	}
	rec.stop()
	_ = ft
}

// The remote link and the Wi-Fi connection never run at the same time; after a
// status read, listing works as before.
func TestStatusAndMediaDoNotOverlap(t *testing.T) {
	files, _ := a5pFiles(t)
	c, ft, rec := newClient(t, osmotest.Camera{Files: files}, nil)
	if _, err := c.Status(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got, err := c.List(context.Background(), osmo.ListOptions{}); err != nil || len(got) != len(files) {
		t.Fatalf("list after status: %d files, %v", len(got), err)
	}
	if err := c.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, err := c.Status(context.Background())
	if !errors.Is(err, osmo.ErrMediaConnected) || osmo.ErrorKind(err) != "media_connected" {
		t.Errorf("status while connected: %v", err)
	}
	if err := c.WatchStatus(context.Background()); !errors.Is(err, osmo.ErrMediaConnected) {
		t.Errorf("watch while connected: %v", err)
	}
	if n := len(ft.RemoteConnections()); n != 1 {
		t.Errorf("%d remote connections", n)
	}
	c.Disconnect()
	if _, err := c.Status(context.Background()); err != nil {
		t.Errorf("status after disconnect: %v", err)
	}
	rec.stop()
}

// WatchStatus reports the first status and every change, and ends cleanly when
// cancelled.
func TestWatchStatus(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var ft *osmotest.Transport
	var reports []osmo.CameraStatus
	c, ft, rec := newClient(t, osmotest.Camera{StatusEvery: 5 * time.Millisecond}, func(e osmo.Event) {
		r, ok := e.(osmo.StatusReport)
		if !ok {
			return
		}
		reports = append(reports, r.Status)
		switch len(reports) {
		case 1:
			st := r.Status
			st.State, st.Recording, st.RecordTime = osmo.StateCapturing, true, 3*time.Second
			go func() { time.Sleep(30 * time.Millisecond); ft.SetStatus(st) }()
		case 2:
			go func() { time.Sleep(30 * time.Millisecond); cancel() }()
		}
	})
	if err := c.WatchStatus(ctx); err != nil {
		t.Fatalf("watch: %v", err)
	}
	rec.stop()
	if len(reports) != 2 || reports[0].Recording || !reports[1].Recording || reports[1].RecordTime != 3*time.Second {
		t.Fatalf("reports %+v", reports)
	}
	if ft.RemotesOpen() != 0 {
		t.Error("remote link left open")
	}
}

func TestStatusErrors(t *testing.T) {
	c, _, rec := newClient(t, osmotest.Camera{RemoteErr: osmo.ErrRemoteRejected}, nil)
	_, err := c.Status(context.Background())
	if !errors.Is(err, osmo.ErrRemoteRejected) || osmo.Hint(err) == "" {
		t.Errorf("rejected: %v", err)
	}
	types := rec.stop()
	if types[len(types)-1] != "error" {
		t.Errorf("events %v", types)
	}
}

func TestCameraStatusSummaryAndJSON(t *testing.T) {
	st := osmo.CameraStatus{Mode: osmo.ModeVideo, ModeCode: 1, ModeParams: "4K 60fps", State: osmo.StateCapturing, Recording: true,
		RecordTime: 65 * time.Second, Battery: 87, StorageFreeMB: 12345, TimeLeft: 3720 * time.Second}
	if got, want := st.Summary(), "video (4K 60fps), recording 0:01:05, battery 87%, 12345 MB free, 1:02:00 of video left"; got != want {
		t.Errorf("summary %q", got)
	}
	ph := osmo.CameraStatus{Mode: osmo.ModePhoto, ModeCode: 5, State: osmo.StateIdle, Battery: 50, StorageFreeMB: 1, PhotosLeft: 10, Overheat: 2}
	if got, want := ph.Summary(), "photo, idle, battery 50%, 1 MB free, 10 photos left, too hot to record"; got != want {
		t.Errorf("summary %q", got)
	}
	b, _ := json.Marshal(osmo.CameraStatus{Mode: 0x3F, ModeCode: 0x3F, State: 9})
	if !strings.Contains(string(b), `"mode":"mode_0x3f"`) || !strings.Contains(string(b), `"state":"state_0x09"`) {
		t.Errorf("json %s", b)
	}
}
