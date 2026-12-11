package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Padomart/osmo-sync/pkg/osmo/osmotest"
)

func runLiveCLI(t *testing.T, ft *osmotest.Transport, stdout *bytes.Buffer, stdin string, args ...string) (stderr string, code int) {
	t.Helper()
	var errOut bytes.Buffer
	code = run(args, env{stdout: stdout, stderr: &errOut, stdin: &typist{r: strings.NewReader(stdin)}, transport: ft})
	return errOut.String(), code
}

// typist holds the commands back for a moment, as a person would: the fake camera
// answers so fast that they could otherwise all be done before the picture is
// reported live.
type typist struct {
	r       io.Reader
	started bool
}

func (t *typist) Read(p []byte) (int, error) {
	if !t.started {
		t.started = true
		time.Sleep(300 * time.Millisecond)
	}
	return t.r.Read(p)
}

// live writes the H.264 stream to stdout and everything else to stderr; the
// commands on stdin go over the live view's datalink.
func TestLiveCommand(t *testing.T) {
	ft := fakeCamera(t)
	var out bytes.Buffer
	errOut, code := runLiveCLI(t, ft, &out, "record start\nrecord stop\nmode photo\nbogus\nmode live\nphoto\nstop\n", "live")
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, errOut)
	}
	if !bytes.HasPrefix(out.Bytes(), []byte{0, 0, 0, 1, 0x67}) || out.Len() < 100 {
		t.Errorf("stdout is not an H.264 stream from a keyframe: %d bytes % x", out.Len(), out.Bytes()[:min(16, out.Len())])
	}
	if bytes.Contains(out.Bytes(), []byte("live view")) {
		t.Error("text on stdout")
	}
	for _, want := range []string{"live view: H.264 on stdout", "picture: live", "  recording: ", "  stopped: ",
		"  mode: photo", `unknown command "bogus"`, `cannot select mode "live"`, "  photo taken: ", "restoring Wi-Fi...",
		"live view ended (user)"} {
		if !strings.Contains(errOut, want) {
			t.Errorf("no %q in stderr:\n%s", want, errOut)
		}
	}
	if got := strings.Join(ft.Commands(), ", "); got != "record start, record stop, mode photo, photo" {
		t.Errorf("commands sent: %s", got)
	}
	if ft.OnCameraNetwork() || ft.LiveSessions() != 0 || len(ft.RemoteConnections()) != 0 {
		t.Error("not cleaned up, or a Bluetooth remote was used")
	}
}

func TestLiveJSON(t *testing.T) {
	ft := fakeCamera(t)
	var out bytes.Buffer
	errOut, code := runLiveCLI(t, ft, &out, "record start\nstop\n", "--json", "live")
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, errOut)
	}
	for _, want := range []string{`"type":"live_view_started"`, `"type":"live_view_state"`, `"type":"control_acked"`,
		`"command":"live_record"`, `"type":"live_view_ended"`, `"reason":"user"`, `"recording":true`, `"command":"live"`} {
		if !strings.Contains(errOut, want) {
			t.Errorf("no %s in stderr:\n%s", want, errOut)
		}
	}
	if !bytes.HasPrefix(out.Bytes(), []byte{0, 0, 0, 1, 0x67}) {
		t.Error("stdout is not the stream")
	}
}

// Video is never written to a terminal; --out writes a file instead.
func TestLiveOutput(t *testing.T) {
	ft := fakeCamera(t)
	var errOut bytes.Buffer
	if code := run([]string{"live"}, env{stdout: &bytes.Buffer{}, stderr: &errOut, tty: true, transport: ft}); code != 2 ||
		!strings.Contains(errOut.String(), "pipe it into a player") || ft.OnCameraNetwork() || ft.LiveViews() != 0 {
		t.Errorf("to a terminal: exit %d %s", code, errOut.String())
	}
	path := filepath.Join(t.TempDir(), "live.h264")
	errOut.Reset()
	var out bytes.Buffer
	code := run([]string{"live", "--out", path}, env{stdout: &out, stderr: &errOut, tty: true,
		stdin: strings.NewReader("stop\n"), transport: ft})
	b, _ := os.ReadFile(path)
	if code != 0 || out.Len() != 0 || !bytes.HasPrefix(b, []byte{0, 0, 0, 1, 0x67}) {
		t.Errorf("--out: exit %d, stdout %d bytes, file %d bytes\n%s", code, out.Len(), len(b), errOut.String())
	}
}

// failingWriter is a player that quits after some data.
type failingWriter struct{ n int }

func (w *failingWriter) Write(p []byte) (int, error) {
	if w.n -= len(p); w.n < 0 {
		return 0, errors.New("write |1: broken pipe")
	}
	return len(p), nil
}

// When the player quits, the live view ends properly and Wi-Fi is restored.
func TestLivePlayerQuits(t *testing.T) {
	ft := fakeCamera(t)
	var errOut bytes.Buffer
	code := run([]string{"live"}, env{stdout: &failingWriter{n: 2000}, stderr: &errOut, transport: ft})
	if code != 0 || !strings.Contains(errOut.String(), "the video output closed") ||
		!strings.Contains(errOut.String(), "live view ended (user)") || ft.OnCameraNetwork() {
		t.Errorf("exit %d\n%s", code, errOut.String())
	}
}

// blockingWriter is a player that stops reading but keeps the pipe open.
type blockingWriter struct{ n int }

func (w *blockingWriter) Write(p []byte) (int, error) {
	if w.n++; w.n > 3 {
		select {}
	}
	return len(p), nil
}

// A stuck player does not keep osmo-sync from ending the live view and exiting.
func TestLivePlayerStuck(t *testing.T) {
	ft := fakeCamera(t)
	var errOut bytes.Buffer
	start := time.Now()
	code := run([]string{"live", "--max", "500ms"}, env{stdout: &blockingWriter{}, stderr: &errOut, transport: ft})
	if code != 0 || time.Since(start) > 6*time.Second || !strings.Contains(errOut.String(), "not reading") ||
		!strings.Contains(errOut.String(), "live view ended (max_duration)") || ft.OnCameraNetwork() {
		t.Errorf("exit %d after %s\n%s", code, time.Since(start), errOut.String())
	}
}
