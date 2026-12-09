package debuglog

import (
	"bytes"
	"strings"
	"testing"

	"github.com/Padomart/osmo-sync/internal/duml"
	"github.com/Padomart/osmo-sync/internal/rsdk"
)

func TestPasswordNeverLogged(t *testing.T) {
	const pass = "s3cretPass!"
	ssid, _ := duml.PackString("OsmoAction5Pro-ABCD")
	pw, _ := duml.PackString(pass)
	// Camera's response to 0x07/0x0e: [status][PackString(password)].
	resp := duml.Frame{Sender: duml.AddrWiFi, Receiver: duml.AddrApp, Seq: 0x800E, Flags: duml.FlagResponse,
		CmdSet: 0x07, CmdID: 0x0E, Payload: append([]byte{0}, pw...)}.MustEncode()
	// Our ConnectToWiFi fallback carries it too.
	conn := duml.Frame{Sender: duml.AddrApp, Receiver: duml.AddrWiFi, Seq: 0x8C19, Flags: duml.FlagRequest,
		CmdSet: 0x07, CmdID: 0x47, Payload: append(ssid, pw...)}.MustEncode()

	var buf bytes.Buffer
	l := New(&buf)
	l.Bytes("BLE<", "fff4", resp)
	l.Bytes("BLE>", "fff5", conn)
	l.Bytes("BLE<", "fff4", append(append([]byte{}, conn...), resp...)) // two in one buffer
	out := buf.String()
	if strings.Contains(out, pass) {
		t.Fatalf("password in clear:\n%s", out)
	}
	// Also not as hex.
	if strings.Contains(strings.ReplaceAll(out, " ", ""), "7333637265745061737321") {
		t.Fatalf("password as hex:\n%s", out)
	}
	if !strings.Contains(out, "cmd=07/0e") || !strings.Contains(out, "<redacted>") {
		t.Fatalf("redacted frame not described:\n%s", out)
	}
}

func TestBytesDecodesFrames(t *testing.T) {
	var buf bytes.Buffer
	New(&buf).Bytes("BLE>", "fff5", sessionOpenCapture)
	out := buf.String()
	for _, want := range []string{"BLE> fff5 len=15", "55 0f 04 a2 02 f0", "DUML 02->f0 seq=cb1b flags=40 cmd=00/2b len=2 payload=0400"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

func TestNilLoggerIsNoop(t *testing.T) {
	var l *Logger
	l.Eventf("x")
	l.Bytes("BLE<", "fff4", []byte{1})
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
}

// sessionOpenCapture is 0x00/0x2b [04 00] → 0xF0 as captured from DJI Mimo.
var sessionOpenCapture = []byte{0x55, 0x0f, 0x04, 0xa2, 0x02, 0xf0, 0x1b, 0xcb, 0x40, 0x00, 0x2b, 0x04, 0x00, 0x9a, 0xb9}

// The remote's device id and MAC never reach the log, in the dump or the decode.
func TestRSDKIdentityMasked(t *testing.T) {
	id := rsdk.Identity{DeviceID: 0xA1B2C3D4, MAC: [6]byte{0x02, 0xE5, 0xF6, 0x17, 0x28, 0x39}}
	req, _ := rsdk.Frame{CmdType: rsdk.CmdWaitResult, Seq: 1, CmdSet: 0x00, CmdID: 0x19, Payload: rsdk.ConnectionRequest(id, 1, 77)}.Encode()
	ack, _ := rsdk.Frame{CmdType: rsdk.AckNoResponse, Seq: 2, CmdSet: 0x00, CmdID: 0x19, Payload: rsdk.ConnectionAck(id)}.Encode()
	sub, _ := rsdk.Frame{CmdType: rsdk.CmdNoResponse, Seq: 3, CmdSet: 0x1D, CmdID: 0x05, Payload: rsdk.Subscribe()}.Encode()
	var buf bytes.Buffer
	l := New(&buf)
	l.RSDK("BLE>", "fff5", req)
	l.RSDK("BLE>", "fff5", ack)
	l.RSDK("BLE>", "fff5", sub)
	out := buf.String()
	flat := strings.ReplaceAll(strings.ReplaceAll(out, " ", ""), "\n", "")
	for _, secret := range []string{"d4c3b2a1", "02e5f6172839", "a1b2c3d4"} {
		if strings.Contains(flat, secret) {
			t.Errorf("%s in the log:\n%s", secret, out)
		}
	}
	for _, want := range []string{"R-SDK 00/19 type=02", "payload=xxxxxxxx06xxxx", "R-SDK 1d/05 type=00 seq=0003 len=6 payload=031400000000"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
}
