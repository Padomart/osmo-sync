package ble

import (
	"bytes"
	"testing"

	"github.com/Padomart/osmo-sync/internal/duml"
	"github.com/Padomart/osmo-sync/internal/safety"
)

func TestSessionOpen(t *testing.T) {
	f := SessionOpen()
	raw := f.MustEncode()
	// Same header/payload as the Mimo capture, only the message id differs
	// (Mimo used 0xcb1b, we use 0x802b).
	want := sessionOpenCapture
	if !bytes.Equal(raw[4:6], want[4:6]) || !bytes.Equal(raw[8:13], want[8:13]) {
		t.Fatalf("got %x, capture %x", raw, want)
	}
	if raw[6] != 0x2B || raw[7] != 0x80 {
		t.Fatalf("msg id bytes %02x %02x, want 2b 80", raw[6], raw[7])
	}
	if err := (safety.Policy{}).CheckRaw(safety.BLE, raw); err != nil {
		t.Fatal(err)
	}
}

func TestAppDeviceInfoAllowedAsReply(t *testing.T) {
	req := duml.Frame{Sender: duml.AddrDM368ID2, Receiver: duml.AddrApp, Seq: 5, Flags: duml.FlagRequest, CmdSet: 0x00, CmdID: 0x81}
	if err := (safety.Policy{}).Check(safety.BLE, req.Reply(AppDeviceInfo())); err != nil {
		t.Fatal(err)
	}
	b := AppDeviceInfo()
	if len(b) != 62 || string(b[1:4]) != "APP" || b[41] != 2 || b[50] != 2 || b[51] != 8 {
		t.Fatalf("bad device info %x", b)
	}
}

// sessionOpenCapture is 0x00/0x2b [04 00] → 0xF0 as captured from DJI Mimo.
var sessionOpenCapture = []byte{0x55, 0x0f, 0x04, 0xa2, 0x02, 0xf0, 0x1b, 0xcb, 0x40, 0x00, 0x2b, 0x04, 0x00, 0x9a, 0xb9}
