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
	liveCtl  bool
	recState uint8 // live control: 0x00 idle, 0x80 recording (@0 of 0x02/0x80)
	mode     uint8 // live control: the mode code (@57 of 0x02/0x80)
	photos   uint16
	refuse   map[uint8]bool // live control: modes answered with 01
	battery  time.Time      // the last 0x0D/0x02 push

	peer       *net.UDPAddr  // the last handshake's sender
	video      bool          // StreamVideo: preview on
	period     time.Duration // between frames
	keyEvery   int           // a keyframe every keyEvery frames
	frameID    uint8
	frameN     int    // frames since the last keyframe; -1: the next is one
	ts         uint32 // the media header's timestamp, ms
	photoPause time.Duration
	savingTill time.Time // a photo is being saved: no preview, 0x84 @2
	videoDone  chan struct{}
	mute       bool // Mute: live-control commands are acted out but not answered
}

// Mute makes the fake act out live-control commands without answering them.
func (c *Camera) Mute(on bool) {
	c.mu.Lock()
	c.mute = on
	c.mu.Unlock()
}

// AllowLiveControl makes the fake also accept the live-view control frames
// (safety.CheckLiveControl) besides what Policy allows. Off by default: every
// other test still fails on a control frame.
//
// With it the fake also acts the commands out in its 0x02/0x80 push: recording
// (@0), the mode (@57, video at first) and photos left (@13), and refuses the modes
// passed here (answer 01, nothing changes).
func (c *Camera) AllowLiveControl(refuseModes ...uint8) {
	c.mu.Lock()
	c.liveCtl, c.mode, c.photos = true, 0x01, 100
	c.refuse = map[uint8]bool{}
	for _, m := range refuseModes {
		c.refuse[m] = true
	}
	c.mu.Unlock()
}

// liveControl acts out a live-view control command and returns the answer byte.
func (c *Camera) liveControl(fr duml.Frame) uint8 {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.liveCtl || fr.CmdSet != 0x02 || len(fr.Payload) != 1 {
		return 0
	}
	switch arg := fr.Payload[0]; fr.CmdID {
	case 0x02:
		c.recState = map[uint8]uint8{1: 0x80, 0: 0x00}[arg]
	case 0x01:
		c.photos--
		c.savingTill = time.Now().Add(c.photoPause)
	case 0xE1:
		if c.refuse[arg] {
			return 1
		}
		if c.mode != arg {
			c.ts, c.frameN = 0, -1 // the camera's clock restarts with a keyframe
		}
		c.mode = arg
	}
	return 0
}

// The A5P's preview parameter sets (1280×720), from our own capture.
var (
	videoSPS = []byte{0x67, 0x64, 0x00, 0x20, 0xac, 0xb4, 0x02, 0x80, 0x2d, 0xd3, 0x50, 0x10, 0x10, 0x10, 0x6d, 0x0a, 0x13, 0x50}
	videoPPS = []byte{0x68, 0xee, 0x06, 0xf2, 0xc0}
)

// StreamVideo makes the fake stream a preview while the session is not in playback
// mode, as the camera does (docs/PROTOCOL.md §4.10): a frame every period, a
// keyframe (SPS, PPS, IDR) every keyEvery frames, sent as 0x02 fragments with the
// media header. With AllowLiveControl, a photo pauses it for SetPhotoPause; a mode
// change restarts the timestamp with a keyframe. StopVideo ends it.
func (c *Camera) StreamVideo(period time.Duration, keyEvery int) {
	c.mu.Lock()
	if c.video {
		c.mu.Unlock()
		return
	}
	c.video, c.period, c.keyEvery, c.frameN = true, period, keyEvery, -1
	done := make(chan struct{})
	c.videoDone = done
	c.mu.Unlock()
	go func() {
		tick := time.NewTicker(period)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-tick.C:
			}
			c.mu.Lock()
			to, play, saving := c.peer, c.inPlay, time.Now().Before(c.savingTill)
			c.mu.Unlock()
			if to == nil || play || saving {
				continue
			}
			for _, frag := range c.nextFrame() {
				c.send(to, datalink.TypeVideo, frag)
			}
		}
	}()
	c.t.Cleanup(c.StopVideo)
}

// StopVideo stops the preview (the camera goes silent on it).
func (c *Camera) StopVideo() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.video {
		c.video = false
		close(c.videoDone)
	}
}

// SetPhotoPause is how long the preview pauses while a photo is saved (0x84 @2).
func (c *Camera) SetPhotoPause(d time.Duration) {
	c.mu.Lock()
	c.photoPause = d
	c.mu.Unlock()
}

