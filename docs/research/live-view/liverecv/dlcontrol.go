package main

// The --dl-control test (LIVE_VIEW.md, "Control over the datalink: test run"): while
// the preview streams, drive the camera with the DUML control frames DJI Mimo sends
// over the datalink, one at a time, and confirm each by the camera's answer and its
// 0x02/0x80 status push.
//
// Every control frame goes through datalink.Transport.SendLiveControl, which checks
// it with safety.CheckLiveControl. Nothing else new is sent: the session is the
// same as a plain liverecv run (registration, ACKs, presence beat). The script stops
// at the first answer that is not 00, the first missing answer, the first status that
// does not confirm, or a stalled stream; then it stops a recording it started and
// switches back to video if it left another mode, and run() restores Wi-Fi.

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/Padomart/osmo-sync/internal/datalink"
	"github.com/Padomart/osmo-sync/internal/duml"
)

// Live-view control commands (cmd set 0x02, docs/PROTOCOL.md §8.2).
const (
	dlShoot  = 0x01
	dlRecord = 0x02
	dlMode   = 0xE1
)

// Mode codes (docs/PROTOCOL.md §10.5).
const (
	modeSlowMotion = 0x00
	modeVideo      = 0x01
	modeTimelapse  = 0x02
	modePhoto      = 0x05
	modeHyperlapse = 0x0A
	modeSuperNight = 0x28
)

var modeNames = map[uint8]string{
	modeSlowMotion: "slow motion", modeVideo: "video", modeTimelapse: "timelapse",
	modePhoto: "photo", modeHyperlapse: "hyperlapse", modeSuperNight: "SuperNight",
}

func modeName(m uint8) string {
	if n, ok := modeNames[m]; ok {
		return n
	}
	return fmt.Sprintf("mode %02x", m)
}

var (
	errRefused   = errors.New("the camera refused the command")
	errNoAnswer  = errors.New("no answer from the camera")
	errNoConfirm = errors.New("the status did not confirm the command")
	errNoStatus  = errors.New("no 0x02/0x80 status from the camera")
)

// camStatus is what the 60-byte 0x02/0x80 push says about control (LIVE_VIEW.md,
// "DJI Mimo capture"; the playback bit and the storage fields are in
// docs/PROTOCOL.md §4.6, §4.7).
type camStatus struct {
	state      uint8  // @0: 01 idle; +40 start requested, +80 recording, c0 stopping; +08 taking a photo
	busy       uint8  // @2: 80 idle, 88 finishing a video, 84 saving a photo
	photosLeft uint16 // @13, photo mode only
	recLeft    uint16 // @17, seconds of recording left (video modes)
	recTime    uint16 // @29, seconds recorded
	mode       uint8  // @57, docs/PROTOCOL.md §10.5
	at         time.Time
}

func parseStatus(p []byte, at time.Time) (camStatus, bool) {
	if len(p) < 58 {
		return camStatus{}, false
	}
	return camStatus{
		state: p[0], busy: p[2],
		photosLeft: binary.LittleEndian.Uint16(p[13:]),
		recLeft:    binary.LittleEndian.Uint16(p[17:]),
		recTime:    binary.LittleEndian.Uint16(p[29:]),
		mode:       p[57], at: at,
	}, true
}

func (s camStatus) recording() bool { return s.state&0xC0 != 0 } // starting, recording or stopping
func (s camStatus) capturing() bool { return s.state&0x08 != 0 }

func (s camStatus) String() string {
	rec := map[uint8]string{0x00: "idle", 0x40: "starting", 0x80: "recording", 0xC0: "stopping"}[s.state&0xC0]
	str := fmt.Sprintf("mode=%s rec=%s", modeName(s.mode), rec)
	if s.capturing() {
		str += " photo=capturing"
	}
	return str + fmt.Sprintf(" busy=%02x rec_time=%ds rec_left=%ds photos_left=%d", s.busy, s.recTime, s.recLeft, s.photosLeft)
}

