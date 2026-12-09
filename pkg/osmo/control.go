package osmo

import (
	"context"
	"errors"
	"fmt"
	"strings"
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

// Record starts or stops a recording over Bluetooth (the camera's remote protocol,
// no Wi-Fi). It reads the camera's status first and sends nothing if the command
// does not fit: ErrAlreadyRecording, ErrNotRecording, ErrWrongMode (photo mode: use
// Photo), ErrNoStorage, ErrCameraBusy (too hot), ErrCameraAsleep. Then it waits for
// the camera to accept the command (ErrNotAcked) and for its status to show the
// recording started or stopped (ErrNotConfirmed).
//
// A recording goes on after Record returns, and after the program exits: nothing
// stops it but Record(ctx, RecordStop) or the camera itself.
func (c *Client) Record(ctx context.Context, action RecordAction) (CameraStatus, error) {
	name := "record_" + action.String()
	return c.control(ctx, name, func(k *controller, st CameraStatus) (CameraStatus, error) {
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
		if err := k.r.Record(k.ctx, action); err != nil {
			return st, err
		}
		c.emit(ControlAcked{Command: name})
		want := func(s CameraStatus) bool { return s.Recording == (action == RecordStart) }
		got, ok, err := k.await(recordConfirm, want)
		if err != nil {
			return got, err
		}
		c.emit(ControlDone{Command: name, Confirmed: ok, Status: got})
		if !ok {
			return got, withKind(ErrNotConfirmed, fmt.Errorf("the camera accepted record %s, but its status still says %s after %s", action, got.State, recordConfirm))
		}
		return got, nil
	})
}

// Photo takes a photo over Bluetooth. The camera must be in photo mode and not
// capturing; otherwise nothing is sent (ErrWrongMode, ErrCameraBusy, ErrNoStorage,
// ErrCameraAsleep). It waits for the camera to accept the command (ErrNotAcked).
// A photo may leave no trace in the camera's status: if none is seen, a Warning is
// emitted and ControlDone says Confirmed false, but Photo does not fail.
func (c *Client) Photo(ctx context.Context) (CameraStatus, error) {
	return c.control(ctx, "photo", func(k *controller, st CameraStatus) (CameraStatus, error) {
		switch {
		case st.Mode != ModePhoto:
			return st, withKind(ErrWrongMode, fmt.Errorf("camera is not in photo mode (it is in %s mode)", st.Mode))
		case st.Busy():
			return st, withKind(ErrCameraBusy, errors.New("the camera is busy capturing"))
		case st.StorageFreeMB == 0 || st.PhotosLeft == 0:
			return st, withKind(ErrNoStorage, errors.New("no space left for a photo"))
		}
		if err := k.r.Record(k.ctx, RecordStart); err != nil {
			return st, err
		}
		c.emit(ControlAcked{Command: "photo"})
		before := st.PhotosLeft
		got, ok, err := k.await(photoConfirm, func(s CameraStatus) bool {
			return s.State == StateCapturing || s.PhotosLeft != before
		})
		if err != nil {
			return got, err
		}
		if !ok {
			c.warn("the camera accepted the photo command, but its status did not show a capture; check the camera")
		}
		c.emit(ControlDone{Command: "photo", Confirmed: ok, Status: got})
		return got, nil
	})
}

// SetMode switches the camera's shooting mode over Bluetooth (SwitchableModes).
// Nothing is sent if the camera is already in that mode (no error), or if it is
// capturing (ErrCameraBusy) or asleep (ErrCameraAsleep). It waits for the camera to
// accept the switch (ErrNotAcked) and for its status to show the mode
// (ErrNotConfirmed).
func (c *Client) SetMode(ctx context.Context, mode CameraMode) (CameraStatus, error) {
	if !rsdk.Switchable(uint8(mode)) {
		return CameraStatus{}, fmt.Errorf("mode %s cannot be selected by osmo-sync", mode)
	}
	return c.control(ctx, "mode", func(k *controller, st CameraStatus) (CameraStatus, error) {
		if st.Mode == mode {
			c.note(fmt.Sprintf("the camera is already in %s mode; nothing sent", mode))
			c.emit(ControlDone{Command: "mode", Mode: mode.String(), Confirmed: true, Status: st})
			return st, nil
		}
		if st.Busy() {
			return st, withKind(ErrCameraBusy, errors.New("the camera is capturing; stop the recording first"))
		}
		if err := k.r.SetMode(k.ctx, mode); err != nil {
			return st, err
		}
		c.emit(ControlAcked{Command: "mode", Mode: mode.String()})
		got, ok, err := k.await(modeConfirm, func(s CameraStatus) bool { return s.Mode == mode })
		if err != nil {
			return got, err
		}
		c.emit(ControlDone{Command: "mode", Mode: mode.String(), Confirmed: ok, Status: got})
		if !ok {
			return got, withKind(ErrNotConfirmed, fmt.Errorf("the camera accepted the switch, but is still in %s mode after %s", got.Mode, modeConfirm))
		}
		return got, nil
	})
}

// control runs one control command on a remote link of its own, under the control
// profile: read the status, then fn.
func (c *Client) control(ctx context.Context, op string, fn func(*controller, CameraStatus) (CameraStatus, error)) (st CameraStatus, err error) {
	end, err := c.begin(op, &err)
	if err != nil {
		return st, err
	}
	defer end()
	_, r, err := c.remote(ctx, true)
	if err != nil {
		return st, err
	}
	defer c.closeRemote(r)
	k := watchStatus(ctx, r)
	defer k.stop()
	st, ok, err := k.await(statusWait, func(CameraStatus) bool { return true })
	if err != nil {
		return st, err
	}
	if !ok {
		return st, withKind(ErrNoStatus, fmt.Errorf("no status from the camera within %s", statusWait))
	}
	c.emit(StatusReport{Status: st})
	if st.Asleep {
		return st, withKind(ErrCameraAsleep, errors.New("the camera is asleep; wake it first"))
	}
	return fn(k, st)
}

// controller follows the camera's status while a command runs.
type controller struct {
	ctx    context.Context
	r      Remote
	cancel context.CancelFunc
	ch     chan CameraStatus
	done   chan error
}

func watchStatus(ctx context.Context, r Remote) *controller {
	wctx, cancel := context.WithCancel(ctx)
	k := &controller{ctx: ctx, r: r, cancel: cancel, ch: make(chan CameraStatus, 256), done: make(chan error, 1)}
	go func() {
		k.done <- r.Watch(wctx, func(s CameraStatus) {
			select {
			case k.ch <- s:
			default: // only if nobody reads for two minutes
			}
		})
	}()
	return k
}

func (k *controller) stop() { k.cancel() }

// await returns the first status from now on for which want holds (ok), or the last
// one seen when timeout passes first (not ok). It fails if the link drops or ctx
// ends.
func (k *controller) await(timeout time.Duration, want func(CameraStatus) bool) (last CameraStatus, ok bool, err error) {
	t := time.NewTimer(timeout)
	defer t.Stop()
	for {
		select {
		case s := <-k.ch:
			last = s
			if want(s) {
				return s, true, nil
			}
		case <-t.C:
			return last, false, nil
		case err := <-k.done:
			if k.ctx.Err() != nil {
				return last, false, k.ctx.Err()
			}
			return last, false, err
		case <-k.ctx.Done():
			return last, false, k.ctx.Err()
		}
	}
}
