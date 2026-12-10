package osmo_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Padomart/osmo-sync/pkg/osmo"
	"github.com/Padomart/osmo-sync/pkg/osmo/osmotest"
)

var ctx = context.Background()

func fast(cam osmotest.Camera) osmotest.Camera {
	cam.StatusEvery = 5 * time.Millisecond
	return cam
}

func photoMode(ft *osmotest.Transport, state osmo.CameraState) {
	st := ft.CameraStatus()
	st.Mode, st.ModeCode, st.State = osmo.ModePhoto, uint8(osmo.ModePhoto), state
	st.Recording = false
	ft.SetStatus(st)
}

func TestRecordStartStop(t *testing.T) {
	c, ft, rec := newClient(t, fast(osmotest.Camera{}), nil)
	st, err := c.Record(ctx, osmo.RecordStart)
	if err != nil || !st.Recording {
		t.Fatalf("start: %+v %v", st, err)
	}
	// Already recording: nothing is sent.
	if _, err := c.Record(ctx, osmo.RecordStart); !errors.Is(err, osmo.ErrAlreadyRecording) || osmo.ErrorKind(err) != "already_recording" {
		t.Errorf("start again: %v", err)
	}
	if st, err := c.Record(ctx, osmo.RecordStop); err != nil || st.Recording {
		t.Fatalf("stop: %+v %v", st, err)
	}
	if _, err := c.Record(ctx, osmo.RecordStop); !errors.Is(err, osmo.ErrNotRecording) {
		t.Errorf("stop again: %v", err)
	}
	if got := ft.Commands(); !slices.Equal(got, []string{"record start", "record stop"}) {
		t.Errorf("commands %v", got)
	}
	if ft.RemotesOpen() != 0 {
		t.Error("remote link left open")
	}
	types := strings.Join(rec.stop(), " ")
	for _, w := range []string{
		"remote_connected camera_status control_acked camera_status control_done remote_disconnected",
		"remote_connected camera_status error remote_disconnected",
	} {
		if !strings.Contains(types, w) {
			t.Errorf("missing %q in %s", w, types)
		}
	}
}

