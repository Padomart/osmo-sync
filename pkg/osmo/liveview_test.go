package osmo_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Padomart/osmo-sync/pkg/osmo"
	"github.com/Padomart/osmo-sync/pkg/osmo/osmotest"
)

// liveEnded returns the LiveViewEnded event recorded, if any.
func liveEnded(r *recorder) (osmo.LiveViewEnded, bool) {
	for _, e := range r.events() {
		if le, ok := e.(osmo.LiveViewEnded); ok {
			return le, true
		}
	}
	return osmo.LiveViewEnded{}, false
}

// readFrames reads n frames from v, or fails after 3 s.
func readFrames(t *testing.T, v *osmo.LiveView, n int) []osmo.Frame {
	t.Helper()
	var out []osmo.Frame
	timeout := time.After(3 * time.Second)
	for len(out) < n {
		select {
		case f, ok := <-v.Frames():
			if !ok {
				t.Fatalf("Frames closed after %d frames (reason %s)", len(out), v.Reason())
			}
			out = append(out, f)
		case <-timeout:
			t.Fatalf("only %d of %d frames", len(out), n)
		}
	}
	return out
}

func waitDone(t *testing.T, v *osmo.LiveView, within time.Duration) {
	t.Helper()
	select {
	case <-v.Done():
	case <-time.After(within):
		t.Fatalf("the live view did not end within %s (state %s)", within, v.State())
	}
}

func drain(v *osmo.LiveView) {
	go func() {
		for range v.Frames() {
		}
	}()
}

// A live view from start to Stop: frames from a keyframe on, cleaned of SEI and
// delimiter, with the picture size; the status as camera_status; State through
// the live view; then everything undone.
func TestLiveViewStartStop(t *testing.T) {
	c, ft, rec := newClient(t, osmotest.Camera{}, nil)
	v, err := c.StartLiveView(context.Background(), osmo.LiveViewOptions{})
	if err != nil {
		t.Fatal(err)
	}
	fr := readFrames(t, v, 25)
	if !fr[0].Keyframe || fr[0].Width != 1280 || fr[0].Height != 720 {
		t.Errorf("first frame: keyframe %v, %d×%d", fr[0].Keyframe, fr[0].Width, fr[0].Height)
	}
	keys := 0
	for i, f := range fr {
		if bytes.Contains(f.AU, []byte{0, 0, 0, 1, 0x06}) || bytes.Contains(f.AU, []byte{0, 0, 0, 1, 0x09}) {
			t.Fatalf("frame %d still has an SEI or a delimiter: % x", i, f.AU)
		}
		if i > 0 && f.Seq != fr[i-1].Seq+1 {
			t.Fatalf("frame %d: seq %d after %d", i, f.Seq, fr[i-1].Seq)
		}
		if f.Keyframe {
			keys++
		}
	}
	if keys < 2 {
		t.Errorf("%d keyframes in 25 frames", keys)
	}
	st := c.State()
	if st.Link != osmo.LinkLive || st.LiveView != osmo.LiveRunning || st.WiFi != osmo.WiFiStateCamera ||
		st.Op == nil || st.Op.Kind != osmo.OpLiveView || st.Op.Phase != osmo.PhaseLive {
		t.Errorf("state while live: %+v op %+v", st, st.Op)
	}
	if s, ok := v.Status(); !ok || s.Mode != osmo.ModeVideo {
		t.Errorf("status %+v %v", s, ok)
	}
	if s := c.State().Status; s == nil || s.Battery != 87 || s.StorageTotalMB != 128000 || !s.Live {
		t.Errorf("State().Status during the live view: %+v", s)
	}
	if err := v.Stop(); err != nil {
		t.Errorf("Stop: %v", err)
	}
	if err := v.Stop(); err != nil {
		t.Errorf("second Stop: %v", err)
	}
	if v.Reason() != osmo.EndUser || v.Err() != nil {
		t.Errorf("reason %s, err %v", v.Reason(), v.Err())
	}
	for range v.Frames() { // closed
	}
	st = c.State()
	if st.Link != osmo.LinkNone || st.LiveView != osmo.LiveOff || st.WiFi != osmo.WiFiStateUsual || st.Op != nil ||
		st.Status == nil || st.Status.Live {
		t.Errorf("state after: %+v", st)
	}
	if ft.LiveSessions() != 0 || ft.OnCameraNetwork() || ft.Restores() != 1 {
		t.Errorf("not cleaned up: live %d, on camera %v, restores %d", ft.LiveSessions(), ft.OnCameraNetwork(), ft.Restores())
	}
	types := strings.Join(rec.stop(), " ")
	for _, want := range []string{"wifi_connected datalink_opening live_view_started", "live_view_state",
		"camera_status", "wifi_restoring", "wifi_restored live_view_ended"} {
		if !strings.Contains(types, want) {
			t.Errorf("no %q in the events:\n%s", want, types)
		}
	}
	le, _ := liveEnded(rec)
	if le.Reason != osmo.EndUser || le.Frames < 25 || le.Recording || le.OpKind != osmo.OpLiveView {
		t.Errorf("live_view_ended %+v", le)
	}
	for _, e := range rec.events() {
		if ls, ok := e.(osmo.LiveViewStarted); ok && (!ls.NoInternet || ls.IdleTimeout != osmo.DefaultLiveIdle ||
			ls.MaxDuration != osmo.DefaultLiveMax || ls.SSID == "" || ls.Interface == "") {
			t.Errorf("live_view_started %+v", ls)
		}
	}
}

