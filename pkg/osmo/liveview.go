package osmo

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/Padomart/osmo-sync/internal/h264"
)

// LiveViewOptions configure StartLiveView.
type LiveViewOptions struct {
	// IdleTimeout ends the live view when the front end has not called Touch (or
	// sent a command) for this long. Default 2 minutes; never "forever".
	IdleTimeout time.Duration
	// MaxDuration ends it in any case, so that a forgotten window cannot keep this
	// computer off the internet. Default 30 minutes.
	MaxDuration time.Duration
	// Buffer is how many frames Frames holds for a slow reader (default 30, about a
	// second).
	Buffer int
}

// Defaults of LiveViewOptions.
const (
	DefaultLiveIdle = 2 * time.Minute
	DefaultLiveMax  = 30 * time.Minute
)

// EndReason is why a live view ended.
type EndReason string

const (
	EndUser           EndReason = "user"            // Stop
	EndIdle           EndReason = "idle"            // no Touch within IdleTimeout
	EndMaxDuration    EndReason = "max_duration"    // MaxDuration passed
	EndCanceled       EndReason = "canceled"        // the context given to StartLiveView ended
	EndCameraLost     EndReason = "camera_lost"     // no picture for too long
	EndWiFiLost       EndReason = "wifi_lost"       // the datalink failed: this computer left the camera's network
	EndMediaOperation EndReason = "media_operation" // a list, pull or sync asked to end it (EndLiveView)
	EndError          EndReason = "error"
)

// Frame is one preview frame: a complete H.264 access unit, in decoding order.
type Frame struct {
	// AU is the access unit in Annex B form with 4-byte start codes, without the
	// camera's SEI and delimiter: SPS, PPS and the IDR slice on keyframes, else the
	// slice. It is the receiver's to keep.
	AU       []byte
	Keyframe bool
	// Width and Height are the picture size from the last SPS (1280×720 in video
	// mode on the A5P).
	Width, Height int
	// Timestamp is the camera's clock for the frame. It restarts at 0 when the
	// camera changes mode (the frame then is a keyframe).
	Timestamp time.Duration
	// Arrived is when its last fragment arrived.
	Arrived time.Time
	// Seq counts the camera's frames, delivered or not, lost on the way or not: a
	// gap means frames were dropped up to this one, which is then a keyframe.
	Seq uint64
}

// LiveStats counts a live view's frames.
type LiveStats struct {
	Frames  int `json:"frames"`  // delivered on Frames
	Dropped int `json:"dropped"` // received but not delivered: before a keyframe, or the reader was slow
	Lost    int `json:"lost"`    // never arrived whole
}

// Timing of the live view's checks (variables for tests).
var (
	liveTick       = 100 * time.Millisecond
	liveStallAfter = time.Second      // no frame delivered: state stalled
	liveLostAfter  = 3 * time.Second  // no frame received: camera lost
	livePauseGrace = 10 * time.Second // the same while a photo or video is being saved, or after a mode change
	liveStartGrace = 5 * time.Second  // for the first frame
	liveModePause  = 3 * time.Second  // how long after a mode command the grace applies
)

// liveFormatAge: a Bluetooth status this client got at most this long ago gives
// the live view the mode's name and parameters, which the datalink status lacks.
var liveFormatAge = 5 * time.Minute // a variable for tests

// LiveView is a running live view (StartLiveView). Its methods may be called from
// any goroutine.
type LiveView struct {
	c       *Client
	id      uint64
	opts    LiveViewOptions
	conn    *connection
	sess    LiveSession
	opEnd   func()
	opErr   error
	frames  chan Frame
	started time.Time

	mu            sync.Mutex
	state         LiveState
	seq           uint64
	waitKey       bool
	width, height int
	gotFrame      bool
	lastFrame     time.Time // received
	lastDelivered time.Time
	delivered     bool
	status        LiveStatus
	haveStatus    bool
	ready         chan struct{} // closed on the first status
	// format: the mode's name and parameters from the last full status before the
	// live view (the datalink status lacks them), kept while the mode stays formatMode.
	format      *CameraStatus
	emitted     CameraStatus
	haveEmitted bool
	touched     time.Time
	modeAt      time.Time       // the last mode command
	sub         chan LiveStatus // the running command's, nil otherwise
	stats       LiveStats
	ending      bool
	reason      EndReason
	err         error // why it ended (nil for user, idle, max_duration)
	restoreErr  error

	cmd     sync.Mutex // one command at a time
	stop    chan struct{}
	supDone chan struct{}
	endOnce sync.Once
	done    chan struct{}
}

