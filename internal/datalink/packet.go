// Package datalink speaks the camera's UDP DUML datalink over its Wi-Fi AP.
//
// See docs/protocol-notes.md §4.
package datalink

import (
	"encoding/binary"
	"fmt"
)

// Packet types, byte 6 of the 8-byte header.
const (
	TypeHandshake uint8 = 0x00 // handshake, both ways
	TypeData      uint8 = 0x01 // camera status / telemetry (34-byte window frames)
	TypeAck       uint8 = 0x04 // our ACK of the camera's stream
	TypeCommand   uint8 = 0x05 // a DUML frame behind a routing header
)

// HeaderLen and RoutingLen are the two header sizes.
const (
	HeaderLen  = 8
	RoutingLen = 12
)

// UDPHeader is the 8-byte transport header:
//
//	u16-LE 0x8000 | (8+payloadLen)&0x3FFF · u16-LE session · u16-LE seq · u8 pktType · u8 XOR(bytes 0..6)
func UDPHeader(pktType uint8, payloadLen int, session, seq uint16) []byte {
	b := make([]byte, HeaderLen)
	binary.LittleEndian.PutUint16(b[0:], 0x8000|uint16(HeaderLen+payloadLen)&0x3FFF)
	binary.LittleEndian.PutUint16(b[2:], session)
	binary.LittleEndian.PutUint16(b[4:], seq)
	b[6] = pktType
	for _, x := range b[:7] {
		b[7] ^= x
	}
	return b
}

// RoutingHeader is the 12-byte header in front of every command DUML frame:
//
//	u16-LE ack = seq-8 · u16-LE seq · 00 00 00 00 · u8 cmdCounter · 01 · 00 (0x60 on drones) · 00
func RoutingHeader(seq uint16, cmdCounter uint8) []byte {
	b := make([]byte, RoutingLen)
	binary.LittleEndian.PutUint16(b[0:], seq-8)
	binary.LittleEndian.PutUint16(b[2:], seq)
	b[8] = cmdCounter
	b[9] = 0x01
	return b
}

// Header is a parsed transport header.
type Header struct {
	Length  int
	Session uint16
	Seq     uint16
	Type    uint8
	XOROK   bool
}

// ParseHeader decodes the first 8 bytes of a datagram.
func ParseHeader(b []byte) (Header, bool) {
	if len(b) < HeaderLen {
		return Header{}, false
	}
	var x uint8
	for _, v := range b[:7] {
		x ^= v
	}
	return Header{
		Length:  int(binary.LittleEndian.Uint16(b[0:]) & 0x3FFF),
		Session: binary.LittleEndian.Uint16(b[2:]),
		Seq:     binary.LittleEndian.Uint16(b[4:]),
		Type:    b[6],
		XOROK:   x == b[7],
	}, true
}

func (h Header) String() string {
	return fmt.Sprintf("type=%02x session=%04x seq=%04x len=%d", h.Type, h.Session, h.Seq, h.Length)
}

// handshakeTemplate is the 40-byte SYN payload; bytes 0-1 are replaced by our base.
// Window 100, MTU 1472 (c0 05); the rest is replayed verbatim from a capture.
var handshakeTemplate = []byte{
	0x00, 0x00, 0x64, 0x00, 0x64, 0x00, 0xc0, 0x05, 0x14, 0x00,
	0x00, 0x64, 0x00, 0x00, 0x01, 0x90, 0x01, 0xc0, 0x05, 0x14,
	0x00, 0x00, 0x64, 0x00, 0x14, 0x00, 0x64, 0x00, 0xc0, 0x05,
	0x14, 0x00, 0x00, 0x64, 0x00, 0x01, 0x01, 0x04, 0x01, 0x02,
}

// HandshakePayload returns the SYN payload proposing base.
func HandshakePayload(base uint16) []byte {
	b := append([]byte(nil), handshakeTemplate...)
	binary.LittleEndian.PutUint16(b, base)
	return b
}

// AckPayload is the 26-byte pktType-0x04 body: three [u16 v][u16 v][u32 0] groups
// (video, download, control) and a trailing u16 0.
func AckPayload(video, download, base uint16) []byte {
	b := make([]byte, 26)
	for i, v := range []uint16{video, download, base} {
		binary.LittleEndian.PutUint16(b[i*8:], v)
		binary.LittleEndian.PutUint16(b[i*8+2:], v)
	}
	return b
}
