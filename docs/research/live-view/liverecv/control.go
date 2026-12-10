package main

// The --with-control experiment (LIVE_VIEW.md, "Control during live view"): while the
// preview streams over the Wi-Fi datalink, open the R-SDK remote link over Bluetooth
// in the same process and drive the camera through a fixed script, recording for
// each step whether the command worked and what the stream did.
//
// It bypasses pkg/osmo's scheduler on purpose (the scheduler suspends control while a
// media session is held). It sends only what osmo-sync's control commands send, under
// the same safety profile (safety.ProfileControl, checked by ble.RemoteLink for every
// frame): the R-SDK connection request and ack, the status subscription, 1D/03 record
// start/stop and 1D/04 mode switch to photo and video. If control does not connect or
// the stream stops, the script stops, and run() restores Wi-Fi as usual.

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/Padomart/osmo-sync/internal/ble"
	"github.com/Padomart/osmo-sync/internal/config"
	"github.com/Padomart/osmo-sync/internal/rsdk"
	"github.com/Padomart/osmo-sync/internal/safety"
)

// stallLimit: no complete frame for this long counts as the stream having died.
const stallLimit = 3 * time.Second

var (
	errStalled  = errors.New("the preview stream stopped")
	errLinkGone = errors.New("the R-SDK link dropped")
)

// control is an open R-SDK link under the control profile.
type control struct {
	link   *ble.RemoteLink
	s      *rsdk.Session
	id     rsdk.Identity
	cancel context.CancelFunc
	done   chan struct{}
	err    error

	mu       sync.Mutex
	last     rsdk.Status
	have     bool
	statuses int
	answers  chan rsdk.Frame
}

// openControl connects as the remote osmo-sync already is (the identity in the config
// file), pairing only if this install was never approved by the camera, as the core
// does. It reports whether the camera asked for approval.
func openControl(ctx context.Context, t *transport) (*control, bool, error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, false, err
	}
	devID, mac, err := cfg.RemoteIdentity()
	if err != nil {
		return nil, false, err
	}
	cam := t.found()
	approvedAt := cfg.Camera(cam.ID()).RemoteApprovedAt
	id := rsdk.Identity{DeviceID: devID, MAC: mac}
	asked := false
	connect := func(pair bool) (*control, error) {
		link, err := ble.ConnectRemote(cam, ble.RemoteOptions{
			Options:  ble.Options{Log: t.log, Status: func(f string, a ...any) { say("ble: "+f, a...) }},
			Profile:  safety.ProfileControl,
			Identity: id,
		})
		if err != nil {
			return nil, err
		}
		var b [2]byte
		rand.Read(b[:])
		code := binary.LittleEndian.Uint16(b[:])%9999 + 1
		s, err := rsdk.Connect(ctx, link, id, rsdk.ConnectOptions{
			Pair: pair, VerifyData: code,
			ApprovalNeeded: func(d time.Duration) {
				asked = true
				say("APPROVAL ASKED on the camera screen: confirm code %04d (waiting up to %s)", code, d)
			},
			Note: func(f string, a ...any) { say("rsdk: "+f, a...) },
		})
		if err != nil {
			link.Close()
			return nil, err
		}
		k := &control{link: link, s: s, id: id, done: make(chan struct{})}
		pctx, cancel := context.WithCancel(context.Background())
		k.cancel = cancel
		go k.pump(pctx)
		return k, nil
	}
	pair := approvedAt.IsZero()
	say("opening the R-SDK control link (%s)...", map[bool]string{true: "pairing a new remote", false: "reconnecting the known remote"}[pair])
	k, err := connect(pair)
	if err != nil && !pair && errors.Is(err, rsdk.ErrRejected) {
		say("the camera did not reconnect this remote; asking it to pair again")
		pair = true
		k, err = connect(true)
	}
	if err != nil {
		return nil, asked, err
	}
	if pair {
		cfg.Camera(cam.ID()).RemoteApprovedAt = time.Now()
		if err := cfg.Save(); err != nil {
			say("warning: could not save the approval: %v", err)
		}
	}
	return k, asked, nil
}

func (k *control) pump(ctx context.Context) {
	k.err = k.s.Watch(ctx, rsdk.Handlers{
		Status: func(st rsdk.Status) {
			k.mu.Lock()
			prev, had := k.last, k.have
			k.last, k.have = st, true
			k.statuses++
			k.mu.Unlock()
			if !had || st.Mode != prev.Mode || st.State != prev.State || st.RemainingPhotos != prev.RemainingPhotos {
				say("status: %s", st)
			}
		},
		Response: func(f rsdk.Frame) {
			k.mu.Lock()
			ch := k.answers
			k.mu.Unlock()
			if ch != nil {
				select {
				case ch <- f:
				default:
				}
			}
		},
	})
	close(k.done)
}

