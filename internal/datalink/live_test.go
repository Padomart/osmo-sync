package datalink_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/Padomart/osmo-sync/internal/datalink"
	"github.com/Padomart/osmo-sync/internal/datalink/dltest"
	"github.com/Padomart/osmo-sync/internal/duml"
	"github.com/Padomart/osmo-sync/internal/h264"
)

// The live loop keeps the preview coming (it never enters playback), frames come out
// whole and in order, and control frames sent from another goroutine meanwhile are
// answered and acted out in the status; a photo pauses the preview.
func TestLiveLoop(t *testing.T) {
	cam := dltest.Start(t, nil)
	cam.AllowLiveControl()
	cam.SetPhotoPause(300 * time.Millisecond)
	cam.StreamVideo(10*time.Millisecond, 10)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s, err := datalink.Open(ctx, datalink.Options{IP: "127.0.0.1", Port: cam.Port()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.Register(); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var frames []datalink.VideoFrame
	var last datalink.LiveStatus
	answers := map[uint16]uint8{}
	asm := &datalink.Assembler{}
	lctx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		done <- s.Live(lctx, datalink.LiveAckEvery, func(dg datalink.Datagram) {
			mu.Lock()
			defer mu.Unlock()
			if vf, ok := asm.Add(dg.At, dg.Raw); ok {
				frames = append(frames, vf)
			}
			for _, f := range dg.Frames {
				switch {
				case f.CmdSet == 0x02 && f.CmdID == 0x80:
					last, _ = datalink.ParseLiveStatus(f.Payload, dg.At)
				case f.CmdSet == 0x02 && f.Flags == duml.FlagResponse && len(f.Payload) > 0:
					answers[f.Seq] = f.Payload[0]
				}
			}
		})
	}()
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
	waitFor("30 frames", func() bool { return len(frames) >= 30 })
	raw, err := s.T.SendLiveControl(liveCmd(0x02, 0x01))
	if err != nil {
		t.Fatal(err)
	}
	seq := uint16(raw[6]) | uint16(raw[7])<<8
	waitFor("the record answer and status", func() bool { _, ok := answers[seq]; return ok && last.Recording() })
	if _, err := s.T.SendLiveControl(liveCmd(0xE1, 0x05)); err != nil {
		t.Fatal(err)
	}
	waitFor("photo mode", func() bool { return last.Mode == 0x05 })
	mu.Lock()
	before := len(frames)
	mu.Unlock()
	if _, err := s.T.SendLiveControl(liveCmd(0x01, 0x01)); err != nil {
		t.Fatal(err)
	}
	waitFor("saving a photo", func() bool { return last.SavingPhoto() })
	waitFor("the preview back", func() bool { return !last.SavingPhoto() && len(frames) > before+10 })
	stop()
	if err := <-done; err != context.Canceled {
		t.Errorf("Live = %v, want context.Canceled", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if asm.Lost != 0 {
		t.Errorf("%d frames lost on loopback", asm.Lost)
	}
	// The stream started during registration: what came before the first keyframe
	// we saw is not decodable, everything after it is.
	first := -1
	for i, f := range frames {
		if i > 0 && f.ID != frames[i-1].ID+1 {
			t.Fatalf("frame %d: id %d after %d", i, f.ID, frames[i-1].ID)
		}
		if f.Keyframe != (h264.Find(f.AU, h264.TypeSPS) != nil) {
			t.Fatalf("frame %d: keyframe %v", i, f.Keyframe)
		}
		if first < 0 && f.Keyframe {
			first = i
		}
		if f.Decodable != (first >= 0) {
			t.Fatalf("frame %d: decodable %v, first keyframe at %d", i, f.Decodable, first)
		}
	}
	var restarted bool
	for i := 1; i < len(frames); i++ {
		if frames[i].Timestamp < frames[i-1].Timestamp {
			restarted = restarted || frames[i].Keyframe && frames[i].Timestamp == 0
		}
	}
	if !restarted {
		t.Error("the mode change did not restart the timestamp with a keyframe")
	}
	for _, p := range cam.Packets() {
		if p.Header.Type == datalink.TypeCommand && p.Frame.Cmd() == "02/0c" {
			t.Fatal("the live loop sent a playback command")
		}
	}
}