// answer is the camera's response to one of our control frames.
type answer struct {
	seq     uint16
	id      uint8
	payload []byte
	at      time.Time
}

// dlState is fed by the receive loop: the latest status and the control answers.
type dlState struct {
	mu      sync.Mutex
	st      camStatus
	have    bool
	answers chan answer
}

func newDLState() *dlState { return &dlState{answers: make(chan answer, 16)} }

// frames looks at what one datagram carried; called from the receive loop.
func (d *dlState) frames(dg datalink.Datagram) {
	for _, f := range dg.Frames {
		switch {
		case f.CmdSet == 0x02 && f.CmdID == 0x80 && f.Sender == duml.AddrCamera:
			if st, ok := parseStatus(f.Payload, dg.At); ok {
				d.mu.Lock()
				prev, had := d.st, d.have
				d.st, d.have = st, true
				d.mu.Unlock()
				if !had || prev.state != st.state || prev.mode != st.mode || prev.busy != st.busy {
					say("status: %s", st)
				}
			}
		case f.CmdSet == 0x02 && f.Flags == duml.FlagResponse && (f.CmdID == dlShoot || f.CmdID == dlRecord || f.CmdID == dlMode):
			select {
			case d.answers <- answer{seq: f.Seq, id: f.CmdID, payload: f.Payload, at: dg.At}:
			default:
			}
		}
	}
}

func (d *dlState) status() (camStatus, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.st, d.have
}

// dlExp drives the script.
type dlExp struct {
	ctx   context.Context
	t     *transport
	rec   *recorder
	d     *dlState
	steps []string
}

func (e *dlExp) result(format string, a ...any) {
	line := fmt.Sprintf(format, a...)
	e.steps = append(e.steps, line)
	say("RESULT %s", line)
}

