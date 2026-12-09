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

// Control is an open control link with the camera (Client.OpenControl): Bluetooth
// only, as a remote, under the control profile. While it is open the camera's status
// is reported as StatusReport events, at the start and on every change, and its
// commands can be sent one at a time. It holds the Client until Close.
//
// Closing it changes nothing on the camera: a recording goes on.
type Control struct {
	c      *Client
	r      Remote
	end    func()
	cancel context.CancelFunc
	done   chan struct{} // the status stream ended: link dropped, or Close
	err    error         // why, set before done is closed

	mu    sync.Mutex
	last  CameraStatus
	have  bool
	first chan struct{}     // closed at the first status
	sub   chan CameraStatus // the running command's, nil otherwise
	cmd   sync.Mutex        // one command at a time
	once  sync.Once
}

// OpenControl connects to the camera as a remote under the control profile and
// waits for its first status. The first time, the camera asks the user to confirm on
// its screen. It fails with ErrMediaConnected while connected over Wi-Fi.
func (c *Client) OpenControl(ctx context.Context) (k *Control, err error) {
	end, err := c.begin("control", &err)
	if err != nil {
		return nil, err
	}
	_, r, err := c.remote(ctx, true)
	if err != nil {
		end()
		return nil, err
	}
	// From here k owns end: shut calls it, exactly once.
	wctx, cancel := context.WithCancel(context.Background())
	k = &Control{c: c, r: r, end: end, cancel: cancel, done: make(chan struct{}), first: make(chan struct{})}
	go k.watch(wctx)
	select {
	case <-k.first:
		return k, nil
	case <-k.done:
		err = k.err
	case <-time.After(statusWait):
		err = withKind(ErrNoStatus, fmt.Errorf("no status from the camera within %s", statusWait))
	case <-ctx.Done():
		err = ctx.Err()
	}
	k.shut() // end reports err (a Failure event) and releases the Client
	return nil, err
}

func (k *Control) watch(ctx context.Context) {
	err := k.r.Watch(ctx, func(s CameraStatus) {
		k.mu.Lock()
		changed := !k.have || s != k.last
		if !k.have {
			close(k.first)
		}
		k.last, k.have = s, true
		sub := k.sub
		k.mu.Unlock()
		if sub != nil {
			select {
			case sub <- s:
			default:
			}
		}
		if changed {
			k.c.emit(StatusReport{Status: s})
		}
	})
	if ctx.Err() != nil {
		err = nil
	} else if err == nil || errors.Is(err, context.Canceled) {
		err = withKind(ErrCameraDisconnected, errors.New("the Bluetooth link to the camera dropped"))
	}
	k.err = err
	close(k.done)
}

// Status is the camera's latest status.
func (k *Control) Status() CameraStatus {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.last
}

// Done is closed when the link drops (Err says why) or Close is called.
func (k *Control) Done() <-chan struct{} { return k.done }

// Err is why the link ended; nil after Close.
func (k *Control) Err() error {
	select {
	case <-k.done:
		return k.err
	default:
		return nil
	}
}

// Close disconnects and releases the Client. The camera keeps doing what it does.
func (k *Control) Close() error {
	k.shut()
	return nil
}

func (k *Control) shut() {
	k.once.Do(func() {
		k.cancel()
		k.c.closeRemote(k.r)
		<-k.done
		k.end()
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
		res, err := exec(name, "", func(ctx context.Context) error { return k.r.Record(ctx, action) }, recordConfirm,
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
		res, err := exec("photo", "", func(ctx context.Context) error { return k.r.Record(ctx, RecordStart) }, photoConfirm,
			func(s CameraStatus) bool { return s.State == StateCapturing || s.PhotosLeft != before })
		if err != nil {
			return res.st, err
		}
		if !res.confirmed {
			if !res.acked {
				return res.st, res.unconfirmed(errors.New("photo: the camera's status did not show a capture"))
			}
			k.c.warn("the camera accepted the photo command, but its status did not show a capture; check the camera")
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
			k.c.note(fmt.Sprintf("the camera is already in %s mode; nothing sent", mode))
			k.c.emit(ControlDone{Command: "mode", Mode: mode.String(), Confirmed: true, Status: st})
			return st, nil
		}
		if st.Busy() {
			return st, withKind(ErrCameraBusy, errors.New("the camera is capturing; stop the recording first"))
		}
		res, err := exec("mode", mode.String(), func(ctx context.Context) error { return k.r.SetMode(ctx, mode) }, modeConfirm,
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
			k.c.emit(Failure{Op: op, Err: err.Error(), Kind: ErrorKind(err), Hint: Hint(err)})
		}
	}()
	if !k.cmd.TryLock() {
		return k.Status(), ErrBusy
	}
	defer k.cmd.Unlock()
	if err := k.Err(); err != nil {
		return k.Status(), err
	}
	select {
	case <-k.done:
		return k.Status(), errors.New("the control link is closed")
	default:
	}
	sub := make(chan CameraStatus, 256)
	k.mu.Lock()
	st = k.last
	k.sub = sub
	k.mu.Unlock()
	defer func() {
		k.mu.Lock()
		k.sub = nil
		k.mu.Unlock()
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
				k.c.note("the camera did not answer the command, but its status shows it took effect")
			}
			k.c.emit(ControlDone{Command: name, Mode: mode, Confirmed: res.confirmed, Status: res.st})
			return res, nil
		}
		for {
			select {
			case err := <-ackc:
				ackc = nil
				switch {
				case err == nil:
					res.acked = true
					k.c.emit(ControlAcked{Command: name, Mode: mode})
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
			case <-k.done:
				return res, k.err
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
	st, err = c.once(ctx, func(k *Control) (CameraStatus, error) {
		var s CameraStatus
		var e error
		act, s, e = k.Shutter(ctx)
		return s, e
	})
	return act, st, err
}

// Record opens a control link, starts or stops a recording (Control.Record) and
// closes the link. The recording goes on.
func (c *Client) Record(ctx context.Context, action RecordAction) (CameraStatus, error) {
	return c.once(ctx, func(k *Control) (CameraStatus, error) { return k.Record(ctx, action) })
}

// Photo opens a control link, takes a photo (Control.Photo) and closes the link.
func (c *Client) Photo(ctx context.Context) (CameraStatus, error) {
	return c.once(ctx, func(k *Control) (CameraStatus, error) { return k.Photo(ctx) })
}

// SetMode opens a control link, switches the mode (Control.SetMode) and closes the
// link.
func (c *Client) SetMode(ctx context.Context, mode CameraMode) (CameraStatus, error) {
	if !rsdk.Switchable(uint8(mode)) {
		return CameraStatus{}, fmt.Errorf("mode %s cannot be selected by osmo-sync", mode)
	}
	return c.once(ctx, func(k *Control) (CameraStatus, error) { return k.SetMode(ctx, mode) })
}

func (c *Client) once(ctx context.Context, fn func(*Control) (CameraStatus, error)) (CameraStatus, error) {
	k, err := c.OpenControl(ctx)
	if err != nil {
		return CameraStatus{}, err
	}
	defer k.Close()
	return fn(k)
}