func (k *control) status() (rsdk.Status, bool, int) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.last, k.have, k.statuses
}

func (k *control) gone() bool {
	select {
	case <-k.done:
		return true
	default:
		return false
	}
}

func (k *control) close() {
	k.cancel()
	k.link.Close()
	<-k.done
}

// command sends one control command and waits up to 5 s for its answer: "ret 0",
// "ret N" or "no answer".
func (k *control) command(ctx context.Context, cmdID uint8, payload []byte) (string, error) {
	ch := make(chan rsdk.Frame, 4)
	k.mu.Lock()
	k.answers = ch
	k.mu.Unlock()
	defer func() {
		k.mu.Lock()
		k.answers = nil
		k.mu.Unlock()
	}()
	seq, err := k.s.Command(rsdk.SetCamera, cmdID, payload)
	if err != nil {
		return "", err
	}
	timeout := time.NewTimer(5 * time.Second)
	defer timeout.Stop()
	for {
		select {
		case f := <-ch:
			if f.Seq != seq || f.CmdID != cmdID {
				continue
			}
			ret, ok := rsdk.DecodeControlResponse(f.Payload)
			if !ok {
				return "empty answer", nil
			}
			return fmt.Sprintf("ret %d", ret), nil
		case <-timeout.C:
			return "no answer", nil
		case <-k.done:
			return "", errLinkGone
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
}

// experiment drives the script. Each wait also watches the stream and the link.
type experiment struct {
	ctx   context.Context
	t     *transport
	rec   *recorder
	k     *control
	steps []string // the result line of each step, printed at the end
}

func (e *experiment) result(format string, a ...any) {
	line := fmt.Sprintf(format, a...)
	e.steps = append(e.steps, line)
	say("RESULT %s", line)
}

// wait waits d, or until cond (if non-nil) holds; it fails if the stream stalls, the
// link drops or ctx ends.
func (e *experiment) wait(d time.Duration, cond func(rsdk.Status) bool) (bool, error) {
	end := time.Now().Add(d)
	for {
		if e.k != nil && cond != nil {
			if st, ok, _ := e.k.status(); ok && cond(st) {
				return true, nil
			}
		}
		if time.Now().After(end) {
			return false, nil
		}
		if since := e.rec.sinceFrame(); since > stallLimit {
			return false, fmt.Errorf("%w: no complete frame for %s", errStalled, since.Round(time.Millisecond))
		}
		if e.k != nil && e.k.gone() {
			return false, fmt.Errorf("%w: %v", errLinkGone, e.k.err)
		}
		select {
		case <-e.ctx.Done():
			return false, e.ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (e *experiment) phase(name string, d time.Duration) error {
	e.rec.mark(name)
	_, err := e.wait(d, nil)
	return err
}

// step sends a command, then waits up to within for the status to satisfy want.
func (e *experiment) step(name string, cmdID uint8, payload []byte, within time.Duration, want func(rsdk.Status) bool) error {
	e.rec.mark(name)
	t0 := time.Now()
	ans, err := e.k.command(e.ctx, cmdID, payload)
	if err != nil {
		e.result("%s: %v", name, err)
		return err
	}
	ok, err := e.wait(within, want)
	st, _, _ := e.k.status()
	e.result("%s: answer %s; status %s after %s (now %s)", name, ans,
		map[bool]string{true: "confirmed", false: "NOT confirmed"}[ok], time.Since(t0).Round(time.Millisecond), st)
	return err
}

func recording(st rsdk.Status) bool {
	return st.Mode != rsdk.ModePhoto && (st.State == rsdk.StateCapturing || st.State == rsdk.StatePreRecording)
}

// runControlExperiment is the script (LIVE_VIEW.md, "Control during live view").
// stepDur is the length of the long phases (10 s by default), shortDur of the ones
// around the photo.
func runControlExperiment(ctx context.Context, t *transport, rec *recorder, stepDur, shortDur time.Duration) []string {
	e := &experiment{ctx: ctx, t: t, rec: rec}
	recStarted, recStopped := false, false
	defer func() {
		if e.k == nil {
			return
		}
		if recStarted && !recStopped && !e.k.gone() {
			// never leave the camera recording because the script stopped early
			ans, err := e.k.command(context.Background(), rsdk.IDRecord, rsdk.Record(e.k.id, rsdk.RecordCtrlStop))
			e.result("cleanup: record stop: answer %s, err %v", ans, err)
		}
		e.rec.mark("closing-control")
		e.k.close()
		e.result("control link closed")
	}()
	fail := func(err error) []string {
		e.result("STOPPED: %v", err)
		return e.steps
	}

	if err := e.phase("preview-before", stepDur); err != nil {
		return fail(err)
	}

	// Only one Bluetooth connection at a time (docs/PROTOCOL.md §10.6): the DUML link
	// kept open since the wake goes first. The datalink does not depend on it.
	e.rec.mark("ble-handoff")
	t.closeWake()
	e.result("DUML Bluetooth link closed (the datalink keeps running)")
	if _, err := e.wait(time.Second, nil); err != nil {
		return fail(err)
	}

	e.rec.mark("control-connect")
	t0 := time.Now()
	k, asked, err := openControl(ctx, t)
	if err != nil {
		e.result("control connect: FAILED after %s: %v", time.Since(t0).Round(time.Millisecond), err)
		return fail(err)
	}
	e.k = k
	e.result("control connect: OK in %s; approval asked: %v", time.Since(t0).Round(time.Millisecond), asked)
	if since := rec.sinceFrame(); since > stallLimit {
		return fail(fmt.Errorf("%w while connecting control (no frame for %s)", errStalled, since.Round(time.Millisecond)))
	}

	e.rec.mark("control-status")
	_, _, n0 := k.status()
	if _, err := e.wait(stepDur, nil); err != nil {
		return fail(err)
	}
	st, have, n1 := k.status()
	e.result("status for %s: %d pushes (%.1f/s); last %s", stepDur, n1-n0, float64(n1-n0)/stepDur.Seconds(), st)
	if !have {
		return fail(errors.New("no status from the camera"))
	}
	if st.PowerMode == rsdk.PowerAsleep {
		return fail(errors.New("the camera reports it is asleep"))
	}

	if st.Mode != rsdk.ModeVideo {
		if err := e.step("prepare-video", rsdk.IDModeSwitch, rsdk.ModeSwitch(k.id, rsdk.ModeVideo), 8*time.Second,
			func(s rsdk.Status) bool { return s.Mode == rsdk.ModeVideo }); err != nil {
			return fail(err)
		}
	}
	if st, _, _ := k.status(); st.State == rsdk.StateCapturing || st.Overheat >= 2 || st.RemainingMB == 0 {
		return fail(fmt.Errorf("the camera cannot start recording now (%s)", st))
	}

	recStarted = true
	if err := e.step("record-start", rsdk.IDRecord, rsdk.Record(k.id, rsdk.RecordCtrlStart), 6*time.Second, recording); err != nil {
		return fail(err)
	}
	if err := e.phase("recording", stepDur); err != nil {
		return fail(err)
	}
	if err := e.step("record-stop", rsdk.IDRecord, rsdk.Record(k.id, rsdk.RecordCtrlStop), 6*time.Second,
		func(s rsdk.Status) bool { return !recording(s) }); err != nil {
		return fail(err)
	}
	recStopped = true

	if err := e.step("mode-photo", rsdk.IDModeSwitch, rsdk.ModeSwitch(k.id, rsdk.ModePhoto), 8*time.Second,
		func(s rsdk.Status) bool { return s.Mode == rsdk.ModePhoto }); err != nil {
		return fail(err)
	}
	if err := e.phase("photo-mode", shortDur); err != nil {
		return fail(err)
	}
	before, _, _ := k.status()
	if err := e.step("photo", rsdk.IDRecord, rsdk.Record(k.id, rsdk.RecordCtrlStart), 5*time.Second,
		func(s rsdk.Status) bool {
			return s.State == rsdk.StateCapturing || s.RemainingPhotos != before.RemainingPhotos
		}); err != nil {
		return fail(err)
	}
	if err := e.phase("after-photo", shortDur); err != nil {
		return fail(err)
	}
	if err := e.step("mode-video", rsdk.IDModeSwitch, rsdk.ModeSwitch(k.id, rsdk.ModeVideo), 8*time.Second,
		func(s rsdk.Status) bool { return s.Mode == rsdk.ModeVideo }); err != nil {
		return fail(err)
	}
	if err := e.phase("video-again", shortDur); err != nil {
		return fail(err)
	}

	// close control (the deferred close runs now), then preview on its own again
	e.rec.mark("closing-control")
	k.close()
	e.k = nil
	e.result("control link closed")
	if err := e.phase("preview-after", stepDur); err != nil {
		return fail(err)
	}
	e.rec.mark("done")
	e.result("script complete")
	return e.steps
}