// StartLiveView wakes the camera, joins its Wi-Fi and opens its datalink without
// entering playback mode, so that the camera streams its preview to Frames. Front
// ends call it only on an explicit user action: from here until the live view
// ends this computer has no internet (LiveViewStarted says so).
//
// It runs as an operation for as long as the live view does: List, Pull, Sync and
// the Bluetooth operations fail with ErrLiveViewActive meanwhile (List, Pull and
// Sync can end it instead, see ListOptions.EndLiveView), and an open control link
// stays suspended. ctx bounds the whole live view: when it ends, so does the live
// view (reason canceled). It ends as well on Stop, after IdleTimeout without
// Touch, after MaxDuration, when the picture stops for 3 s (10 s while a photo is
// saved or after a mode change), or when the datalink fails; every end closes the datalink and restores
// Wi-Fi, then reports LiveViewEnded. A recording the camera makes goes on.
//
// A held media session (Connect) must be ended first (ErrMediaConnected).
func (c *Client) StartLiveView(ctx context.Context, opts LiveViewOptions) (*LiveView, error) {
	v := &LiveView{c: c, state: LiveStarting, waitKey: true, stop: make(chan struct{}),
		supDone: make(chan struct{}), done: make(chan struct{}), ready: make(chan struct{})}
	end, err := c.begin(OpLiveView, &v.opErr)
	if err != nil {
		return nil, err
	}
	if opts.IdleTimeout <= 0 {
		opts.IdleTimeout = DefaultLiveIdle
	}
	if opts.MaxDuration <= 0 {
		opts.MaxDuration = DefaultLiveMax
	}
	if opts.Buffer <= 0 {
		opts.Buffer = 30
	}
	v.opts, v.frames = opts, make(chan Frame, opts.Buffer)
	c.smu.Lock()
	v.id = c.op.id
	c.smu.Unlock()
	fail := func(err error, conn *connection) (*LiveView, error) {
		if conn != nil {
			c.teardown(conn, v.ref()) // a restore error is reported by WiFiRestored
		}
		c.mutate(func(s *State) { s.LiveView = LiveOff })
		v.opErr = err
		end()
		return nil, err
	}
	if c.Connected() {
		return fail(withKind(ErrMediaConnected, errors.New("a media session is held: disconnect first")), nil)
	}
	c.mutate(func(s *State) { s.LiveView = LiveStarting })
	c.stmu.Lock()
	if !c.btFormatAt.IsZero() && time.Since(c.btFormatAt) <= liveFormatAge {
		st := c.btFormat
		v.format = &st
	}
	c.stmu.Unlock()
	cam, err := c.find(ctx)
	if err != nil {
		return fail(err, nil)
	}
	conn := &connection{cam: cam}
	addr, err := c.wakeAndJoin(ctx, conn)
	if err != nil {
		return fail(err, conn)
	}
	c.emit(DatalinkOpening{})
	sess, err := c.t.LiveView(ctx, LiveViewRequest{LocalAddr: addr, Note: c.note, Warn: c.warn,
		Frame: v.onFrame, Status: v.onStatus})
	if err != nil {
		return fail(err, conn)
	}
	now := time.Now()
	v.conn, v.sess, v.opEnd = conn, sess, end
	v.mu.Lock()
	v.started, v.touched, v.lastFrame, v.state = now, now, now, LiveWaitingKeyframe
	v.mu.Unlock()
	c.smu.Lock()
	c.live = v
	c.smu.Unlock()
	c.emit(LiveViewStarted{Camera: cam, SSID: conn.ssid, Interface: conn.wifi.Interface(), NoInternet: true,
		IdleTimeout: opts.IdleTimeout, MaxDuration: opts.MaxDuration})
	go v.supervise(ctx)
	return v, nil
}

// ref is the live view's operation, which its events belong to.
func (v *LiveView) ref() OpRef { return OpRef{OpID: v.id, OpKind: OpLiveView} }

// Frames delivers the preview in decoding order, from the first keyframe on. A
// P-frame depends on the frames before it, so frames are never skipped one by one:
// after a frame lost on the way, or when the reader falls behind and the buffer is
// full, everything up to the next keyframe is dropped (Frame.Seq shows the gap),
// and the picture freezes for up to a second instead of breaking up. Closed when
// the live view ends.
func (v *LiveView) Frames() <-chan Frame { return v.frames }

