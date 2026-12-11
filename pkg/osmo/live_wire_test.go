package osmo_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Padomart/osmo-sync/internal/datalink"
	"github.com/Padomart/osmo-sync/internal/datalink/dltest"
	"github.com/Padomart/osmo-sync/pkg/osmo"
)

// The real live-view transport against the UDP fake camera: frames and statuses
// arrive, commands are answered and acted out, a refused mode is ErrNotAcked, a
// mode outside the profile is never sent, and Close ends the loop.
func TestLiveViewWired(t *testing.T) {
	cam := dltest.Start(t, nil)
	cam.AllowLiveControl(0x28)
	cam.SetPhotoPause(200 * time.Millisecond)
	cam.StreamVideo(10*time.Millisecond, 10)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var mu sync.Mutex
	var frames []osmo.LiveFrame
	var st osmo.LiveStatus
	var sawSaving bool
	ls, err := osmo.OpenWiredLive(ctx, cam.Port(), osmo.LiveViewRequest{
		Frame: func(f osmo.LiveFrame) { mu.Lock(); frames = append(frames, f); mu.Unlock() },
		Status: func(s osmo.LiveStatus) {
			mu.Lock()
			st = s
			sawSaving = sawSaving || s.SavingPhoto
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	waitFor := func(what string, cond func() bool) {
		t.Helper()
		for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			mu.Lock()
			ok := cond()
			mu.Unlock()
			if ok {
				return
			}
		}
		t.Fatalf("timed out waiting for %s", what)
	}
	waitFor("frames and a status", func() bool { return len(frames) > 20 && st.ModeCode == 0x01 })
	// The battery's push comes from the battery (0x05), not the camera.
	waitFor("the battery", func() bool { return st.Battery == 55 })
	if st.StorageTotalMB != 120000 || st.StorageFreeMB != 60000 {
		t.Errorf("storage %d of %d MB", st.StorageFreeMB, st.StorageTotalMB)
	}

	if err := ls.Record(ctx, osmo.RecordStart); err != nil {
		t.Fatalf("record start: %v", err)
	}
	waitFor("recording", func() bool { return st.Recording && st.State == osmo.StateCapturing })
	if err := ls.Record(ctx, osmo.RecordStop); err != nil {
		t.Fatalf("record stop: %v", err)
	}
	if err := ls.SetMode(ctx, osmo.ModeSuperNight); !errors.Is(err, osmo.ErrNotAcked) {
		t.Errorf("SuperNight (refused by the fake): err = %v, want ErrNotAcked", err)
	}
	if err := ls.SetMode(ctx, osmo.ModeLive); err == nil {
		t.Error("live-streaming mode accepted")
	}
	if err := ls.SetMode(ctx, osmo.ModePhoto); err != nil {
		t.Fatalf("photo mode: %v", err)
	}
	waitFor("photo mode", func() bool { return st.Mode == osmo.ModePhoto })
	if err := ls.Photo(ctx); err != nil {
		t.Fatalf("photo: %v", err)
	}
	waitFor("the photo being saved", func() bool { return sawSaving })
	if err := ls.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
	select {
	case <-ls.Done():
	default:
		t.Error("Done not closed after Close")
	}
	if ls.Err() != nil {
		t.Errorf("Err after Close = %v", ls.Err())
	}
	if err := ls.Record(ctx, osmo.RecordStart); !errors.Is(err, osmo.ErrDatalink) {
		t.Errorf("command after Close: err = %v, want ErrDatalink", err)
	}

	var sent []string
	for _, p := range cam.Packets() {
		if p.Header.Type == datalink.TypeCommand && p.Frame.CmdSet == 0x02 && p.Frame.CmdID != 0x80 {
			sent = append(sent, p.Frame.Cmd()+" "+string(rune('0'+p.Frame.Payload[0]%10)))
		}
		if p.Header.Type == datalink.TypeCommand && p.Frame.Cmd() == "02/0c" {
			t.Error("a playback command was sent")
		}
	}
	want := []string{"02/02 1", "02/02 0", "02/e1 0", "02/e1 5", "02/01 1"} // 0x28 % 10 = 0
	if len(sent) != len(want) {
		t.Fatalf("sent %v, want %v", sent, want)
	}
	for i := range want {
		if sent[i] != want[i] {
			t.Errorf("command %d: %s, want %s", i, sent[i], want[i])
		}
	}
	mu.Lock()
	defer mu.Unlock()
	keys := 0
	for _, f := range frames {
		if f.Keyframe {
			keys++
		}
	}
	if keys == 0 || !frames[len(frames)-1].Decodable {
		t.Errorf("%d frames, %d keyframes", len(frames), keys)
	}
}

// A command the camera never answers is resent once, then fails with ErrNoAnswer;
// the photo is never resent.
func TestLiveViewNoAnswer(t *testing.T) {
	defer osmo.ShortenLiveAnswer(600*time.Millisecond, 200*time.Millisecond)()
	cam := dltest.Start(t, nil)
	cam.AllowLiveControl()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ls, err := osmo.OpenWiredLive(ctx, cam.Port(), osmo.LiveViewRequest{})
	if err != nil {
		t.Fatal(err)
	}
	defer ls.Close()
	cam.Mute(true)
	if err := ls.Record(ctx, osmo.RecordStart); !errors.Is(err, osmo.ErrNoAnswer) || !errors.Is(err, osmo.ErrNotAcked) {
		t.Errorf("record: err = %v, want ErrNoAnswer", err)
	}
	if err := ls.Photo(ctx); !errors.Is(err, osmo.ErrNoAnswer) {
		t.Errorf("photo: err = %v, want ErrNoAnswer", err)
	}
	n := map[uint8]int{}
	for _, p := range cam.Packets() {
		if p.Header.Type == datalink.TypeCommand && p.Frame.CmdSet == 0x02 && (p.Frame.CmdID == 0x02 || p.Frame.CmdID == 0x01) {
			n[p.Frame.CmdID]++
		}
	}
	if n[0x02] != 2 || n[0x01] != 1 {
		t.Errorf("record sent %d times (want 2: one resend), photo %d (want 1)", n[0x02], n[0x01])
	}
}
