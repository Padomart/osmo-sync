package osmo

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Padomart/osmo-sync/internal/rsdk"
)

// RecordAction is what Record does.
type RecordAction int

const (
	RecordStart RecordAction = iota + 1
	RecordStop
)

func (a RecordAction) String() string {
	switch a {
	case RecordStart:
		return "start"
	case RecordStop:
		return "stop"
	}
	return fmt.Sprintf("RecordAction(%d)", int(a))
}

// How long the camera's status gets to show that a command took effect (variables
// for the tests).
var (
	recordConfirm = 6 * time.Second
	photoConfirm  = 5 * time.Second
	modeConfirm   = 8 * time.Second
)

// SwitchableModes are the modes SetMode can select: the shooting modes, not live
// streaming or webcam.
func SwitchableModes() []CameraMode {
	out := make([]CameraMode, len(rsdk.SwitchableModes))
	for i, m := range rsdk.SwitchableModes {
		out[i] = CameraMode(m)
	}
	return out
}

// ParseMode reads a mode name as CameraMode.String writes it ("video", "photo",
// "slow_motion", …; "-" and "_" are the same, case is ignored).
func ParseMode(name string) (CameraMode, error) {
	n := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(name)), "-", "_")
	for m, s := range modeNames {
		if s == n {
			return m, nil
		}
	}
	return 0, fmt.Errorf("unknown mode %q", name)
}

// Control is a control link with the camera (Client.OpenControl): Bluetooth only, as
// a remote, under the control profile. While it is live the camera's status is
// reported as StatusReport events, at the start and on every change, and commands
// can be sent one at a time.
//
// The camera cannot keep this link while it serves a media session (Wi-Fi and the
// datalink: Connect, List, Pull, Sync), nor while another operation of the Client
// uses Bluetooth. Such an operation suspends the control link (ControlSuspended: the
// link is closed, commands fail with ErrControlSuspended) and, when it ends, the
// Client reopens it (ControlOpening, then ControlLive). A media session held open
// with Connect keeps the control link suspended until Disconnect: user interfaces
// should Disconnect when the user leaves the file view, or after a while idle.
//
// Closing it changes nothing on the camera: a recording goes on.
type Control struct {
	c  *Client
	id uint64 // its operation's ID

	cmd sync.Mutex // one command at a time; taken by suspend, too

	mu         sync.Mutex
	state      ControlState
	unlisted   bool               // returned suspended, not in State yet: resume waits for it
	suspending bool               // a suspension waits for the running command
	r          Remote             // the link, while it is up
	wcancel    context.CancelFunc // stops the current watch
	wdone      chan struct{}      // closed when the current watch ends
	last       CameraStatus
	have       bool
	sub        chan CameraStatus  // the running command's, nil otherwise
	cur        Remote             // the running command's link (kept if the link closes meanwhile)
	curDone    chan struct{}      // its watch's end
	rcancel    context.CancelFunc // the running connection attempt, registered with the
	rdone      chan struct{}      // change to Opening; rdone is closed when it ended

	link sync.Mutex // held by dropLink, so a second caller waits for the first

	done      chan struct{} // closed when the control link is closed for good
	err       error         // why, set before done is closed
	closeOnce sync.Once
}

// How long a reopened control link waits for the camera to leave playback mode
// (after a media session), and between attempts to reopen it (variables for tests).
var (
	playbackWait = 6 * time.Second
	reopenPause  = time.Second
)

