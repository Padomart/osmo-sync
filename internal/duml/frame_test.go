package duml

import (
	"bytes"
	"encoding/hex"
	"errors"
	"testing"

	"osmo-sync/internal/docframes"
)

func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatalf("bad hex %q: %v", s, err)
	}
	return b
}

// Every example frame in MEDIA_PROTOCOL.md must decode, re-encode byte-for-byte, and
// be found by Scan. This pins the length/version packing and both CRCs on real
// captures from several Osmo models.
func TestDocVectorsRoundTrip(t *testing.T) {
	if len(docframes.Vectors) != 39 {
		t.Fatalf("expected 39 doc vectors, have %d", len(docframes.Vectors))
	}
	for _, v := range docframes.Vectors {
		raw := v.Bytes()
		f, err := Decode(raw)
		if err != nil {
			t.Errorf("MP:%d %s: decode: %v", v.Line, v.Note, err)
			continue
		}
		enc, err := f.Encode()
		if err != nil {
			t.Errorf("MP:%d: encode: %v", v.Line, err)
			continue
		}
		if !bytes.Equal(enc, raw) {
			t.Errorf("MP:%d: re-encode mismatch\n got %x\nwant %x", v.Line, enc, raw)
		}
		found := Scan(raw)
		want := 1
		if v.Line == 1072 { // drone 0x51/0x01 tunnel: the outer frame carries a whole inner frame
			want = 2
		}
		if len(found) != want || found[0].Offset != 0 || !bytes.Equal(found[0].Raw, raw) {
			t.Errorf("MP:%d: Scan found %d frames, want %d", v.Line, len(found), want)
		}
	}
}

func vectorAt(t *testing.T, line int) []byte {
	t.Helper()
	b := docframes.At(line)
	if b == nil {
		t.Fatalf("no doc vector at MP:%d", line)
	}
	return b
}

// Field-level decode of specific captures.
func TestDecodeFields(t *testing.T) {
	cases := []struct {
		line int
		want Frame
	}{
		// MP:985 — BLE session open 0x00/0x2b [04 00] → 0xF0.
		{985, Frame{Sender: 0x02, Receiver: 0xF0, Seq: 0xCB1B, Flags: 0x40, CmdSet: 0x00, CmdID: 0x2B, Payload: []byte{0x04, 0x00}}},
		// MP:627 — enter playback 0x02/0x0c [01 01 00 01] → camera.
		{627, Frame{Sender: 0x02, Receiver: 0x01, Seq: 0xA000, Flags: 0x40, CmdSet: 0x02, CmdID: 0x0C, Payload: []byte{1, 1, 0, 1}}},
		// MP:699 — gimbal init 0x03/0xDA [05 ff ff ff ff].
		{699, Frame{Sender: 0x02, Receiver: 0x03, Seq: 0xA000, Flags: 0x40, CmdSet: 0x03, CmdID: 0xDA, Payload: []byte{5, 0xFF, 0xFF, 0xFF, 0xFF}}},
		// MP:740 — a cmd_type-4 frame to DM368 id 2 with an empty payload.
		{740, Frame{Sender: 0x02, Receiver: 0x48, Seq: 0xA000, Flags: 0x80, CmdSet: 0x00, CmdID: 0x00, Payload: []byte{}}},
		// MP:1025 — SSID query 0x07/0x07, empty payload.
		{1025, Frame{Sender: 0x02, Receiver: 0x07, Seq: 0xA000, Flags: 0x40, CmdSet: 0x07, CmdID: 0x07, Payload: []byte{}}},
	}
	for _, c := range cases {
		f, err := Decode(vectorAt(t, c.line))
		if err != nil {
			t.Fatalf("MP:%d: %v", c.line, err)
		}
		if f.Sender != c.want.Sender || f.Receiver != c.want.Receiver || f.Seq != c.want.Seq ||
			f.Flags != c.want.Flags || f.CmdSet != c.want.CmdSet || f.CmdID != c.want.CmdID ||
			!bytes.Equal(f.Payload, c.want.Payload) {
			t.Errorf("MP:%d:\n got %v\nwant %v", c.line, f, c.want)
		}
	}
}

// Frames captured from Mimo, pinned in $TEST/.../duml/SessionCommandsTest.kt:13-14.
func TestEncodeMatchesMimoCaptures(t *testing.T) {
	cases := []struct {
		f    Frame
		want string
	}{
		{Frame{Sender: AddrApp, Receiver: AddrSessionF0, Seq: 0xCB1B, Flags: FlagRequest, CmdSet: 0x00, CmdID: 0x2B, Payload: []byte{0x04, 0x00}},
			"550f04a202f01bcb40002b04009ab9"},
		{Frame{Sender: AddrApp, Receiver: AddrSession1C, Seq: 0xCB1D, Flags: FlagRequest, CmdSet: 0x53, CmdID: 0x10, Payload: []byte{0, 0, 0, 0}},
			"55110492021c1dcb4053100000000089" + "4a"},
	}
	for _, c := range cases {
		want := mustHex(t, c.want)
		if got := c.f.MustEncode(); !bytes.Equal(got, want) {
			t.Errorf("encode %v\n got %x\nwant %x", c.f, got, want)
		}
	}
}

