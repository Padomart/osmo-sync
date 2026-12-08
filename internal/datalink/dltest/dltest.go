// Package dltest is a fake camera on the UDP datalink, for tests above the datalink
// package. It handshakes, answers registration, enters playback (and reports it with
// bit 30 of 0x02/0x80), streams window status, answers media-list queries by replaying a
// recorded list dump, and records every packet it receives.
package dltest

import (
	"bytes"
	"encoding/binary"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/Padomart/osmo-sync/internal/datalink"
	"github.com/Padomart/osmo-sync/internal/duml"
	"github.com/Padomart/osmo-sync/internal/manifest"
	"github.com/Padomart/osmo-sync/internal/safety"
)

// typeReply is the camera's pktType for DUML replies (docs/PROTOCOL.md §4.2).
const typeReply uint8 = 0x03

// Packet is one packet the camera received.
type Packet struct {
	At      time.Time
	Header  datalink.Header
	AckSeq  uint16 // routing header, commands only
	RSeq    uint16 // routing header seq, commands only
	Counter uint8  // routing header command counter, commands only
	Frame   duml.Frame
}

// segment is one of our list frames in a dump and the camera frames that followed it.
type segment struct {
	ours   []byte // payload of our 0x00/0x26
	answer [][]byte
	used   bool
}

// Camera is the fake.
type Camera struct {
	t    testing.TB
	conn *net.UDPConn

	mu       sync.Mutex
	session  uint16
	channel  uint16
	inPlay   bool
	packets  []Packet
	segments []*segment
}

// Start listens on 127.0.0.1. dump, if non-nil, is a list dump to answer from.
func Start(t testing.TB, dump []byte) *Camera {
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	cam := &Camera{t: t, conn: c, channel: 0x3000}
	var cur *segment
	for _, f := range manifest.Frames(dump) {
		raw := f.MustEncode()
		if f.Sender == duml.AddrApp {
			cur = &segment{ours: f.Payload}
			cam.segments = append(cam.segments, cur)
		} else if cur != nil {
			cur.answer = append(cur.answer, raw)
		}
	}
	go cam.serve()
	t.Cleanup(func() { c.Close() })
	return cam
}

// Port is the UDP port to pass as datalink.Options.Port.
func (c *Camera) Port() int { return c.conn.LocalAddr().(*net.UDPAddr).Port }

// Packets returns what the camera received, in order.
func (c *Camera) Packets() []Packet {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]Packet(nil), c.packets...)
}

func (c *Camera) send(to *net.UDPAddr, pktType uint8, payload []byte) {
	c.mu.Lock()
	c.channel += 8
	pkt := append(datalink.UDPHeader(pktType, len(payload), c.session, 0), payload...)
	c.mu.Unlock()
	c.conn.WriteToUDP(pkt, to)
}

func (c *Camera) status(to *net.UDPAddr) {
	p := make([]byte, 26)
	c.mu.Lock()
	binary.LittleEndian.PutUint16(p[0:], c.channel)
	c.mu.Unlock()
	binary.LittleEndian.PutUint16(p[2:], 0x0A0A)
	binary.LittleEndian.PutUint16(p[10:], 0x0D0D)
	c.send(to, datalink.TypeData, p)
}

func (c *Camera) push80(to *net.UDPAddr) {
	p := make([]byte, 60)
	c.mu.Lock()
	if c.inPlay {
		binary.LittleEndian.PutUint32(p, 0x40000000)
	}
	c.mu.Unlock()
	binary.LittleEndian.PutUint32(p[5:], 120000)
	binary.LittleEndian.PutUint32(p[9:], 60000)
	fr := duml.Frame{Sender: 0x01, Receiver: 0x02, Flags: duml.FlagPush, CmdSet: 0x02, CmdID: 0x80, Payload: p}
	c.send(to, typeReply, fr.MustEncode())
}