// OpenControl connects to the camera as a remote under the control profile and
// waits for its first status. The first time, the camera asks the user to confirm on
// its screen. One control link per Client: a second fails with ErrBusy.
//
// While a media operation runs or a media session is held (Connect), the control
// link is returned suspended; it connects when the session ends.
func (c *Client) OpenControl(ctx context.Context) (k *Control, err error) {
	c.smu.Lock()
	if c.ctl != nil {
		c.smu.Unlock()
		return nil, withKind(ErrBusy, errors.New("a control link is already open"))
	}
	if err := c.lockProcessLocked(); err != nil {
		c.smu.Unlock()
		c.fail(OpControl, err)
		return nil, err
	}
	c.nextID++
	k = &Control{c: c, id: c.nextID, state: ControlOpening, done: make(chan struct{})}
	// A media operation or session (also one still being undone) has the camera:
	// the link waits, suspended, for it to end. Else the attempt is registered
	// before k is published, so that suspend and Close always find it.
	deferred := c.op != nil || c.Connected() || c.tearing > 0
	var rctx context.Context
	var stop func()
	if deferred {
		k.state, k.unlisted = ControlSuspended, true
	} else {
		rctx, stop = k.attemptLocked()
	}
	c.ctl = k
	c.smu.Unlock()

	op := &Operation{ID: k.id, Kind: OpControl, Phase: PhaseStarting, Started: time.Now()}
	c.mutate(func(s *State) { c.ctlOp, s.Control = op, k.State(); c.foreground(s) })
	if deferred {
		k.mu.Lock()
		k.unlisted = false
		k.mu.Unlock()
		k.resume() // in case what it waited for ended meanwhile
		return k, nil
	}
	stopCtx := context.AfterFunc(ctx, stop) // the caller's ctx cancels the attempt too
	err = k.connect(rctx)
	stopCtx()
	stop()
	k.mu.Lock()
	// An operation suspended it meanwhile (or is doing so: suspend cancelled the
	// attempt and waits for it): it reconnects afterwards.
	suspended := k.state == ControlSuspended || k.suspending
	k.mu.Unlock()
	switch {
	case err == nil || ctx.Err() == nil && suspended:
		k.live() // a no-op unless it is still opening
		return k, nil
	}
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	k.closeFor(nil)
	c.fail(OpControl, err)
	return nil, err
}

// attemptLocked registers a connection attempt that suspend and Close can cancel;
// stop ends it. k.mu is held (or k is not published yet).
func (k *Control) attemptLocked() (context.Context, func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	k.rcancel, k.rdone = cancel, done
	var once sync.Once
	return ctx, func() {
		once.Do(func() {
			cancel()
			k.mu.Lock()
			if k.rdone == done {
				k.rcancel, k.rdone = nil, nil
			}
			k.mu.Unlock()
			close(done)
		})
	}
}

// stopAttempt cancels a running connection attempt and waits until it ended.
func (k *Control) stopAttempt() {
	k.mu.Lock()
	cancel, done := k.rcancel, k.rdone
	k.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
}

// connect opens the link and waits for a first status that is not playback mode
// (the camera leaves it after a media session; until then its status is not the one
// to show). On failure nothing stays open.
// ref is the control link's operation, which its events belong to.
func (k *Control) ref() OpRef { return OpRef{OpID: k.id, OpKind: OpControl} }

// emit sends e as an event of the control link.
func (k *Control) emit(e Event) { k.c.emitAs(k.ref(), e) }

func (k *Control) connect(ctx context.Context) error {
	ctx = withOrigin(ctx, k.ref())
	_, r, err := k.c.remote(ctx, true)
	if err != nil {
		return err
	}
	wctx, wcancel := context.WithCancel(context.Background())
	wdone := make(chan struct{})
	ready := make(chan struct{})
	var held *CameraStatus // a status in playback mode, not shown yet
	var readyOnce sync.Once
	show := func(s CameraStatus) {
		k.mu.Lock()
		changed := !k.have || s != k.last
		k.last, k.have = s, true
		sub := k.sub
		k.mu.Unlock()
		readyOnce.Do(func() { close(ready) })
		if changed { // before a command waiting for it returns, so State agrees with it
			k.emit(StatusReport{Status: s})
		}
		if sub != nil {
			select {
			case sub <- s:
			default:
			}
		}
	}
	var gate sync.Mutex
	open := false
	k.mu.Lock()
	k.r, k.wcancel, k.wdone = r, wcancel, wdone
	k.mu.Unlock()
	go func() {
		werr := r.Watch(wctx, func(s CameraStatus) {
			gate.Lock()
			if !open && s.State == StatePlayback {
				held = &s
				gate.Unlock()
				return
			}
			open = true
			gate.Unlock()
			show(s)
		})
		if wctx.Err() == nil { // the link dropped
			if werr == nil || errors.Is(werr, context.Canceled) {
				werr = errors.New("the Bluetooth link to the camera dropped")
			}
			k.dropped(withKind(ErrCameraDisconnected, werr))
		}
		close(wdone)
	}()

	// No status at all within statusWait fails; statuses in playback mode only are
	// waited out for playbackWait, then the last one is shown with a warning.
	first := time.NewTimer(statusWait)
	defer first.Stop()
	leave := time.NewTimer(playbackWait)
	defer leave.Stop()
	heldNow := func() *CameraStatus {
		gate.Lock()
		defer gate.Unlock()
		return held
	}
	for {
		select {
		case <-ready:
			return nil
		case <-wdone:
			k.dropLink()
			return withKind(ErrCameraDisconnected, errors.New("the Bluetooth link to the camera dropped"))
		case <-first.C:
			if heldNow() == nil {
				k.dropLink()
				return withKind(ErrNoStatus, fmt.Errorf("no status from the camera within %s", statusWait))
			}
		case <-leave.C:
			gate.Lock()
			h := held
			if h != nil {
				open = true
			}
			gate.Unlock()
			if h != nil {
				k.emit(Warning{Message: fmt.Sprintf("the camera still reports playback mode %s after the media session", playbackWait)})
				show(*h)
			}
		case <-ctx.Done():
			k.dropLink()
			return ctx.Err()
		}
	}
}

