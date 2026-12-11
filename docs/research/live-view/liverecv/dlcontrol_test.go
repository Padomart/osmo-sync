package main

import (
	"context"
	"encoding/hex"
	"strings"
	"testing"
	"time"

	"github.com/Padomart/osmo-sync/internal/datalink"
	"github.com/Padomart/osmo-sync/internal/datalink/dltest"
)

// A 0x02/0x80 push from the DJI Mimo capture (idle, video mode), and the bytes the
// capture showed changing with each action.
const mimoStatus80 = "010280000154bf0000ab2b000000000000940700000000000000000000000000005f0000010000000000000000000000000000000000000000010000"

func TestParseStatus(t *testing.T) {
	base, _ := hex.DecodeString(mimoStatus80)
	patch := func(kv map[int]byte) []byte {
		b := append([]byte(nil), base...)
		for i, v := range kv {
			b[i] = v
		}
		return b
	}
	cases := []struct {
		name             string
		p                []byte
		rec, capt        bool
		mode             uint8
		recLeft, recTime uint16
		photosLeft       uint16
	}{
		{"idle video", base, false, false, modeVideo, 0x0794, 0, 0},
		{"record start requested", patch(map[int]byte{0: 0x41}), true, false, modeVideo, 0x0794, 0, 0},
		{"recording 7 s", patch(map[int]byte{0: 0x81, 29: 7}), true, false, modeVideo, 0x0794, 7, 0},
		{"stopping", patch(map[int]byte{0: 0xC1, 2: 0x88}), true, false, modeVideo, 0x0794, 0, 0},
		{"photo mode", patch(map[int]byte{4: 0, 13: 0x5d, 14: 0x0a, 17: 0, 18: 0, 57: 0x05}), false, false, modePhoto, 0, 0, 0x0a5d},
		{"taking a photo", patch(map[int]byte{0: 0x09, 2: 0x84, 57: 0x05}), false, true, modePhoto, 0x0794, 0, 0},
		{"slow motion", patch(map[int]byte{17: 0xd9, 18: 0x04, 57: 0x00}), false, false, modeSlowMotion, 0x04d9, 0, 0},
	}
	for _, c := range cases {
		st, ok := parseStatus(c.p, time.Now())
		if !ok {
			t.Fatalf("%s: not parsed", c.name)
		}
		if st.recording() != c.rec || st.capturing() != c.capt || st.mode != c.mode ||
			st.recLeft != c.recLeft || st.recTime != c.recTime || st.photosLeft != c.photosLeft {
			t.Errorf("%s: got %s", c.name, st)
		}
	}
	if _, ok := parseStatus(base[:57], time.Now()); ok {
		t.Error("a 57-byte push parsed")
	}
}

// runAgainst runs the --dl-control script against the fake camera, which refuses
// the modes given, and returns the result lines and the control commands that
// reached the camera.
func runAgainst(t *testing.T, refuse ...uint8) ([]string, []string) {
	t.Helper()
	return runScriptAgainst(t, func(ctx context.Context, tr *transport, rec *recorder) []string {
		return runDLControl(ctx, tr, rec, 100*time.Millisecond)
	}, refuse...)
}

func runScriptAgainst(t *testing.T, script func(context.Context, *transport, *recorder) []string, refuse ...uint8) ([]string, []string) {
	t.Helper()
	dlLong = 300 * time.Millisecond
	cam := dltest.Start(t, nil)
	cam.AllowLiveControl(refuse...)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	s, err := datalink.Open(ctx, datalink.Options{IP: "127.0.0.1", Port: cam.Port()})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.Register(); err != nil || !ok {
		t.Fatalf("register: %v %v", ok, err)
	}
	rec, err := newRecorder(t.TempDir(), datalink.HeaderLen, false)
	if err != nil {
		t.Fatal(err)
	}
	defer rec.close()
	tr := &transport{rec: rec, ack: 30 * time.Millisecond, dl: newDLState(), dls: s}
	lctx, stop := context.WithCancel(ctx)
	loopDone := make(chan struct{})
	go func() { defer close(loopDone); tr.loop(lctx, s) }()
	go func() { // the fake does not stream: pretend frames keep arriving
		for lctx.Err() == nil {
			rec.mu.Lock()
			rec.lastFrameAt = time.Now()
			rec.mu.Unlock()
			time.Sleep(50 * time.Millisecond)
		}
	}()
	steps := script(ctx, tr, rec)
	stop()
	<-loopDone
	s.T.Close()

	var sent []string
	for _, p := range cam.Packets() {
		if p.Header.Type == datalink.TypeCommand && p.Frame.CmdSet == 0x02 {
			sent = append(sent, hex.EncodeToString([]byte{p.Frame.CmdID, p.Frame.Payload[0]}))
		}
	}
	return steps, sent
}

func TestDLControlScript(t *testing.T) {
	steps, sent := runAgainst(t)
	want := "0201 0200 e105 0101 e101 e100 e101 e102 e101 e10a e101 e128 e101"
	if got := strings.Join(sent, " "); got != want {
		t.Errorf("commands sent:\n got %s\nwant %s", got, want)
	}
	if last := steps[len(steps)-1]; last != "script complete" {
		t.Errorf("last result %q; all:\n%s", last, strings.Join(steps, "\n"))
	}
	for _, s := range steps {
		if strings.Contains(s, "NOT confirmed") || strings.Contains(s, "REFUSED") {
			t.Errorf("step failed: %s", s)
		}
	}
}

// The first refused mode stops the script; the camera stayed in video, so no
// cleanup command follows.
func TestDLControlStopsAtRefusal(t *testing.T) {
	steps, sent := runAgainst(t, modeHyperlapse)
	want := "0201 0200 e105 0101 e101 e100 e101 e102 e101 e10a"
	if got := strings.Join(sent, " "); got != want {
		t.Errorf("commands sent:\n got %s\nwant %s", got, want)
	}
	found := false
	for _, s := range steps {
		found = found || strings.Contains(s, "mode-hyperlapse: REFUSED, answer 01")
	}
	if !found {
		t.Errorf("no refusal result:\n%s", strings.Join(steps, "\n"))
	}
}

func TestDLRecordScript(t *testing.T) {
	steps, sent := runScriptAgainst(t, func(ctx context.Context, tr *transport, rec *recorder) []string {
		return runDLRecord(ctx, tr, rec, 300*time.Millisecond)
	})
	if got := strings.Join(sent, " "); got != "0201 0200" {
		t.Errorf("commands sent: %s, want 0201 0200", got)
	}
	if last := steps[len(steps)-1]; last != "recording check complete" {
		t.Errorf("last result %q; all:\n%s", last, strings.Join(steps, "\n"))
	}
}