// A photo is taken only in photo mode and while the camera is not capturing;
// otherwise nothing at all is sent.
func TestPhotoOnlyInPhotoMode(t *testing.T) {
	c, ft, rec := newClient(t, fast(osmotest.Camera{}), nil)
	_, err := c.Photo(ctx) // video mode
	if !errors.Is(err, osmo.ErrWrongMode) || !strings.Contains(err.Error(), "camera is not in photo mode") {
		t.Errorf("video mode: %v", err)
	}
	photoMode(ft, osmo.StateCapturing)
	if _, err := c.Photo(ctx); !errors.Is(err, osmo.ErrCameraBusy) {
		t.Errorf("capturing: %v", err)
	}
	if got := ft.Commands(); len(got) != 0 {
		t.Fatalf("sent %v", got)
	}
	photoMode(ft, osmo.StateIdle)
	before := ft.CameraStatus().PhotosLeft
	st, err := c.Photo(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := ft.Commands(); !slices.Equal(got, []string{"record start"}) {
		t.Errorf("commands %v", got)
	}
	if st.PhotosLeft != before-1 && st.State != osmo.StateCapturing {
		t.Errorf("status %+v", st)
	}
	// Recording in photo mode is refused too.
	if _, err := c.Record(ctx, osmo.RecordStart); !errors.Is(err, osmo.ErrWrongMode) {
		t.Errorf("record in photo mode: %v", err)
	}
	rec.stop()
	if len(ft.Commands()) != 1 {
		t.Errorf("commands %v", ft.Commands())
	}
}

func TestSetMode(t *testing.T) {
	c, ft, rec := newClient(t, fast(osmotest.Camera{ModeSwitchTime: 20 * time.Millisecond}), nil)
	st, err := c.SetMode(ctx, osmo.ModePhoto)
	if err != nil || st.Mode != osmo.ModePhoto {
		t.Fatalf("%+v %v", st, err)
	}
	if _, err := c.SetMode(ctx, osmo.ModePhoto); err != nil { // already there: nothing sent
		t.Error(err)
	}
	for _, m := range []osmo.CameraMode{osmo.ModeLive, osmo.ModeUVC, osmo.ModeTracking, 0x77} {
		if _, err := c.SetMode(ctx, m); err == nil {
			t.Errorf("mode %s selected", m)
		}
	}
	if _, err := c.SetMode(ctx, osmo.ModeVideo); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Record(ctx, osmo.RecordStart); err != nil {
		t.Fatal(err)
	}
	if _, err := c.SetMode(ctx, osmo.ModePhoto); !errors.Is(err, osmo.ErrCameraBusy) {
		t.Errorf("while recording: %v", err)
	}
	if got := ft.Commands(); !slices.Equal(got, []string{"mode photo", "mode video", "record start"}) {
		t.Errorf("commands %v", got)
	}
	rec.stop()
}

func TestParseMode(t *testing.T) {
	for _, m := range osmo.SwitchableModes() {
		if got, err := osmo.ParseMode(strings.ToUpper(m.String())); err != nil || got != m {
			t.Errorf("%s: %v %v", m, got, err)
		}
	}
	if m, err := osmo.ParseMode("slow-motion"); err != nil || m != osmo.ModeSlowMotion {
		t.Errorf("slow-motion: %v %v", m, err)
	}
	if _, err := osmo.ParseMode("cinema"); err == nil {
		t.Error("unknown mode parsed")
	}
}

func TestControlFailures(t *testing.T) {
	defer osmo.ShortenControlWaits(100 * time.Millisecond)()
	cases := []struct {
		name string
		cam  osmotest.Camera
		prep func(*osmotest.Transport)
		run  func(*osmo.Client) error
		want error
		sent int
	}{
		{"refused", osmotest.Camera{ControlRefuse: 1}, nil, startRec, osmo.ErrNotAcked, 1},
		{"no answer", osmotest.Camera{ControlSilent: true}, nil, startRec, osmo.ErrNotAcked, 1},
		{"no answer, mode", osmotest.Camera{ControlSilent: true}, nil, func(c *osmo.Client) error { _, err := c.SetMode(ctx, osmo.ModePhoto); return err }, osmo.ErrNotAcked, 1},
		{"record not confirmed", osmotest.Camera{ControlIgnored: true}, nil, startRec, osmo.ErrNotConfirmed, 1},
		{"mode not confirmed", osmotest.Camera{ControlIgnored: true}, nil, func(c *osmo.Client) error { _, err := c.SetMode(ctx, osmo.ModePhoto); return err }, osmo.ErrNotConfirmed, 1},
		{"asleep", osmotest.Camera{}, func(ft *osmotest.Transport) { st := ft.CameraStatus(); st.Asleep = true; ft.SetStatus(st) }, startRec, osmo.ErrCameraAsleep, 0},
		{"no storage", osmotest.Camera{}, func(ft *osmotest.Transport) {
			st := ft.CameraStatus()
			st.StorageFreeMB, st.TimeLeft = 0, 0
			ft.SetStatus(st)
		}, startRec, osmo.ErrNoStorage, 0},
		{"too hot", osmotest.Camera{}, func(ft *osmotest.Transport) { st := ft.CameraStatus(); st.Overheat = 2; ft.SetStatus(st) }, startRec, osmo.ErrCameraBusy, 0},
		{"no photos left", osmotest.Camera{}, func(ft *osmotest.Transport) {
			photoMode(ft, osmo.StateIdle)
			st := ft.CameraStatus()
			st.PhotosLeft = 0
			ft.SetStatus(st)
		}, func(c *osmo.Client) error { _, err := c.Photo(ctx); return err }, osmo.ErrNoStorage, 0},
		{"remote refused", osmotest.Camera{RemoteErr: osmo.ErrRemoteRejected}, nil, startRec, osmo.ErrRemoteRejected, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, ft, rec := newClient(t, fast(tc.cam), nil)
			if tc.prep != nil {
				tc.prep(ft)
			}
			err := tc.run(c)
			rec.stop()
			if !errors.Is(err, tc.want) || osmo.Hint(err) == "" && tc.want != osmo.ErrNotRecording {
				t.Errorf("got %v (hint %q), want %v", err, osmo.Hint(err), tc.want)
			}
			if n := len(ft.Commands()); n != tc.sent {
				t.Errorf("%d commands sent: %v", n, ft.Commands())
			}
			if ft.RemotesOpen() != 0 {
				t.Error("remote link left open")
			}
		})
	}
}

