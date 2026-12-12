package osmo_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Padomart/osmo-sync/pkg/osmo"
	"github.com/Padomart/osmo-sync/pkg/osmo/osmotest"
)

func startLive(t *testing.T, cam osmotest.Camera) (*osmo.Client, *osmotest.Transport, *recorder, *osmo.LiveView) {
	t.Helper()
	c, ft, rec := newClient(t, cam, nil)
	v, err := c.StartLiveView(context.Background(), osmo.LiveViewOptions{})
	if err != nil {
		t.Fatal(err)
	}
	drain(v)
	for end := time.Now().Add(2 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, ok := v.Status(); ok {
			break
		}
		if time.Now().After(end) {
			t.Fatal("no status")
		}
	}
	t.Cleanup(func() { v.Stop(); rec.stop() })
	return c, ft, rec, v
}

// During a live view, Client.Record, Photo, SetMode and Shutter go over the
// datalink (no Bluetooth remote is opened), with the status checks and
// confirmations.
func TestLiveControlRoutes(t *testing.T) {
	c, ft, rec, v := startLive(t, osmotest.Camera{})
	ctx := context.Background()
	if _, err := c.Record(ctx, osmo.RecordStop); !errors.Is(err, osmo.ErrNotRecording) {
		t.Errorf("stop while idle: %v", err)
	}
	if _, err := c.Photo(ctx); !errors.Is(err, osmo.ErrWrongMode) {
		t.Errorf("photo in video mode: %v", err)
	}
	st, err := c.Record(ctx, osmo.RecordStart)
	if err != nil || !st.Recording {
		t.Fatalf("record start: %v %+v", err, st)
	}
	if _, err := c.Record(ctx, osmo.RecordStart); !errors.Is(err, osmo.ErrAlreadyRecording) {
		t.Errorf("start while recording: %v", err)
	}
	if _, err := c.SetMode(ctx, osmo.ModePhoto); !errors.Is(err, osmo.ErrCameraBusy) {
		t.Errorf("mode while recording: %v", err)
	}
	act, st, err := c.Shutter(ctx)
	if err != nil || act != osmo.ShutterStopRecording || st.Recording {
		t.Fatalf("shutter: %s %v %+v", act, err, st)
	}
	if st, err = c.SetMode(ctx, osmo.ModeVideo); err != nil || st.Mode != osmo.ModeVideo {
		t.Errorf("mode to the current one: %v", err)
	}
	if _, err := c.SetMode(ctx, osmo.ModeLive); err == nil {
		t.Error("live-streaming mode accepted")
	}
	if st, err = c.SetMode(ctx, osmo.ModeTimelapse); err != nil || st.Mode != osmo.ModeTimelapse {
		t.Fatalf("timelapse: %v %+v", err, st)
	}
	if st, err = v.SetMode(ctx, osmo.ModePhoto); err != nil || st.Mode != osmo.ModePhoto {
		t.Fatalf("photo mode: %v %+v", err, st)
	}
	before := st.PhotosLeft
	if st, err = c.Photo(ctx); err != nil {
		t.Fatalf("photo: %v", err)
	}
	if got := strings.Join(ft.Commands(), ", "); got != "record start, record stop, mode timelapse, mode photo, photo" {
		t.Errorf("commands: %s", got)
	}
	if ft.RemotesOpen() != 0 || len(ft.RemoteConnections()) != 0 {
		t.Error("a Bluetooth remote was opened during the live view")
	}
	if ft.CameraStatus().PhotosLeft != before-1 {
		t.Errorf("photos left %d, want %d", ft.CameraStatus().PhotosLeft, before-1)
	}
	var acked, done, failures int
	for end := time.Now().Add(time.Second); time.Now().Before(end) && done < 6; time.Sleep(10 * time.Millisecond) {
		acked, done, failures = 0, 0, 0
		for _, e := range rec.events() {
			switch e := e.(type) {
			case osmo.ControlAcked:
				acked++
				if e.OpKind != osmo.OpLiveView {
					t.Errorf("control_acked of %s", e.OpKind)
				}
			case osmo.ControlDone:
				done++
			case osmo.Failure:
				failures++
			}
		}
	}
	if acked != 5 || done != 6 || failures != 5 { // done: 5 commands + the no-op mode
		t.Errorf("acked %d, done %d, failures %d", acked, done, failures)
	}
}

