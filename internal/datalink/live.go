package datalink

import (
	"context"
	"time"
)

// LiveAckEvery is how often the live-view loop acknowledges the camera's stream:
// its window is 100 packets, about 0.3 s of preview (docs/PROTOCOL.md §4.10).
const LiveAckEvery = 30 * time.Millisecond

// liveBeat is the presence beat's period during live view, as in the hold loop.
const liveBeat = 1500 * time.Millisecond

// Live runs the live-view loop until ctx ends or a write fails: it receives in
// slices of ack, acknowledges after each and sends the presence beat every 1.5 s.
// It never enters playback, so the camera streams its preview. fn sees every
// datagram, on the loop's goroutine, and must not block. Live-view control frames
// may be sent meanwhile from other goroutines (Transport.SendLiveControl).
func (s *Session) Live(ctx context.Context, ack time.Duration, fn func(Datagram)) error {
	var beat time.Time
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		start := time.Now()
		dgs := s.T.Recv(ack)
		s.parse(dgs)
		for _, dg := range dgs {
			fn(dg)
		}
		if err := s.T.Ack(); err != nil {
			return err
		}
		if time.Since(beat) >= liveBeat {
			if err := s.T.SendDUML(presence()); err != nil {
				return err
			}
			beat = time.Now()
		}
		if d := time.Since(start); d < ack/2 { // a read error returned early: do not spin
			select {
			case <-ctx.Done():
			case <-time.After(ack - d):
			}
		}
	}
}