// answer finds our list frame among the dump's, in order, and replays what followed it.
// Frames the dump does not have go unanswered.
func (c *Camera) answer(to *net.UDPAddr, payload []byte) {
	c.mu.Lock()
	var seg, again *segment
	for _, s := range c.segments {
		if bytes.Equal(s.ours, payload) {
			if !s.used {
				seg = s
				break
			}
			again = s
		}
	}
	if seg == nil {
		seg = again // asked again (a second list): the same answer
	}
	if seg != nil {
		seg.used = true
	}
	c.mu.Unlock()
	if seg == nil {
		return
	}
	for _, raw := range seg.answer {
		c.send(to, typeReply, raw)
	}
}

func (c *Camera) serve() {
	buf := make([]byte, 65536)
	for {
		n, from, err := c.conn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		pkt := append([]byte(nil), buf[:n]...)
		h, ok := datalink.ParseHeader(pkt)
		if !ok || !h.XOROK || h.Length != n {
			c.t.Errorf("dltest: bad packet header %x", pkt)
			continue
		}
		p := Packet{At: time.Now(), Header: h}
		if h.Type == datalink.TypeCommand && n >= datalink.HeaderLen+datalink.RoutingLen {
			rt := pkt[datalink.HeaderLen:]
			p.AckSeq, p.RSeq, p.Counter = binary.LittleEndian.Uint16(rt[0:]), binary.LittleEndian.Uint16(rt[2:]), rt[8]
			fr, err := duml.Decode(pkt[datalink.HeaderLen+datalink.RoutingLen:])
			if err != nil {
				c.t.Errorf("dltest: bad command frame: %v", err)
				continue
			}
			if err := (safety.Policy{}).Check(safety.UDP, fr); err != nil {
				c.t.Errorf("dltest: camera received a refused frame: %v", err)
			}
			p.Frame = fr
		}
		c.mu.Lock()
		c.packets = append(c.packets, p)
		c.mu.Unlock()

		switch h.Type {
		case datalink.TypeHandshake:
			c.mu.Lock()
			c.session = h.Session
			c.mu.Unlock()
			c.send(from, datalink.TypeHandshake, pkt[8:10])
			c.status(from)
		case datalink.TypeAck:
			c.status(from)
			c.push80(from)
		case datalink.TypeCommand:
			fr := p.Frame
			if fr.Cmd() == "02/0c" {
				c.mu.Lock()
				c.inPlay = bytes.Equal(fr.Payload, []byte{1, 1, 0, 1})
				c.mu.Unlock()
			}
			if fr.CmdSet == 0x00 && fr.CmdID == 0x26 {
				c.answer(from, fr.Payload)
				continue
			}
			c.send(from, typeReply, fr.Reply([]byte{0}).MustEncode())
			c.push80(from)
		}
	}
}

// CheckWire fails t unless the commands of session sess arrived, in the order the
// camera received them, with consecutive
// sequencing: seq +8 each, routing seq = seq, ackSeq = seq - 8, command counter +1,
// DUML seq +1; and every ACK with seq 0. It returns the commands.
func (c *Camera) CheckWire(t testing.TB, sess uint16) []Packet {
	t.Helper()
	var cmds []Packet
	for _, p := range c.Packets() {
		if p.Header.Session != sess {
			continue
		}
		switch p.Header.Type {
		case datalink.TypeAck:
			if p.Header.Seq != 0 {
				t.Errorf("ACK with seq %04x", p.Header.Seq)
			}
		case datalink.TypeCommand:
			cmds = append(cmds, p)
		}
	}
	for i, p := range cmds {
		if p.RSeq != p.Header.Seq || p.AckSeq != p.Header.Seq-8 {
			t.Errorf("command %d: seq %04x, routing seq %04x, ackSeq %04x", i, p.Header.Seq, p.RSeq, p.AckSeq)
		}
		if i == 0 {
			continue
		}
		q := cmds[i-1]
		if p.Header.Seq != q.Header.Seq+8 || p.Counter != q.Counter+1 || p.Frame.Seq != q.Frame.Seq+1 {
			t.Errorf("command %d (%s) after %s: seq %04x→%04x, counter %d→%d, DUML seq %04x→%04x",
				i, p.Frame.Cmd(), q.Frame.Cmd(), q.Header.Seq, p.Header.Seq, q.Counter, p.Counter, q.Frame.Seq, p.Frame.Seq)
		}
	}
	return cmds
}