// wait waits d, or until cond (if non-nil) holds on the status; it fails if the
// stream stalls or ctx ends.
func (e *dlExp) wait(d time.Duration, cond func(camStatus) bool) (bool, error) {
	end := time.Now().Add(d)
	for {
		if st, ok := e.d.status(); ok && cond != nil && cond(st) {
			return true, nil
		}
		if since := e.rec.sinceFrame(); since > stallLimit {
			return false, fmt.Errorf("%w: no complete frame for %s", errStalled, since.Round(time.Millisecond))
		}
		if time.Now().After(end) {
			return false, nil
		}
		select {
		case <-e.ctx.Done():
			return false, e.ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func (e *dlExp) phase(name string, d time.Duration) error {
	e.rec.mark(name)
	_, err := e.wait(d, nil)
	return err
}

// send sends one control frame and waits up to 5 s for its answer. With resend, a
// frame not answered within 1.5 s goes out once more with the same DUML seq (never
// for the photo). It returns the answer's first byte.
func (e *dlExp) send(ctx context.Context, id, arg uint8, resend bool) (uint8, time.Duration, error) {
	for drained := false; !drained; { // drop stale answers
		select {
		case <-e.d.answers:
		default:
			drained = true
		}
	}
	s := e.t.dlSession()
	if s == nil {
		return 0, 0, errors.New("no datalink session")
	}
	f := duml.Frame{Receiver: duml.AddrCamera, Flags: duml.FlagRequest, CmdSet: 0x02, CmdID: id, Payload: []byte{arg}}
	t0 := time.Now()
	raw, err := s.T.SendLiveControl(f)
	if err != nil {
		return 0, 0, err
	}
	seq := binary.LittleEndian.Uint16(raw[6:8])
	say("sent %s", hex.EncodeToString(raw))
	retry := time.After(1500 * time.Millisecond)
	if !resend {
		retry = nil
	}
	deadline := time.After(5 * time.Second)
	for {
		select {
		case a := <-e.d.answers:
			if a.seq != seq || a.id != id {
				continue
			}
			if len(a.payload) == 0 {
				return 0, 0, fmt.Errorf("%w: empty answer", errNoAnswer)
			}
			return a.payload[0], a.at.Sub(t0), nil
		case <-retry:
			retry = nil
			if err := s.T.ResendLiveControl(raw); err != nil {
				return 0, 0, err
			}
			say("no answer after 1.5 s: resent %s (same DUML seq)", hex.EncodeToString(raw))
		case <-deadline:
			return 0, 0, fmt.Errorf("%w within 5 s", errNoAnswer)
		case <-ctx.Done():
			return 0, 0, ctx.Err()
		}
	}
}

// step sends a command and waits up to within for the status to satisfy want.
func (e *dlExp) step(name string, id, arg uint8, resend bool, within time.Duration, want func(camStatus) bool) error {
	e.rec.mark(name)
	t0 := time.Now()
	ret, took, err := e.send(e.ctx, id, arg, resend)
	if err != nil {
		e.result("%s: %v", name, err)
		return err
	}
	if ret != 0x00 {
		st, _ := e.d.status()
		e.result("%s: REFUSED, answer %02x after %s (status %s)", name, ret, took.Round(time.Millisecond), st)
		return fmt.Errorf("%w: answer %02x", errRefused, ret)
	}
	ok, err := e.wait(within, want)
	st, _ := e.d.status()
	e.result("%s: answer 00 after %s; status %s after %s (now %s)", name, took.Round(time.Millisecond),
		map[bool]string{true: "confirmed", false: "NOT confirmed"}[ok], time.Since(t0).Round(time.Millisecond), st)
	if err != nil {
		return err
	}
	if !ok {
		return errNoConfirm
	}
	return nil
}

func (e *dlExp) mode(m uint8) error {
	return e.step("mode-"+modeName(m), dlMode, m, true, 8*time.Second, func(s camStatus) bool { return s.mode == m })
}

// dlLong is the length of the preview phases and of the recording; tests shorten it.
var dlLong = 5 * time.Second

// runDLControl is the script. pause is the wait between steps.
func runDLControl(ctx context.Context, t *transport, rec *recorder, pause time.Duration) []string {
	e := &dlExp{ctx: ctx, t: t, rec: rec, d: t.dl}
	recStarted, recStopped := false, false
	leftVideo := false
	defer func() {
		// Never leave the camera recording, or in a mode other than video, because the
		// script stopped early. Both use approved frames only.
		cctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		e.ctx = cctx
		if recStarted && !recStopped {
			ret, _, err := e.send(cctx, dlRecord, 0x00, true)
			e.result("cleanup: record stop: answer %02x, err %v", ret, err)
		}
		if st, ok := e.d.status(); leftVideo && ok && st.mode != modeVideo && !st.recording() && !st.capturing() {
			ret, _, err := e.send(cctx, dlMode, modeVideo, true)
			e.result("cleanup: mode video: answer %02x, err %v", ret, err)
		}
		e.rec.mark("done")
	}()

	e.rec.mark("waiting-live")
	if ok, err := e.wait(10*time.Second, func(camStatus) bool { return rec.sinceFrame() > 0 }); err != nil || !ok {
		e.result("waiting for the preview and the status: ok=%v err=%v", ok, err)
		return e.steps
	}
	st, have := e.d.status()
	if !have {
		e.result("%v", errNoStatus)
		return e.steps
	}
	e.result("live; status %s", st)
	if err := e.phase("preview-before", dlLong); err != nil {
		e.result("preview-before: %v", err)
		return e.steps
	}

	if st, _ := e.d.status(); st.recording() || st.capturing() {
		e.result("the camera is recording or capturing already: nothing sent")
		return e.steps
	}
	if st, _ := e.d.status(); st.mode != modeVideo {
		leftVideo = true
		if e.mode(modeVideo) != nil {
			return e.steps
		}
	}

	// Record: start, 5 s, stop.
	recStarted = true
	if e.step("record-start", dlRecord, 0x01, true, 6*time.Second, func(s camStatus) bool { return s.state&0xC0 == 0x80 }) != nil {
		return e.steps
	}
	if e.phase("recording", dlLong) != nil {
		return e.steps
	}
	if e.step("record-stop", dlRecord, 0x00, true, 8*time.Second, func(s camStatus) bool { return !s.recording() }) != nil {
		return e.steps
	}
	recStopped = true
	if e.phase("after-record", pause) != nil {
		return e.steps
	}

	// Photo mode, one photo, back to video.
	leftVideo = true
	if e.mode(modePhoto) != nil || e.phase("photo-mode", pause) != nil {
		return e.steps
	}
	st, _ = e.d.status()
	if st.mode != modePhoto || st.capturing() {
		e.result("photo: not sent (status %s)", st)
		return e.steps
	}
	before := st.photosLeft
	seen := false
	if e.step("photo", dlShoot, 0x01, false, 5*time.Second, func(s camStatus) bool {
		seen = seen || s.capturing()
		return seen || s.photosLeft != before
	}) != nil {
		return e.steps
	}
	if e.phase("after-photo", pause) != nil {
		return e.steps
	}
	if e.mode(modeVideo) != nil || e.phase("video", pause) != nil {
		return e.steps
	}

	// The other modes, each once, then back to video; stop at the first failure.
	for _, m := range []uint8{modeSlowMotion, modeTimelapse, modeHyperlapse, modeSuperNight} {
		if e.mode(m) != nil || e.phase(modeName(m), pause) != nil {
			return e.steps
		}
		if e.mode(modeVideo) != nil || e.phase("video", pause) != nil {
			return e.steps
		}
	}
	leftVideo = false
	e.phase("preview-after", dlLong)
	e.result("script complete")
	return e.steps
}

// runDLRecord is the short recording check (--dl-record): preview, record start,
// recFor, record stop, preview. With --pipe it shows whether the preview stays sharp
// while the camera records. It sends only record start and stop (and video mode
// first if the camera is in another mode).
func runDLRecord(ctx context.Context, t *transport, rec *recorder, recFor time.Duration) []string {
	e := &dlExp{ctx: ctx, t: t, rec: rec, d: t.dl}
	recStarted, recStopped := false, false
	defer func() {
		if recStarted && !recStopped {
			cctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			e.ctx = cctx
			ret, _, err := e.send(cctx, dlRecord, 0x00, true)
			e.result("cleanup: record stop: answer %02x, err %v", ret, err)
		}
		e.rec.mark("done")
	}()
	e.rec.mark("waiting-live")
	if ok, err := e.wait(10*time.Second, func(camStatus) bool { return rec.sinceFrame() > 0 }); err != nil || !ok {
		e.result("waiting for the preview and the status: ok=%v err=%v", ok, err)
		return e.steps
	}
	if e.phase("preview-before", dlLong) != nil {
		return e.steps
	}
	st, _ := e.d.status()
	if st.recording() || st.capturing() {
		e.result("the camera is recording or capturing already: nothing sent")
		return e.steps
	}
	if st.mode != modeVideo && e.mode(modeVideo) != nil {
		return e.steps
	}
	recStarted = true
	if e.step("record-start", dlRecord, 0x01, true, 6*time.Second, func(s camStatus) bool { return s.state&0xC0 == 0x80 }) != nil {
		return e.steps
	}
	if e.phase("recording", recFor) != nil {
		return e.steps
	}
	if e.step("record-stop", dlRecord, 0x00, true, 8*time.Second, func(s camStatus) bool { return !s.recording() }) != nil {
		return e.steps
	}
	recStopped = true
	e.phase("preview-after", dlLong)
	e.result("recording check complete")
	return e.steps
}