func startRec(c *osmo.Client) error { _, err := c.Record(ctx, osmo.RecordStart); return err }

// A photo the status does not show is a warning, not a failure.
func TestPhotoUnconfirmedWarns(t *testing.T) {
	defer osmo.ShortenControlWaits(100 * time.Millisecond)()
	c, ft, rec := newClient(t, fast(osmotest.Camera{ControlIgnored: true}), nil)
	photoMode(ft, osmo.StateIdle)
	if _, err := c.Photo(ctx); err != nil {
		t.Fatal(err)
	}
	types := strings.Join(rec.stop(), " ")
	if !strings.Contains(types, "control_acked control_done warning") {
		t.Errorf("events %s", types)
	}
}

// The status link cannot send commands: only control commands open a control link.
func TestStatusLinkIsNotControl(t *testing.T) {
	c, ft, rec := newClient(t, fast(osmotest.Camera{}), nil)
	if _, err := c.Status(ctx); err != nil {
		t.Fatal(err)
	}
	rec.stop()
	if len(ft.Commands()) != 0 {
		t.Errorf("commands %v", ft.Commands())
	}
}

// One control link carries several commands. While it is open, Status reads its
// status (no second link), WatchStatus and a second control link are refused.
func TestOpenControl(t *testing.T) {
	c, ft, rec := newClient(t, fast(osmotest.Camera{}), nil)
	k, err := c.OpenControl(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if k.Status().Mode != osmo.ModeVideo || k.State() != osmo.ControlLive {
		t.Errorf("status %+v, state %s", k.Status(), k.State())
	}
	if st, err := c.Status(ctx); err != nil || st.Mode != osmo.ModeVideo || len(ft.RemoteConnections()) != 1 {
		t.Errorf("status while control is open: %+v %v, %d links", st, err, len(ft.RemoteConnections()))
	}
	if err := c.WatchStatus(ctx); !errors.Is(err, osmo.ErrBusy) {
		t.Errorf("watch while control is open: %v", err)
	}
	if _, err := c.OpenControl(ctx); !errors.Is(err, osmo.ErrBusy) {
		t.Errorf("second control link: %v", err)
	}
	steps := []func() error{
		func() error { _, err := k.Record(ctx, osmo.RecordStart); return err },
		func() error { _, err := k.Record(ctx, osmo.RecordStop); return err },
		func() error { _, err := k.SetMode(ctx, osmo.ModePhoto); return err },
		func() error { _, err := k.Photo(ctx); return err },
	}
	for i, step := range steps {
		if err := step(); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
	}
	if err := k.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := k.Photo(ctx); err == nil {
		t.Error("command after Close")
	}
	if _, err := c.Status(ctx); err != nil {
		t.Errorf("status after Close: %v", err)
	}
	rec.stop()
	if got := ft.Commands(); !slices.Equal(got, []string{"record start", "record stop", "mode photo", "record start"}) {
		t.Errorf("commands %v", got)
	}
	if n := len(ft.RemoteConnections()); n != 2 || ft.RemotesOpen() != 0 {
		t.Errorf("%d remote connections, %d open", n, ft.RemotesOpen())
	}
}

// The A5P switches modes without answering: the status decides, quickly.
func TestCommandsWithoutAnswer(t *testing.T) {
	c, ft, rec := newClient(t, fast(osmotest.Camera{ControlUnanswered: true, ModeSwitchTime: 20 * time.Millisecond}), nil)
	start := time.Now()
	st, err := c.SetMode(ctx, osmo.ModePhoto)
	if err != nil || st.Mode != osmo.ModePhoto {
		t.Fatalf("mode: %+v %v", st, err)
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("took %s: waited for the missing answer", d)
	}
	if _, err := c.SetMode(ctx, osmo.ModeVideo); err != nil {
		t.Fatal(err)
	}
	if st, err := c.Record(ctx, osmo.RecordStart); err != nil || !st.Recording {
		t.Fatalf("record: %+v %v", st, err)
	}
	types := strings.Join(rec.stop(), " ")
	if strings.Contains(types, "control_acked") || strings.Contains(types, "error") || !strings.Contains(types, "note control_done") {
		t.Errorf("events %s", types)
	}
	if got := ft.Commands(); !slices.Equal(got, []string{"mode photo", "mode video", "record start"}) {
		t.Errorf("commands %v", got)
	}
}

// The shutter does what the camera's button does: photo in photo mode, else start
// or stop a recording; the checks still apply.
func TestShutter(t *testing.T) {
	c, ft, rec := newClient(t, fast(osmotest.Camera{}), nil)
	want := []osmo.ShutterAction{osmo.ShutterStartRecording, osmo.ShutterStopRecording}
	for _, w := range want {
		act, _, err := c.Shutter(ctx)
		if err != nil || act != w {
			t.Fatalf("got %s %v, want %s", act, err, w)
		}
	}
	photoMode(ft, osmo.StateIdle)
	if act, _, err := c.Shutter(ctx); err != nil || act != osmo.ShutterTakePhoto {
		t.Fatalf("photo mode: %s %v", act, err)
	}
	photoMode(ft, osmo.StateCapturing) // busy: refused, nothing sent
	if act, _, err := c.Shutter(ctx); act != osmo.ShutterTakePhoto || !errors.Is(err, osmo.ErrCameraBusy) {
		t.Errorf("capturing: %s %v", act, err)
	}
	rec.stop()
	if got := ft.Commands(); !slices.Equal(got, []string{"record start", "record stop", "record start"}) {
		t.Errorf("commands %v", got)
	}
	for st, w := range map[osmo.CameraStatus]string{
		{Mode: osmo.ModePhoto}:                                                  "take photo",
		{Mode: osmo.ModeVideo, State: osmo.StateIdle}:                           "start recording",
		{Mode: osmo.ModeTimelapse, State: osmo.StateCapturing, Recording: true}: "stop recording",
	} {
		if got := st.ShutterAction().String(); got != w {
			t.Errorf("%+v: %s, want %s", st, got, w)
		}
	}
	if b, _ := osmo.ShutterTakePhoto.MarshalText(); string(b) != "take_photo" {
		t.Errorf("json %s", b)
	}
}

// OpenControl failing after the remote link is up (no status, or cancelled) returns
// the error once, releases the client and the camera lock, and does not crash.
func TestOpenControlFailsCleanly(t *testing.T) {
	defer osmo.ShortenStatusWait(100 * time.Millisecond)()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var links atomic.Int32
	c, ft, rec := newClient(t, fast(osmotest.Camera{NoStatus: true}), func(e osmo.Event) {
		if _, ok := e.(osmo.RemoteConnected); ok && links.Add(1) == 2 {
			cancel() // the second link is up: cancel while waiting for its first status
		}
	})
	if _, err := c.OpenControl(context.Background()); !errors.Is(err, osmo.ErrNoStatus) {
		t.Fatalf("no status: %v", err)
	}
	if _, err := c.OpenControl(ctx); !errors.Is(err, context.Canceled) || links.Load() != 2 {
		t.Fatalf("cancelled: %v", err)
	}
	if n := ft.RemotesOpen(); n != 0 {
		t.Errorf("%d remote links left open", n)
	}
	other, err := osmo.New(osmo.Options{Transport: osmotest.New(osmotest.Camera{})})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.Status(context.Background()); err != nil { // the camera lock is free
		t.Errorf("another client: %v", err)
	}
	if _, err := c.Status(context.Background()); !errors.Is(err, osmo.ErrNoStatus) { // and the client
		t.Errorf("same client: %v", err)
	}
	types := rec.stop()
	if got := strings.Count(" "+strings.Join(types, " ")+" ", " error "); got != 3 {
		t.Errorf("%d error events, want 3: %v", got, types)
	}
}
