package datalink

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"time"

	"osmo-sync/internal/debuglog"
	"osmo-sync/internal/duml"
	"osmo-sync/internal/safety"
)

// Datagram is one received UDP packet with whatever DUML frames it carries.
type Datagram struct {
	At     time.Time
	Raw    []byte
	Header Header
	Frames []duml.Located
}

// Transport is the UDP socket plus the sequencing state of $SRC/net/DumlTransport.kt.
// It is NOT safe for concurrent use: like the reference (CameraSession.kt:1017-1020),
// all sends must come from one goroutine or the counters interleave.
type Transport struct {
	conn   *net.UDPConn
	port   int
	log    *debuglog.Logger
	policy safety.Policy

	Session uint16 // random 0x1000..0xFFFD, DumlTransport.kt:110
	Base    uint16 // random 0x1000..0xEFFF & 0xFFF8, DumlTransport.kt:113

	seq        uint16 // our send seq, +8 per type 0x00/0x05 packet (DumlTransport.kt:298)
	dumlSeq    uint16 // DUML msg id, starts 0xA000 (DumlTransport.kt:42)
	cmdCounter uint8  // ++ before each command (DumlTransport.kt:200)
	camChannel uint16 // last non-zero u16 @8 of any received packet (DumlTransport.kt:251-254)
	// firstChannel is u16 @8 of the camera's first non-handshake packet in this session.
	// On the A5P it echoes our base in every session logged (notes §9.22); once the camera
	// starts streaming, @8 runs with its stream and camChannel drifts away from it.
	firstChannel uint16
	haveFirst    bool
	peerVideo    uint16 // u16 @10 of the camera's 34-byte type-0x01 frames (DumlTransport.kt:259-262)
	peerDownload uint16 // u16 @18 of the same

	buf []byte

	// OnSend, if set, sees every DUML frame after it was sent (the --dump-manifest markers).
	OnSend func(raw []byte)
}

func randRange(lo, hi int) uint16 {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return uint16(lo + int(binary.LittleEndian.Uint32(b[:])%uint32(hi-lo)))
}

// Dial opens the UDP socket to ip:port, bound to localIP if given.
func Dial(ip string, port int, localIP string, log *debuglog.Logger, policy safety.Policy) (*Transport, error) {
	raddr := &net.UDPAddr{IP: net.ParseIP(ip), Port: port}
	var laddr *net.UDPAddr
	if localIP != "" {
		laddr = &net.UDPAddr{IP: net.ParseIP(localIP)}
	}
	c, err := net.DialUDP("udp4", laddr, raddr)
	if err != nil {
		return nil, err
	}
	t := &Transport{
		conn: c, port: port, log: log, policy: policy,
		Session: randRange(0x1000, 0xFFFE),
		Base:    randRange(0x1000, 0xF000) & 0xFFF8,
		dumlSeq: 0xA000,
		buf:     make([]byte, 65536),
	}
	t.camChannel = t.Base // DumlTransport.kt:114
	log.Eventf("udp/%d: socket %s -> %s, session=%04x base=%04x", port, c.LocalAddr(), raddr, t.Session, t.Base)
	return t, nil
}

// Close closes the socket.
func (t *Transport) Close() error { return t.conn.Close() }

// Port is the remote UDP port.
func (t *Transport) Port() int { return t.port }

// Channel is the camera's sequence channel learned so far.
func (t *Transport) Channel() uint16 { return t.camChannel }

func (t *Transport) write(pktType uint8, seq uint16, payload []byte) error {
	pkt := append(UDPHeader(pktType, len(payload), t.Session, seq), payload...)
	h, _ := ParseHeader(pkt)
	t.log.Bytes("UDP>", fmt.Sprintf("udp/%d %s", t.port, h), pkt)
	_, err := t.conn.Write(pkt)
	return err
}

// sendRaw sends a type-0x00 packet and advances seq. DumlTransport.kt:158-161.
func (t *Transport) sendRaw(pktType uint8, payload []byte) error {
	if err := t.write(pktType, t.seq, payload); err != nil {
		return err
	}
	t.seq += 8
	return nil
}

// Ack sends the window acknowledgement with seq 0; seq does not advance.
// DumlTransport.kt:183-194.
func (t *Transport) Ack() error {
	return t.write(TypeAck, 0, AckPayload(t.peerVideo, t.peerDownload, t.Base))
}