// Touch tells the live view the user is still there (window visible, input): it
// restarts the IdleTimeout.
func (v *LiveView) Touch() {
	v.mu.Lock()
	v.touched = time.Now()
	v.mu.Unlock()
}

// Status is the camera's latest status over the datalink; false before the first.
// The datalink carries no ModeName and ModeParams: they are kept from the last
// Bluetooth status this Client got (at most 5 minutes before the live view
// started) while the mode stays the same, and empty after a mode change.
func (v *LiveView) Status() (CameraStatus, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.status.CameraStatus, v.haveStatus
}

// State is the live view's state: waiting_keyframe, live, saving or switching
// (the picture paused for a photo being saved or a mode change), stalled (paused
// for no known reason), ending, or off once it ended.
func (v *LiveView) State() LiveState {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.state
}

// Stats counts the frames so far.
func (v *LiveView) Stats() LiveStats {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.stats
}

// Stop ends the live view (reason user), waits until Wi-Fi is restored and returns
// a restore error (ErrWiFiRestore), if any. It may be called more than once.
func (v *LiveView) Stop() error {
	v.end(EndUser, nil)
	<-v.done
	return v.restoreErr
}

// Done is closed when the live view has ended and Wi-Fi is restored.
func (v *LiveView) Done() <-chan struct{} { return v.done }

// Reason is why the live view ended; empty while it runs.
func (v *LiveView) Reason() EndReason {
	v.mu.Lock()
	defer v.mu.Unlock()
	if !v.ending {
		return ""
	}
	return v.reason
}

// Err is the error that ended the live view (camera_lost, wifi_lost, error); nil
// while it runs and for the other reasons.
func (v *LiveView) Err() error {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.err
}

// onFrame takes a frame from the transport's receive loop; it never blocks.
func (v *LiveView) onFrame(f LiveFrame) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.ending {
		return
	}
	v.seq += uint64(f.Lost) + 1
	v.gotFrame, v.lastFrame = true, f.Arrived
	v.stats.Lost += f.Lost
	if !f.Decodable {
		v.waitKey = true
	}
	if v.waitKey && !(f.Keyframe && f.Decodable) {
		v.stats.Dropped++
		return
	}
	if f.Keyframe {
		if w, h, ok := h264.PictureSize(h264.Find(f.AU, h264.TypeSPS)); ok {
			v.width, v.height = w, h
		}
	}
	fr := Frame{AU: h264.Clean(f.AU), Keyframe: f.Keyframe, Width: v.width, Height: v.height,
		Timestamp: time.Duration(f.Timestamp) * time.Millisecond, Arrived: f.Arrived, Seq: v.seq}
	select {
	case v.frames <- fr:
		v.waitKey = false
		v.stats.Frames++
		v.delivered, v.lastDelivered = true, f.Arrived
	default: // the reader is behind: drop up to the next keyframe
		v.waitKey = true
		v.stats.Dropped++
	}
}

// onStatus takes a status from the transport's receive loop; it never blocks.
func (v *LiveView) onStatus(s LiveStatus) {
	v.mu.Lock()
	if !v.haveStatus {
		close(v.ready)
	}
	if f := v.format; f != nil {
		if s.Mode == f.Mode {
			s.ModeName, s.ModeParams = f.ModeName, f.ModeParams
		} else {
			v.format = nil // a new mode: its format is not known until a full status says it
		}
	}
	if v.haveStatus && s.Mode != v.status.Mode {
		v.modeAt = time.Now() // changed on the camera too: the preview pauses
	}
	v.status, v.haveStatus = s, true
	if v.sub != nil {
		select {
		case v.sub <- s:
		default:
		}
	}
	v.mu.Unlock()
}

// pausesPreview: the camera takes or saves a photo, or finishes a video, which
// pauses its preview.
func (s LiveStatus) pausesPreview() bool {
	return s.SavingPhoto || s.FinishingVideo || s.State == StateCapturing && !s.Recording
}

// recordingStatus is the camera's status if it records (or is starting to) by the
// live view's status, or by the client's last known one before the first.
func (v *LiveView) recordingStatus() (CameraStatus, bool) {
	v.mu.Lock()
	st, have := v.status, v.haveStatus && time.Since(v.status.At) < liveStatusStale
	v.mu.Unlock()
	if have {
		return st.CameraStatus, st.Recording || st.Starting
	}
	if cs, ok := v.c.recentStatus(recordingAge); ok && cs.Recording {
		return cs, true
	}
	return CameraStatus{}, false
}