// The pairing frame: 51 bytes, payload = PackString(identifier) + PackString("osmo").
// DjiCrcTest.kt:124-142 and MP:995.
func TestPairingFrame(t *testing.T) {
	raw := vectorAt(t, 995)
	if len(raw) != 51 {
		t.Fatalf("pair frame is %d bytes, want 51", len(raw))
	}
	f, err := Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	if f.Receiver != AddrWiFi || f.CmdSet != 0x07 || f.CmdID != 0x45 {
		t.Fatalf("unexpected header: %v", f)
	}
	id, rest, err := ReadPackString(f.Payload)
	if err != nil {
		t.Fatal(err)
	}
	pin, rest, err := ReadPackString(rest)
	if err != nil {
		t.Fatal(err)
	}
	if id != "284ae5b8d76b3375a04a6417ad71bea3" || pin != "osmo" || len(rest) != 0 {
		t.Fatalf("id=%q pin=%q rest=%x", id, pin, rest)
	}

	// Building it ourselves reproduces the capture.
	a, _ := PackString(id)
	b, _ := PackString(pin)
	g := Frame{Sender: AddrApp, Receiver: AddrWiFi, Seq: f.Seq, Flags: FlagRequest, CmdSet: 0x07, CmdID: 0x45, Payload: append(a, b...)}
	if !bytes.Equal(g.MustEncode(), raw) {
		t.Fatalf("rebuilt pair frame differs:\n got %x\nwant %x", g.MustEncode(), raw)
	}
}

// Frames over 255 bytes use bits 8-9 of the length word, so byte 2 becomes 0x05..0x07
// ($SRC/net/DumlTransport.kt:342-356, DumlTransportTest "a frame over 255 bytes").
func TestLongFrame(t *testing.T) {
	for _, n := range []int{242, 243, 300, 600, 900, MaxPayload} {
		f := Frame{Sender: AddrCamera, Receiver: AddrApp, Seq: 7, Flags: FlagPush, CmdSet: 0x00, CmdID: 0x27, Payload: ramp(n)}
		raw, err := f.Encode()
		if err != nil {
			t.Fatalf("n=%d: %v", n, err)
		}
		L := Overhead + n
		if raw[1] != byte(L) || raw[2] != byte(L>>8)|0x04 {
			t.Errorf("n=%d: length bytes %02x %02x, want %02x %02x", n, raw[1], raw[2], byte(L), byte(L>>8)|0x04)
		}
		g, err := Decode(raw)
		if err != nil || !bytes.Equal(g.Payload, f.Payload) {
			t.Errorf("n=%d: round trip failed: %v", n, err)
		}
		if s := Scan(raw); len(s) != 1 {
			t.Errorf("n=%d: Scan found %d frames", n, len(s))
		}
	}
	if _, err := (Frame{Payload: make([]byte, MaxPayload+1)}).Encode(); !errors.Is(err, ErrTooLong) {
		t.Errorf("oversized payload: err = %v, want ErrTooLong", err)
	}
}

// Any single-bit flip must make the frame undecodable (CRC16 catches every single-bit
// error) and invisible to Scan — DumlTransportTest "scanFrames finds a frame and verifies both CRCs".
func TestSingleBitCorruptionRejected(t *testing.T) {
	raw := vectorAt(t, 149)
	for i := range raw {
		for bit := 0; bit < 8; bit++ {
			c := append([]byte(nil), raw...)
			c[i] ^= 1 << bit
			if _, err := Decode(c); err == nil {
				t.Fatalf("flip byte %d bit %d: decoded without error", i, bit)
			}
			for _, l := range Scan(c) {
				if l.Offset == 0 {
					t.Fatalf("flip byte %d bit %d: Scan still found the frame", i, bit)
				}
			}
		}
	}
}

func TestDecodeErrors(t *testing.T) {
	good := vectorAt(t, 985)
	mut := func(f func(b []byte) []byte) []byte { return f(append([]byte(nil), good...)) }
	cases := []struct {
		name string
		in   []byte
		want error
	}{
		{"short", good[:12], ErrShort},
		{"sof", mut(func(b []byte) []byte { b[0] = 0x56; return b }), ErrSOF},
		{"version", mut(func(b []byte) []byte { b[2] = 0x08; return b }), ErrVersion},
		{"truncated", good[:len(good)-1], ErrLength},
		{"trailing", append(append([]byte(nil), good...), 0), ErrLength},
		{"header crc", mut(func(b []byte) []byte { b[3] ^= 0xFF; return b }), ErrHeaderCRC},
		{"crc", mut(func(b []byte) []byte { b[len(b)-1] ^= 0xFF; return b }), ErrCRC},
	}
	for _, c := range cases {
		if _, err := Decode(c.in); !errors.Is(err, c.want) {
			t.Errorf("%s: err = %v, want %v", c.name, err, c.want)
		}
	}
}

