package h264

import (
	"bytes"
	"encoding/hex"
	"testing"
)

// The A5P's preview SPS and PPS (1280×720, High profile), from our own capture.
var (
	camSPS = mustHex("67640020acb402802dd3501010106d0a1350")
	camPPS = mustHex("68ee06f2c0")
)

func mustHex(s string) []byte {
	b, err := hex.DecodeString(s)
	if err != nil {
		panic(err)
	}
	return b
}

func sc(nals ...[]byte) []byte {
	var b []byte
	for _, n := range nals {
		b = append(b, 0, 0, 0, 1)
		b = append(b, n...)
	}
	return b
}

func TestPictureSize(t *testing.T) {
	w, h, ok := PictureSize(camSPS)
	if !ok || w != 1280 || h != 720 {
		t.Errorf("PictureSize = %d×%d %v, want 1280×720", w, h, ok)
	}
	for _, bad := range [][]byte{nil, camPPS, camSPS[:4]} {
		if _, _, ok := PictureSize(bad); ok {
			t.Errorf("PictureSize(% x) ok", bad)
		}
	}
}

// The camera's access unit after its media header: parameter sets on keyframes, the
// slice, then an SEI and a delimiter (docs/PROTOCOL.md §4.10).
func TestDecodableDropsSEIAndAUD(t *testing.T) {
	idr := []byte{0x65, 0x88, 0x80, 0x00, 0x00, 0x03, 0x01}
	sei := []byte{0x06, 0x00, 0x01, 0xc0, 0x80}
	aud := []byte{0x09, 0xf0}
	meta := []byte{0xff, 0x01, 0x02}
	au := append(sc(meta, camSPS, camPPS, idr, sei), 0, 0, 1, 0x09, 0xf0)
	got := Decodable(au)
	if len(got) != 3 || !bytes.Equal(got[0], camSPS) || !bytes.Equal(got[1], camPPS) || !bytes.Equal(got[2], idr) {
		t.Fatalf("Decodable = % x", got)
	}
	if !Keyframe(au) || Keyframe(sc([]byte{0x41, 0x9a}, sei, aud)) {
		t.Error("Keyframe wrong")
	}
	if want := sc(camSPS, camPPS, idr); !bytes.Equal(Clean(au), want) {
		t.Errorf("Clean = % x, want % x", Clean(au), want)
	}
	if !bytes.Equal(Find(au, TypePPS), camPPS) || Find(au, TypeSlice) != nil {
		t.Error("Find wrong")
	}
}

func TestNALsEdges(t *testing.T) {
	if n := NALs(nil); len(n) != 0 {
		t.Errorf("NALs(nil) = %v", n)
	}
	// 3-byte start codes, junk before the first, an empty unit, trailing zeros.
	got := NALs([]byte{0xaa, 0, 0, 1, 0x41, 0x01, 0, 0, 1, 0, 0, 1, 0x68, 0x02, 0, 0})
	if len(got) != 2 || !bytes.Equal(got[0], []byte{0x41, 0x01}) || !bytes.Equal(got[1], []byte{0x68, 0x02}) {
		t.Errorf("NALs = % x", got)
	}
	if Type(nil) != -1 || Type([]byte{0xff}) != -1 || Type([]byte{0x67}) != TypeSPS {
		t.Error("Type wrong")
	}
}
