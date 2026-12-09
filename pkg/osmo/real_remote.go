package osmo

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/Padomart/osmo-sync/internal/ble"
	"github.com/Padomart/osmo-sync/internal/rsdk"
	"github.com/Padomart/osmo-sync/internal/safety"
)

// ackWait bounds how long a command waits for the camera's answer.
const ackWait = 5 * time.Second

func (t *realTransport) Remote(ctx context.Context, cam Camera, req RemoteRequest) (Remote, error) {
	f, err := t.found(cam)
	if err != nil {
		return nil, err
	}
	say := sayTo(req.Note)
	id := rsdk.Identity{DeviceID: req.DeviceID, MAC: req.MAC}
	prof := safety.ProfileStatus
	if req.Control {
		prof = safety.ProfileControl
	}
	link, err := ble.ConnectRemote(f, ble.RemoteOptions{
		Options:  ble.Options{Log: t.log, Status: say},
		Profile:  prof,
		Identity: id,
	})
	if err != nil {
		return nil, err
	}
	s, err := rsdk.Connect(ctx, link, id, rsdk.ConnectOptions{
		Pair:           req.Pair,
		VerifyData:     req.Code,
		ApprovalNeeded: req.ApprovalNeeded,
		Note:           say,
	})
	if err != nil {
		link.Close()
		return nil, err
	}
	r := &realRemote{link: link, s: s, id: id, done: make(chan struct{}), subs: map[int]func(CameraStatus){}}
	pctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	go r.pump(pctx)
	return r, nil
}

// realRemote reads the link on one goroutine (pump) and hands statuses to the
// Watch calls and answers to the command waiting for them.
type realRemote struct {
	link   *ble.RemoteLink
	s      *rsdk.Session
	id     rsdk.Identity
	cancel context.CancelFunc
	done   chan struct{} // pump ended
	err    error         // why, set before done is closed

	mu      sync.Mutex
	subs    map[int]func(CameraStatus)
	nsub    int
	text    rsdk.StatusText
	last    rsdk.Status
	have    bool
	answers chan rsdk.Frame // the waiting command's, nil when none waits
	cmdMu   sync.Mutex      // one command at a time
}

func (r *realRemote) pump(ctx context.Context) {
	r.err = r.s.Watch(ctx, rsdk.Handlers{
		Status: func(st rsdk.Status) {
			r.mu.Lock()
			r.last, r.have = st, true
			r.mu.Unlock()
			r.publish()
		},
		Text: func(t rsdk.StatusText) {
			r.mu.Lock()
			r.text = t
			have := r.have
			r.mu.Unlock()
			if have {
				r.publish()
			}
		},
		Response: func(f rsdk.Frame) {
			r.mu.Lock()
			ch := r.answers
			r.mu.Unlock()
			if ch != nil {
				select {
				case ch <- f:
				default:
				}
			}
		},
	})
	close(r.done)
}

func (r *realRemote) publish() {
	r.mu.Lock()
	cs := cameraStatusOf(r.last, r.text)
	fns := make([]func(CameraStatus), 0, len(r.subs))
	for _, fn := range r.subs {
		fns = append(fns, fn)
	}
	r.mu.Unlock()
	for _, fn := range fns {
		fn(cs)
	}
}

func (r *realRemote) Watch(ctx context.Context, fn func(CameraStatus)) error {
	r.mu.Lock()
	r.nsub++
	n := r.nsub
	r.subs[n] = fn
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.subs, n)
		r.mu.Unlock()
	}()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-r.done:
		if r.err == nil || errors.Is(r.err, context.Canceled) {
			return rsdk.ErrLinkLost
		}
		return r.err
	}
}

func (r *realRemote) Record(ctx context.Context, action RecordAction) error {
	ctrl, err := recordControl(action)
	if err != nil {
		return err
	}
	return r.command(ctx, rsdk.IDRecord, rsdk.Record(r.id, ctrl))
}

func (r *realRemote) SetMode(ctx context.Context, mode CameraMode) error {
	if !rsdk.Switchable(uint8(mode)) {
		return fmt.Errorf("mode %s cannot be selected", mode)
	}
	return r.command(ctx, rsdk.IDModeSwitch, rsdk.ModeSwitch(r.id, uint8(mode)))
}

// recordControl maps the API's action to the R-SDK byte, whose numbering is
// inverted from DUML's (rsdk.RecordControl).
func recordControl(a RecordAction) (rsdk.RecordControl, error) {
	switch a {
	case RecordStart:
		return rsdk.RecordCtrlStart, nil
	case RecordStop:
		return rsdk.RecordCtrlStop, nil
	}
	return 0, fmt.Errorf("unknown record action %d", int(a))
}

// command sends one command (cmd type 02) and waits for the answer with its seq.
func (r *realRemote) command(ctx context.Context, id uint8, payload []byte) error {
	r.cmdMu.Lock()
	defer r.cmdMu.Unlock()
	ch := make(chan rsdk.Frame, 4)
	r.mu.Lock()
	r.answers = ch
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		r.answers = nil
		r.mu.Unlock()
	}()
	seq, err := r.s.Command(rsdk.SetCamera, id, payload)
	if err != nil {
		return err
	}
	timeout := time.NewTimer(ackWait)
	defer timeout.Stop()
	for {
		select {
		case f := <-ch:
			if f.Seq != seq || f.CmdID != id {
				continue
			}
			ret, ok := rsdk.DecodeControlResponse(f.Payload)
			if !ok {
				return withKind(ErrNotAcked, errors.New("the camera's answer is empty"))
			}
			if ret != 0 {
				return withKind(ErrNotAcked, fmt.Errorf("the camera refused the command (code %d)", ret))
			}
			return nil
		case <-timeout.C:
			return withKind(ErrNotAcked, fmt.Errorf("no answer from the camera within %s", ackWait))
		case <-r.done:
			return rsdk.ErrLinkLost
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (r *realRemote) Close() error {
	r.cancel()
	err := r.link.Close()
	<-r.done
	return err
}

// cameraStatusOf merges the numeric status push with the latest text push.
func cameraStatusOf(st rsdk.Status, text rsdk.StatusText) CameraStatus {
	cs := CameraStatus{
		Mode:          CameraMode(st.Mode),
		ModeCode:      st.Mode,
		ModeName:      text.Name,
		ModeParams:    text.Params,
		State:         CameraState(st.State),
		RecordTime:    time.Duration(st.RecordSeconds) * time.Second,
		Battery:       int(st.Battery),
		StorageFreeMB: int(st.RemainingMB),
		PhotosLeft:    int(st.RemainingPhotos),
		TimeLeft:      time.Duration(st.RemainingSeconds) * time.Second,
		Asleep:        st.PowerMode == rsdk.PowerAsleep,
		Overheat:      int(st.Overheat),
	}
	cs.Recording = cs.Busy() && cs.Mode != ModePhoto
	return cs
}
