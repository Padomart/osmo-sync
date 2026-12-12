package osmo

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// recordStopConfirm is how long a recording stop gets to show in the status during
// live view (1.4 s measured on the A5P; a variable for tests).
var recordStopConfirm = 8 * time.Second

// liveFirstStatus is how long a command right after StartLiveView waits for the
// camera's first status over the datalink (the A5P sends one about every 100 ms;
// a variable for tests).
var liveFirstStatus = 2 * time.Second

// liveStatusStale: a command is not checked against a status older than this (the
// camera sends one about ten times a second).
const liveStatusStale = 3 * time.Second

// Record starts or stops a recording over the datalink (the live-view control
// profile). It checks the camera's status first and sends nothing if the command
// does not fit (ErrAlreadyRecording, ErrNotRecording, ErrWrongMode: photo mode,
// ErrCameraBusy: capturing or saving, ErrNoStorage). Right after StartLiveView it
// waits up to 2 s for the camera's first status (then ErrNoStatus).
// Then it waits for the camera to accept it (ErrNotAcked) and for the status to
// show it (ErrNotConfirmed). A recording goes on after the live view ends.
func (v *LiveView) Record(ctx context.Context, action RecordAction) (CameraStatus, error) {
	name := "record_" + action.String()
	return v.command(ctx, name, "", func(st LiveStatus) error {
		switch action {
		case RecordStart:
			switch {
			case st.Recording || st.Starting:
				return withKind(ErrAlreadyRecording, fmt.Errorf("the camera is already recording (%s)", Clock(st.RecordTime)))
			case st.Mode == ModePhoto:
				return withKind(ErrWrongMode, errors.New("the camera is in photo mode: take a photo, or switch to a video mode first"))
			case st.State == StateCapturing || st.SavingPhoto || st.FinishingVideo:
				return withKind(ErrCameraBusy, errors.New("the camera is busy saving"))
			case st.StorageFreeMB == 0 && st.TimeLeft == 0:
				return withKind(ErrNoStorage, errors.New("no space left for a recording"))
			}
		case RecordStop:
			if !st.Recording && !st.Starting {
				return withKind(ErrNotRecording, errors.New("the camera is not recording"))
			}
		default:
			return fmt.Errorf("unknown record action %d", int(action))
		}
		return nil
	}, func(ctx context.Context) error { return v.sess.Record(ctx, action) },
		map[RecordAction]time.Duration{RecordStart: recordConfirm, RecordStop: recordStopConfirm}[action],
		func(before, s LiveStatus) bool {
			if action == RecordStart {
				return s.Recording && !s.Stopping
			}
			return !s.Recording && !s.Starting
		})
}

// Photo takes a photo over the datalink. The camera must be in photo mode and not
// capturing or saving; otherwise nothing is sent (ErrWrongMode, ErrCameraBusy,
// ErrNoStorage, ErrNoStatus). The command is sent once, never repeated. It waits
// for the camera to accept it (ErrNotAcked) and for the status to show the capture
// (ErrNotConfirmed). The preview pauses while the camera saves the photo (about 2 s
// on the A5P): the live view goes saving meanwhile, not stalled or lost.
func (v *LiveView) Photo(ctx context.Context) (CameraStatus, error) {
	return v.command(ctx, "photo", "", func(st LiveStatus) error {
		switch {
		case st.Mode != ModePhoto:
			return withKind(ErrWrongMode, fmt.Errorf("camera is not in photo mode (it is in %s mode)", st.Mode))
		case st.State == StateCapturing || st.SavingPhoto:
			return withKind(ErrCameraBusy, errors.New("the camera is still taking or saving a photo"))
		case st.PhotosLeft == 0:
			return withKind(ErrNoStorage, errors.New("no space left for a photo"))
		}
		return nil
	}, v.sess.Photo, photoConfirm, func(before, s LiveStatus) bool {
		return s.State == StateCapturing || s.SavingPhoto || s.PhotosLeft != before.PhotosLeft
	})
}

// SetMode switches the shooting mode over the datalink: only LiveViewModes.
// Nothing is sent if the camera is in that mode already (no error), or while it
// records or saves (ErrCameraBusy). It waits for the camera to accept the switch
// (ErrNotAcked) and for the status to show the mode (ErrNotConfirmed). The preview
// pauses for about half a second (state switching) and restarts with a keyframe.
func (v *LiveView) SetMode(ctx context.Context, mode CameraMode) (CameraStatus, error) {
	return v.command(ctx, "mode", mode.String(), func(st LiveStatus) error {
		switch {
		case !liveViewMode(mode):
			return fmt.Errorf("mode %s cannot be selected during live view", mode)
		case st.Mode == mode:
			return errSame
		case st.Recording || st.Starting || st.State == StateCapturing || st.SavingPhoto || st.FinishingVideo:
			return withKind(ErrCameraBusy, errors.New("the camera is recording or saving; stop the recording first"))
		}
		return nil
	}, func(ctx context.Context) error {
		v.mu.Lock()
		v.modeAt = time.Now() // the preview pauses: not "camera lost"
		v.mu.Unlock()
		return v.sess.SetMode(ctx, mode)
	}, modeConfirm, func(before, s LiveStatus) bool { return s.Mode == mode })
}