// A refused command is ErrNotAcked; a command whose effect never shows is
// ErrNotConfirmed.
func TestLiveControlRefusedAndUnconfirmed(t *testing.T) {
	c, _, _, _ := startLive(t, osmotest.Camera{ControlRefuse: 1})
	if _, err := c.Record(context.Background(), osmo.RecordStart); !errors.Is(err, osmo.ErrNotAcked) {
		t.Errorf("refused: %v", err)
	}
	t.Cleanup(osmo.ShortenControlWaits(300 * time.Millisecond))
	c2, _, _, _ := startLive(t, osmotest.Camera{ControlIgnored: true})
	if _, err := c2.Record(context.Background(), osmo.RecordStart); !errors.Is(err, osmo.ErrNotConfirmed) {
		t.Errorf("ignored: %v", err)
	}
}

// The preview pauses while a photo is saved, longer than the lost time: the live
// view goes saving (the reason is known), not stalled or camera_lost.
func TestLivePhotoPauseIsNotLost(t *testing.T) {
	t.Cleanup(osmo.ShortenLiveTimers(300*time.Millisecond, 2*time.Second, time.Second, 100*time.Millisecond)) // after the live view's cleanup
	c, _, rec, v := startLive(t, osmotest.Camera{PhotoTime: 50 * time.Millisecond, LivePhotoPause: 600 * time.Millisecond,
		StatusEvery: 20 * time.Millisecond, Status: osmo.CameraStatus{Mode: osmo.ModePhoto, ModeCode: 5,
			State: osmo.StateIdle, StorageFreeMB: 9000, PhotosLeft: 100}})
	time.Sleep(100 * time.Millisecond)
	if _, err := c.Photo(context.Background()); err != nil {
		t.Fatalf("photo: %v", err)
	}
	time.Sleep(900 * time.Millisecond)
	if v.Reason() != "" {
		t.Fatalf("ended during the photo pause: %s %v", v.Reason(), v.Err())
	}
	var saving, stalled, back bool
	for _, e := range rec.events() {
		if s, ok := e.(osmo.LiveViewState); ok {
			saving = saving || s.State == osmo.LiveSaving
			stalled = stalled || s.State == osmo.LiveStalled
			back = back || saving && s.State == osmo.LiveRunning
		}
	}
	if !saving || stalled || !back {
		t.Errorf("saving %v, stalled %v, back to live %v", saving, stalled, back)
	}
}

// A live view that ends while the camera records says so; the recording goes on.
func TestLiveEndWhileRecording(t *testing.T) {
	c, ft, rec, v := startLive(t, osmotest.Camera{})
	if _, err := c.Record(context.Background(), osmo.RecordStart); err != nil {
		t.Fatal(err)
	}
	if err := v.Stop(); err != nil {
		t.Fatal(err)
	}
	if le, _ := liveEnded(rec); !le.Recording {
		t.Errorf("live_view_ended %+v", le)
	}
	if !ft.CameraStatus().Recording || strings.Contains(strings.Join(ft.Commands(), ","), "stop") {
		t.Error("the recording was stopped")
	}
	if _, err := v.Record(context.Background(), osmo.RecordStop); !errors.Is(err, osmo.ErrDatalink) {
		t.Errorf("command after the end: %v", err)
	}
}

