package osmo_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Padomart/osmo-sync/pkg/osmo"
	"github.com/Padomart/osmo-sync/pkg/osmo/osmotest"
)

// waitControl waits until the control link is in state want, and State says so (it
// follows the link a moment later).
func waitControl(t *testing.T, c *osmo.Client, k *osmo.Control, want osmo.ControlState) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for k.State() != want || c.State().Control != want {
		if time.Now().After(deadline) {
			t.Fatalf("control %s, State.Control %s, want %s (err %v)", k.State(), c.State().Control, want, k.Err())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// sequence keeps the values of f over the states, without repeats.
func sequence[T comparable](states []osmo.State, f func(osmo.State) T) []T {
	var out []T
	for _, s := range states {
		v := f(s)
		if len(out) == 0 || out[len(out)-1] != v {
			out = append(out, v)
		}
	}
	return out
}

// inOrder reports whether want appears in got in order (not necessarily adjacent).
func inOrder[T comparable](got, want []T) bool {
	i := 0
	for _, g := range got {
		if i < len(want) && g == want[i] {
			i++
		}
	}
	return i == len(want)
}

// A fresh client knows nothing; State says so without touching the camera.
func TestStateIdle(t *testing.T) {
	c, ft, rec := newClient(t, osmotest.Camera{}, nil)
	defer rec.stop()
	s := c.State()
	if s.Camera != nil || s.Link != osmo.LinkNone || s.WiFi != osmo.WiFiStateUsual || s.Control != osmo.ControlClosed || s.Op != nil || s.Status != nil {
		t.Errorf("%+v", s)
	}
	if _, err := c.Pair(ctx); err != nil {
		t.Fatal(err)
	}
	s = c.State()
	if s.Camera == nil || s.Camera.Name != "OsmoAction" || !s.Camera.Paired || s.Camera.RemoteApproved || s.Op != nil {
		t.Errorf("after pairing: %+v %+v", s, s.Camera)
	}
	if len(ft.RemoteConnections()) != 0 {
		t.Error("State used the camera")
	}
}

// A user interface opened in the middle of a sync draws it from State alone: the
// operation, its phase and progress, the network, the camera.
func TestStateMidSync(t *testing.T) {
	files, _ := a5pFiles(t)
	var mid *osmo.State
	var c *osmo.Client
	c, _, rec := newClient(t, osmotest.Camera{Files: files}, func(e osmo.Event) {
		if p, ok := e.(osmo.FileProgress); ok && mid == nil && p.Index == 2 {
			s := c.State()
			mid = &s
		}
	})
	since := time.Date(2026, 12, 8, 0, 0, 0, 0, time.Local)
	if _, err := c.Sync(ctx, osmo.SyncOptions{Dest: t.TempDir(), Since: since}); err != nil {
		t.Fatal(err)
	}
	rec.stop() // every event is recorded
	states := rec.states()
	if mid == nil {
		t.Fatal("no progress seen")
	}
	if mid.Op == nil || mid.Op.Kind != osmo.OpSync || mid.Op.Phase != osmo.PhaseDownloading || mid.Op.Progress == nil ||
		mid.Op.Progress.FilesTotal != 13 || mid.Op.Progress.FilesDone != 1 || mid.Op.Progress.File == "" || mid.Op.Progress.BytesTotal == 0 {
		t.Errorf("op %+v progress %+v", mid.Op, mid.Op.Progress)
	}
	if mid.Link != osmo.LinkMedia || mid.WiFi != osmo.WiFiStateCamera || mid.Camera == nil || mid.Camera.Name != "OsmoAction" {
		t.Errorf("mid state %+v", mid)
	}
	end := c.State()
	if end.Op != nil || end.Link != osmo.LinkNone || end.WiFi != osmo.WiFiStateUsual || end.Camera.LastSync.IsZero() {
		t.Errorf("end state %+v %+v", end, end.Camera)
	}
	wifi := sequence(states, func(s osmo.State) osmo.WiFiState { return s.WiFi })
	if !slices.Equal(wifi, []osmo.WiFiState{osmo.WiFiStateUsual, osmo.WiFiStateJoining, osmo.WiFiStateCamera, osmo.WiFiStateRestoring, osmo.WiFiStateUsual}) {
		t.Errorf("wifi %v", wifi)
	}
	phases := sequence(states, func(s osmo.State) osmo.Phase {
		if s.Op == nil {
			return ""
		}
		return s.Op.Phase
	})
	want := []osmo.Phase{osmo.PhaseStarting, osmo.PhaseFinding, osmo.PhasePairing, osmo.PhaseJoiningWiFi, osmo.PhaseOpeningDatalink,
		osmo.PhaseConnected, osmo.PhaseListing, osmo.PhaseDownloading, osmo.PhaseRestoringWiFi, ""}
	if !slices.Equal(phases, want) {
		t.Errorf("phases %v", phases)
	}
	for i := 1; i < len(states); i++ {
		if states[i].Version <= states[i-1].Version {
			t.Fatalf("versions %d then %d", states[i-1].Version, states[i].Version)
		}
	}
}

// Sync with a control link open: the link is suspended for the sync and reopened
// afterwards. No ErrBusy, nothing sent to the camera.
func TestSyncSuspendsControl(t *testing.T) {
	files, _ := a5pFiles(t)
	c, ft, rec := newClient(t, fast(osmotest.Camera{Files: files}), nil)
	k, err := c.OpenControl(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ctlID := c.State().Op.ID
	var syncID uint64
	since := time.Date(2026, 12, 8, 0, 0, 0, 0, time.Local)
	sum, err := c.Sync(ctx, osmo.SyncOptions{Dest: t.TempDir(), Since: since})
	if err != nil || sum.Saved != 13 {
		t.Fatalf("%+v %v", sum, err)
	}
	waitControl(t, c, k, osmo.ControlLive)
	if s := c.State(); s.Op == nil || s.Op.ID != ctlID || s.Op.Phase != osmo.PhaseLive || s.Link != osmo.LinkControl {
		t.Errorf("after: %+v", s)
	}
	if st, err := k.Record(ctx, osmo.RecordStart); err != nil || !st.Recording {
		t.Errorf("command after the sync: %+v %v", st, err)
	}
	if len(ft.Commands()) != 1 {
		t.Errorf("commands %v", ft.Commands())
	}
	if got := ft.RemoteConnections(); !slices.Equal(got, []bool{true, false}) || ft.Joins() != 1 {
		t.Errorf("remote connections %v, joins %d", got, ft.Joins())
	}
	k.Close()
	rec.stop() // every event is recorded
	states := rec.states()
	for _, s := range states {
		if s.Op != nil && s.Op.Kind == osmo.OpSync {
			syncID = s.Op.ID
		}
	}
	if syncID == 0 || syncID == ctlID {
		t.Errorf("op ids: control %d, sync %d", ctlID, syncID)
	}
	ctl := sequence(states, func(s osmo.State) osmo.ControlState { return s.Control })
	if !slices.Equal(ctl, []osmo.ControlState{osmo.ControlOpening, osmo.ControlLive, osmo.ControlSuspended, osmo.ControlOpening, osmo.ControlLive, osmo.ControlClosed}) {
		t.Errorf("control %v", ctl)
	}
	links := sequence(states, func(s osmo.State) osmo.Link { return s.Link })
	if !slices.Equal(links, []osmo.Link{osmo.LinkNone, osmo.LinkControl, osmo.LinkNone, osmo.LinkMedia, osmo.LinkNone, osmo.LinkControl, osmo.LinkNone}) {
		t.Errorf("links %v", links)
	}
	ctlPhases := sequence(states, func(s osmo.State) osmo.Phase {
		if s.Op == nil || s.Op.ID != ctlID {
			return ""
		}
		return s.Op.Phase
	})
	if !inOrder(ctlPhases, []osmo.Phase{osmo.PhaseConnectingRemote, osmo.PhaseLive, osmo.PhaseResumingControl, osmo.PhaseLive}) ||
		slices.Contains(ctlPhases[slices.Index(ctlPhases, osmo.PhaseResumingControl)+1:], osmo.PhaseConnectingRemote) {
		t.Errorf("control phases %v", ctlPhases)
	}
}

// The GUI flow: List, pick, Pull on one held session (one Wi-Fi join). The control
// link stays suspended while the session is held: commands and Status fail with
// ErrControlSuspended and send nothing; Disconnect reopens it.
func TestHeldSessionKeepsControlSuspended(t *testing.T) {
	files, _ := a5pFiles(t)
	c, ft, rec := newClient(t, fast(osmotest.Camera{Files: files}), nil)
	k, err := c.OpenControl(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	if k.State() != osmo.ControlSuspended || c.State().Control != osmo.ControlSuspended {
		t.Fatalf("control %s", k.State())
	}
	if _, _, err := k.Shutter(ctx); !errors.Is(err, osmo.ErrControlSuspended) || osmo.ErrorKind(err) != "control_suspended" {
		t.Errorf("shutter: %v", err)
	}
	if _, _, err := c.Shutter(ctx); !errors.Is(err, osmo.ErrControlSuspended) {
		t.Errorf("client shutter: %v", err)
	}
	if _, err := c.Status(ctx); !errors.Is(err, osmo.ErrControlSuspended) {
		t.Errorf("status: %v", err)
	}
	got, err := c.List(ctx, osmo.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if sum, err := c.Pull(ctx, osmo.PullOptions{Dest: t.TempDir(), Files: got[:3]}); err != nil || sum.Saved != 3 {
		t.Fatalf("%+v %v", sum, err)
	}
	if ft.Joins() != 1 || k.State() != osmo.ControlSuspended {
		t.Errorf("joins %d, control %s", ft.Joins(), k.State())
	}
	if err := c.Disconnect(); err != nil {
		t.Fatal(err)
	}
	waitControl(t, c, k, osmo.ControlLive)
	if len(ft.Commands()) != 0 {
		t.Errorf("commands %v", ft.Commands())
	}
	k.Close()
	rec.stop()
	// The held session's teardown belongs to no operation, not to the control link.
	for _, e := range rec.events() {
		switch e.(type) {
		case osmo.WiFiRestoring, osmo.WiFiRestored, osmo.Disconnected:
			if r := osmo.OriginOf(e); r.OpID != 0 {
				t.Errorf("%s from %s", e.Type(), r.OpKind)
			}
		}
	}
	for _, s := range rec.states() {
		if s.Op != nil && s.Op.Kind == osmo.OpControl && s.Op.Phase == osmo.PhaseRestoringWiFi {
			t.Error("the control link's phase says restoring Wi-Fi")
		}
	}
}

// OpenControl while a media operation runs returns a suspended link, which connects
// once the operation ends.
func TestOpenControlDuringMediaOp(t *testing.T) {
	c, ft, rec := newClient(t, fast(osmotest.Camera{ListDelay: 300 * time.Millisecond}), nil)
	defer rec.stop()
	errc := make(chan error, 1)
	go func() { _, err := c.List(ctx, osmo.ListOptions{}); errc <- err }()
	for c.State().Op == nil || c.State().Op.Phase != osmo.PhaseListing {
		time.Sleep(5 * time.Millisecond)
	}
	k, err := c.OpenControl(ctx)
	if err != nil || k.State() != osmo.ControlSuspended {
		t.Fatalf("%v %v", k, err)
	}
	defer k.Close()
	if _, err := k.Photo(ctx); !errors.Is(err, osmo.ErrControlSuspended) {
		t.Errorf("photo: %v", err)
	}
	if s := c.State(); s.Op.Kind != osmo.OpList || s.Control != osmo.ControlSuspended {
		t.Errorf("state %+v", s)
	}
	if err := <-errc; err != nil {
		t.Fatal(err)
	}
	waitControl(t, c, k, osmo.ControlLive)
	if len(ft.RemoteConnections()) != 1 || len(ft.Commands()) != 0 {
		t.Errorf("remotes %v, commands %v", ft.RemoteConnections(), ft.Commands())
	}
}

// A media operation waits for a running command to end (it is never cut short),
// then suspends the control link.
func TestMediaOpWaitsForCommand(t *testing.T) {
	c, ft, rec := newClient(t, fast(osmotest.Camera{ModeSwitchTime: 200 * time.Millisecond}), nil)
	defer rec.stop()
	k, err := c.OpenControl(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	errc := make(chan error, 1)
	go func() { _, err := k.SetMode(ctx, osmo.ModePhoto); errc <- err }()
	for c.State().Op.Phase != osmo.PhaseCommand {
		time.Sleep(time.Millisecond)
	}
	if _, err := c.List(ctx, osmo.ListOptions{}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-errc:
		if err != nil {
			t.Errorf("mode: %v", err)
		}
	default:
		t.Error("the list ran before the command ended")
	}
	if got := ft.Commands(); !slices.Equal(got, []string{"mode photo"}) {
		t.Errorf("commands %v", got)
	}
	waitControl(t, c, k, osmo.ControlLive)
	if k.Status().Mode != osmo.ModePhoto {
		t.Errorf("mode %s", k.Status().Mode)
	}
}

// After a media session the camera may still say playback mode for a while: the
// reopened link waits for it to leave before going live, and shows no playback
// status.
func TestResumeWaitsForPlaybackExit(t *testing.T) {
	c, ft, rec := newClient(t, fast(osmotest.Camera{PlaybackExit: 150 * time.Millisecond}), nil)
	k, err := c.OpenControl(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.List(ctx, osmo.ListOptions{}); err != nil {
		t.Fatal(err)
	}
	if ft.CameraStatus().State != osmo.StatePlayback {
		t.Fatal("the fake camera left playback mode at once")
	}
	waitControl(t, c, k, osmo.ControlLive)
	if st := k.Status(); st.State != osmo.StateIdle {
		t.Errorf("status %s", st.State)
	}
	k.Close()
	rec.stop()
	for _, e := range rec.events() {
		if r, ok := e.(osmo.StatusReport); ok && r.Status.State == osmo.StatePlayback {
			t.Fatal("a playback status was shown")
		}
	}
}

// If the camera stays in playback mode, the link goes live after playbackWait anyway,
// with a warning.
func TestResumePlaybackTimeout(t *testing.T) {
	defer osmo.ShortenResumeWaits(100*time.Millisecond, 10*time.Millisecond)()
	c, _, rec := newClient(t, fast(osmotest.Camera{PlaybackExit: time.Minute}), nil)
	k, err := c.OpenControl(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.List(ctx, osmo.ListOptions{}); err != nil {
		t.Fatal(err)
	}
	waitControl(t, c, k, osmo.ControlLive)
	if k.Status().State != osmo.StatePlayback {
		t.Errorf("status %s", k.Status().State)
	}
	k.Close()
	types := strings.Join(rec.stop(), " ")
	if !strings.Contains(types, "warning") {
		t.Errorf("no warning: %s", types)
	}
}

// If the link cannot be reopened after the operation, the control link closes for
// good (Done, Err, a warning); the operation's result stands.
func TestResumeFails(t *testing.T) {
	defer osmo.ShortenResumeWaits(time.Second, 10*time.Millisecond)()
	c, ft, rec := newClient(t, fast(osmotest.Camera{}), nil)
	k, err := c.OpenControl(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ft.SetRemoteErr(errors.New("fake camera: out of range"))
	if _, err := c.List(ctx, osmo.ListOptions{}); err != nil {
		t.Fatalf("list: %v", err)
	}
	select {
	case <-k.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("control not closed")
	}
	if k.Err() == nil || k.State() != osmo.ControlClosed {
		t.Errorf("err %v, state %s", k.Err(), k.State())
	}
	if s := c.State(); s.Control != osmo.ControlClosed || s.Op != nil || s.Link != osmo.LinkNone {
		t.Errorf("state %+v", s)
	}
	// The client and the camera lock are free again.
	ft.SetRemoteErr(nil)
	k2, err := c.OpenControl(ctx)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	k2.Close()
	types := strings.Join(rec.stop(), " ")
	if !strings.Contains(types, "warning") {
		t.Errorf("events %s", types)
	}
}

// While the camera's status says it records, a media operation is refused (entering
// playback mode could end the recording): nothing joins, the control link stays
// live.
func TestMediaOpRefusedWhileRecording(t *testing.T) {
	c, ft, rec := newClient(t, fast(osmotest.Camera{}), nil)
	defer rec.stop()
	k, err := c.OpenControl(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	if _, err := k.Record(ctx, osmo.RecordStart); err != nil {
		t.Fatal(err)
	}
	for _, op := range []func() error{
		func() error { _, err := c.List(ctx, osmo.ListOptions{}); return err },
		func() error { _, err := c.Sync(ctx, osmo.SyncOptions{Dest: t.TempDir(), All: true}); return err },
		func() error { return c.Connect(ctx) },
	} {
		if err := op(); !errors.Is(err, osmo.ErrCameraBusy) || !strings.Contains(err.Error(), "recording") {
			t.Errorf("err %v", err)
		}
	}
	if ft.Joins() != 0 || k.State() != osmo.ControlLive || len(ft.RemoteConnections()) != 1 {
		t.Errorf("joins %d, control %s, remotes %v", ft.Joins(), k.State(), ft.RemoteConnections())
	}
	if _, err := k.Record(ctx, osmo.RecordStop); err != nil {
		t.Fatal(err)
	}
	if _, err := c.List(ctx, osmo.ListOptions{}); err != nil {
		t.Errorf("list after stopping: %v", err)
	}
}

// A second media operation of the same client is refused with ErrBusy (not queued);
// another process gets ErrInUse.
func TestBusyIsThisProcess(t *testing.T) {
	c, _, rec := newClient(t, fast(osmotest.Camera{ListDelay: 200 * time.Millisecond}), nil)
	defer rec.stop()
	errc := make(chan error, 1)
	go func() { _, err := c.List(ctx, osmo.ListOptions{}); errc <- err }()
	for c.State().Op == nil {
		time.Sleep(time.Millisecond)
	}
	if _, err := c.Sync(ctx, osmo.SyncOptions{Dest: t.TempDir(), All: true}); !errors.Is(err, osmo.ErrBusy) || errors.Is(err, osmo.ErrInUse) {
		t.Errorf("second operation: %v", err)
	}
	if err := <-errc; err != nil {
		t.Fatal(err)
	}
	if _, err := c.List(context.Background(), osmo.ListOptions{}); err != nil {
		t.Errorf("after: %v", err)
	}
}

// Options.IdleDisconnect ends a held session after it stayed idle, never during an
// operation; a suspended control link then comes back.
func TestIdleDisconnect(t *testing.T) {
	t.Setenv("OSMO_SYNC_CONFIG_DIR", t.TempDir())
	ft := osmotest.New(fast(osmotest.Camera{ListDelay: 300 * time.Millisecond}))
	t.Cleanup(ft.Close)
	rec := record(nil)
	c, err := osmo.New(osmo.Options{Transport: ft, Events: rec.ch, IdleDisconnect: 150 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	k, err := c.OpenControl(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := c.List(ctx, osmo.ListOptions{}); err != nil { // longer than the idle time: not cut short
		t.Fatal(err)
	}
	if !c.Connected() {
		t.Fatal("disconnected during the list")
	}
	waitControl(t, c, k, osmo.ControlLive)
	if c.Connected() || ft.OnCameraNetwork() || c.State().WiFi != osmo.WiFiStateUsual {
		t.Errorf("still connected: %+v", c.State())
	}
	k.Close()
	if types := strings.Join(rec.stop(), " "); !strings.Contains(types, "wifi_restored") {
		t.Errorf("events %s", types)
	}
}

// Every event names its operation: an ApprovalNeeded of the control link and one of
// a sync are told apart, and the events of the control link reopening after the
// sync are the control link's.
func TestEventsCarryOperation(t *testing.T) {
	files, _ := a5pFiles(t)
	c, _, rec := newClient(t, fast(osmotest.Camera{Files: files, Pair: osmo.Approved, ApprovalDelay: 20 * time.Millisecond}), nil)
	k, err := c.OpenControl(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ctlID := c.State().Op.ID
	since := time.Date(2026, 12, 8, 0, 0, 0, 0, time.Local)
	if _, err := c.Sync(ctx, osmo.SyncOptions{Dest: t.TempDir(), Since: since}); err != nil {
		t.Fatal(err)
	}
	waitControl(t, c, k, osmo.ControlLive)
	k.Close()
	rec.stop()
	var syncID uint64
	var approvals []osmo.OpRef
	inSync := false
	for _, e := range rec.events() {
		ref := osmo.OriginOf(e)
		if _, ok := e.(osmo.StateChanged); ok {
			continue
		}
		if ref.OpID == 0 {
			t.Errorf("%s without an operation", e.Type())
			continue
		}
		switch ref.OpKind {
		case osmo.OpControl:
			if ref.OpID != ctlID {
				t.Errorf("%s: control id %d, want %d", e.Type(), ref.OpID, ctlID)
			}
		case osmo.OpSync:
			if syncID == 0 {
				syncID = ref.OpID
			}
			if ref.OpID != syncID || ref.OpID == ctlID {
				t.Errorf("%s: sync id %d", e.Type(), ref.OpID)
			}
		default:
			t.Errorf("%s from %s", e.Type(), ref.OpKind)
		}
		switch e.(type) {
		case osmo.ApprovalNeeded:
			approvals = append(approvals, ref)
		case osmo.WiFiConnecting, osmo.FileDone, osmo.PullDone:
			inSync = true
			if ref.OpKind != osmo.OpSync {
				t.Errorf("%s from %s", e.Type(), ref.OpKind)
			}
		case osmo.StatusReport:
			if ref.OpKind != osmo.OpControl {
				t.Errorf("status from %s", ref.OpKind)
			}
		}
	}
	if !inSync || len(approvals) != 2 || approvals[0].OpKind != osmo.OpControl || approvals[1].OpKind != osmo.OpSync {
		t.Errorf("approvals %+v", approvals)
	}
}

// A refused start has no operation id; its Failure still names the kind.
func TestRefusedStartHasNoOperation(t *testing.T) {
	var got []osmo.Event
	c, ft, rec := newClient(t, osmotest.Camera{ListDelay: 200 * time.Millisecond}, nil)
	errc := make(chan error, 1)
	go func() { _, err := c.List(ctx, osmo.ListOptions{}); errc <- err }()
	for c.State().Op == nil {
		time.Sleep(time.Millisecond)
	}
	_ = ft
	if _, err := c.Sync(ctx, osmo.SyncOptions{Dest: t.TempDir(), All: true}); !errors.Is(err, osmo.ErrBusy) {
		t.Errorf("%v", err)
	}
	if err := <-errc; err != nil {
		t.Fatal(err)
	}
	rec.stop()
	got = rec.events()
	for _, e := range got {
		if f, ok := e.(osmo.Failure); ok && f.Op == "sync" {
			// ErrBusy is returned without a Failure event; anything else must be this.
			t.Errorf("failure %+v", f)
		}
		if r := osmo.OriginOf(e); r.OpID != 0 && r.OpKind != osmo.OpList {
			t.Errorf("%s from %s", e.Type(), r.OpKind)
		}
	}
}

// OpenControl while a session is still being undone (Wi-Fi restore) waits for it,
// suspended, then connects; it never talks to the camera during the teardown.
func TestOpenControlDuringDisconnect(t *testing.T) {
	for i := 0; i < 20; i++ {
		c, ft, rec := newClient(t, fast(osmotest.Camera{RestoreDelay: time.Duration(i%4) * 10 * time.Millisecond}), nil)
		if err := c.Connect(ctx); err != nil {
			t.Fatal(err)
		}
		errc := make(chan error, 1)
		go func() { errc <- c.Disconnect() }()
		for i%4 != 0 && ft.OnCameraNetwork() && c.State().WiFi != osmo.WiFiStateRestoring {
			time.Sleep(time.Millisecond)
		}
		k, err := c.OpenControl(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := <-errc; err != nil {
			t.Fatal(err)
		}
		waitControl(t, c, k, osmo.ControlLive)
		if ft.OnCameraNetwork() {
			t.Error("connected during the teardown")
		}
		k.Close()
		rec.stop()
	}
}

// OpenControl racing a short operation: the link ends live (never stuck suspended or
// opening), State agrees with it, and Close leaves no remote link open.
func TestOpenControlRacingOperation(t *testing.T) {
	for i := 0; i < 40; i++ {
		c, ft, rec := newClient(t, fast(osmotest.Camera{}), nil)
		var wg sync.WaitGroup
		var k *osmo.Control
		wg.Add(2)
		go func() { defer wg.Done(); c.Scan(ctx, 0) }()
		go func() { defer wg.Done(); k, _ = c.OpenControl(ctx) }()
		wg.Wait()
		if k == nil {
			rec.stop()
			continue
		}
		waitControl(t, c, k, osmo.ControlLive)
		if s := c.State(); s.Control != osmo.ControlLive {
			t.Errorf("iteration %d: State.Control %s, link %s", i, s.Control, k.State())
		}
		k.Close()
		if n := ft.RemotesOpen(); n != 0 {
			t.Errorf("iteration %d: %d remote links open after Close", i, n)
		}
		if s := c.State(); s.Control != osmo.ControlClosed || s.Op != nil {
			t.Errorf("iteration %d: after Close %+v", i, s)
		}
		rec.stop()
	}
}

// An operation that begins just as another ends (a retry on ErrBusy) never runs
// with the control link reopening under it.
func TestOperationBeginsAsAnotherEnds(t *testing.T) {
	for i := 0; i < 30; i++ {
		c, _, rec := newClient(t, fast(osmotest.Camera{ListDelay: 60 * time.Millisecond}), nil)
		k, err := c.OpenControl(ctx)
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			var wg sync.WaitGroup
			wg.Add(2)
			go func() { defer wg.Done(); c.Scan(ctx, 0) }()
			go func() {
				defer wg.Done()
				for {
					if _, err := c.List(ctx, osmo.ListOptions{}); !errors.Is(err, osmo.ErrBusy) {
						return
					}
				}
			}()
			wg.Wait()
		}()
	watch:
		for {
			select {
			case <-done:
				break watch
			default:
			}
			s := c.State()
			if s.Op != nil && s.Op.Kind == osmo.OpList && s.Op.Phase != osmo.PhaseStarting &&
				s.Op.Phase != osmo.PhaseSuspendingControl && k.State() != osmo.ControlSuspended {
				t.Fatalf("iteration %d: list %s while the control link is %s", i, s.Op.Phase, k.State())
			}
			time.Sleep(200 * time.Microsecond)
		}
		waitControl(t, c, k, osmo.ControlLive)
		k.Close()
		rec.stop()
	}
}

// The window the stress test above rarely hits, made likely: the event reader is
// slow right as a Scan ends, so the Scan's end blocks on its next event while a List
// (retrying on ErrBusy) begins. The control link must not reopen under the List.
func TestNoResumeUnderNextOperation(t *testing.T) {
	for i := 0; i < 10; i++ {
		var c *osmo.Client
		listed := make(chan error, 1)
		var once sync.Once
		c, _, rec := newClient(t, fast(osmotest.Camera{ListDelay: 30 * time.Millisecond}), func(e osmo.Event) {
			if osmo.OriginOf(e).OpKind != osmo.OpScan {
				return
			}
			if _, ok := e.(osmo.StateChanged); ok {
				return
			}
			once.Do(func() {
				go func() {
					for {
						_, err := c.List(ctx, osmo.ListOptions{})
						if !errors.Is(err, osmo.ErrBusy) {
							listed <- err
							return
						}
					}
				}()
				time.Sleep(30 * time.Millisecond) // slow reader: the Scan ends meanwhile
			})
		})
		k, err := c.OpenControl(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Scan(ctx, 0); err != nil {
			t.Fatal(err)
		}
		if err := <-listed; err != nil {
			t.Fatal(err)
		}
		waitControl(t, c, k, osmo.ControlLive)
		k.Close()
		rec.stop()
		for _, s := range rec.states() {
			if s.Op != nil && s.Op.Kind == osmo.OpList && s.Op.Phase != osmo.PhaseStarting &&
				s.Op.Phase != osmo.PhaseSuspendingControl && s.Control != osmo.ControlSuspended {
				t.Fatalf("iteration %d: the control link is %s during the list's %s", i, s.Control, s.Op.Phase)
			}
		}
	}
}

// OpenControl while a List begins never fails: if the List suspends the link while
// it connects, OpenControl returns it suspended, and it connects afterwards.
func TestOpenControlRacingList(t *testing.T) {
	for i := 0; i < 10; i++ {
		var c *osmo.Client
		listed := make(chan error, 1)
		var once sync.Once
		c, ft, rec := newClient(t, fast(osmotest.Camera{RemoteDelay: 20 * time.Millisecond}), func(e osmo.Event) {
			if _, ok := e.(osmo.RemoteConnecting); ok {
				once.Do(func() { // while OpenControl connects
					go func() { _, err := c.List(ctx, osmo.ListOptions{}); listed <- err }()
				})
			}
		})
		k, err := c.OpenControl(ctx)
		if err != nil {
			t.Fatalf("iteration %d: open: %v", i, err)
		}
		if err := <-listed; err != nil {
			t.Fatalf("iteration %d: list: %v", i, err)
		}
		waitControl(t, c, k, osmo.ControlLive)
		k.Close()
		if n := ft.RemotesOpen(); n != 0 {
			t.Errorf("iteration %d: %d remote links open", i, n)
		}
		for _, e := range rec.stop() {
			if e == "error" {
				t.Errorf("iteration %d: a Failure event", i)
			}
		}
	}
}