// dropLink stops the watch and closes the link, if one is up. A second caller waits
// until the first has closed it.
func (k *Control) dropLink() {
	k.link.Lock()
	defer k.link.Unlock()
	k.mu.Lock()
	r, wcancel, wdone := k.r, k.wcancel, k.wdone
	k.r, k.wcancel, k.wdone = nil, nil, nil
	k.mu.Unlock()
	if r == nil {
		return
	}
	wcancel()
	<-wdone
	k.c.closeRemote(r, k.ref())
}

// dropped: the link went down on its own. A live control link is closed for good
// (the user reconnects); during a connection attempt, connect reports it.
func (k *Control) dropped(err error) {
	k.mu.Lock()
	live := k.state == ControlLive
	k.mu.Unlock()
	if live {
		go k.closeFor(err) // not from the watch goroutine: closeFor waits for it
	}
}

// live marks the link live, unless it was suspended or closed meanwhile.
func (k *Control) live() {
	k.mu.Lock()
	if k.state != ControlOpening {
		k.mu.Unlock()
		return
	}
	k.state = ControlLive
	k.mu.Unlock()
	k.publish(func(op *Operation) {
		if k.State() == ControlLive {
			op.Phase = PhaseLive
		}
	})
}

// publish mirrors the link's state into State and lets fn change its operation; a
// no-op once State is about another control link. Every change of k.state is
// followed by a publish, so the last one leaves State right.
func (k *Control) publish(fn func(op *Operation)) {
	c := k.c
	c.mutate(func(s *State) {
		if c.ctlOp == nil || c.ctlOp.ID != k.id {
			return
		}
		s.Control = k.State()
		if fn != nil {
			fn(c.ctlOp)
		}
	})
}

// suspend closes the link for an operation of the Client (op is set). It waits for
// a running command or connection attempt to end.
func (k *Control) suspend() {
	k.mu.Lock()
	if k.state == ControlClosed || k.state == ControlSuspended {
		k.mu.Unlock()
		return
	}
	k.suspending = true
	k.mu.Unlock()
	k.stopAttempt()
	k.cmd.Lock()
	k.mu.Lock()
	k.suspending = false
	closed := k.state == ControlClosed
	if !closed {
		k.state = ControlSuspended
	}
	k.mu.Unlock()
	if !closed {
		k.dropLink()
		k.publish(nil)
	}
	k.cmd.Unlock()
}

// resume reopens a suspended link in the background, trying twice, if nothing has
// the camera: no operation, no media session, none being undone. If that fails the
// control link is closed for good (Done, Err) with a Warning. The check, the change
// to Opening and the attempt's registration are one step under smu, so an
// operation that begins either sees the attempt (and suspend stops it) or keeps
// resume away.
func (k *Control) resume() {
	c := k.c
	c.smu.Lock()
	if c.ctl != k || c.op != nil || c.Connected() || c.tearing > 0 {
		c.smu.Unlock()
		return
	}
	k.mu.Lock()
	if k.state != ControlSuspended || k.unlisted {
		k.mu.Unlock()
		c.smu.Unlock()
		return
	}
	k.state = ControlOpening
	ctx, stop := k.attemptLocked()
	k.mu.Unlock()
	c.smu.Unlock()
	k.publish(func(op *Operation) { op.Phase = PhaseResumingControl })
	go func() {
		defer stop()
		err := k.connect(ctx)
		if err != nil && ctx.Err() == nil {
			select {
			case <-time.After(reopenPause):
				err = k.connect(ctx)
			case <-ctx.Done():
			}
		}
		switch {
		case ctx.Err() != nil: // suspended again, or closed
		case err != nil:
			err = classify(err)
			k.emit(Warning{Message: fmt.Sprintf("could not reopen the control link: %v", err)})
			go k.closeFor(err) // closeFor waits for this attempt
		default:
			k.live()
		}
	}()
}