// nextFrame builds the next frame and cuts it into 0x02 payloads (fragment header
// and up to 1452 bytes each).
func (c *Camera) nextFrame() [][]byte {
	c.mu.Lock()
	key := c.frameN < 0 || c.frameN >= c.keyEvery-1
	if key {
		c.frameN = 0
	} else {
		c.frameN++
	}
	id, ts := c.frameID, c.ts
	c.frameID++
	c.ts += uint32(c.period / time.Millisecond)
	c.mu.Unlock()
	var au []byte
	nal := func(b ...byte) { au = append(append(au, 0, 0, 0, 1), b...) }
	size := 900
	if key {
		nal(videoSPS...)
		nal(videoPPS...)
		nal(0x65, 0x88, 0x84)
		size = 3500
	} else {
		nal(0x41, 0x9a, 0x02)
	}
	for len(au) < size {
		au = append(au, byte(len(au))|0x01)
	}
	nal(0x06, 0x00, 0x01, 0x80)
	nal(0x09, 0xf0)
	b := make([]byte, datalink.MediaHeaderLen, datalink.MediaHeaderLen+len(au))
	copy(b, []byte{0, 0, 1, 0xff})
	binary.LittleEndian.PutUint32(b[4:], uint32(len(au)))
	binary.LittleEndian.PutUint32(b[8:], 0x00a61190)
	binary.LittleEndian.PutUint32(b[12:], ts)
	b = append(b, au...)
	const max = 1452
	n := (len(b) + max - 1) / max
	out := make([][]byte, 0, n)
	for i := range n {
		fh := make([]byte, datalink.FragmentHeaderLen, datalink.FragmentHeaderLen+max)
		fh[8] = id
		binary.LittleEndian.PutUint16(fh[9:], uint16(n)|uint16(i)<<7|0x6000)
		out = append(out, append(fh, b[i*max:min(len(b), (i+1)*max)]...))
	}
	return out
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

// BatteryPayload is a 0x0D/0x02 payload captured from an Action 5 Pro during a
// live view: 3910 mV, -449 mA, 55 %.
var BatteryPayload = []byte{0x00, 0x46, 0x0f, 0x00, 0x00, 0x3f, 0xfe, 0xff, 0xff, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
	0x00, 0x00, 0x54, 0x01, 0x00, 0x37, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x20, 0x04, 0x00, 0x00, 0x00, 0x00, 0x01}

// pushBattery sends the battery's push about once a second, as the camera does:
// from the battery (0x05), not from the camera.
func (c *Camera) pushBattery(to *net.UDPAddr) {
	c.mu.Lock()
	due := time.Since(c.battery) >= time.Second
	if due {
		c.battery = time.Now()
	}
	c.mu.Unlock()
	if due {
		fr := duml.Frame{Sender: duml.AddrBattery, Receiver: 0x02, Flags: duml.FlagPush, CmdSet: 0x0D, CmdID: 0x02, Payload: BatteryPayload}
		c.send(to, typeReply, fr.MustEncode())
	}
}

func (c *Camera) push80(to *net.UDPAddr) {
	p := make([]byte, 60)
	c.mu.Lock()
	if c.inPlay {
		binary.LittleEndian.PutUint32(p, 0x40000000)
	}
	if c.liveCtl {
		p[0] = 0x01 | c.recState
		p[2] = 0x80
		if time.Now().Before(c.savingTill) {
			p[2] = 0x84
		}
		binary.LittleEndian.PutUint16(p[13:], c.photos)
		p[57] = c.mode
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
				c.mu.Lock()
				live := c.liveCtl
				c.mu.Unlock()
				if !live || safety.CheckLiveControl(pkt[datalink.HeaderLen+datalink.RoutingLen:]) != nil {
					c.t.Errorf("dltest: camera received a refused frame: %v", err)
				}
			}
			p.Frame = fr
		}
		c.mu.Lock()
		c.packets = append(c.packets, p)
		c.mu.Unlock()

		switch h.Type {
		case datalink.TypeHandshake:
			c.mu.Lock()
			c.session, c.peer = h.Session, from
			c.mu.Unlock()
			c.send(from, datalink.TypeHandshake, pkt[8:10])
			c.status(from)
		case datalink.TypeAck:
			c.status(from)
			c.push80(from)
			c.pushBattery(from)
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
			code := c.liveControl(fr)
			c.mu.Lock()
			mute := c.mute && fr.CmdSet == 0x02
			c.mu.Unlock()
			if !mute {
				c.send(from, typeReply, fr.Reply([]byte{code}).MustEncode())
			}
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
