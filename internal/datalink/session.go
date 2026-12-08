package datalink

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"time"

	"osmo-sync/internal/ble"
	"osmo-sync/internal/config"
	"osmo-sync/internal/debuglog"
	"osmo-sync/internal/duml"
	"osmo-sync/internal/safety"
)

// CameraIP is the camera's address on its own AP. PM:145-147, $SRC/net/HttpClient.kt.
const CameraIP = "192.168.2.1"

// Ports: the Action 5 Pro answers on 9004 after a TCP-7001 poke; the alternative is
// 10004 with no poke. MP:69, $SRC/ble/CameraModel.kt:16-17, 51-56, 83-88.
type portPlan struct {
	port int
	poke bool
}

var portPlans = []portPlan{{9004, true}, {10004, false}}

// ErrNoHandshake means neither datalink port answered.
var ErrNoHandshake = errors.New("datalink: no handshake on udp/9004 (with poke) or udp/10004")

// Options configure a Session.
type Options struct {
	IP       string // CameraIP if empty
	LocalIP  string // our address on the camera AP, to bind the socket
	Policy   safety.Policy
	Log      *debuglog.Logger
	Say      func(format string, a ...any)
	SyncTime bool // send 0x00/0x6A after registration (--sync-time)

	plans []portPlan // tests only; portPlans if nil
}

func (o Options) say(format string, a ...any) {
	o.Log.Eventf("datalink: "+format, a...)
	if o.Say != nil {
		o.Say(format, a...)
	}
}

// Status is what the camera's pushes told us.
type Status struct {
	Playback     *bool       // bit 30 of 0x02/0x80 @0
	StorageTotal int         // MiB, active store, 0x02/0x80 @5
	StorageFree  int         // MiB, 0x02/0x80 @9
	Battery      ble.Battery // 0x0d/0x02
	HaveBattery  bool
}

// Session is a registered datalink. Single goroutine only (see Transport).
type Session struct {
	T      *Transport
	opt    Options
	Status Status
	held   bool
	tick   int
}

// Open brings the datalink up: optional TCP poke, handshake, drain heartbeats with
// ACKs, sync our seq. $SRC/net/DumlSession.kt:87-134.
func Open(ctx context.Context, opt Options) (*Session, error) {
	if opt.IP == "" {
		opt.IP = CameraIP
	}
	plans := opt.plans
	if plans == nil {
		plans = portPlans
	}
	for _, plan := range plans {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if plan.poke {
			if err := poke(opt); err != nil {
				opt.say("TCP 7001 poke: %v (continuing, as the reference does)", err)
			} else {
				opt.say("TCP 7001 poke: sent")
			}
		}
		t, err := Dial(opt.IP, plan.port, opt.LocalIP, opt.Log, opt.Policy)
		if err != nil {
			return nil, err
		}
		opt.say("handshake on udp/%d (session %04x, base %04x)...", plan.port, t.Session, t.Base)
		ok, err := t.Handshake(20) // DumlTransport.kt:124 attempts = 20
		if err != nil || !ok {
			t.Close()
			opt.say("no handshake on udp/%d (%v)", plan.port, err)
			continue
		}
		s := &Session{T: t, opt: opt}
		opt.say("handshake OK on udp/%d", plan.port)
		for i := 0; i < 5; i++ { // DumlSession.kt:113-117
			s.parse(t.Recv(400 * time.Millisecond))
			if err := t.Ack(); err != nil {
				return nil, err
			}
		}
		t.SyncSeqToChannel()
		opt.say("session up: channel=%04x (base %04x)", t.SyncChannel(), t.Base)
		if t.Channel() != t.SyncChannel() {
			opt.say("  the camera's stream has moved @8 to %04x already; our seq follows %04x", t.Channel(), t.SyncChannel())
		}
		if t.SyncChannel() != t.Base { // DumlSession.kt:138-151
			opt.say("  the camera answered on its own channel, not our base: it may still hold a previous session")
		}
		return s, nil
	}
	return nil, ErrNoHandshake
}

