package osmo

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/Padomart/osmo-sync/internal/ble"
	"github.com/Padomart/osmo-sync/internal/datalink"
	"github.com/Padomart/osmo-sync/internal/debuglog"
	"github.com/Padomart/osmo-sync/internal/duml"
)

// Live-view control commands (docs/PROTOCOL.md §8.2): cmd set 0x02, one argument byte.
const (
	liveCmdPhoto  uint8 = 0x01
	liveCmdRecord uint8 = 0x02
	liveCmdMode   uint8 = 0xE1
)

// How long a live-view command waits for its answer, and when it is resent (from
// the test run on the A5P: answers came within 0.6 s; variables for tests).
var (
	liveAnswerWait = 5 * time.Second
	liveResendWait = 1500 * time.Millisecond
)

func (t *realTransport) LiveView(ctx context.Context, req LiveViewRequest) (LiveSession, error) {
	say := sayTo(req.Note)
	opts := datalink.Options{LocalIP: req.LocalAddr, Policy: t.policy, Log: t.log, Say: say}
	s, err := datalink.Open(ctx, opts)
	if err != nil {
		return nil, err
	}
	answered, err := s.Register()
	if err == nil && !answered {
		// As in Open: a session the camera does not answer stays deaf.
		say("the camera did not answer register: opening a fresh datalink session")
		s.T.Close()
		if s, err = datalink.Open(ctx, opts); err != nil {
			return nil, err
		}
		answered, err = s.Register()
		if err == nil && !answered && req.Warn != nil {
			req.Warn("the camera still does not answer; carrying on")
		}
	}
	if err != nil {
		s.Close()
		return nil, err
	}
	return startLive(s, t.log, req), nil
}

// realLive runs the live-view loop of one datalink session on its own goroutine.
type realLive struct {
	s   *datalink.Session
	log *debuglog.Logger
	req LiveViewRequest

	asm     datalink.Assembler // used by the loop only
	lost    int                // Assembler.Lost already reported; loop only
	battery *ble.Battery       // the last 0x0d/0x02; loop only

	cmd    sync.Mutex // one command at a time
	mu     sync.Mutex
	wait   *liveWaiter
	cancel context.CancelFunc
	done   chan struct{}
	err    error
	closed bool
}

// liveWaiter is the running command: the answer to its DUML seq goes to ch.
type liveWaiter struct {
	id     uint8
	seq    uint16
	haveSq bool
	ch     chan uint8
}

func startLive(s *datalink.Session, log *debuglog.Logger, req LiveViewRequest) *realLive {
	ctx, cancel := context.WithCancel(context.Background())
	l := &realLive{s: s, log: log, req: req, cancel: cancel, done: make(chan struct{})}
	go func() {
		err := s.Live(ctx, datalink.LiveAckEvery, l.datagram)
		l.mu.Lock()
		if ctx.Err() == nil {
			l.err = withKind(ErrDatalink, fmt.Errorf("the live-view datalink stopped: %w", err))
		}
		l.mu.Unlock()
		close(l.done)
	}()
	return l
}

// datagram handles what arrived, on the loop's goroutine.
func (l *realLive) datagram(dg datalink.Datagram) {
	if vf, ok := l.asm.Add(dg.At, dg.Raw); ok {
		lost := l.asm.Lost - l.lost
		l.lost = l.asm.Lost
		if l.req.Frame != nil {
			l.req.Frame(LiveFrame{AU: vf.AU, Keyframe: vf.Keyframe, Decodable: vf.Decodable,
				Timestamp: vf.Timestamp, Arrived: vf.Last, Lost: lost})
		}
		return
	}
	for _, f := range dg.Frames {
		switch {
		case f.CmdSet == 0x0D && f.CmdID == 0x02 && f.Sender == duml.AddrBattery: // not from the camera (0x01)
			if b, ok := ble.DecodeBattery(f.Payload); ok {
				l.battery = &b
			}
		case f.Sender != duml.AddrCamera:
		case f.CmdSet == 0x02 && f.CmdID == 0x80:
			if ls, ok := datalink.ParseLiveStatus(f.Payload, dg.At); ok && l.req.Status != nil {
				l.req.Status(liveStatusOf(ls, l.battery))
			}
		case f.CmdSet == 0x02 && f.Flags == duml.FlagResponse && len(f.Payload) > 0 &&
			(f.CmdID == liveCmdPhoto || f.CmdID == liveCmdRecord || f.CmdID == liveCmdMode):
			l.mu.Lock()
			if w := l.wait; w != nil && w.haveSq && w.id == f.CmdID && w.seq == f.Seq {
				select {
				case w.ch <- f.Payload[0]:
				default:
				}
			}
			l.mu.Unlock()
		}
	}
}

