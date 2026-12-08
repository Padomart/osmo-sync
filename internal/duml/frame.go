package duml

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
)

const (
	// SOF is the start-of-frame byte. $SRC/duml/DjiMessage.kt:39.
	SOF = 0x55
	// Overhead is the frame size with an empty payload: 11 header bytes + 2 CRC16 bytes.
	// $SRC/duml/DjiMessage.kt:40 (13 + payload.size).
	Overhead = 13
	// MaxFrameLen is the largest length the 10-bit length field can carry.
	// $SRC/net/DumlTransport.kt:352 (& 0x3FF).
	MaxFrameLen = 0x3FF
	// MaxPayload is the largest payload that fits in one frame.
	MaxPayload = MaxFrameLen - Overhead
	// Version is the protocol version in bits 10-15 of the length word. With L ≤ 255
	// this makes byte 2 = 0x04. $SRC/net/DumlTransport.kt:353, $SRC/duml/DjiMessage.kt:41.
	Version = 1
)

// Decode errors.
var (
	ErrShort     = errors.New("duml: frame shorter than 13 bytes")
	ErrSOF       = errors.New("duml: bad start-of-frame byte")
	ErrVersion   = errors.New("duml: unsupported version")
	ErrLength    = errors.New("duml: length field does not match frame size")
	ErrHeaderCRC = errors.New("duml: header CRC8 mismatch")
	ErrCRC       = errors.New("duml: frame CRC16 mismatch")
	ErrTooLong   = errors.New("duml: payload too long for one frame")
)

// Frame is one decoded DUML message.
type Frame struct {
	Sender   uint8
	Receiver uint8
	Seq      uint16 // message id; the peer echoes it in its response
	Flags    uint8  // FlagRequest, FlagResponse, ...
	CmdSet   uint8
	CmdID    uint8
	Payload  []byte
}

// Len is the encoded size of the frame.
func (f Frame) Len() int { return Overhead + len(f.Payload) }

// Encode serialises the frame, computing both CRCs. Unlike the reference
// (DjiMessage.kt:40-41, which writes the length as u8 and byte 2 as 0x04) it
// encodes the full 10-bit length, so frames over 255 bytes are valid too.
func (f Frame) Encode() ([]byte, error) {
	if len(f.Payload) > MaxPayload {
		return nil, ErrTooLong
	}
	n := f.Len()
	b := make([]byte, n)
	b[0] = SOF
	binary.LittleEndian.PutUint16(b[1:3], uint16(n)|Version<<10)
	b[3] = CRC8(b[0:3])
	b[4] = f.Sender
	b[5] = f.Receiver
	binary.LittleEndian.PutUint16(b[6:8], f.Seq)
	b[8] = f.Flags
	b[9] = f.CmdSet
	b[10] = f.CmdID
	copy(b[11:], f.Payload)
	binary.LittleEndian.PutUint16(b[n-2:], CRC16(b[:n-2]))
	return b, nil
}

// MustEncode is Encode for frames whose payload is known to fit.
func (f Frame) MustEncode() []byte {
	b, err := f.Encode()
	if err != nil {
		panic(err)
	}
	return b
}

// headerLen validates the fixed header at b[0:4] and returns the declared frame length.
func headerLen(b []byte) (int, error) {
	if len(b) < Overhead {
		return 0, ErrShort
	}
	if b[0] != SOF {
		return 0, ErrSOF
	}
	w := binary.LittleEndian.Uint16(b[1:3])
	if w>>10 != Version {
		return 0, ErrVersion
	}
	n := int(w & MaxFrameLen)
	if n < Overhead {
		return 0, ErrLength
	}
	if CRC8(b[0:3]) != b[3] {
		return 0, ErrHeaderCRC
	}
	return n, nil
}

// Decode parses exactly one frame occupying all of b, verifying both CRCs.
// The returned payload is a copy.
func Decode(b []byte) (Frame, error) {
	n, err := headerLen(b)
	if err != nil {
		return Frame{}, err
	}
	if n != len(b) {
		return Frame{}, fmt.Errorf("%w: header says %d, have %d", ErrLength, n, len(b))
	}
	if CRC16(b[:n-2]) != binary.LittleEndian.Uint16(b[n-2:]) {
		return Frame{}, ErrCRC
	}
	return Frame{
		Sender:   b[4],
		Receiver: b[5],
		Seq:      binary.LittleEndian.Uint16(b[6:8]),
		Flags:    b[8],
		CmdSet:   b[9],
		CmdID:    b[10],
		Payload:  append([]byte(nil), b[11:n-2]...),
	}, nil
}

// Located is a frame found by Scan together with its byte offset in the input.
type Located struct {
	Offset int
	Raw    []byte // the frame's bytes, sliced from the input
	Frame
}

// Scan returns every CRC-valid frame in raw, in order.
//
// Like the reference scanFrames ($SRC/net/DumlTransport.kt:342-366) it advances one
// byte at a time, even past a match: the two CRCs make false positives practically
// impossible, and a frame nested inside another frame's payload (drone tunnels) is
// still found. For the Osmo cameras we talk to, frames do not nest.
func Scan(raw []byte) []Located {
	var out []Located
	for i := 0; i+Overhead <= len(raw); i++ {
		if raw[i] != SOF {
			continue
		}
		n, err := headerLen(raw[i:])
		if err != nil || i+n > len(raw) {
			continue
		}
		f, err := Decode(raw[i : i+n])
		if err != nil {
			continue
		}
		out = append(out, Located{Offset: i, Raw: raw[i : i+n], Frame: f})
	}
	return out
}

// Reply builds the response to a request frame: sender and receiver swapped, same
// seq, flags 0xC0, same CmdSet/CmdId. $SRC/ui/MainActivity.kt:2227-2232.
func (f Frame) Reply(payload []byte) Frame {
	return Frame{
		Sender:   f.Receiver,
		Receiver: f.Sender,
		Seq:      f.Seq,
		Flags:    FlagResponse,
		CmdSet:   f.CmdSet,
		CmdID:    f.CmdID,
		Payload:  payload,
	}
}

// Cmd returns "SS/II", the conventional CmdSet/CmdId notation.
func (f Frame) Cmd() string { return fmt.Sprintf("%02x/%02x", f.CmdSet, f.CmdID) }

// String is a one-line summary for logs. It prints the payload in full, so callers
// must redact sensitive payloads (Wi-Fi password) before logging.
func (f Frame) String() string {
	return fmt.Sprintf("%02x->%02x seq=%04x flags=%02x cmd=%s len=%d payload=%s",
		f.Sender, f.Receiver, f.Seq, f.Flags, f.Cmd(), len(f.Payload), hex.EncodeToString(f.Payload))
}
