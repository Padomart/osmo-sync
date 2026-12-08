package datalink

import (
	"bytes"
	"encoding/hex"
	"testing"
)

// $TEST/java/dev/konraditurbe/osmosis/net/DumlTransportTest.kt:30-50.
func TestUDPHeader(t *testing.T) {
	h := UDPHeader(0x05, 40, 0x2965, 0x87C0)
	want := []byte{0x30, 0x80, 0x65, 0x29, 0xC0, 0x87, 0x05}
	if !bytes.Equal(h[:7], want) {
		t.Fatalf("header %x, want %x..", h, want)
	}
	var x byte
	for _, v := range h[:7] {
		x ^= v
	}
	if h[7] != x {
		t.Fatalf("xor byte %02x, want %02x", h[7], x)
	}
	p, ok := ParseHeader(h)
	if !ok || !p.XOROK || p.Length != 48 || p.Session != 0x2965 || p.Seq != 0x87C0 || p.Type != 5 {
		t.Fatalf("parse %+v", p)
	}
}

// DumlTransportTest.kt:55-80: ack trails our own seq by 8, wraps, byte 10 = 0 for cameras.
func TestRoutingHeader(t *testing.T) {
	r := RoutingHeader(0x1570, 3)
	if hex.EncodeToString(r) != "68157015000000000301"+"0000" {
		t.Fatalf("routing %x", r)
	}
	if r := RoutingHeader(0x0004, 0); r[0] != 0xFC || r[1] != 0xFF {
		t.Fatalf("ack did not wrap: %x", r)
	}
}

func TestHandshakePayload(t *testing.T) {
	p := HandshakePayload(0x1238)
	// DumlSession.kt:80-82 with the base in bytes 0-1.
	if hex.EncodeToString(p) != "381264006400c005140000640000019001c005140000640014006400c00514000064000101040102" || len(p) != 40 {
		t.Fatalf("handshake %x", p)
	}
	if HandshakePayload(1)[0] != 1 || handshakeTemplate[0] != 0 {
		t.Fatal("template mutated")
	}
}

func TestAckPayload(t *testing.T) {
	p := AckPayload(0x1111, 0x2233, 0x4448)
	want := "11111111" + "00000000" + "33223322" + "00000000" + "48444844" + "00000000" + "0000"
	if hex.EncodeToString(p) != want {
		t.Fatalf("ack %x\nwant %s", p, want)
	}
}