// Media operations and the Bluetooth ones are refused while live, unless a media
// operation asks to end the live view.
func TestLiveViewExcludesOperations(t *testing.T) {
	files, _ := a5pFiles(t)
	c, ft, rec := newClient(t, osmotest.Camera{Files: files}, nil)
	defer rec.stop()
	ctx := context.Background()
	v, err := c.StartLiveView(ctx, osmo.LiveViewOptions{})
	if err != nil {
		t.Fatal(err)
	}
	drain(v)
	if _, err := c.StartLiveView(ctx, osmo.LiveViewOptions{}); !errors.Is(err, osmo.ErrLiveViewActive) {
		t.Errorf("second live view: %v", err)
	}
	if _, err := c.List(ctx, osmo.ListOptions{}); !errors.Is(err, osmo.ErrLiveViewActive) || osmo.ErrorKind(err) != "live_view_active" {
		t.Errorf("list: %v", err)
	}
	if _, err := c.Pull(ctx, osmo.PullOptions{Dest: t.TempDir()}); !errors.Is(err, osmo.ErrLiveViewActive) {
		t.Errorf("pull: %v", err)
	}
	if err := c.Connect(ctx); !errors.Is(err, osmo.ErrLiveViewActive) {
		t.Errorf("connect: %v", err)
	}
	if _, err := c.Battery(ctx); !errors.Is(err, osmo.ErrLiveViewActive) {
		t.Errorf("battery: %v", err)
	}
	if _, err := c.Scan(ctx, time.Second); !errors.Is(err, osmo.ErrLiveViewActive) {
		t.Errorf("scan: %v", err)
	}
	if v.State() == osmo.LiveOff || ft.LiveSessions() != 1 {
		t.Fatal("a refused operation touched the live view")
	}
	got, err := c.List(ctx, osmo.ListOptions{EndLiveView: true})
	if err != nil || len(got) == 0 {
		t.Fatalf("list ending the live view: %d files, %v", len(got), err)
	}
	if v.Reason() != osmo.EndMediaOperation || ft.LiveSessions() != 0 || ft.OpenSessions() != 0 {
		t.Errorf("reason %s, live %d, open %d", v.Reason(), ft.LiveSessions(), ft.OpenSessions())
	}
}

