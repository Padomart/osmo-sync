package rsdk

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// Conn carries R-SDK frames to and from the camera: the Bluetooth link, or a fake in
// tests. Send must apply the safety allowlist.
type Conn interface {
	Send(Frame) error
	Frames() <-chan Frame
	Gone() <-chan struct{}
}

// Errors of the connection handshake and the status stream.
var (
	ErrNoReply  = errors.New("rsdk: the camera did not answer the remote connection request")
	ErrRejected = errors.New("rsdk: the camera refused the remote connection")
	ErrApproval = errors.New("rsdk: the remote connection was not confirmed on the camera in time")
	ErrLinkLost = errors.New("rsdk: Bluetooth link lost")
	ErrNoStatus = errors.New("rsdk: the camera sent no status")
)

// Timings of the handshake and the status stream; tests shorten them.
type Timings struct {
	Reply    time.Duration // for the response to our connection request
	Prompt   time.Duration // without a verdict by then, the camera is probably asking the user
	Approval time.Duration // for the user to confirm on the camera
	Quiet    time.Duration // status silence after which we subscribe again
	Poll     time.Duration // how often the silence is checked
}

// DefaultTimings follow the camera's behaviour (docs/PROTOCOL.md §10.2, §10.4).
var DefaultTimings = Timings{
	Reply:    5 * time.Second,
	Prompt:   3 * time.Second,
	Approval: 40 * time.Second,
	Quiet:    2 * time.Second,
	Poll:     1500 * time.Millisecond,
}

// ConnectOptions configure Connect.
type ConnectOptions struct {
	// Pair asks for a new pairing (verify mode 1); otherwise the camera is asked to
	// reconnect a remote it knows (verify mode 0). Either way it may ask the user.
	Pair bool
	// VerifyData is the code sent with the request, at most MaxVerifyData.
	VerifyData uint16
	// ApprovalNeeded is called once when the camera is waiting for the user, with
	// how long it will be waited for.
	ApprovalNeeded func(time.Duration)
	Note           func(format string, a ...any)
	Timings        Timings // zero: DefaultTimings
}

// Session is a remote connection the camera accepted.
type Session struct {
	c  Conn
	id Identity
	t  Timings

	mu  sync.Mutex
	seq uint16
}

func (s *Session) next() uint16 {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	return s.seq
}

func (s *Session) send(set, id, typ uint8, payload []byte) error {
	return s.c.Send(Frame{CmdType: typ, Seq: s.next(), CmdSet: set, CmdID: id, Payload: payload})
}

// Command sends a command the camera must answer (cmd type 0x02) and returns its
// sequence number; the answer reaches Watch's Response handler with the same one.
// It may be called while Watch runs.
func (s *Session) Command(set, id uint8, payload []byte) (seq uint16, err error) {
	seq = s.next()
	return seq, s.c.Send(Frame{CmdType: CmdWaitResult, Seq: seq, CmdSet: set, CmdID: id, Payload: payload})
}

// Handlers receive what Watch reads; nil ones are skipped. They run on Watch's
// goroutine.
type Handlers struct {
	Status   func(Status)
	Text     func(StatusText)
	Response func(Frame) // responses to Command
}

