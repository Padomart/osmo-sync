package ble

import (
	"encoding/hex"
	"testing"

	"github.com/Padomart/osmo-sync/internal/duml"
)

// A real 0x0D/0x02 push from the user's Action 5 Pro over BLE (probe, 2026-12-08).
func TestDecodeBatteryA5P(t *testing.T) {
	raw, _ := hex.DecodeString("552f04630525a502000d0200d610000081feffff00000000000000001801005f00000000000020000000000001c705")
	f, err := duml.Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	if f.Sender != 0x05 || f.Receiver != 0x25 || f.Cmd() != "0d/02" || len(f.Payload) != 34 {
		t.Fatalf("frame %v", f)
	}
	b, ok := DecodeBattery(f.Payload)
	if !ok || b.MilliVolts != 4310 || b.MilliAmps != -383 || b.Percent != 95 {
		t.Fatalf("battery %+v", b)
	}
}
