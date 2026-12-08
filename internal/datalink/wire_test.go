package datalink_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/Padomart/osmo-sync/internal/datalink"
	"github.com/Padomart/osmo-sync/internal/datalink/dltest"
	"github.com/Padomart/osmo-sync/internal/duml"
)

// presence is the 0x00/0x88 beat (docs/PROTOCOL.md §4.5), sent here as filler.
var presence = duml.Frame{Receiver: duml.AddrDM368, Flags: duml.FlagRequest, CmdSet: 0x00, CmdID: 0x88,
	Payload: []byte{0x17, 0x00, 0x46, 0x23, 0x7c, 0x41, 0x50, 0x50, 0, 0, 0, 0, 0, 0x02}}

// The hold loop and other goroutines sending at the same time still put consecutive
// counters on the wire: every send takes the transport's lock.
func TestSendsFromManyGoroutinesStayOrdered(t *testing.T) {
	cam := dltest.Start(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	s, err := datalink.Open(ctx, datalink.Options{IP: "127.0.0.1", Port: cam.Port()})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.Register(); err != nil || !ok {
		t.Fatalf("register: %v %v", ok, err)
	}
	if ok, err := s.EnterPlayback(ctx); err != nil || !ok {
		t.Fatalf("playback: %v %v", ok, err)
	}

	holdCtx, stop := context.WithCancel(ctx)
	held := make(chan error, 1)
	go func() {
		held <- s.Hold(holdCtx, func(int, []datalink.Datagram) ([]duml.Frame, bool) {
			return []duml.Frame{presence, presence}, false
		})
	}()
	const senders, each = 6, 60
	var wg sync.WaitGroup
	for range senders {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range each {
				if err := s.T.SendDUML(presence); err != nil {
					t.Error(err)
					return
				}
				if err := s.T.Ack(); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wg.Wait()
	time.Sleep(700 * time.Millisecond) // at least one more hold tick
	stop()
	<-held
	s.Close()
	time.Sleep(100 * time.Millisecond) // let the camera read the last packets

	cmds := cam.CheckWire(t, s.T.Session)
	if len(cmds) < 3+senders*each+2 {
		t.Errorf("only %d commands arrived", len(cmds))
	}
}

// Left alone, the hold loop renews the session well before the camera would drop it:
// the 0x00/0x88 presence beat (the registration frame) every ~1.5 s and the playback
// request every ~16.5 s.
func TestHoldRenewsTheSession(t *testing.T) {
	if testing.Short() {
		t.Skip("runs for 18 s")
	}
	cam := dltest.Start(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s, err := datalink.Open(ctx, datalink.Options{IP: "127.0.0.1", Port: cam.Port()})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.Register(); err != nil || !ok {
		t.Fatalf("register: %v %v", ok, err)
	}
	if ok, err := s.EnterPlayback(ctx); err != nil || !ok {
		t.Fatalf("playback: %v %v", ok, err)
	}
	holdCtx, stop := context.WithTimeout(ctx, 18*time.Second)
	defer stop()
	start := time.Now()
	s.Hold(holdCtx, nil)
	s.Close()
	time.Sleep(100 * time.Millisecond)

	var beats, enters []time.Time
	for _, p := range cam.CheckWire(t, s.T.Session) {
		if p.At.Before(start) {
			continue
		}
		switch {
		case p.Frame.Cmd() == "00/88":
			beats = append(beats, p.At)
		case p.Frame.Cmd() == "02/0c" && p.Frame.Payload[3] == 1:
			enters = append(enters, p.At)
		}
	}
	maxGap := func(ts []time.Time) (g time.Duration) {
		for i := 1; i < len(ts); i++ {
			g = max(g, ts[i].Sub(ts[i-1]))
		}
		return g
	}
	if len(beats) < 10 || maxGap(beats) > 2500*time.Millisecond {
		t.Errorf("%d presence beats, longest gap %v", len(beats), maxGap(beats))
	}
	if len(enters) < 2 || maxGap(enters) > 20*time.Second {
		t.Errorf("%d playback requests, longest gap %v", len(enters), maxGap(enters))
	}
	t.Logf("presence: %d beats, longest gap %v; playback: %d requests, gap %v",
		len(beats), maxGap(beats), len(enters), maxGap(enters))
}