// usable is nil if a command may be sent now: ErrControlSuspended while suspended
// or reopening, the reason once closed.
func (k *Control) usable() error {
	k.mu.Lock()
	state, suspending := k.state, k.suspending
	k.mu.Unlock()
	switch {
	case state == ControlClosed:
		if err := k.Err(); err != nil {
			return err
		}
		return errors.New("the control link is closed")
	case state != ControlLive || suspending:
		return withKind(ErrControlSuspended, errors.New("the control link is suspended while the camera serves a media session; it reopens when that ends"))
	}
	return nil
}

// phase sets the control operation's phase.
func (k *Control) phase(p Phase) { k.publish(func(op *Operation) { op.Phase = p }) }

// Status is the camera's latest status (as of the suspension, while suspended).
func (k *Control) Status() CameraStatus {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.last
}

// State is the control link's state: live, opening, suspended or closed.
func (k *Control) State() ControlState {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.state
}

// Done is closed when the control link is closed for good: Close, the link dropped,
// or it could not be reopened after a media operation (Err says why). A suspension
// does not close it.
func (k *Control) Done() <-chan struct{} { return k.done }

// Err is why the control link was closed; nil after Close.
func (k *Control) Err() error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.state != ControlClosed {
		return nil
	}
	return k.err
}

// Close disconnects and releases the Client. The camera keeps doing what it does.
func (k *Control) Close() error {
	k.closeFor(nil)
	return nil
}

// closeFor closes the control link for good; err is why (nil: Close).
func (k *Control) closeFor(err error) {
	k.closeOnce.Do(func() {
		k.mu.Lock()
		k.state, k.err = ControlClosed, err
		k.mu.Unlock()
		k.stopAttempt()
		k.dropLink()
		c := k.c
		c.smu.Lock()
		if c.ctl == k {
			c.ctl = nil
		}
		c.smu.Unlock()
		c.mutate(func(s *State) {
			if c.ctlOp != nil && c.ctlOp.ID == k.id { // not a newer link's
				s.Control = ControlClosed
				c.ctlOp = nil
				c.foreground(s)
			}
		})
		c.releaseIfIdle()
		close(k.done) // last: by Done, State and the camera lock say it is closed
	})
}

// Record starts or stops a recording. It checks the camera's status first and sends
// nothing if the command does not fit: ErrAlreadyRecording, ErrNotRecording,
// ErrWrongMode (photo mode: use Photo), ErrNoStorage, ErrCameraBusy (capturing, too
// hot), ErrCameraAsleep. Then it waits for the camera to accept the command
// (ErrNotAcked) and for its status to show the recording started or stopped
// (ErrNotConfirmed).
//
// A recording goes on after Record returns, after Close, and after the program
// exits: nothing stops it but Record(ctx, RecordStop) or the camera itself.
func (k *Control) Record(ctx context.Context, action RecordAction) (CameraStatus, error) {
	name := "record_" + action.String()
	return k.command(ctx, name, func(st CameraStatus, exec execFunc) (CameraStatus, error) {
		switch action {
		case RecordStart:
			switch {
			case st.Busy() && st.Mode != ModePhoto:
				return st, withKind(ErrAlreadyRecording, fmt.Errorf("the camera is already recording (%s)", Clock(st.RecordTime)))
			case st.Mode == ModePhoto:
				return st, withKind(ErrWrongMode, errors.New("the camera is in photo mode: take a photo, or switch to a video mode first"))
			case st.Busy():
				return st, withKind(ErrCameraBusy, errors.New("the camera is busy capturing"))
			case st.Overheat >= 2:
				return st, withKind(ErrCameraBusy, errors.New("the camera is too hot to record"))
			case st.StorageFreeMB == 0 || st.Mode == ModeVideo && st.TimeLeft == 0:
				return st, withKind(ErrNoStorage, errors.New("no space left for a recording"))
			}
		case RecordStop:
			if !st.Recording {
				return st, withKind(ErrNotRecording, fmt.Errorf("the camera is not recording (%s)", st.State))
			}
		default:
			return st, fmt.Errorf("unknown record action %d", int(action))
		}
		res, err := exec(name, "", func(ctx context.Context) error { return k.cur.Record(ctx, action) }, recordConfirm,
			func(s CameraStatus) bool { return s.Recording == (action == RecordStart) })
		if err != nil {
			return res.st, err
		}
		if !res.confirmed {
			return res.st, res.unconfirmed(fmt.Errorf("record %s: the camera's status still says %s after %s", action, res.st.State, recordConfirm))
		}
		return res.st, nil
	})
}