// Connect runs the connection handshake (docs/PROTOCOL.md §10.2) and subscribes to
// the camera status:
//
//	→ 0x00/0x19 request (verify mode 0 or 1)
//	← 0x00/0x19 response, ret 0
//	← 0x00/0x19 camera request, verify mode 2, verify data 0 = approved (after the
//	  user confirms on the camera screen, the first time)
//	→ 0x00/0x19 response with the camera's seq
//	→ 0x1D/0x05 subscription
func Connect(ctx context.Context, c Conn, id Identity, opt ConnectOptions) (*Session, error) {
	s := &Session{c: c, id: id, t: opt.Timings}
	if s.t == (Timings{}) {
		s.t = DefaultTimings
	}
	note := opt.Note
	if note == nil {
		note = func(string, ...any) {}
	}
	if opt.VerifyData > MaxVerifyData {
		return nil, fmt.Errorf("rsdk: verify data %d over %d", opt.VerifyData, MaxVerifyData)
	}
	mode := uint8(VerifyReconnect)
	if opt.Pair {
		mode = VerifyPair
	}
	if err := s.send(SetGeneral, IDConnection, CmdWaitResult, ConnectionRequest(id, mode, opt.VerifyData)); err != nil {
		return nil, err
	}
	note("remote connection request sent (verify mode %d)", mode)

	reply := time.NewTimer(s.t.Reply)
	defer reply.Stop()
	prompt := time.NewTimer(s.t.Prompt)
	defer prompt.Stop()
	approval := time.NewTimer(s.t.Approval)
	defer approval.Stop()
	answered, asked := false, false
	ask := func() {
		if !asked {
			asked = true
			if opt.ApprovalNeeded != nil {
				opt.ApprovalNeeded(s.t.Approval)
			}
		}
	}
	for {
		select {
		case f := <-c.Frames():
			if f.CmdSet != SetGeneral || f.CmdID != IDConnection {
				continue
			}
			if f.IsResponse() {
				ret, ok := DecodeConnectionResponse(f.Payload)
				if !ok {
					continue
				}
				if ret != 0 {
					return nil, fmt.Errorf("%w (response code %d)", ErrRejected, ret)
				}
				answered = true
				prompt.Reset(s.t.Prompt) // from the answer on
				note("camera answered the request")
				if opt.Pair {
					ask()
				}
				continue
			}
			req, ok := DecodeCameraRequest(f.Payload)
			if !ok || req.VerifyMode != VerifyCamera {
				continue
			}
			if !req.Approved() {
				return nil, fmt.Errorf("%w (verify data %d)", ErrRejected, req.VerifyData)
			}
			ack := Frame{CmdType: AckNoResponse, Seq: f.Seq, CmdSet: SetGeneral, CmdID: IDConnection, Payload: ConnectionAck(id)}
			if err := c.Send(ack); err != nil {
				return nil, err
			}
			note("camera accepted the remote")
			if err := s.Subscribe(); err != nil {
				return nil, err
			}
			return s, nil
		case <-reply.C:
			if !answered {
				return nil, ErrNoReply
			}
		case <-prompt.C:
			if answered {
				ask()
			}
		case <-approval.C:
			return nil, ErrApproval
		case <-c.Gone():
			return nil, ErrLinkLost
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// Subscribe asks the camera to push its status periodically and on every change.
func (s *Session) Subscribe() error {
	return s.send(SetCamera, IDSubscribe, CmdNoResponse, Subscribe())
}

// Watch delivers status pushes and command responses until ctx ends (it then
// returns ctx.Err()) or the link drops. Some cameras answer the subscription once and
// then fall silent: after Timings.Quiet without a status push it subscribes again.
func (s *Session) Watch(ctx context.Context, h Handlers) error {
	last := time.Now()
	tick := time.NewTicker(s.t.Poll)
	defer tick.Stop()
	for {
		select {
		case f := <-s.c.Frames():
			if f.CmdSet != SetCamera {
				continue
			}
			if f.IsResponse() {
				if (f.CmdID == IDRecord || f.CmdID == IDModeSwitch) && h.Response != nil {
					h.Response(f)
				}
				continue
			}
			switch f.CmdID {
			case IDStatus:
				if st, ok := DecodeStatus(f.Payload); ok {
					last = time.Now()
					if h.Status != nil {
						h.Status(st)
					}
				}
			case IDStatusText:
				if t, ok := DecodeStatusText(f.Payload); ok {
					last = time.Now()
					if h.Text != nil {
						h.Text(t)
					}
				}
			}
		case <-tick.C:
			if time.Since(last) > s.t.Quiet {
				if err := s.Subscribe(); err != nil {
					return err
				}
			}
		case <-s.c.Gone():
			return ErrLinkLost
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
