// Package rsdk is the codec of DJI's R-SDK protocol: the framing that the Osmo
// cameras accept from Bluetooth remotes, used for the camera status and (in the
// control profile) for recording and mode changes. It is a different framing from
// DUML (package duml), on the same GATT characteristics. See docs/PROTOCOL.md §10.
//
//	0     SOF 0xAA
//	1-2   u16-LE: version<<10 | total length (10 bits); version 0
//	3     cmd type: bit 5 = response; bits 0-4 = whether a response is wanted
//	4     encryption, 0
//	5-7   reserved, 0
//	8-9   u16-LE sequence number
//	10-11 u16-LE CRC16 over bytes 0-9
//	12    command set
//	13    command id
//	14..  payload
//	+4    u32-LE CRC32 over everything before it
package rsdk

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// SOF is the first byte of every R-SDK frame (a DUML frame starts with 0x55).
const SOF = 0xAA

// Cmd types (byte 3).
const (
	CmdNoResponse  = 0x00 // a command; no response wanted
	CmdResponseOK  = 0x01 // a command; a response wanted, its absence is not an error
	CmdWaitResult  = 0x02 // a command; a response required
	AckNoResponse  = 0x20 // a response
	AckResponseOK  = 0x21 // a response that itself wants one
	cmdTypeRespBit = 0x20
)

// Overhead is the size of a frame with an empty payload.
const Overhead = 14 + 4

// MaxLen is the largest frame the 10-bit length field can describe.
const MaxLen = 0x3FF

// Frame is one decoded R-SDK frame.
type Frame struct {
	CmdType uint8
	Seq     uint16
	CmdSet  uint8
	CmdID   uint8
	Payload []byte
}

// Cmd is "1d/02"-style.
func (f Frame) Cmd() string { return fmt.Sprintf("%02x/%02x", f.CmdSet, f.CmdID) }

// IsResponse reports whether the frame answers a command.
func (f Frame) IsResponse() bool { return f.CmdType&cmdTypeRespBit != 0 }

func (f Frame) String() string {
	return fmt.Sprintf("R-SDK %s type=%02x seq=%04x len=%d payload=%x", f.Cmd(), f.CmdType, f.Seq, len(f.Payload), f.Payload)
}

// Encode builds the wire bytes.
func (f Frame) Encode() ([]byte, error) {
	n := Overhead + len(f.Payload)
	if n > MaxLen {
		return nil, fmt.Errorf("rsdk: frame of %d bytes is over the %d-byte limit", n, MaxLen)
	}
	b := make([]byte, n)
	b[0] = SOF
	binary.LittleEndian.PutUint16(b[1:3], uint16(n)) // version 0
	b[3] = f.CmdType
	binary.LittleEndian.PutUint16(b[8:10], f.Seq)
	binary.LittleEndian.PutUint16(b[10:12], CRC16(b[:10]))
	b[12], b[13] = f.CmdSet, f.CmdID
	copy(b[14:], f.Payload)
	binary.LittleEndian.PutUint32(b[n-4:], CRC32(b[:n-4]))
	return b, nil
}

// Errors from Decode.
var (
	ErrShort  = errors.New("rsdk: too short for a frame")
	ErrSOF    = errors.New("rsdk: no 0xAA start byte")
	ErrLength = errors.New("rsdk: length field does not match")
	ErrCRC16  = errors.New("rsdk: header CRC16 mismatch")
	ErrCRC32  = errors.New("rsdk: frame CRC32 mismatch")
)

// Decode parses raw as exactly one frame and checks both CRCs.
func Decode(raw []byte) (Frame, error) {
	if len(raw) < Overhead {
		return Frame{}, ErrShort
	}
	if raw[0] != SOF {
		return Frame{}, ErrSOF
	}
	if n := int(binary.LittleEndian.Uint16(raw[1:3]) & MaxLen); n != len(raw) {
		return Frame{}, fmt.Errorf("%w: header says %d bytes, got %d", ErrLength, n, len(raw))
	}
	if binary.LittleEndian.Uint16(raw[10:12]) != CRC16(raw[:10]) {
		return Frame{}, ErrCRC16
	}
	end := len(raw) - 4
	if binary.LittleEndian.Uint32(raw[end:]) != CRC32(raw[:end]) {
		return Frame{}, ErrCRC32
	}
	return Frame{
		CmdType: raw[3],
		Seq:     binary.LittleEndian.Uint16(raw[8:10]),
		CmdSet:  raw[12],
		CmdID:   raw[13],
		Payload: append([]byte(nil), raw[14:end]...),
	}, nil
}

// Located is a frame found in a buffer, with its offset and raw bytes.
type Located struct {
	Frame
	Offset int
	Raw    []byte
}

// Scan finds the valid frames in buf: a notification may carry one or more frames,
// or none (a DUML frame, or noise). Bytes that do not start a valid frame are skipped.
func Scan(buf []byte) []Located {
	var out []Located
	for i := 0; i+Overhead <= len(buf); {
		if buf[i] != SOF {
			i++
			continue
		}
		n := int(binary.LittleEndian.Uint16(buf[i+1:i+3]) & MaxLen)
		if n < Overhead || i+n > len(buf) {
			i++
			continue
		}
		f, err := Decode(buf[i : i+n])
		if err != nil {
			i++
			continue
		}
		out = append(out, Located{Frame: f, Offset: i, Raw: buf[i : i+n]})
		i += n
	}
	return out
}

// Assembler joins notifications into frames: the camera may split a frame across
// notifications when it is longer than the link allows in one.
type Assembler struct{ buf []byte }

// maxPending bounds the bytes kept while waiting for the rest of a frame.
const maxPending = 4 * MaxLen

// Add appends a notification and returns the complete frames now available, in
// order. Bytes before the first SOF that can no longer start a frame are dropped.
func (a *Assembler) Add(b []byte) []Located {
	a.buf = append(a.buf, b...)
	var out []Located
	for {
		i := indexSOF(a.buf)
		if i < 0 {
			a.buf = a.buf[:0]
			return out
		}
		a.buf = a.buf[i:]
		if len(a.buf) < 3 {
			return out
		}
		n := int(binary.LittleEndian.Uint16(a.buf[1:3]) & MaxLen)
		if n < Overhead {
			a.buf = a.buf[1:]
			continue
		}
		// The header CRC tells a real start from a stray 0xAA before the rest arrives.
		if len(a.buf) >= 12 && binary.LittleEndian.Uint16(a.buf[10:12]) != CRC16(a.buf[:10]) {
			a.buf = a.buf[1:]
			continue
		}
		if len(a.buf) < n {
			if len(a.buf) > maxPending {
				a.buf = a.buf[1:]
				continue
			}
			return out
		}
		raw := append([]byte(nil), a.buf[:n]...)
		f, err := Decode(raw)
		if err != nil {
			a.buf = a.buf[1:] // not a frame after all: look for the next SOF
			continue
		}
		out = append(out, Located{Frame: f, Raw: raw})
		a.buf = a.buf[n:]
	}
}

func indexSOF(b []byte) int {
	for i, c := range b {
		if c == SOF {
			return i
		}
	}
	return -1
}