// Photo takes a photo. The camera must be in photo mode and not capturing; otherwise
// nothing is sent (ErrWrongMode, ErrCameraBusy, ErrNoStorage, ErrCameraAsleep). It
// waits for the camera to accept the command (ErrNotAcked). A photo may leave no
// trace in the camera's status: if none is seen, a Warning is emitted and
// ControlDone says Confirmed false, but Photo does not fail.
func (k *Control) Photo(ctx context.Context) (CameraStatus, error) {
	return k.command(ctx, "photo", func(st CameraStatus, exec execFunc) (CameraStatus, error) {
		switch {
		case st.Mode != ModePhoto:
			return st, withKind(ErrWrongMode, fmt.Errorf("camera is not in photo mode (it is in %s mode)", st.Mode))
		case st.Busy():
			return st, withKind(ErrCameraBusy, errors.New("the camera is busy capturing"))
		case st.StorageFreeMB == 0 || st.PhotosLeft == 0:
			return st, withKind(ErrNoStorage, errors.New("no space left for a photo"))
		}
		before := st.PhotosLeft
		res, err := exec("photo", "", func(ctx context.Context) error { return k.cur.Record(ctx, RecordStart) }, photoConfirm,
			func(s CameraStatus) bool { return s.State == StateCapturing || s.PhotosLeft != before })
		if err != nil {
			return res.st, err
		}
		if !res.confirmed {
			if !res.acked {
				return res.st, res.unconfirmed(errors.New("photo: the camera's status did not show a capture"))
			}
			k.emit(Warning{Message: "the camera accepted the photo command, but its status did not show a capture; check the camera"})
		}
		return res.st, nil
	})
}

// SetMode switches the shooting mode (SwitchableModes). Nothing is sent if the
// camera is already in that mode (no error), or if it is capturing (ErrCameraBusy)
// or asleep (ErrCameraAsleep). It waits for the camera to accept the switch
// (ErrNotAcked) and for its status to show the mode (ErrNotConfirmed).
func (k *Control) SetMode(ctx context.Context, mode CameraMode) (CameraStatus, error) {
	return k.command(ctx, "mode", func(st CameraStatus, exec execFunc) (CameraStatus, error) {
		if !rsdk.Switchable(uint8(mode)) {
			return st, fmt.Errorf("mode %s cannot be selected by osmo-sync", mode)
		}
		if st.Mode == mode {
			k.emit(Note{Message: fmt.Sprintf("the camera is already in %s mode; nothing sent", mode)})
			k.emit(ControlDone{Command: "mode", Mode: mode.String(), Confirmed: true, Status: st})
			return st, nil
		}
		if st.Busy() {
			return st, withKind(ErrCameraBusy, errors.New("the camera is capturing; stop the recording first"))
		}
		res, err := exec("mode", mode.String(), func(ctx context.Context) error { return k.cur.SetMode(ctx, mode) }, modeConfirm,
			func(s CameraStatus) bool { return s.Mode == mode })
		if err != nil {
			return res.st, err
		}
		if !res.confirmed {
			return res.st, res.unconfirmed(fmt.Errorf("mode %s: the camera is still in %s mode after %s", mode, res.st.Mode, modeConfirm))
		}
		return res.st, nil
	})
}

// execFunc sends a command (send) and follows the camera's answer and status, until
// the status shows the command took effect (want) or timeout passes. See exec.
type execFunc func(name, mode string, send func(context.Context) error, timeout time.Duration, want func(CameraStatus) bool) (execResult, error)

