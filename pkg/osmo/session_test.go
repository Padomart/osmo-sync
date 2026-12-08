package osmo

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Padomart/osmo-sync/internal/datalink"
	"github.com/Padomart/osmo-sync/internal/duml"
)

// fakeHolder ticks every millisecond like datalink.Session.Hold: fn, then the frames
// it returned go out through OnSend.
type fakeHolder struct {
	mu     sync.Mutex
	onSend func([]byte)
	fail   chan error // a value here ends Hold with that error
	closed bool
}

func (h *fakeHolder) Hold(ctx context.Context, fn datalink.TickFunc) error {
	for tick := 0; ; tick++ {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-h.fail:
			return err
		case <-time.After(time.Millisecond):
		}
		send, done := fn(tick, nil)
		for _, f := range send {
			if h.onSend != nil {
				h.onSend(f.MustEncode())
			}
		}
		if done {
			return nil
		}
	}
}
func (h *fakeHolder) SetOnSend(f func([]byte)) { h.onSend = f }
func (h *fakeHolder) Status() datalink.Status {
	return datalink.Status{StorageTotal: 10, StorageFree: 4}
}
func (h *fakeHolder) LocalIP() string { return "192.168.2.20" }
func (h *fakeHolder) Close() error    { h.mu.Lock(); h.closed = true; h.mu.Unlock(); return nil }

// countdown sends a frame on its last tick and is done after n ticks.
func countdown(n int) datalink.TickFunc {
	return func(int, []datalink.Datagram) ([]duml.Frame, bool) {
		n--
		if n > 0 {
			return nil, false
		}
		return []duml.Frame{{CmdSet: 0x00, CmdID: 0x26, Payload: []byte{0x4a}}}, true
	}
}

func TestSessionJobsSeeTheirLastFrames(t *testing.T) {
	h := &fakeHolder{fail: make(chan error)}
	rs := startSession(h, nil, true, nil)
	for i := 0; i < 3; i++ {
		var sent int
		if err := rs.run(context.Background(), countdown(5), func([]byte) { sent++ }); err != nil {
			t.Fatal(err)
		}
		// run returns only after the done tick's frames went through OnSend.
		if sent != 1 {
			t.Fatalf("job %d: %d frames recorded", i, sent)
		}
	}
	if st := rs.Status(); st.StorageTotal != 10<<20 || st.StorageFree != 4<<20 {
		t.Errorf("status %+v", st)
	}
	rs.Close()
	if !h.closed {
		t.Error("datalink not closed")
	}
}

func TestSessionJobCancelAndLoopDeath(t *testing.T) {
	h := &fakeHolder{fail: make(chan error, 1)}
	var warned []string
	rs := startSession(h, nil, true, func(s string) { warned = append(warned, s) })
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(20 * time.Millisecond); cancel() }()
	if err := rs.run(ctx, countdown(1<<30), nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled job: %v", err)
	}
	// The loop is still alive for the next job.
	if err := rs.run(context.Background(), countdown(2), nil); err != nil {
		t.Fatal(err)
	}
	// A job running when the loop dies gets the loop's error; later jobs get ErrSessionExpired.
	boom := errors.New("udp: network is down")
	go func() { time.Sleep(20 * time.Millisecond); h.fail <- boom }()
	if err := rs.run(context.Background(), countdown(1<<30), nil); !errors.Is(err, boom) {
		t.Fatalf("job during loop death: %v", err)
	}
	if err := rs.run(context.Background(), countdown(2), nil); !errors.Is(err, ErrSessionExpired) {
		t.Fatalf("job after loop death: %v", err)
	}
	if len(warned) != 1 {
		t.Errorf("warnings %q", warned)
	}
	rs.Close()
}
