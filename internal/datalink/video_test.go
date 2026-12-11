package datalink

import (
	"bytes"
	"encoding/binary"
	"testing"
	"time"
)

// frame builds a camera frame: media header, then an access unit (a keyframe has
// SPS, PPS and an IDR slice; the others a non-IDR slice), then SEI and delimiter.
func frame(ts uint32, key bool, size int) []byte {
	var au []byte
	if key {
		au = append(au, 0, 0, 0, 1, 0x67, 0x64, 0, 0x20, 0, 0, 0, 1, 0x68, 0xee, 0, 0, 0, 1, 0x65)
	} else {
		au = append(au, 0, 0, 0, 1, 0x41)
	}
	for len(au) < size {
		au = append(au, byte(len(au)|1))
	}
	au = append(au, 0, 0, 0, 1, 0x06, 0x00, 0x80, 0, 0, 0, 1, 0x09, 0xf0)
	h := make([]byte, MediaHeaderLen)
	copy(h, []byte{0, 0, 1, 0xff})
	binary.LittleEndian.PutUint32(h[4:], uint32(len(au)))
	binary.LittleEndian.PutUint32(h[8:], 0x00a61190)
	binary.LittleEndian.PutUint32(h[12:], ts)
	return append(h, au...)
}

// fragments cuts a frame into 0x02 datagrams of at most 1452 data bytes.
func fragments(id uint8, b []byte) [][]byte {
	const max = 1452
	n := (len(b) + max - 1) / max
	var out [][]byte
	for i := range n {
		part := b[i*max : min(len(b), (i+1)*max)]
		raw := make([]byte, HeaderLen+FragmentHeaderLen, HeaderLen+FragmentHeaderLen+len(part))
		raw[6] = TypeVideo
		raw[HeaderLen+8] = id
		binary.LittleEndian.PutUint16(raw[HeaderLen+9:], uint16(n)|uint16(i)<<7|0x2000)
		out = append(out, append(raw, part...))
	}
	return out
}

type got struct {
	id        uint8
	ts        uint32
	key, dec  bool
	fragments int
}

func feed(a *Assembler, dgs [][]byte) []got {
	var out []got
	t0 := time.Unix(1000, 0)
	for i, dg := range dgs {
		if vf, ok := a.Add(t0.Add(time.Duration(i)*time.Millisecond), dg); ok {
			out = append(out, got{vf.ID, vf.Timestamp, vf.Keyframe, vf.Decodable, vf.Fragments})
		}
	}
	return out
}

func TestAssemblerInOrder(t *testing.T) {
	var dgs [][]byte
	dgs = append(dgs, fragments(254, frame(0, false, 3000))...) // before the first keyframe
	dgs = append(dgs, fragments(255, frame(33, true, 20000))...)
	dgs = append(dgs, fragments(0, frame(67, false, 1000))...) // id wraps
	dgs = append(dgs, []byte{0x1a, 0x80, 0, 0, 0, 0, TypeData, 0})
	a := &Assembler{}
	res := feed(a, dgs)
	want := []got{{254, 0, false, false, 3}, {255, 33, true, true, 14}, {0, 67, false, true, 1}}
	if len(res) != len(want) {
		t.Fatalf("frames %+v, want %+v", res, want)
	}
	for i := range want {
		if res[i] != want[i] {
			t.Errorf("frame %d: %+v, want %+v", i, res[i], want[i])
		}
	}
	if a.Lost != 0 {
		t.Errorf("Lost = %d", a.Lost)
	}
}

func TestAssemblerAU(t *testing.T) {
	b := frame(1234, true, 5000)
	a := &Assembler{}
	var vf VideoFrame
	for _, dg := range fragments(7, b) {
		if f, ok := a.Add(time.Now(), dg); ok {
			vf = f
		}
	}
	if !bytes.Equal(vf.AU, b[MediaHeaderLen:]) || vf.Timestamp != 1234 || !vf.Keyframe {
		t.Errorf("frame: ts %d key %v, AU equal %v", vf.Timestamp, vf.Keyframe, bytes.Equal(vf.AU, b[MediaHeaderLen:]))
	}
}

// A lost fragment drops its frame, and the frames after it are not decodable until
// the next keyframe.
func TestAssemblerLossUntilKeyframe(t *testing.T) {
	var dgs [][]byte
	dgs = append(dgs, fragments(1, frame(0, true, 4000))...)
	f2 := fragments(2, frame(33, false, 4000))
	dgs = append(dgs, f2[0], f2[2]) // fragment 1 lost
	dgs = append(dgs, fragments(3, frame(67, false, 4000))...)
	dgs = append(dgs, f2[1]) // arrives late: ignored
	dgs = append(dgs, fragments(4, frame(100, false, 100))...)
	dgs = append(dgs, fragments(5, frame(133, true, 4000))...)
	dgs = append(dgs, fragments(6, frame(167, false, 100))...)
	a := &Assembler{}
	res := feed(a, dgs)
	var ids []uint8
	var dec []bool
	for _, r := range res {
		ids, dec = append(ids, r.id), append(dec, r.dec)
	}
	if string(ids) != string([]uint8{1, 3, 4, 5, 6}) || fmtBools(dec) != "TFFTT" {
		t.Errorf("ids %v decodable %s", ids, fmtBools(dec))
	}
	if a.Lost != 1 {
		t.Errorf("Lost = %d, want 1", a.Lost)
	}
}