// execResult: the status at the end; whether the camera answered that it accepted
// the command; whether its status showed the command took effect.
type execResult struct {
	st               CameraStatus
	acked, confirmed bool
}

// unconfirmed is the error for a command the status did not confirm: not acked
// if the camera never answered either, else not confirmed.
func (r execResult) unconfirmed(err error) error {
	if !r.acked {
		return withKind(ErrNotAcked, fmt.Errorf("%w; no answer from the camera either", err))
	}
	return withKind(ErrNotConfirmed, fmt.Errorf("the camera accepted the command, but %w", err))
}

// ackGrace is how long an answer is still waited for once the status confirmed the
// command.
const ackGrace = 700 * time.Millisecond

// command runs one command against the latest status; failures are classified and
// reported as Failure events with op.
func (k *Control) command(ctx context.Context, op string, fn func(CameraStatus, execFunc) (CameraStatus, error)) (st CameraStatus, err error) {
	defer func() {
		if err != nil {
			err = classify(err)
			k.emit(Failure{Op: op, Err: err.Error(), Kind: ErrorKind(err), Hint: Hint(err)})
		}
	}()
	if err := k.usable(); err != nil {
		return k.Status(), err
	}
	if !k.cmd.TryLock() {
		if err := k.usable(); err != nil {
			return k.Status(), err
		}
		return k.Status(), withKind(ErrBusy, errors.New("another command is running"))
	}
	defer k.cmd.Unlock()
	sub := make(chan CameraStatus, 256)
	k.mu.Lock()
	if k.state != ControlLive || k.r == nil { // suspended between the checks
		k.mu.Unlock()
		return k.Status(), k.usable()
	}
	st = k.last
	k.sub = sub
	k.cur, k.curDone = k.r, k.wdone
	k.mu.Unlock()
	k.phase(PhaseCommand)
	defer func() {
		k.mu.Lock()
		k.sub = nil
		live := k.state == ControlLive
		k.mu.Unlock()
		if live {
			k.phase(PhaseLive)
		}
	}()
	if st.Asleep {
		return st, withKind(ErrCameraAsleep, errors.New("the camera is asleep; wake it first"))
	}
	exec := func(name, mode string, send func(context.Context) error, timeout time.Duration, want func(CameraStatus) bool) (res execResult, err error) {
		res.st = st
		actx, cancel := context.WithCancel(ctx)
		defer cancel()
		ackc := make(chan error, 1)
		go func() { ackc <- send(actx) }()
		deadline := time.NewTimer(timeout)
		defer deadline.Stop()
		var grace <-chan time.Time
		finish := func() (execResult, error) {
			if res.confirmed && !res.acked {
				k.emit(Note{Message: "the camera did not answer the command, but its status shows it took effect"})
			}
			k.emit(ControlDone{Command: name, Mode: mode, Confirmed: res.confirmed, Status: res.st})
			return res, nil
		}
		for {
			select {
			case err := <-ackc:
				ackc = nil
				switch {
				case err == nil:
					res.acked = true
					k.emit(ControlAcked{Command: name, Mode: mode})
				case errors.Is(err, ErrNoAnswer):
					// The status decides (the A5P switches modes without answering).
				default:
					return res, err // refused, or the link dropped
				}
				if res.confirmed {
					return finish()
				}
			case s := <-sub:
				res.st = s
				if !res.confirmed && want(s) {
					res.confirmed = true
					if ackc == nil {
						return finish()
					}
					grace = time.After(ackGrace)
				}
			case <-grace:
				return finish()
			case <-deadline.C:
				return finish()
			case <-k.curDone:
				if err := k.Err(); err != nil {
					return res, err
				}
				return res, errors.New("the control link was closed")
			case <-ctx.Done():
				return res, ctx.Err()
			}
		}
	}
	return fn(st, exec)
}

// ShutterAction is what the shutter does: what the camera's own button does in the
// current state.
type ShutterAction int

const (
	ShutterTakePhoto      ShutterAction = iota + 1 // photo mode
	ShutterStartRecording                          // other modes, not recording
	ShutterStopRecording                           // recording
)

