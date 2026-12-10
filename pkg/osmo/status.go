package osmo

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"time"
)

// statusWait bounds how long Status waits for the camera's first status push.
var statusWait = 5 * time.Second

// remote opens the remote link to the camera: find it, then connect as a remote with
// this install's identity, pairing (confirmed on the camera screen) if the camera
// has not accepted it before. control opens it under the control profile.
func (c *Client) remote(ctx context.Context, control bool) (Camera, Remote, error) {
	if c.Connected() {
		return Camera{}, nil, withKind(ErrMediaConnected, errors.New("the camera is connected over Wi-Fi; disconnect before reading its status"))
	}
	cam, err := c.find(ctx)
	if err != nil {
		return Camera{}, nil, err
	}
	c.mu.Lock()
	devID, mac, err := c.cfg.RemoteIdentity()
	approved := c.cfg.Camera(cam.ID).RemoteApprovedAt
	c.mu.Unlock()
	if err != nil {
		return Camera{}, nil, fmt.Errorf("remote identity: %w", err)
	}
	pair := approved.IsZero()
	c.emitCtx(ctx, RemoteConnecting{Camera: cam, Pair: pair})
	var code [2]byte
	if _, err := rand.Read(code[:]); err != nil {
		return Camera{}, nil, err
	}
	req := RemoteRequest{
		DeviceID: devID, MAC: mac, Pair: pair, Note: c.note, Control: control,
		Code: binary.LittleEndian.Uint16(code[:])%9999 + 1, // 1–9999: 0 would read as "no code"
	}
	req.ApprovalNeeded = func(d time.Duration) { c.emitCtx(ctx, ApprovalNeeded{Timeout: d, Code: int(req.Code)}) }
	r, err := c.t.Remote(ctx, cam, req)
	if !pair && errors.Is(classify(err), ErrRemoteRejected) {
		// The camera may have forgotten this remote: ask to pair it again.
		c.note("the camera did not reconnect this remote; asking it to pair again")
		req.Pair = true
		r, err = c.t.Remote(ctx, cam, req)
	}
	if err != nil {
		return Camera{}, nil, err
	}
	c.mu.Lock()
	cc := c.cfg.Camera(cam.ID)
	cc.Name = cam.Name
	cc.RemoteApprovedAt = time.Now()
	err = c.cfg.Save()
	c.mu.Unlock()
	if err != nil {
		r.Close()
		return Camera{}, nil, err
	}
	c.emitCtx(ctx, RemoteConnected{Camera: cam})
	return cam, r, nil
}

func (c *Client) closeRemote(r Remote, ref OpRef) {
	r.Close()
	c.emitAs(ref, RemoteDisconnected{})
}

// Status reads the camera's status over Bluetooth LE: mode, recording, battery,
// space left. It connects as a remote on a Bluetooth link of its own (no Wi-Fi); the
// first time, the camera asks the user to confirm on its screen. It changes nothing
// on the camera and must not be called while connected (ErrMediaConnected).
//
// With a control link open, Status is its latest status: no second link is opened
// (ErrControlSuspended while it is suspended).
func (c *Client) Status(ctx context.Context) (st CameraStatus, err error) {
	c.smu.Lock()
	k, running := c.ctl, c.op
	c.smu.Unlock()
	if k != nil && running == nil {
		if err := k.usable(); err != nil {
			c.fail(OpStatus, err)
			return k.Status(), err
		}
		st = k.Status()
		c.emit(StatusReport{Status: st})
		return st, nil
	}
	end, err := c.begin(OpStatus, &err)
	if err != nil {
		return st, err
	}
	defer end()
	_, r, err := c.remote(ctx, false)
	if err != nil {
		return st, err
	}
	defer c.closeRemote(r, OpRef{})

	wctx, cancel := context.WithTimeout(ctx, statusWait)
	defer cancel()
	// The watch ends through the cancelled context at the first status push. (The
	// mode text push, when a camera sends one, may come later; the A5P sends none.)
	got := false
	werr := r.Watch(wctx, func(s CameraStatus) {
		if !got {
			got, st = true, s
			cancel()
		}
	})
	if !got {
		if err := ctx.Err(); err != nil {
			return st, err
		}
		if werr != nil && !errors.Is(werr, context.DeadlineExceeded) && !errors.Is(werr, context.Canceled) {
			return st, werr // the link dropped
		}
		return st, withKind(ErrNoStatus, fmt.Errorf("no status from the camera within %s", statusWait))
	}
	c.emit(StatusReport{Status: st})
	return st, nil
}

// WatchStatus reports the camera's status as StatusReport events, at the start and
// whenever it changes, until ctx is cancelled (it then returns nil) or the link
// drops. Like Status, it changes nothing on the camera. It fails with ErrBusy while a
// control link is open: that reports the status itself.
func (c *Client) WatchStatus(ctx context.Context) (err error) {
	c.smu.Lock()
	k := c.ctl
	c.smu.Unlock()
	if k != nil {
		err = withKind(ErrBusy, errors.New("a control link is open; it reports the camera's status"))
		c.fail(OpStatus, err)
		return err
	}
	end, err := c.begin(OpStatus, &err)
	if err != nil {
		return err
	}
	defer end()
	_, r, err := c.remote(ctx, false)
	if err != nil {
		return err
	}
	defer c.closeRemote(r, OpRef{})

	var (
		last CameraStatus
		seen bool
	)
	noStatus := time.AfterFunc(statusWait, func() { c.warn(fmt.Sprintf("no status from the camera within %s; still waiting", statusWait)) })
	defer noStatus.Stop()
	err = r.Watch(ctx, func(s CameraStatus) {
		noStatus.Stop()
		if seen && s == last {
			return
		}
		seen, last = true, s
		c.emit(StatusReport{Status: s})
	})
	if errors.Is(err, context.Canceled) && ctx.Err() != nil {
		return nil
	}
	return err
}