// A command sent as soon as the live view starts, before the camera's first status
// over the datalink, waits for it instead of failing with ErrNoStatus.
func TestLiveControlBeforeFirstStatus(t *testing.T) {
	c, _, rec := newClient(t, osmotest.Camera{StatusEvery: 300 * time.Millisecond}, nil)
	defer rec.stop()
	ctx := context.Background()
	v, err := c.StartLiveView(ctx, osmo.LiveViewOptions{})
	if err != nil {
		t.Fatal(err)
	}
	drain(v)
	defer v.Stop()
	if _, ok := v.Status(); ok {
		t.Fatal("a status already: the test proves nothing")
	}
	if st, err := v.Record(ctx, osmo.RecordStart); err != nil || !st.Recording {
		t.Fatalf("record right after the start: %v %+v", err, st)
	}
	if act, _, err := v.Shutter(ctx); err != nil || act != osmo.ShutterStopRecording {
		t.Errorf("shutter: %s %v", act, err)
	}

	// No status at all: ErrNoStatus once the wait is over, and nothing sent.
	defer osmo.ShortenLiveFirstStatus(50 * time.Millisecond)()
	c2, ft2, rec2 := newClient(t, osmotest.Camera{StatusEvery: time.Hour}, nil)
	defer rec2.stop()
	v2, err := c2.StartLiveView(ctx, osmo.LiveViewOptions{})
	if err != nil {
		t.Fatal(err)
	}
	drain(v2)
	defer v2.Stop()
	if _, err := v2.Photo(ctx); !errors.Is(err, osmo.ErrNoStatus) {
		t.Errorf("photo without a status: %v", err)
	}
	start := time.Now()
	if act, _, err := v2.Shutter(ctx); !errors.Is(err, osmo.ErrNoStatus) || act != 0 || time.Since(start) > time.Second {
		t.Errorf("shutter without a status: %s %v after %s (one wait only)", act, err, time.Since(start))
	}
	if n := len(ft2.Commands()); n != 0 {
		t.Errorf("%d commands sent: %v", n, ft2.Commands())
	}
}

// A mode change pauses the preview: the live view goes switching, not stalled,
// whether the app or the camera's own button changed the mode.
func TestLiveModePauseIsSwitching(t *testing.T) {
	t.Cleanup(osmo.ShortenLiveTimers(2*time.Second, time.Second, time.Second, 100*time.Millisecond)) // mode pause 1 s
	c, ft, rec, v := startLive(t, osmotest.Camera{StatusEvery: 20 * time.Millisecond})
	from := 0
	states := func() (switching, stalled bool) {
		for _, e := range rec.events()[from:] {
			if s, ok := e.(osmo.LiveViewState); ok {
				switching = switching || s.State == osmo.LiveSwitching
				stalled = stalled || s.State == osmo.LiveStalled
			}
		}
		return
	}
	waitLive := func() {
		for end := time.Now().Add(3 * time.Second); v.State() != osmo.LiveRunning; time.Sleep(10 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("not live again: %s", v.State())
			}
		}
	}
	waitLive()
	ft.StopVideo()
	if _, err := c.SetMode(context.Background(), osmo.ModePhoto); err != nil {
		t.Fatal(err)
	}
	time.Sleep(400 * time.Millisecond)
	ft.StartVideo()
	waitLive()
	if sw, st := states(); !sw || st {
		t.Errorf("mode command: switching %v, stalled %v", sw, st)
	}

	// The camera's own button: the status shows the new mode.
	time.Sleep(1100 * time.Millisecond) // past the mode pause
	from = len(rec.events())
	ft.StopVideo()
	st := ft.CameraStatus()
	st.Mode = osmo.ModeVideo
	ft.SetStatus(st)
	time.Sleep(400 * time.Millisecond)
	ft.StartVideo()
	waitLive()
	if sw, st := states(); !sw || st {
		t.Errorf("camera button: switching %v, stalled %v", sw, st)
	}

	// No known cause: stalled.
	time.Sleep(1100 * time.Millisecond) // past the mode pause
	from = len(rec.events())
	ft.StopVideo()
	time.Sleep(400 * time.Millisecond)
	ft.StartVideo()
	waitLive()
	if sw, st := states(); sw || !st {
		t.Errorf("no cause: switching %v, stalled %v", sw, st)
	}
}