// A media operation that would be refused anyway (the camera records) leaves the
// live view running instead of ending it first.
func TestLiveViewEndRefusedWhileRecording(t *testing.T) {
	files, _ := a5pFiles(t)
	c, ft, rec := newClient(t, osmotest.Camera{Files: files}, nil)
	defer rec.stop()
	ctx := context.Background()
	v, err := c.StartLiveView(ctx, osmo.LiveViewOptions{})
	if err != nil {
		t.Fatal(err)
	}
	drain(v)
	defer v.Stop()
	st := ft.CameraStatus()
	st.Recording, st.State, st.RecordTime = true, osmo.StateCapturing, 42*time.Second
	ft.SetStatus(st)
	deadline := time.Now().Add(5 * time.Second)
	for s, _ := v.Status(); !s.Recording; s, _ = v.Status() {
		if time.Now().After(deadline) {
			t.Fatal("the live status never showed the recording")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := c.Sync(ctx, osmo.SyncOptions{Dest: t.TempDir(), EndLiveView: true}); !errors.Is(err, osmo.ErrCameraBusy) {
		t.Errorf("sync while recording: %v", err)
	}
	if _, err := c.List(ctx, osmo.ListOptions{EndLiveView: true}); !errors.Is(err, osmo.ErrCameraBusy) {
		t.Errorf("list while recording: %v", err)
	}
	if v.Reason() != "" || v.State() == osmo.LiveOff || ft.LiveSessions() != 1 || ft.OpenSessions() != 0 {
		t.Fatalf("the live view was touched: reason %q, state %s, live %d, open %d", v.Reason(), v.State(), ft.LiveSessions(), ft.OpenSessions())
	}
	st.Recording, st.State, st.RecordTime = false, osmo.StateIdle, 0
	ft.SetStatus(st)
	deadline = time.Now().Add(5 * time.Second)
	for s := c.State().Status; s == nil || s.Recording; s = c.State().Status { // reported on the next tick
		if time.Now().After(deadline) {
			t.Fatal("the state never showed the stop")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := c.List(ctx, osmo.ListOptions{EndLiveView: true}); err != nil || v.Reason() != osmo.EndMediaOperation {
		t.Errorf("list after the recording: %v, reason %q", err, v.Reason())
	}
}

func TestLiveViewIdleAndTouch(t *testing.T) {
	c, ft, rec := newClient(t, osmotest.Camera{}, nil)
	defer rec.stop()
	v, err := c.StartLiveView(context.Background(), osmo.LiveViewOptions{IdleTimeout: 400 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	drain(v)
	for range 6 { // 600 ms, touched every 100 ms
		time.Sleep(100 * time.Millisecond)
		v.Touch()
	}
	if v.Reason() != "" {
		t.Fatalf("ended (%s) although touched", v.Reason())
	}
	waitDone(t, v, 2*time.Second)
	if v.Reason() != osmo.EndIdle || v.Err() != nil || ft.OnCameraNetwork() {
		t.Errorf("reason %s, err %v, on camera %v", v.Reason(), v.Err(), ft.OnCameraNetwork())
	}
}

func TestLiveViewMaxDuration(t *testing.T) {
	c, _, rec := newClient(t, osmotest.Camera{}, nil)
	defer rec.stop()
	v, err := c.StartLiveView(context.Background(), osmo.LiveViewOptions{MaxDuration: 300 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	drain(v)
	waitDone(t, v, 2*time.Second)
	if v.Reason() != osmo.EndMaxDuration {
		t.Errorf("reason %s", v.Reason())
	}
}

func TestLiveViewCanceled(t *testing.T) {
	c, ft, rec := newClient(t, osmotest.Camera{}, nil)
	defer rec.stop()
	ctx, cancel := context.WithCancel(context.Background())
	v, err := c.StartLiveView(ctx, osmo.LiveViewOptions{})
	if err != nil {
		t.Fatal(err)
	}
	drain(v)
	cancel()
	waitDone(t, v, 2*time.Second)
	if v.Reason() != osmo.EndCanceled || ft.OnCameraNetwork() {
		t.Errorf("reason %s, on camera %v", v.Reason(), ft.OnCameraNetwork())
	}
}

// No picture for the lost time ends the live view (camera_lost).
func TestLiveViewCameraLost(t *testing.T) {
	defer osmo.ShortenLiveTimers(300*time.Millisecond, 2*time.Second, time.Second, 100*time.Millisecond)()
	c, ft, rec := newClient(t, osmotest.Camera{}, nil)
	defer rec.stop()
	v, err := c.StartLiveView(context.Background(), osmo.LiveViewOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer v.Stop()
	drain(v)
	time.Sleep(200 * time.Millisecond)
	ft.StopVideo()
	waitDone(t, v, 2*time.Second)
	if v.Reason() != osmo.EndCameraLost || !errors.Is(v.Err(), osmo.ErrSessionExpired) || ft.OnCameraNetwork() {
		t.Errorf("reason %s, err %v, on camera %v", v.Reason(), v.Err(), ft.OnCameraNetwork())
	}
	var sawStalled bool
	for _, e := range rec.events() {
		if s, ok := e.(osmo.LiveViewState); ok && s.State == osmo.LiveStalled {
			sawStalled = true
		}
	}
	if !sawStalled {
		t.Error("no live_view_state stalled before the end")
	}
	if le, _ := liveEnded(rec); le.Err == "" {
		t.Error("live_view_ended without the error")
	}
}

func TestLiveViewWiFiLost(t *testing.T) {
	c, ft, rec := newClient(t, osmotest.Camera{}, nil)
	defer rec.stop()
	v, err := c.StartLiveView(context.Background(), osmo.LiveViewOptions{})
	if err != nil {
		t.Fatal(err)
	}
	drain(v)
	time.Sleep(50 * time.Millisecond)
	ft.DropLive(errors.New("write udp: network is unreachable"))
	waitDone(t, v, 2*time.Second)
	if v.Reason() != osmo.EndWiFiLost || v.Err() == nil {
		t.Errorf("reason %s, err %v", v.Reason(), v.Err())
	}
}

// A lost frame and a slow reader: frames are dropped up to the next keyframe,
// never one by one.
func TestLiveViewDropUntilKeyframe(t *testing.T) {
	c, ft, rec := newClient(t, osmotest.Camera{LiveFrameEvery: 5 * time.Millisecond, LiveKeyEvery: 8}, nil)
	defer rec.stop()
	v, err := c.StartLiveView(context.Background(), osmo.LiveViewOptions{Buffer: 4})
	if err != nil {
		t.Fatal(err)
	}
	defer v.Stop()
	prev := readFrames(t, v, 10)
	last := prev[len(prev)-1]
	check := func(fr []osmo.Frame) int {
		gaps := 0
		for _, f := range fr {
			if f.Seq != last.Seq+1 {
				gaps++
				if !f.Keyframe {
					t.Fatalf("frame after a gap (seq %d → %d) is not a keyframe", last.Seq, f.Seq)
				}
			}
			last = f
		}
		return gaps
	}
	ft.LoseFrames(2)
	if check(readFrames(t, v, 30)) == 0 {
		t.Error("no gap after lost frames")
	}
	if v.Stats().Lost != 2 {
		t.Errorf("lost %d, want 2", v.Stats().Lost)
	}
	time.Sleep(200 * time.Millisecond) // the reader falls behind: the buffer (4) overflows
	if check(readFrames(t, v, 30)) == 0 || v.Stats().Dropped == 0 {
		t.Errorf("no drop for a slow reader: %+v", v.Stats())
	}
}

// An open control link is suspended for the live view and reopens after it.
func TestLiveViewSuspendsControl(t *testing.T) {
	defer osmo.ShortenResumeWaits(200*time.Millisecond, 50*time.Millisecond)()
	c, ft, rec := newClient(t, osmotest.Camera{}, nil)
	defer rec.stop()
	ctx := context.Background()
	k, err := c.OpenControl(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	v, err := c.StartLiveView(ctx, osmo.LiveViewOptions{})
	if err != nil {
		t.Fatal(err)
	}
	drain(v)
	if k.State() != osmo.ControlSuspended || ft.RemotesOpen() != 0 {
		t.Errorf("control %s, remotes %d during the live view", k.State(), ft.RemotesOpen())
	}
	if err := v.Stop(); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(3 * time.Second); k.State() != osmo.ControlLive && time.Now().Before(end); {
		time.Sleep(20 * time.Millisecond)
	}
	if k.State() != osmo.ControlLive {
		t.Errorf("control %s after the live view", k.State())
	}
}

func TestLiveViewNeedsNoHeldSession(t *testing.T) {
	c, _, rec := newClient(t, osmotest.Camera{}, nil)
	defer rec.stop()
	ctx := context.Background()
	if err := c.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	defer c.Disconnect()
	if _, err := c.StartLiveView(ctx, osmo.LiveViewOptions{}); !errors.Is(err, osmo.ErrMediaConnected) {
		t.Errorf("live view with a held session: %v", err)
	}
	if st := c.State(); st.LiveView != osmo.LiveOff || st.Op != nil {
		t.Errorf("state after the refusal: %+v", st)
	}
}

// A failure on the way (Wi-Fi join) undoes everything and leaves the state off.
func TestLiveViewStartFails(t *testing.T) {
	c, ft, rec := newClient(t, osmotest.Camera{LiveErr: errors.New("fake: datalink down")}, nil)
	defer rec.stop()
	if _, err := c.StartLiveView(context.Background(), osmo.LiveViewOptions{}); err == nil {
		t.Fatal("no error")
	}
	if st := c.State(); st.LiveView != osmo.LiveOff || st.Op != nil || st.WiFi != osmo.WiFiStateUsual || ft.OnCameraNetwork() {
		t.Errorf("state after the failure: %+v", st)
	}
}