// SendDUML stamps f with our DUML seq and sends it as a type-0x05 command, after the
// safety check. DumlTransport.kt:196-208.
func (t *Transport) SendDUML(f duml.Frame) error {
	f.Sender = duml.AddrApp
	f.Seq = t.dumlSeq
	raw, err := f.Encode()
	if err != nil {
		return err
	}
	if err := t.policy.CheckRaw(safety.UDP, raw); err != nil {
		t.log.Eventf("BLOCKED %v", err)
		return err
	}
	t.cmdCounter++
	rt := RoutingHeader(t.seq, t.cmdCounter)
	if err := t.write(TypeCommand, t.seq, append(rt, raw...)); err != nil {
		return err
	}
	t.dumlSeq++
	t.seq += 8
	if t.OnSend != nil {
		t.OnSend(raw)
	}
	return nil
}

// Recv collects datagrams for d, learning the camera's channel and window cursors.
// DumlTransport.kt:240-268.
func (t *Transport) Recv(d time.Duration) []Datagram {
	var out []Datagram
	deadline := time.Now().Add(d)
	for {
		if err := t.conn.SetReadDeadline(deadline); err != nil {
			return out
		}
		n, err := t.conn.Read(t.buf)
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				return out
			}
			t.log.Eventf("udp/%d: read error: %v", t.port, err)
			return out
		}
		raw := append([]byte(nil), t.buf[:n]...)
		h, _ := ParseHeader(raw)
		t.log.Bytes("UDP<", fmt.Sprintf("udp/%d %s", t.port, h), raw)
		if n >= 10 {
			if ch := binary.LittleEndian.Uint16(raw[8:10]); ch != 0 {
				t.camChannel = ch
				if !t.haveFirst && h.Type != TypeHandshake && h.Session == t.Session {
					t.firstChannel, t.haveFirst = ch, true
				}
			}
		}
		if n == 34 && raw[6] == TypeData {
			t.peerVideo = binary.LittleEndian.Uint16(raw[10:12])
			t.peerDownload = binary.LittleEndian.Uint16(raw[18:20])
		}
		dg := Datagram{At: time.Now(), Raw: raw, Header: h}
		if n > HeaderLen {
			dg.Frames = duml.Scan(raw[HeaderLen:])
			for i := range dg.Frames {
				dg.Frames[i].Offset += HeaderLen
			}
		}
		out = append(out, dg)
	}
}

// Handshake sends the SYN up to attempts times, 350 ms apart, until the camera
// answers with a type-0x00 packet. DumlTransport.kt:124-130.
func (t *Transport) Handshake(attempts int) (bool, error) {
	payload := HandshakePayload(t.Base)
	for i := 0; i < attempts; i++ {
		if err := t.sendRaw(TypeHandshake, payload); err != nil {
			return false, err
		}
		for _, dg := range t.Recv(350 * time.Millisecond) {
			if len(dg.Raw) >= HeaderLen && dg.Header.Type == TypeHandshake {
				return true, nil
			}
		}
	}
	return false, nil
}

// SyncSeqToChannel starts our seq at the camera's channel + 8. DumlTransport.kt:136-138.
//
// The reference syncs to the last channel seen (DumlTransport.kt:136-138). We sync to the
// first: in one A5P session the camera began streaming during the drain, the last @8 had
// run 0x0c30 past our base, and the camera dropped every command we sent (notes §9.22).
// The two agree whenever the camera has not started streaming yet.
func (t *Transport) SyncSeqToChannel() { t.seq = t.SyncChannel() + 8 }

// SyncChannel is the channel our send seq follows: the first one seen, else the last.
func (t *Transport) SyncChannel() uint16 {
	if t.haveFirst {
		return t.firstChannel
	}
	return t.camChannel
}

// FindReply returns the payload of the first non-empty response frame set/id in dgs
// (the camera sends an empty transport ACK before the real reply). DumlTransport.kt:370-392.
func FindReply(dgs []Datagram, set, id uint8) ([]byte, bool) {
	for _, dg := range dgs {
		for _, f := range dg.Frames {
			if f.CmdSet == set && f.CmdID == id && len(f.Payload) > 0 { // any flags, as the reference
				return f.Payload, true
			}
		}
	}
	return nil, false
}

// LocalIP is our address on the camera network.
func (t *Transport) LocalIP() string {
	if a, ok := t.conn.LocalAddr().(*net.UDPAddr); ok {
		return a.IP.String()
	}
	return ""
}