// Shutter does what the camera's shutter button does now (CameraStatus.ShutterAction):
// Photo in photo mode, else Record stop while recording or Record start. Without
// a status from the camera within 2 s of the start it fails with ErrNoStatus and
// action 0.
func (v *LiveView) Shutter(ctx context.Context) (ShutterAction, CameraStatus, error) {
	v.awaitStatus(ctx)
	st, ok := v.Status()
	if !ok { // the action is unknown without a status; Record would only wait again
		err := withKind(ErrNoStatus, fmt.Errorf("no status from the camera within %s", liveFirstStatus))
		if cerr := ctx.Err(); cerr != nil {
			err = cerr
		}
		v.c.emitAs(v.ref(), Failure{Op: "shutter", Err: err.Error(), Kind: ErrorKind(err), Hint: Hint(err)})
		return 0, st, err
	}
	act := st.ShutterAction()
	var err error
	switch act {
	case ShutterTakePhoto:
		st, err = v.Photo(ctx)
	case ShutterStopRecording:
		st, err = v.Record(ctx, RecordStop)
	default:
		st, err = v.Record(ctx, RecordStart)
	}
	return act, st, err
}

// awaitStatus waits up to liveFirstStatus for the camera's first status, so that
// a command sent as soon as the picture shows does not fail with ErrNoStatus.
func (v *LiveView) awaitStatus(ctx context.Context) {
	t := time.NewTimer(liveFirstStatus)
	defer t.Stop()
	select {
	case <-v.ready:
	case <-t.C:
	case <-v.done:
	case <-ctx.Done():
	}
}

// errSame: the command is already done (SetMode to the current mode).
var errSame = errors.New("already so")

func (v *LiveView) statusNow() CameraStatus {
	st, _ := v.Status()
	return st
}

// command checks the status (check), sends the command (send), waits for its
// answer and for the status to show it took effect (want), within timeout.
func (v *LiveView) command(ctx context.Context, name, mode string, check func(LiveStatus) error,
	send func(context.Context) error, timeout time.Duration, want func(before, now LiveStatus) bool) (st CameraStatus, err error) {
	c := v.c
	defer func() {
		if err != nil {
			err = classify(err)
			c.emitAs(v.ref(), Failure{Op: name, Err: err.Error(), Kind: ErrorKind(err), Hint: Hint(err)})
		}
	}()
	if !v.cmd.TryLock() {
		return v.statusNow(), withKind(ErrBusy, errors.New("another command is running"))
	}
	defer v.cmd.Unlock()
	v.awaitStatus(ctx)
	if err := ctx.Err(); err != nil {
		return v.statusNow(), err
	}
	sub := make(chan LiveStatus, 64)
	v.mu.Lock()
	if v.ending {
		v.mu.Unlock()
		return v.statusNow(), withKind(ErrDatalink, errors.New("the live view is ending"))
	}
	v.touched = time.Now()
	before, have := v.status, v.haveStatus
	v.sub = sub
	v.mu.Unlock()
	defer func() {
		v.mu.Lock()
		v.sub = nil
		v.mu.Unlock()
	}()
	if !have {
		return CameraStatus{}, withKind(ErrNoStatus, fmt.Errorf("no status from the camera within %s", liveFirstStatus))
	}
	if age := time.Since(before.At); age > liveStatusStale {
		return before.CameraStatus, withKind(ErrNoStatus, fmt.Errorf("no status from the camera for %s", age.Round(time.Second)))
	}
	if err := check(before); err != nil {
		if errors.Is(err, errSame) {
			c.emitAs(v.ref(), Note{Message: fmt.Sprintf("the camera is already in %s mode; nothing sent", mode)})
			c.emitAs(v.ref(), ControlDone{Command: name, Mode: mode, Confirmed: true, Status: before.CameraStatus})
			return before.CameraStatus, nil
		}
		return before.CameraStatus, err
	}
	if err := send(ctx); err != nil {
		return v.statusNow(), err
	}
	c.emitAs(v.ref(), ControlAcked{Command: name, Mode: mode})
	cur := v.statusNow()
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		select {
		case s := <-sub:
			cur = s.CameraStatus
			if want(before, s) {
				c.emitAs(v.ref(), ControlDone{Command: name, Mode: mode, Confirmed: true, Status: cur})
				return cur, nil
			}
		case <-deadline.C:
			c.emitAs(v.ref(), ControlDone{Command: name, Mode: mode, Status: cur})
			return cur, withKind(ErrNotConfirmed, fmt.Errorf("the camera accepted %s, but its status did not show it within %s", name, timeout))
		case <-v.done:
			return cur, withKind(ErrDatalink, errors.New("the live view ended"))
		case <-ctx.Done():
			return cur, ctx.Err()
		}
	}
}