func TestAssemblerSkippedFrames(t *testing.T) {
	var dgs [][]byte
	dgs = append(dgs, fragments(10, frame(0, true, 100))...)
	dgs = append(dgs, fragments(13, frame(100, false, 100))...) // 11 and 12 never seen
	dgs = append(dgs, fragments(14, frame(133, true, 100))...)
	a := &Assembler{}
	res := feed(a, dgs)
	if len(res) != 3 || !res[0].dec || res[1].dec || !res[2].dec || a.Lost != 2 {
		t.Errorf("frames %+v, Lost %d", res, a.Lost)
	}
}

// A pause of 128 frames or more wraps the 8-bit id "backwards": the assembler
// starts over instead of taking every later fragment for a late piece.
func TestAssemblerIDJump(t *testing.T) {
	var dgs [][]byte
	dgs = append(dgs, fragments(200, frame(0, true, 100))...)
	dgs = append(dgs, fragments(201, frame(33, false, 3000))...)
	dgs = append(dgs, fragments(199, frame(0, false, 100))...)    // late: dropped
	dgs = append(dgs, fragments(150, frame(5000, false, 100))...) // 51 behind 201: a jump
	dgs = append(dgs, fragments(151, frame(5033, true, 100))...)
	dgs = append(dgs, fragments(152, frame(5066, false, 100))...)
	a := &Assembler{}
	res := feed(a, dgs)
	if len(res) != 5 || res[2].id != 150 || res[2].dec || !res[3].dec || !res[4].dec || a.Lost != 1 {
		t.Errorf("frames %+v, Lost %d", res, a.Lost)
	}
}

func TestAssemblerBadMediaHeader(t *testing.T) {
	bad := frame(0, true, 100)
	binary.LittleEndian.PutUint32(bad[4:], 99) // wrong length
	var dgs [][]byte
	dgs = append(dgs, fragments(1, bad)...)
	dgs = append(dgs, fragments(2, frame(33, false, 100))...)
	noMagic := frame(67, true, 100)
	noMagic[3] = 0x65
	dgs = append(dgs, fragments(3, noMagic)...)
	a := &Assembler{}
	res := feed(a, dgs)
	if len(res) != 1 || res[0].id != 2 || res[0].dec || a.Lost != 2 {
		t.Errorf("frames %+v, Lost %d", res, a.Lost)
	}
}

func TestAssemblerDuplicateAndCountChange(t *testing.T) {
	f := fragments(1, frame(0, true, 4000))
	a := &Assembler{}
	res := feed(a, [][]byte{f[0], f[0], f[1], f[2]})
	if len(res) != 1 || res[0].fragments != 3 {
		t.Fatalf("frames %+v", res)
	}
	// The same id with another fragment count: the frame in progress is dropped.
	g := fragments(2, frame(33, false, 4000))
	h := fragments(2, frame(33, false, 100))
	res = feed(a, [][]byte{g[0], h[0], g[1], g[2]})
	if len(res) != 0 || a.Lost != 1 {
		t.Errorf("frames %+v, Lost %d", res, a.Lost)
	}
}

func TestParseFragment(t *testing.T) {
	for _, raw := range [][]byte{nil, make([]byte, HeaderLen+FragmentHeaderLen-1)} {
		if _, ok := ParseFragment(raw); ok {
			t.Errorf("ParseFragment(%d bytes) ok", len(raw))
		}
	}
	raw := fragments(9, frame(0, false, 3000))[1]
	f, ok := ParseFragment(raw)
	if !ok || f.FrameID != 9 || f.Count != 3 || f.Index != 1 {
		t.Errorf("ParseFragment = %+v %v", f, ok)
	}
	raw[HeaderLen+9], raw[HeaderLen+10] = 0x83, 0x01 // index 3 of 3
	if _, ok := ParseFragment(raw); ok {
		t.Error("index past count accepted")
	}
	raw[6] = TypeData
	if _, ok := ParseFragment(raw); ok {
		t.Error("type 0x01 accepted")
	}
}

func fmtBools(b []bool) string {
	s := ""
	for _, v := range b {
		if v {
			s += "T"
		} else {
			s += "F"
		}
	}
	return s
}

func TestParseLiveStatus(t *testing.T) {
	p := make([]byte, 60)
	p[0], p[2], p[3] = 0x81, 0x84, 0x40
	binary.LittleEndian.PutUint32(p[9:], 120000)
	binary.LittleEndian.PutUint16(p[13:], 3013)
	binary.LittleEndian.PutUint16(p[17:], 1274)
	binary.LittleEndian.PutUint16(p[29:], 12)
	p[57] = 0x05
	s, ok := ParseLiveStatus(p, time.Time{})
	if !ok || !s.Recording() || s.RecordState() != RecActive || s.Capturing() || !s.SavingPhoto() || s.FinishingVideo() ||
		!s.Playback || s.StorageMiB != 120000 || s.PhotosLeft != 3013 || s.RecordLeft != 1274 || s.Recorded != 12 || s.Mode != 5 {
		t.Errorf("ParseLiveStatus = %+v %v", s, ok)
	}
	if _, ok := ParseLiveStatus(p[:57], time.Time{}); ok {
		t.Error("short payload accepted")
	}
	p[0], p[2], p[3] = 0x09, 0x88, 0
	s, _ = ParseLiveStatus(p, time.Time{})
	if s.Recording() || !s.Capturing() || s.SavingPhoto() || !s.FinishingVideo() || s.Playback {
		t.Errorf("idle+capturing: %+v", s)
	}
}