// supervise reports state and status changes and ends the live view when it must.
func (v *LiveView) supervise(ctx context.Context) {
	defer close(v.supDone)
	tick := time.NewTicker(liveTick)
	defer tick.Stop()
	for {
		select {
		case <-v.stop:
			return
		case <-v.sess.Done():
			err := v.sess.Err()
			if err == nil {
				err = errors.New("the live-view datalink stopped")
			}
			v.end(EndWiFiLost, err)
			return
		case <-ctx.Done():
			v.end(EndCanceled, nil)
			return
		case now := <-tick.C:
			if v.check(now) {
				return
			}
		}
	}
}

// check runs once per tick; it reports whether it ended the live view.
func (v *LiveView) check(now time.Time) bool {
	v.mu.Lock()
	limit := liveLostAfter
	if !v.gotFrame {
		limit = liveStartGrace
	}
	saving := v.haveStatus && now.Sub(v.status.At) < liveStatusStale && v.status.pausesPreview()
	switching := now.Sub(v.modeAt) < liveModePause
	if saving || switching {
		limit = max(limit, livePauseGrace)
	}
	sinceFrame := now.Sub(v.lastFrame)
	state := v.state
	switch {
	case !v.delivered:
		state = LiveWaitingKeyframe
	case now.Sub(v.lastDelivered) > liveStallAfter:
		switch {
		case saving:
			state = LiveSaving
		case switching:
			state = LiveSwitching
		case state == LiveSaving || state == LiveSwitching:
			// The cause is over, the picture not back yet: keep saying why it stopped.
		default:
			state = LiveStalled
		}
	default:
		state = LiveRunning
	}
	changed := state != v.state
	v.state = state
	st, report := v.status.CameraStatus, v.haveStatus && (!v.haveEmitted || v.status.CameraStatus != v.emitted)
	if report {
		v.emitted, v.haveEmitted = st, true
	}
	idle := now.Sub(v.touched) > v.opts.IdleTimeout
	maxed := now.Sub(v.started) > v.opts.MaxDuration
	v.mu.Unlock()

	if report {
		v.c.emitAs(v.ref(), StatusReport{Status: st})
	}
	if changed {
		v.c.emitAs(v.ref(), LiveViewState{State: state})
	}
	switch {
	case sinceFrame > limit:
		v.end(EndCameraLost, withKind(ErrSessionExpired, fmt.Errorf("no picture from the camera for %s", sinceFrame.Round(100*time.Millisecond))))
	case maxed:
		v.c.emitAs(v.ref(), Note{Message: fmt.Sprintf("ending the live view: it ran for %s", v.opts.MaxDuration)})
		v.end(EndMaxDuration, nil)
	case idle:
		v.c.emitAs(v.ref(), Note{Message: fmt.Sprintf("ending the live view: nobody watched for %s", v.opts.IdleTimeout)})
		v.end(EndIdle, nil)
	default:
		return false
	}
	return true
}

// end ends the live view once, for reason; the teardown runs on its own goroutine.
func (v *LiveView) end(reason EndReason, err error) {
	v.endOnce.Do(func() {
		v.mu.Lock()
		v.ending, v.reason, v.err = true, reason, err
		v.mu.Unlock()
		go v.teardown()
	})
}

// teardown closes the datalink and the frames, restores Wi-Fi, reports the end and
// releases the operation.
func (v *LiveView) teardown() {
	c := v.c
	close(v.stop)
	<-v.supDone
	v.mu.Lock()
	v.state = LiveEnding
	v.mu.Unlock()
	c.mutate(func(s *State) { s.LiveView = LiveEnding })
	v.sess.Close()
	close(v.frames) // after Close: no frame callback runs any more
	restoreErr := c.teardown(v.conn, v.ref())
	v.mu.Lock()
	v.state = LiveOff
	ev := LiveViewEnded{Reason: v.reason, Duration: time.Since(v.started), Frames: v.stats.Frames,
		Dropped: v.stats.Dropped, Lost: v.stats.Lost, Recording: v.haveStatus && v.status.Recording}
	if v.err != nil {
		ev.Err = classify(v.err).Error()
	}
	v.restoreErr = restoreErr
	v.mu.Unlock()
	c.emitAs(v.ref(), ev)
	c.smu.Lock()
	if c.live == v {
		c.live = nil
	}
	c.smu.Unlock()
	v.opEnd()
	close(v.done)
}
