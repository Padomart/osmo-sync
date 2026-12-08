// Package manifest reassembles and decodes the camera's media list: the 0x00/0x27
// chunk stream answering a 0x00/0x26 query, and the CompositePack records in it.
//
// See docs/PROTOCOL.md §5.
package manifest

import (
	"encoding/binary"
	"fmt"
	"sort"
	"strings"

	"github.com/Padomart/osmo-sync/internal/duml"
)

// Sub-header subtypes, byte +1 of every 0x00/0x27 payload.
const (
	SubData  = 0x01
	SubState = 0x03
	SubStart = 0x04
)

const (
	subHeaderLen = 10
	lastChunk    = 0x1000 // u16 @+2 flag on the final data chunk
	countMax     = 512
)

// Frames walks raw bytes: a frame at 0x55 is taken whole and
// skipped by its length; anything else advances one byte. We additionally require both
// CRCs, so a 0x55 inside binary data cannot pass for a frame.
func Frames(raw []byte) []duml.Frame {
	var out []duml.Frame
	for _, l := range Walk(raw) {
		out = append(out, l.Frame)
	}
	return out
}

// Walk is Frames keeping each frame's raw bytes and offset.
func Walk(raw []byte) []duml.Located {
	var out []duml.Located
	for i := 0; i+duml.Overhead <= len(raw); {
		if raw[i] != duml.SOF {
			i++
			continue
		}
		n := int(binary.LittleEndian.Uint16(raw[i+1:]) & 0x3FF)
		if n < duml.Overhead || i+n > len(raw) {
			i++
			continue
		}
		f, err := duml.Decode(raw[i : i+n])
		if err != nil {
			i++
			continue
		}
		out = append(out, duml.Located{Offset: i, Raw: raw[i : i+n], Frame: f})
		i += n
	}
	return out
}

// IsList reports whether f is a list chunk: 0x00/0x27 with a 0x4A sub-header.
func IsList(f duml.Frame) bool {
	return f.CmdSet == 0x00 && f.CmdID == 0x27 && len(f.Payload) >= subHeaderLen && f.Payload[0] == 0x4A
}

// Bytes concatenates the data chunks answering request counter ctr (ctr < 0: any), in
// arrival order and without their 10-byte sub-headers.
func Bytes(frames []duml.Frame, ctr int) []byte {
	var out []byte
	for _, f := range frames {
		p := f.Payload
		if IsList(f) && len(p) > subHeaderLen && p[1] == SubData && (ctr < 0 || int(p[4]) == ctr) {
			out = append(out, p[subHeaderLen:]...)
		}
	}
	return out
}

// Answer is how far the camera got answering one query.
type Answer int

const (
	Silent    Answer = iota // nothing under this counter yet
	Waiting                 // only 4A 03 state frames
	Empty                   // a 4A 04 start and no data: store with nothing on it
	Streaming               // data, final chunk not in yet
	Done                    // the chunk flagged 0x1000 arrived
)

func (a Answer) String() string {
	return [...]string{"silent", "waiting", "empty", "streaming", "done"}[a]
}

// State reads the answer to ctr from frames.
func State(frames []duml.Frame, ctr int) Answer {
	var start, state, data, closed bool
	for _, f := range frames {
		p := f.Payload
		if !IsList(f) || int(p[4]) != ctr {
			continue
		}
		switch p[1] {
		case SubStart:
			start = true
		case SubState:
			state = true
		case SubData:
			data = true
			closed = closed || p[3]&0x10 != 0
		}
	}
	switch {
	case data && closed:
		return Done
	case data:
		return Streaming
	case start:
		return Empty
	case state:
		return Waiting
	}
	return Silent
}

// Census tallies list frames by counter and subtype, e.g. "ctr1={start=1} ctr2={data=17,state=1}".
// Census counts the list frames per counter and sub-type, for the log.
func Census(frames []duml.Frame) string {
	t := map[int]map[int]int{}
	for _, f := range frames {
		if IsList(f) {
			ctr, sub := int(f.Payload[4]), int(f.Payload[1])
			if t[ctr] == nil {
				t[ctr] = map[int]int{}
			}
			t[ctr][sub]++
		}
	}
	if len(t) == 0 {
		return "none"
	}
	name := map[int]string{SubStart: "start", SubData: "data", SubState: "state"}
	var ctrs []int
	for c := range t {
		ctrs = append(ctrs, c)
	}
	sort.Ints(ctrs)
	var parts []string
	for _, c := range ctrs {
		var subs []string
		for _, s := range []int{SubStart, SubData, SubState} {
			if n := t[c][s]; n > 0 {
				subs = append(subs, fmt.Sprintf("%s=%d", name[s], n))
			}
		}
		parts = append(parts, fmt.Sprintf("ctr%d={%s}", c, strings.Join(subs, ",")))
	}
	return strings.Join(parts, " ")
}

// HasEndMarker finds the `0c 01 0d` run that sits before the last record's name on a
// store's final page (Mimo's isPageLastFile).
func HasEndMarker(b []byte) bool {
	for i := 0; i+2 < len(b); i++ {
		if b[i] == 0x0C && b[i+1] == 0x01 && b[i+2] == 0x0D {
			return true
		}
	}
	return false
}

// Declared is the u32-LE record count at offset 0, -1 if too short. The Action 5 Pro
// writes 0 there.
func Declared(b []byte) int {
	if len(b) < 4 {
		return -1
	}
	return int(binary.LittleEndian.Uint32(b))
}

// SliceInfo is what one store's answer looked like on the wire.
type SliceInfo struct {
	Declared  int
	Records   int
	EndMarker bool
	Answer    Answer
}

// Incomplete: fewer records than a plausible declared count.
func (s SliceInfo) Incomplete() bool {
	return s.Declared >= 1 && s.Declared <= countMax && s.Records < s.Declared
}

// Merged is the whole-blob path: the reassembled chunks of
// every counter, unless the blob itself carries more intact media paths (an already
// assembled manifest, or a model that streams the list some other way).
func Merged(raw []byte) []byte {
	b := Bytes(Frames(raw), -1)
	if len(b) > 0 && CountPaths(b) >= CountPaths(raw) {
		return b
	}
	return raw
}
