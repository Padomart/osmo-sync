package debuglog

import (
	"bytes"
	"strings"
	"testing"

	"github.com/Padomart/osmo-sync/internal/duml"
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
