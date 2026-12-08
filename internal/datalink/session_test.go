package datalink

import (
	"bytes"
	"context"
	"encoding/binary"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/Padomart/osmo-sync/internal/duml"
	"github.com/Padomart/osmo-sync/internal/safety"
)

// fakeCamera is a UDP peer that behaves like the A5P.
type fakeCamera struct {
	t       *testing.T
	conn    *net.UDPConn
	channel uint16
	mu      sync.Mutex
	cmds    []duml.Frame
	hdrs    []Header
	routing [][]byte
	acks    [][]byte
	inPlay  bool
	session uint16 // echoed from our handshake, as the A5P does
	deaf    bool   // drops every command, as the deaf A5P session did (docs §4.8)
}

func startFake(t *testing.T) *fakeCamera {
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeCamera{t: t, conn: c, channel: 0x3000}
	go f.serve()
	t.Cleanup(func() { c.Close() })
	return f
}

func (f *fakeCamera) port() int { return f.conn.LocalAddr().(*net.UDPAddr).Port }

func (f *fakeCamera) send(to *net.UDPAddr, pktType uint8, payload []byte) {
	f.channel += 8
	pkt := append(UDPHeader(pktType, len(payload), f.session, 0), payload...)
	f.conn.WriteToUDP(pkt, to)
}

// status sends a 34-byte type-0x01 window frame: channel @8, video @10, download @18.
func (f *fakeCamera) status(to *net.UDPAddr) {
	p := make([]byte, 26)
	binary.LittleEndian.PutUint16(p[0:], f.channel) // bytes 8-9 of the packet
	binary.LittleEndian.PutUint16(p[2:], 0x0A0A)    // @10 video
	binary.LittleEndian.PutUint16(p[10:], 0x0D0D)   // @18 download
	f.send(to, TypeData, p)
}

func (f *fakeCamera) push80(to *net.UDPAddr) {
	p := make([]byte, 60)
	if f.inPlay {
		binary.LittleEndian.PutUint32(p, 0x40000000)
	}
	binary.LittleEndian.PutUint32(p[5:], 120000)
	binary.LittleEndian.PutUint32(p[9:], 60000)
	fr := duml.Frame{Sender: 0x01, Receiver: 0x02, Flags: duml.FlagPush, CmdSet: 0x02, CmdID: 0x80, Payload: p}
	f.send(to, TypeCommand, append(make([]byte, RoutingLen), fr.MustEncode()...))
}

func (f *fakeCamera) serve() {
	buf := make([]byte, 2048)
	for {
		n, from, err := f.conn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		pkt := append([]byte(nil), buf[:n]...)
		h, ok := ParseHeader(pkt)
		if !ok || !h.XOROK || h.Length != n {
			f.t.Errorf("bad packet header %x", pkt)
			continue
		}
		switch h.Type {
		case TypeHandshake:
			f.session = h.Session
			f.send(from, TypeHandshake, pkt[8:10])
			f.status(from)
		case TypeAck:
			f.mu.Lock()
			f.acks = append(f.acks, pkt[8:])
			f.mu.Unlock()
			f.status(from)
			f.push80(from)
		case TypeCommand:
			fr, err := duml.Decode(pkt[20:])
			if err != nil {
				f.t.Errorf("bad command frame: %v", err)
				continue
			}
			if err := (safety.Policy{}).Check(safety.UDP, fr); err != nil {
				f.t.Errorf("camera received a refused frame: %v", err)
			}
			f.mu.Lock()
			f.cmds = append(f.cmds, fr)
			f.hdrs = append(f.hdrs, h)
			f.routing = append(f.routing, pkt[8:20])
			if fr.Cmd() == "02/0c" {
				f.inPlay = bytes.Equal(fr.Payload, []byte{1, 1, 0, 1})
			}
			deaf := f.deaf
			f.mu.Unlock()
			if deaf {
				f.status(from)
				continue
			}
			f.send(from, TypeCommand, append(make([]byte, RoutingLen), fr.Reply([]byte{0}).MustEncode()...))
			f.push80(from)
		}
	}
}