// poke connects to TCP 7001 and writes SetPairingPIN("osmo") with the default
// (Osmosis) identifier and msg id 0x8092, waits 400 ms and closes.
// $SRC/net/DumlSession.kt:96-106 (OsmoCommands.setPairingPin("osmo") defaults).
func poke(opt Options) error {
	f, err := ble.SetPairingPIN(config.OsmosisIdentifier)
	if err != nil {
		return err
	}
	raw := f.MustEncode()
	if err := opt.Policy.CheckRaw(safety.TCPPoke, raw); err != nil {
		return err
	}
	c, err := net.DialTimeout("tcp4", net.JoinHostPort(opt.IP, "7001"), 1200*time.Millisecond)
	if err != nil {
		return err
	}
	defer c.Close()
	opt.Log.Bytes("TCP>", "tcp/7001", raw)
	if _, err := c.Write(raw); err != nil {
		return err
	}
	time.Sleep(400 * time.Millisecond)
	return nil
}

// appPresence is the 0x00/0x88 "APP" presence beat, 14 bytes. CameraSession.kt:91-100.
var appPresence = []byte{0x17, 0x00, 0x46, 0x23, 0x7c, 0x41, 0x50, 0x50, 0x00, 0x00, 0x00, 0x00, 0x00, 0x02}

func presence() duml.Frame {
	return duml.Frame{Receiver: duml.AddrDM368, Flags: duml.FlagRequest, CmdSet: 0x00, CmdID: 0x88, Payload: appPresence}
}

// Playback mode payloads for 0x02/0x0c → camera. MP:615-648, CameraSession.kt:1035, 1302.
var (
	playbackEnter = []byte{0x01, 0x01, 0x00, 0x01}
	playbackLeave = []byte{0x01, 0x01, 0x00, 0x00}
)

func playback(p []byte) duml.Frame {
	return duml.Frame{Receiver: duml.AddrCamera, Flags: duml.FlagRequest, CmdSet: 0x02, CmdID: 0x0C, Payload: p}
}

// Register sends device info, presence and gimbal init, each followed by 400 ms of
// receive and an ACK; the 0x00/0x99 subscriptions are skipped (CameraSession.kt:297-322).
// It reports whether the camera answered the presence frame: it did in every healthy A5P
// session and did not in the one that then ignored all commands (notes §9.22).
func (s *Session) Register() (bool, error) {
	steps := []struct {
		f    duml.Frame
		what string
	}{
		{duml.Frame{Receiver: duml.AddrDM368ID2, Flags: duml.FlagCmdType4, CmdSet: 0x00, CmdID: 0x81, Payload: ble.AppDeviceInfo()}, "device info"},
		{presence(), "register/presence"},
		{duml.Frame{Receiver: duml.AddrGimbal, Flags: duml.FlagRequest, CmdSet: 0x03, CmdID: 0xDA, Payload: []byte{0x05, 0xFF, 0xFF, 0xFF, 0xFF}}, "gimbal init"},
	}
	answered := false
	for _, st := range steps {
		if err := s.T.SendDUML(st.f); err != nil {
			return false, fmt.Errorf("%s: %w", st.what, err)
		}
		dgs := s.T.Recv(400 * time.Millisecond)
		s.parse(dgs)
		reply := "no reply"
		if p, ok := FindReply(dgs, st.f.CmdSet, st.f.CmdID); ok {
			reply = fmt.Sprintf("reply %x", p)
			if st.f.CmdID == 0x88 {
				answered = true
			}
		}
		s.opt.say("sent %s %s: %s", st.f.Cmd(), st.what, reply)
		if err := s.T.Ack(); err != nil {
			return answered, err
		}
	}
	return answered, nil
}

// SyncTime sends 0x00/0x6A with this Mac's clock and zone (only under --sync-time).
// MP:857-873, CameraSession.kt:2518-2539.
func (s *Session) SyncTime(now time.Time, tzName string) error {
	_, off := now.Zone()
	p := []byte{0x01, 0x00}
	p = binary.LittleEndian.AppendUint64(p, uint64(now.Unix()))
	p = binary.LittleEndian.AppendUint16(p, uint16(int16(off/60)))
	p = append(p, byte(len(tzName)))
	p = append(p, tzName...)
	if err := s.T.SendDUML(duml.Frame{Receiver: duml.AddrDM368, Flags: duml.FlagRequest, CmdSet: 0x00, CmdID: 0x6A, Payload: p}); err != nil {
		return err
	}
	dgs := s.T.Recv(300 * time.Millisecond)
	s.parse(dgs)
	if r, ok := FindReply(dgs, 0x00, 0x6A); ok {
		s.opt.say("set time: reply %x (00 = OK)", r)
	} else {
		s.opt.say("set time: no reply")
	}
	return s.T.Ack()
}

