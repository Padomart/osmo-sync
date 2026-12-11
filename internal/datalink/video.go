package datalink

import (
	"encoding/binary"
	"time"

	"github.com/Padomart/osmo-sync/internal/h264"
)

// Live preview (docs/PROTOCOL.md §4.10).
const (
	TypeVideo uint8 = 0x02 // live preview fragments, camera to us

	FragmentHeaderLen = 12 // after the udp hdr of every 0x02 packet
	MediaHeaderLen    = 16 // at the start of every frame, before its access unit
	MaxFrameLen       = 4 << 20
)

// Fragment is one 0x02 packet: a piece of one preview frame.
type Fragment struct {
	FrameID uint8 // +1 per frame, wraps
	Count   int   // fragments of the frame
	Index   int   // from 0
	Data    []byte
}

// ParseFragment reads a 0x02 datagram (udp hdr included).
func ParseFragment(raw []byte) (Fragment, bool) {
	const h = HeaderLen
	if len(raw) < h+FragmentHeaderLen || raw[6] != TypeVideo {
		return Fragment{}, false
	}
	v := binary.LittleEndian.Uint16(raw[h+9:])
	f := Fragment{FrameID: raw[h+8], Count: int(v & 0x7f), Index: int(v >> 7 & 0x3f), Data: raw[h+FragmentHeaderLen:]}
	return f, f.Count > 0 && f.Index < f.Count
}

// VideoFrame is one complete preview frame.
type VideoFrame struct {
	ID uint8
	// Timestamp is the camera's clock for the frame, in milliseconds. It counts from
	// the start of the stream and restarts at 0 when the camera changes mode.
	Timestamp uint32
	// AU is the H.264 access unit in Annex B form, as the camera sent it: still with
	// its SEI and delimiter (h264.Decodable drops them).
	AU        []byte
	Keyframe  bool // an IDR with its SPS and PPS
	Fragments int
	// First and Last are when the frame's first and last fragments arrived.
	First, Last time.Time
	// Decodable is false for frames that follow a lost one up to the next keyframe,
	// and for frames before the first keyframe: a P-frame needs the frames before it.
	Decodable bool
}

// Assembler puts 0x02 fragments together into frames, in order. A fragment of
// another frame ends the frame being assembled: if it is still incomplete it is
// dropped, never continued, and the frames after it are marked not decodable until
// the next keyframe. So are frames after a frame id that was skipped entirely.
type Assembler struct {
	active   bool
	id       uint8
	parts    [][]byte
	have     int
	first    time.Time
	last     time.Time
	prevID   uint8
	havePrev bool
	synced   bool // a keyframe arrived since the last loss

	// Lost counts frames that were started but never completed, or that failed the
	// media-header check, plus frame ids skipped entirely.
	Lost int
}

// lateWindow: a fragment up to this many frame ids behind is a late piece of an
// earlier frame; further back, the ids jumped.
const lateWindow = 4

// Add takes one received datagram and returns the frame it completes, if any.
// Datagrams other than 0x02 fragments are ignored.
func (a *Assembler) Add(at time.Time, raw []byte) (VideoFrame, bool) {
	f, ok := ParseFragment(raw)
	if !ok {
		return VideoFrame{}, false
	}
	if a.havePrev {
		switch d := int8(f.FrameID - a.prevID); {
		case d < -lateWindow:
			// Too far back to be late: the ids jumped (a pause of 128 frames or
			// more wraps the 8-bit id). Start over from this frame.
			if a.active {
				a.lose()
			}
			a.Lost++
			a.synced = false
		case d < 0:
			return VideoFrame{}, false // a late piece of an earlier frame
		case d == 0:
			if !a.active {
				return VideoFrame{}, false // a late piece of a frame already ended
			}
			if f.Count != len(a.parts) {
				a.lose()
				return VideoFrame{}, false
			}
		default:
			if a.active {
				a.lose()
			}
			if d > 1 { // whole frames never seen
				a.Lost += int(d) - 1
				a.synced = false
			}
		}
	}
	if !a.active {
		a.active, a.id, a.parts, a.have, a.first = true, f.FrameID, make([][]byte, f.Count), 0, at
		a.prevID, a.havePrev = f.FrameID, true
	}
	if a.parts[f.Index] == nil {
		a.parts[f.Index] = f.Data
		a.have++
	}
	a.last = at
	if a.have < len(a.parts) {
		return VideoFrame{}, false
	}
	a.active = false
	n := 0
	for _, p := range a.parts {
		n += len(p)
	}
	b := make([]byte, 0, n)
	for _, p := range a.parts {
		b = append(b, p...)
	}
	vf, ok := parseFrame(b)
	if !ok {
		a.Lost++
		a.synced = false
		return VideoFrame{}, false
	}
	vf.ID, vf.Fragments, vf.First, vf.Last = a.id, len(a.parts), a.first, a.last
	if vf.Keyframe {
		a.synced = true
	}
	vf.Decodable = a.synced
	return vf, true
}

func (a *Assembler) lose() {
	a.active = false
	a.Lost++
	a.synced = false
}

// parseFrame checks a reassembled frame's media header: 00 00 01 ff, the u32-LE
// length of the access unit that follows, four bytes of unknown meaning, and the
// u32-LE timestamp in milliseconds.
func parseFrame(b []byte) (VideoFrame, bool) {
	if len(b) < MediaHeaderLen || len(b) > MaxFrameLen || b[0] != 0 || b[1] != 0 || b[2] != 1 || b[3] != 0xff {
		return VideoFrame{}, false
	}
	if int(binary.LittleEndian.Uint32(b[4:])) != len(b)-MediaHeaderLen {
		return VideoFrame{}, false
	}
	au := b[MediaHeaderLen:]
	return VideoFrame{Timestamp: binary.LittleEndian.Uint32(b[12:]), AU: au, Keyframe: h264.Keyframe(au)}, true
}