func TestSessionAgainstFakeCamera(t *testing.T) {
	cam := startFake(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	s, err := Open(ctx, Options{IP: "127.0.0.1", plans: []portPlan{{cam.port(), false}}})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.Register(); err != nil || !ok {
		t.Fatal(err)
	}
	ok, err := s.EnterPlayback(ctx)
	if err != nil || !ok {
		t.Fatalf("playback ok=%v err=%v", ok, err)
	}
	if s.Status.StorageTotal != 120000 || s.Status.StorageFree != 60000 {
		t.Fatalf("status %+v", s.Status)
	}
	ticks := 0
	if err := s.Hold(ctx, func(tick int, _ []Datagram) ([]duml.Frame, bool) { ticks++; return nil, tick >= 3 }); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)

	cam.mu.Lock()
	defer cam.mu.Unlock()
	var got []string
	for _, f := range cam.cmds {
		got = append(got, f.Cmd())
	}
	// Registration, playback, hold (presence on tick 0 and 3, re-enter on tick 0), leave.
	want := []string{"00/81", "00/88", "03/da", "02/0c", "00/88", "02/0c", "00/88", "02/0c"}
	if len(got) != len(want) {
		t.Fatalf("commands %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("commands %v, want %v", got, want)
		}
	}
	if !bytes.Equal(cam.cmds[len(cam.cmds)-1].Payload, []byte{1, 1, 0, 0}) {
		t.Fatal("last command is not leave-playback")
	}
	if cam.cmds[0].Flags != 0x80 || cam.cmds[0].Receiver != 0x48 {
		t.Fatalf("device info frame %v", cam.cmds[0])
	}
	for i, h := range cam.hdrs {
		// DUML msg id from 0xA000 (+1 each), routing ack = seq-8, seq matches the header,
		// command counter from 1 (+1 each), seq +8 per command.
		if cam.cmds[i].Seq != 0xA000+uint16(i) {
			t.Errorf("cmd %d duml seq %04x", i, cam.cmds[i].Seq)
		}
		r := cam.routing[i]
		if binary.LittleEndian.Uint16(r[2:]) != h.Seq || binary.LittleEndian.Uint16(r[0:]) != h.Seq-8 || r[8] != uint8(i+1) || r[9] != 1 {
			t.Errorf("cmd %d routing %x hdr seq %04x", i, r, h.Seq)
		}
		// The fake's @8 moves on every packet; our seq follows the first one after the
		// handshake (0x3008, sent with the first status frame), not the last.
		if i == 0 && h.Seq != 0x3010 {
			t.Errorf("first command seq %04x, want 3010 (first channel + 8)", h.Seq)
		}
		if i > 0 && h.Seq != cam.hdrs[i-1].Seq+8 {
			t.Errorf("cmd %d seq %04x does not follow %04x", i, h.Seq, cam.hdrs[i-1].Seq)
		}
	}
	// ACKs echo the camera's video and download cursors, and our base.
	last := cam.acks[len(cam.acks)-1]
	if binary.LittleEndian.Uint16(last[0:]) != 0x0A0A || binary.LittleEndian.Uint16(last[8:]) != 0x0D0D ||
		binary.LittleEndian.Uint16(last[16:]) != s.T.Base || len(last) != 26 {
		t.Fatalf("ack %x", last)
	}
	if ticks != 4 {
		t.Fatalf("ticks %d", ticks)
	}
}

// A camera that ignores our commands: Register says so, so the caller can reopen.
func TestRegisterReportsSilence(t *testing.T) {
	cam := startFake(t)
	cam.mu.Lock()
	cam.deaf = true
	cam.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	s, err := Open(ctx, Options{IP: "127.0.0.1", plans: []portPlan{{cam.port(), false}}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.T.Close()
	if ok, err := s.Register(); err != nil || ok {
		t.Fatalf("answered=%v err=%v, want false, nil", ok, err)
	}
}