// The datalink status has no mode name or parameters: the live view keeps those of
// the last Bluetooth status while the mode stays, and drops them on a mode change.
func TestLiveKeepsModeFormat(t *testing.T) {
	c, _, rec := newClient(t, osmotest.Camera{StatusEvery: 20 * time.Millisecond}, nil)
	defer rec.stop()
	ctx := context.Background()
	if st, err := c.Status(ctx); err != nil || st.ModeParams != "4K 60fps" {
		t.Fatalf("status over Bluetooth: %v %+v", err, st)
	}
	v, err := c.StartLiveView(ctx, osmo.LiveViewOptions{})
	if err != nil {
		t.Fatal(err)
	}
	drain(v)
	defer v.Stop()
	for end := time.Now().Add(2 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if s := c.State().Status; s != nil && s.Live && s.StorageTotalMB != 0 { // a datalink status
			if s.ModeName != "VIDEO" || s.ModeParams != "4K 60fps" {
				t.Errorf("State().Status during the live view: %q %q", s.ModeName, s.ModeParams)
			}
			break
		}
		if time.Now().After(end) {
			t.Fatal("no datalink status in State")
		}
	}
	if s, _ := v.Status(); s.ModeParams != "4K 60fps" {
		t.Errorf("LiveView.Status: %q", s.ModeParams)
	}
	if _, err := v.SetMode(ctx, osmo.ModePhoto); err != nil {
		t.Fatal(err)
	}
	if _, err := v.SetMode(ctx, osmo.ModeVideo); err != nil { // back: still not known
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond) // a status tick and a report
	if s := c.State().Status; s == nil || s.Mode != osmo.ModeVideo || s.ModeName != "" || s.ModeParams != "" {
		t.Errorf("after a mode change: %+v", s)
	}

	// A later live view takes them only from a Bluetooth status, not from what the
	// previous live view reported (State.Status, refreshed by every live status).
	defer osmo.ShortenLiveFormatAge(300 * time.Millisecond)()
	if _, err := v.SetMode(ctx, osmo.ModePhoto); err != nil {
		t.Fatal(err)
	}
	v.Stop()
	if _, err := c.Status(ctx); err != nil { // a fresh Bluetooth status: photo mode, no format (the fake clears it)
		t.Fatal(err)
	}
	c2, ft2, rec2 := newClient(t, osmotest.Camera{StatusEvery: 20 * time.Millisecond}, nil)
	defer rec2.stop()
	if _, err := c2.Status(ctx); err != nil {
		t.Fatal(err)
	}
	v2, err := c2.StartLiveView(ctx, osmo.LiveViewOptions{})
	if err != nil {
		t.Fatal(err)
	}
	drain(v2)
	time.Sleep(400 * time.Millisecond) // past the format age since the Bluetooth status
	st := ft2.CameraStatus()
	st.Battery-- // a change, reported with the kept format and a fresh Seen
	ft2.SetStatus(st)
	for end := time.Now().Add(2 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if s := c2.State().Status; s != nil && s.Battery == st.Battery {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the change was not reported")
		}
	}
	v2.Stop()
	// State.Status still says 4K 60fps, seen just now (the live view's last report).
	if s := c2.State().Status; s == nil || s.ModeParams != "4K 60fps" || time.Since(s.Seen) > 200*time.Millisecond {
		t.Fatalf("State().Status after the first live view: %+v", s)
	}
	v3, err := c2.StartLiveView(ctx, osmo.LiveViewOptions{})
	if err != nil {
		t.Fatal(err)
	}
	drain(v3)
	defer v3.Stop()
	time.Sleep(100 * time.Millisecond)
	if s, ok := v3.Status(); !ok || s.ModeParams != "" {
		t.Errorf("second live view took the format from the first one's reports: %q (status %v)", s.ModeParams, ok)
	}
}