// A UDP datagram is 20 header bytes followed by one or more frames; a BLE
// notification may carry several. Scan must find them all, skip junk, and ignore a
// truncated tail.
func TestScanStream(t *testing.T) {
	a := vectorAt(t, 985)
	b := vectorAt(t, 627)
	c := vectorAt(t, 149)
	junk := []byte{0x80, 0x1C, 0x65, 0x29, 0xC0, 0x87, 0x05, 0x00, 0x55, 0x55, 0x00}
	stream := bytes.Join([][]byte{junk, a, b, {0x55, 0x0f}, c, c[:20]}, nil)
	got := Scan(stream)
	if len(got) != 3 {
		t.Fatalf("Scan found %d frames, want 3", len(got))
	}
	for i, want := range [][]byte{a, b, c} {
		if !bytes.Equal(got[i].Raw, want) {
			t.Errorf("frame %d: got %x want %x", i, got[i].Raw, want)
		}
	}
	if got[0].Offset != len(junk) {
		t.Errorf("first offset %d, want %d", got[0].Offset, len(junk))
	}
}

// Auto-response to a camera request: swapped addresses, same seq, flags 0xC0.
// $SRC/ui/MainActivity.kt:2227-2232.
func TestReply(t *testing.T) {
	req := Frame{Sender: AddrWiFi, Receiver: AddrApp, Seq: 0x1234, Flags: FlagRequest, CmdSet: 0x07, CmdID: 0x46, Payload: []byte{1}}
	r := req.Reply(req.Payload)
	if r.Sender != AddrApp || r.Receiver != AddrWiFi || r.Seq != 0x1234 || r.Flags != FlagResponse ||
		r.CmdSet != 0x07 || r.CmdID != 0x46 || !bytes.Equal(r.Payload, []byte{1}) {
		t.Fatalf("bad reply: %v", r)
	}
}

func TestPackString(t *testing.T) {
	b, err := PackString("osmo")
	if err != nil || !bytes.Equal(b, []byte{4, 'o', 's', 'm', 'o'}) {
		t.Fatalf("PackString(osmo) = %x, %v", b, err)
	}
	if b, _ := PackString(""); !bytes.Equal(b, []byte{0}) {
		t.Fatalf("PackString(\"\") = %x", b)
	}
	if _, err := PackString(string(make([]byte, 256))); !errors.Is(err, ErrPackString) {
		t.Fatalf("256-byte string: err = %v", err)
	}
	s, rest, err := ReadPackString([]byte{2, 'h', 'i', 9})
	if err != nil || s != "hi" || !bytes.Equal(rest, []byte{9}) {
		t.Fatalf("ReadPackString = %q %x %v", s, rest, err)
	}
	if _, _, err := ReadPackString([]byte{5, 'a'}); !errors.Is(err, ErrPackString) {
		t.Fatalf("truncated: err = %v", err)
	}
	if _, _, err := ReadPackString(nil); !errors.Is(err, ErrPackString) {
		t.Fatalf("empty: err = %v", err)
	}
}

func TestAddr(t *testing.T) {
	// SessionCommandsTest.kt: 0xF0 = type 0x10 id 7; 0x1C = type 0x1C id 0; MP:32-44.
	cases := []struct{ id, typ, want uint8 }{
		{7, 0x10, AddrSessionF0}, {0, 0x1C, AddrSession1C}, {1, 0x08, AddrDM368}, {2, 0x08, AddrDM368ID2},
		{0, 0x02, AddrApp}, {0, 0x01, AddrCamera}, {0, 0x07, AddrWiFi}, {0, 0x03, AddrGimbal},
	}
	for _, c := range cases {
		if got := Addr(c.id, c.typ); got != c.want {
			t.Errorf("Addr(%d,%#x) = %#02x, want %#02x", c.id, c.typ, got, c.want)
		}
	}
}

// A frame nested in another frame's payload (drone 0x51/0x01 tunnel carrying 0x51/0x02, MP:1072) is
// still found, because Scan advances one byte at a time like the reference
// scanFrames ($SRC/net/DumlTransport.kt:339-347).
func TestScanFindsNestedFrame(t *testing.T) {
	got := Scan(vectorAt(t, 1072))
	if len(got) != 2 {
		t.Fatalf("found %d frames, want 2", len(got))
	}
	outer, inner := got[0], got[1]
	if outer.Cmd() != "51/01" || inner.Cmd() != "51/02" {
		t.Fatalf("outer %s inner %s, want 51/01 wrapping 51/02", outer.Cmd(), inner.Cmd())
	}
	if inner.Offset <= outer.Offset || inner.Offset+len(inner.Raw) > len(outer.Raw) {
		t.Fatalf("inner frame at %d (len %d) is not inside the outer frame (len %d)", inner.Offset, len(inner.Raw), len(outer.Raw))
	}
	if !bytes.Contains(outer.Payload, inner.Raw) {
		t.Fatalf("inner frame bytes are not in the outer payload")
	}
}