// EnterPlayback asks for playback mode and confirms it by the camera's own status
// bit, not by the command's reply. $SRC/camera/CameraSession.kt:1021-1064.
// The reference falls back to 0x01/0x01 for Pocket 3 / Action 4; that command is
// refused by our allowlist and the Action 5 Pro does not need it.
func (s *Session) EnterPlayback(ctx context.Context) (bool, error) {
	s.parse(s.T.Recv(120 * time.Millisecond))
	if s.Status.Playback != nil && *s.Status.Playback {
		s.held = true
		s.opt.say("playback mode already held (camera says so)")
		return true, nil
	}
	for n := 0; n < 3; n++ {
		if err := s.T.SendDUML(playback(playbackEnter)); err != nil {
			return false, err
		}
		s.opt.say("sent 02/0c 01010001 (enter playback), attempt %d", n+1)
		deadline := time.Now().Add(900 * time.Millisecond)
		for time.Now().Before(deadline) {
			if err := ctx.Err(); err != nil {
				return false, err
			}
			dgs := s.T.Recv(100 * time.Millisecond)
			s.parse(dgs)
			if s.Status.Playback != nil && *s.Status.Playback {
				s.held = true
				s.opt.say("playback mode confirmed by the camera (0x02/0x80 bit 30)")
				return true, nil
			}
			if r, ok := FindReply(dgs, 0x02, 0x0C); ok && r[0] != 0x00 {
				s.opt.say("playback refused: reply %x (MP:756-763)", r)
				return false, nil
			}
			if err := s.T.Ack(); err != nil {
				return false, err
			}
		}
	}
	s.opt.say("playback mode NOT confirmed after 3 attempts")
	return false, nil
}

// TickFunc is called once per hold-loop tick with what arrived; it returns frames to
// send at the end of the tick and whether the loop is done.
type TickFunc func(tick int, dgs []Datagram) (send []duml.Frame, done bool)

// Hold runs the reference's keep-alive loop ($SRC/camera/CameraSession.kt:1184-1298):
// every ~300 ms receive 200 ms, ACK, a 0x00/0x88 presence beat every 3 ticks,
// re-enter playback every 33 ticks, then send whatever fn asks for.
func (s *Session) Hold(ctx context.Context, fn TickFunc) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		dgs := s.T.Recv(200 * time.Millisecond)
		s.parse(dgs)
		var send []duml.Frame
		done := false
		if fn != nil {
			send, done = fn(s.tick, dgs)
		}
		if err := s.T.Ack(); err != nil {
			return err
		}
		if s.tick%3 == 0 {
			if err := s.T.SendDUML(presence()); err != nil {
				return err
			}
		}
		if s.held && s.tick%33 == 0 {
			if err := s.T.SendDUML(playback(playbackEnter)); err != nil {
				return err
			}
		}
		for _, f := range send {
			if err := s.T.SendDUML(f); err != nil {
				return err
			}
		}
		if done {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
		s.tick++
	}
}

// Close leaves playback if we entered it and closes the socket. CameraSession.kt:1300-1306.
func (s *Session) Close() error {
	if s.held {
		if err := s.T.SendDUML(playback(playbackLeave)); err == nil {
			s.parse(s.T.Recv(150 * time.Millisecond))
			s.opt.say("sent 02/0c 01010000 (leave playback)")
		}
		s.held = false
	}
	return s.T.Close()
}

// parse updates Status from the pushes in dgs. $SRC/net/DumlSession.kt:226-245.
func (s *Session) parse(dgs []Datagram) {
	for _, dg := range dgs {
		for _, f := range dg.Frames {
			p := f.Payload
			switch {
			case f.CmdSet == 0x02 && f.CmdID == 0x80 && len(p) >= 13:
				in := binary.LittleEndian.Uint32(p[0:])&0x40000000 != 0
				if s.Status.Playback == nil || *s.Status.Playback != in {
					s.opt.Log.Eventf("datalink: camera reports playback mode: %v", in)
				}
				s.Status.Playback = &in
				if total := int(binary.LittleEndian.Uint32(p[5:])); total >= 1 && total <= 50_000_000 {
					s.Status.StorageTotal = total
				}
				if free := int(binary.LittleEndian.Uint32(p[9:])); free >= 0 && free <= 50_000_000 {
					s.Status.StorageFree = free
				}
			case f.CmdSet == 0x0D && f.CmdID == 0x02:
				if b, ok := ble.DecodeBattery(p); ok {
					s.Status.Battery, s.Status.HaveBattery = b, true
				}
			}
		}
	}
}