// liveStatusOf turns the datalink's status into the API's.
func liveStatusOf(ls datalink.LiveStatus, battery *ble.Battery) LiveStatus {
	st := CameraStatus{
		Mode: CameraMode(ls.Mode), ModeCode: ls.Mode, State: StateIdle,
		Recording:  ls.State&0x80 != 0, // recording or stopping
		RecordTime: time.Duration(ls.Recorded) * time.Second, StorageFreeMB: ls.StorageMiB, StorageTotalMB: ls.TotalMiB,
		PhotosLeft: ls.PhotosLeft, TimeLeft: time.Duration(ls.RecordLeft) * time.Second,
	}
	switch {
	case ls.Playback:
		st.State = StatePlayback
	case ls.Recording() || ls.Capturing():
		st.State = StateCapturing
	}
	if battery != nil {
		st.Battery = battery.Percent
	}
	return LiveStatus{CameraStatus: st, Starting: ls.RecordState() == datalink.RecStarting,
		Stopping: ls.RecordState() == datalink.RecStopping, SavingPhoto: ls.SavingPhoto(),
		FinishingVideo: ls.FinishingVideo(), At: ls.At}
}

func (l *realLive) Record(ctx context.Context, action RecordAction) error {
	arg := map[RecordAction]uint8{RecordStart: 0x01, RecordStop: 0x00}
	a, ok := arg[action]
	if !ok {
		return fmt.Errorf("unknown record action %d", int(action))
	}
	return l.command(ctx, "record "+action.String(), liveCmdRecord, a, true)
}

func (l *realLive) Photo(ctx context.Context) error {
	return l.command(ctx, "photo", liveCmdPhoto, 0x01, false)
}

func (l *realLive) SetMode(ctx context.Context, mode CameraMode) error {
	if !liveViewMode(mode) {
		return fmt.Errorf("mode %s cannot be selected during live view", mode)
	}
	return l.command(ctx, "mode "+mode.String(), liveCmdMode, uint8(mode), true)
}

// command sends one control frame and waits for its answer; with resend, a frame
// not answered within liveResendWait goes out once more with the same DUML seq.
func (l *realLive) command(ctx context.Context, name string, id, arg uint8, resend bool) error {
	l.cmd.Lock()
	defer l.cmd.Unlock()
	select {
	case <-l.done:
		return withKind(ErrDatalink, errors.New("the live-view datalink is closed"))
	default:
	}
	w := &liveWaiter{id: id, ch: make(chan uint8, 1)}
	f := duml.Frame{Receiver: duml.AddrCamera, Flags: duml.FlagRequest, CmdSet: 0x02, CmdID: id, Payload: []byte{arg}}
	// The waiter is in place, with its seq, before the loop can see the answer.
	l.mu.Lock()
	l.wait = w
	raw, err := l.s.T.SendLiveControl(f)
	if err == nil {
		w.seq, w.haveSq = binary.LittleEndian.Uint16(raw[6:8]), true
	}
	l.mu.Unlock()
	defer func() {
		l.mu.Lock()
		l.wait = nil
		l.mu.Unlock()
	}()
	if err != nil {
		return err
	}
	l.log.Eventf("live view: sent %s (%02x/%02x %02x)", name, 0x02, id, arg)
	var retry <-chan time.Time
	if resend {
		retry = time.After(liveResendWait)
	}
	deadline := time.NewTimer(liveAnswerWait)
	defer deadline.Stop()
	for {
		select {
		case code := <-w.ch:
			l.log.Eventf("live view: %s answered %02x", name, code)
			if code != 0x00 {
				return withKind(ErrNotAcked, fmt.Errorf("the camera refused %s (code %02x)", name, code))
			}
			return nil
		case <-retry:
			retry = nil
			if err := l.s.T.ResendLiveControl(raw); err != nil {
				return withKind(ErrDatalink, fmt.Errorf("resend %s: %w", name, err))
			}
			l.log.Eventf("live view: %s not answered within %s: resent", name, liveResendWait)
		case <-deadline.C:
			return withKind(ErrNotAcked, fmt.Errorf("%s: %w within %s", name, ErrNoAnswer, liveAnswerWait))
		case <-l.done:
			return withKind(ErrDatalink, errors.New("the live-view datalink stopped"))
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (l *realLive) Done() <-chan struct{} { return l.done }

func (l *realLive) Err() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.err
}

func (l *realLive) Close() error {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return nil
	}
	l.closed = true
	l.mu.Unlock()
	l.cancel()
	<-l.done
	return l.s.Close()
}