func (a ShutterAction) String() string {
	switch a {
	case ShutterTakePhoto:
		return "take photo"
	case ShutterStartRecording:
		return "start recording"
	case ShutterStopRecording:
		return "stop recording"
	}
	return fmt.Sprintf("ShutterAction(%d)", int(a))
}

// MarshalText makes the JSON form "take_photo", "start_recording", "stop_recording".
func (a ShutterAction) MarshalText() ([]byte, error) {
	return []byte(strings.ReplaceAll(a.String(), " ", "_")), nil
}

// ShutterAction is what the shutter would do now: take a photo in photo mode, else
// stop a running recording or start one.
func (s CameraStatus) ShutterAction() ShutterAction {
	switch {
	case s.Mode == ModePhoto:
		return ShutterTakePhoto
	case s.Recording:
		return ShutterStopRecording
	}
	return ShutterStartRecording
}

// Shutter does what the camera's shutter button does in the current state (the
// latest status's ShutterAction): Photo in photo mode, else Record stop while
// recording or Record start. The checks are those of Photo and Record. It returns
// what it did.
func (k *Control) Shutter(ctx context.Context) (ShutterAction, CameraStatus, error) {
	act := k.Status().ShutterAction()
	var (
		st  CameraStatus
		err error
	)
	switch act {
	case ShutterTakePhoto:
		st, err = k.Photo(ctx)
	case ShutterStopRecording:
		st, err = k.Record(ctx, RecordStop)
	default:
		st, err = k.Record(ctx, RecordStart)
	}
	return act, st, err
}

// Shutter opens a control link, presses the shutter (Control.Shutter) and closes
// the link. A recording it starts goes on.
func (c *Client) Shutter(ctx context.Context) (act ShutterAction, st CameraStatus, err error) {
	if v := c.liveView(); v != nil {
		return v.Shutter(ctx)
	}
	st, err = c.once(ctx, func(k *Control) (CameraStatus, error) {
		var s CameraStatus
		var e error
		act, s, e = k.Shutter(ctx)
		return s, e
	})
	return act, st, err
}

// Record opens a control link, starts or stops a recording (Control.Record) and
// closes the link. The recording goes on. During a live view it goes over the
// datalink instead (LiveView.Record), as do Photo, SetMode and Shutter.
func (c *Client) Record(ctx context.Context, action RecordAction) (CameraStatus, error) {
	if v := c.liveView(); v != nil {
		return v.Record(ctx, action)
	}
	return c.once(ctx, func(k *Control) (CameraStatus, error) { return k.Record(ctx, action) })
}

// Photo opens a control link, takes a photo (Control.Photo) and closes the link.
func (c *Client) Photo(ctx context.Context) (CameraStatus, error) {
	if v := c.liveView(); v != nil {
		return v.Photo(ctx)
	}
	return c.once(ctx, func(k *Control) (CameraStatus, error) { return k.Photo(ctx) })
}

// SetMode opens a control link, switches the mode (Control.SetMode) and closes the
// link.
func (c *Client) SetMode(ctx context.Context, mode CameraMode) (CameraStatus, error) {
	if v := c.liveView(); v != nil {
		return v.SetMode(ctx, mode)
	}
	if !rsdk.Switchable(uint8(mode)) {
		return CameraStatus{}, fmt.Errorf("mode %s cannot be selected by osmo-sync", mode)
	}
	return c.once(ctx, func(k *Control) (CameraStatus, error) { return k.SetMode(ctx, mode) })
}

// liveView is the running live view, nil if none. While one runs, Shutter, Record,
// Photo and SetMode go over its datalink instead of Bluetooth.
func (c *Client) liveView() *LiveView {
	c.smu.Lock()
	defer c.smu.Unlock()
	return c.live
}

// once runs fn on the open control link, if there is one, else on a link opened
// for it and closed afterwards. A suspended link fails with ErrControlSuspended.
func (c *Client) once(ctx context.Context, fn func(*Control) (CameraStatus, error)) (CameraStatus, error) {
	c.smu.Lock()
	k := c.ctl
	c.smu.Unlock()
	if k != nil {
		return fn(k)
	}
	k, err := c.OpenControl(ctx)
	if err != nil {
		return CameraStatus{}, err
	}
	defer k.Close()
	if err := k.usable(); err != nil { // opened suspended: a media session is held
		c.fail(OpControl, err)
		return k.Status(), err
	}
	return fn(k)
}
