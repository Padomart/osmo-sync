package datalink_test

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"testing"
	"time"

	"github.com/Padomart/osmo-sync/internal/ble"
	"github.com/Padomart/osmo-sync/internal/datalink"
	"github.com/Padomart/osmo-sync/internal/datalink/dltest"
	"github.com/Padomart/osmo-sync/internal/duml"
)

// Pushes captured from an Action 5 Pro during a live view (dlctl1), whole DUML
// frames: the camera's status, the battery's status, the camera's storage list.
const (
	captured80      = "55490493010245a5000280010280000154bf0000872b0000000000008e0700000000000000000000000000005f000001000000000000000000000000000000000000000001000077b0"
	capturedBattery = "552f046305026c0c000d0200460f00003ffeffff00000000000000005401003700000000000020040000000001c9e8"
	capturedDC      = "55350468010244a50002dc11120200000200000000000000000000000000000000010154bf0000872b0000000000008e0700005d54"
)

func capturedFrame(t *testing.T, h string) duml.Frame {
	t.Helper()
	b, err := hex.DecodeString(h)
	if err != nil {
		t.Fatal(err)
	}
	f, err := duml.Decode(b)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestCapturedLivePushes(t *testing.T) {
	f := capturedFrame(t, captured80)
	if f.Sender != duml.AddrCamera || f.Cmd() != "02/80" {
		t.Fatalf("status frame %s from %02x", f.Cmd(), f.Sender)
	}
	s, ok := datalink.ParseLiveStatus(f.Payload, time.Time{})
	if !ok || s.TotalMiB != 48980 || s.StorageMiB != 11143 || s.RecordLeft != 1934 || s.Mode != 0x01 || s.Recording() {
		t.Errorf("status %+v", s)
	}
	f = capturedFrame(t, capturedBattery)
	if f.Sender != duml.AddrBattery || f.Cmd() != "0d/02" || f.Flags != duml.FlagPush {
		t.Fatalf("battery frame %s from %02x flags %02x", f.Cmd(), f.Sender, f.Flags)
	}
	if !bytes.Equal(f.Payload, dltest.BatteryPayload) {
		t.Error("dltest.BatteryPayload is not the captured payload")
	}
	b, ok := ble.DecodeBattery(f.Payload)
	if !ok || b.Percent != 55 || b.MilliVolts != 3910 || b.MilliAmps != -449 {
		t.Errorf("battery %+v", b)
	}
	// 0x02/0xDC repeats 0x02/0x80's figures per storage (docs/PROTOCOL.md §4.7):
	// the record at @22 is the active one.
	f = capturedFrame(t, capturedDC)
	p := f.Payload
	if f.Cmd() != "02/dc" || len(p) != 4+2*18 || p[2] != 2 ||
		binary.LittleEndian.Uint32(p[22+2:]) != uint32(s.TotalMiB) || binary.LittleEndian.Uint32(p[22+6:]) != uint32(s.StorageMiB) ||
		binary.LittleEndian.Uint32(p[22+14:]) != uint32(s.RecordLeft) {
		t.Errorf("02/dc % x", p)
	}
}
