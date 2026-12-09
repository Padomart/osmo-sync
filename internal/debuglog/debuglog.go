// Package debuglog writes the --debug log: a timestamped trace of every BLE and
// UDP frame, with full hex dumps, plus connection events.
//
// Secrets are never written in clear: frames that carry the camera's Wi-Fi
// password are masked before they reach the file (see Redact).
package debuglog

import (
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/Padomart/osmo-sync/internal/duml"
	"github.com/Padomart/osmo-sync/internal/rsdk"
)

// Logger is safe for concurrent use. A nil *Logger discards everything, so
// callers never need to check whether --debug is on.
type Logger struct {
	mu   sync.Mutex
	w    io.Writer
	f    *os.File
	t0   time.Time
	path string
}

// Open creates (or truncates) path with mode 0600 and writes a header.
func Open(path string) (*Logger, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, err
	}
	l := &Logger{w: f, f: f, t0: time.Now(), path: path}
	l.Eventf("osmo-sync debug log, started %s", l.t0.Format(time.RFC3339Nano))
	return l, nil
}

// New writes to w; used by tests.
func New(w io.Writer) *Logger { return &Logger{w: w, t0: time.Now()} }

// Path is the log file path ("" for New).
func (l *Logger) Path() string {
	if l == nil {
		return ""
	}
	return l.path
}

// Close flushes and closes the file.
func (l *Logger) Close() error {
	if l == nil || l.f == nil {
		return nil
	}
	l.Eventf("log closed")
	return l.f.Close()
}

func (l *Logger) stamp() string {
	now := time.Now()
	return fmt.Sprintf("%s +%8.3fs", now.Format("15:04:05.000"), now.Sub(l.t0).Seconds())
}

// Eventf logs a free-form line. Never pass secrets here.
func (l *Logger) Eventf(format string, a ...any) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	fmt.Fprintf(l.w, "%s  %s\n", l.stamp(), fmt.Sprintf(format, a...))
}

// Bytes logs a raw buffer as it crossed the wire: dir is e.g. "BLE<" / "BLE>" /
// "UDP<" / "UDP>", where says which characteristic or socket. Every DUML frame
// found inside is decoded on the following lines. The hex dump of a buffer that
// contains a secret-bearing frame has that frame masked.
func (l *Logger) Bytes(dir, where string, raw []byte) {
	if l == nil {
		return
	}
	frames := duml.Scan(raw)
	masked := Redact(raw, frames)
	var b strings.Builder
	fmt.Fprintf(&b, "%s  %s %s len=%d\n", l.stamp(), dir, where, len(raw))
	for _, line := range strings.Split(strings.TrimRight(hex.Dump(masked), "\n"), "\n") {
		b.WriteString("        ")
		b.WriteString(line)
		b.WriteByte('\n')
	}
	for _, f := range frames {
		fmt.Fprintf(&b, "        @%d DUML %s\n", f.Offset, describe(f.Frame))
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	io.WriteString(l.w, b.String())
}

// Secret reports whether a frame may carry the Wi-Fi password:
//   - 0x07/0x0e GetWifiPassword (its response holds the password);
//   - 0x07/0x47 ConnectToWiFi (PackString(ssid)+PackString(password)).
func Secret(f duml.Frame) bool {
	return f.CmdSet == 0x07 && (f.CmdID == 0x0E || f.CmdID == 0x47)
}

// Redact returns a copy of raw where every secret-bearing frame's payload and
// CRC16 are replaced by 'x' bytes (the CRC is masked too: with a short password
// it would allow an offline guess). Headers stay readable.
func Redact(raw []byte, frames []duml.Located) []byte {
	out := append([]byte(nil), raw...)
	for _, f := range frames {
		if !Secret(f.Frame) {
			continue
		}
		for i := f.Offset + 11; i < f.Offset+len(f.Raw); i++ {
			out[i] = 'x'
		}
	}
	return out
}

func describe(f duml.Frame) string {
	if Secret(f) {
		return fmt.Sprintf("%02x->%02x seq=%04x flags=%02x cmd=%s len=%d payload=<redacted>",
			f.Sender, f.Receiver, f.Seq, f.Flags, f.Cmd(), len(f.Payload))
	}
	return f.String()
}

// RSDK logs a buffer that carries R-SDK frames (docs/PROTOCOL.md §10), like Bytes.
// Fields that identify this computer are masked in the dump and the decode: the
// device id in every connection frame and in the control commands we send, and the
// MAC in every connection request (with the CRC32 that covers them).
func (l *Logger) RSDK(dir, where string, raw []byte) {
	if l == nil {
		return
	}
	outgoing := strings.HasSuffix(dir, ">")
	hide := make([]bool, len(raw))
	var lines []string
	for _, f := range rsdk.Scan(raw) {
		spans := rsdkSecret(f.Frame, outgoing)
		for _, sp := range spans {
			for i := sp[0]; i < sp[1] && i < len(f.Payload); i++ {
				hide[f.Offset+14+i] = true
			}
		}
		if len(spans) > 0 {
			for i := f.Offset + len(f.Raw) - 4; i < f.Offset+len(f.Raw); i++ {
				hide[i] = true
			}
		}
		payload := maskedHex(f.Raw[14:len(f.Raw)-4], hide[f.Offset+14:f.Offset+len(f.Raw)-4])
		lines = append(lines, fmt.Sprintf("        @%d R-SDK %s type=%02x seq=%04x len=%d payload=%s\n",
			f.Offset, f.Cmd(), f.CmdType, f.Seq, len(f.Payload), payload))
	}
	masked := append([]byte(nil), raw...)
	for i, h := range hide {
		if h {
			masked[i] = 'x'
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s  %s %s len=%d\n", l.stamp(), dir, where, len(raw))
	for _, line := range strings.Split(strings.TrimRight(hex.Dump(masked), "\n"), "\n") {
		b.WriteString("        ")
		b.WriteString(line)
		b.WriteByte('\n')
	}
	for _, line := range lines {
		b.WriteString(line)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	io.WriteString(l.w, b.String())
}

// rsdkSecret lists the payload spans [from, to) of f that identify this computer.
func rsdkSecret(f rsdk.Frame, outgoing bool) [][2]int {
	var spans [][2]int
	connection := f.CmdSet == rsdk.SetGeneral && f.CmdID == rsdk.IDConnection
	control := f.CmdSet == rsdk.SetCamera && (f.CmdID == rsdk.IDRecord || f.CmdID == rsdk.IDModeSwitch)
	if (connection || outgoing && control) && len(f.Payload) >= 4 {
		spans = append(spans, [2]int{0, 4}) // a device id: ours, or one the camera may echo
	}
	if f.CmdSet == rsdk.SetGeneral && f.CmdID == rsdk.IDConnection && !f.IsResponse() {
		spans = append(spans, [2]int{5, 21}) // MAC, ours or the camera's
	}
	return spans
}

// maskedHex is hex with the hidden bytes shown as "xx".
func maskedHex(b []byte, hide []bool) string {
	var s strings.Builder
	for i, c := range b {
		if hide[i] {
			s.WriteString("xx")
		} else {
			fmt.Fprintf(&s, "%02x", c)
		}
	}
	return s.String()
}
