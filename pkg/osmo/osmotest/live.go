package osmotest

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/Padomart/osmo-sync/internal/h264"
	"github.com/Padomart/osmo-sync/pkg/osmo"
)

// The A5P's preview parameter sets (1280×720), from our own capture.
var (
	liveSPS = []byte{0x67, 0x64, 0x00, 0x20, 0xac, 0xb4, 0x02, 0x80, 0x2d, 0xd3, 0x50, 0x10, 0x10, 0x10, 0x6d, 0x0a, 0x13, 0x50}
	livePPS = []byte{0x68, 0xee, 0x06, 0xf2, 0xc0}
)

// LiveView starts a fake preview; it fails unless the fake Wi-Fi joined the camera
// network, or while a remote link is open (the camera offers no Bluetooth then).
func (t *Transport) LiveView(ctx context.Context, req osmo.LiveViewRequest) (osmo.LiveSession, error) {
	if t.cam.LiveErr != nil {
		return nil, t.cam.LiveErr
	}
	if !t.OnCameraNetwork() {
		return nil, fmt.Errorf("not on the camera network")
	}
	if t.RemotesOpen() > 0 {
		return nil, fmt.Errorf("fake camera: datalink opened while a remote link is open")
	}
	if err := sleep(ctx, t.cam.OpenDelay); err != nil {
		return nil, err
	}
	l := &liveSession{t: t, req: req, stop: make(chan struct{}), done: make(chan struct{}), drop: make(chan error, 1)}
	t.mu.Lock()
	t.live++
	t.liveViews++
	t.liveRestart = true
	t.liveDrops = append(t.liveDrops, l.drop)
	t.mu.Unlock()
	go l.run()
	return l, nil
}

// LiveSessions is the number of live-view sessions open.
func (t *Transport) LiveSessions() int { t.mu.Lock(); defer t.mu.Unlock(); return t.live }

// LiveViews is the number of live-view sessions opened so far.
func (t *Transport) LiveViews() int { t.mu.Lock(); defer t.mu.Unlock(); return t.liveViews }

// StopVideo stops the preview frames (the camera goes silent); StartVideo resumes
// them. The status keeps coming.
func (t *Transport) StopVideo()  { t.mu.Lock(); t.videoOff = true; t.mu.Unlock() }
func (t *Transport) StartVideo() { t.mu.Lock(); t.videoOff = false; t.mu.Unlock() }

// LoseFrames makes the next n frames never arrive.
func (t *Transport) LoseFrames(n int) { t.mu.Lock(); t.loseFrames += n; t.mu.Unlock() }

// DropLive ends the open live-view sessions on their own with err, as a datalink
// that failed (this computer left the camera's network).
func (t *Transport) DropLive(err error) {
	t.mu.Lock()
	drops := t.liveDrops
	t.liveDrops = nil
	t.mu.Unlock()
	for _, d := range drops {
		select {
		case d <- err:
		default:
		}
	}
}

type liveSession struct {
	t    *Transport
	req  osmo.LiveViewRequest
	cmd  sync.Mutex
	stop chan struct{}
	drop chan error
	done chan struct{}

	mu     sync.Mutex
	err    error
	closed bool
}

func (l *liveSession) run() {
	defer close(l.done)
	every := l.t.cam.LiveFrameEvery
	if every <= 0 {
		every = 10 * time.Millisecond
	}
	keyEvery := l.t.cam.LiveKeyEvery
	if keyEvery <= 0 {
		keyEvery = 10
	}
	clip := splitClip(l.t.cam.LiveClip)
	pos := 0 // the next clip frame
	frames := time.NewTicker(every)
	defer frames.Stop()
	status := time.NewTicker(l.t.cam.StatusEvery)
	defer status.Stop()
	var n, sinceKey, lost int
	var ts uint32
	decodable := false
	for {
		select {
		case <-l.stop:
			return
		case err := <-l.drop:
			l.mu.Lock()
			l.err = err
			l.mu.Unlock()
			return
		case <-status.C:
			if l.req.Status != nil {
				l.req.Status(l.t.liveStatus())
			}
		case now := <-frames.C:
			t := l.t
			t.mu.Lock()
			off, saving := t.videoOff, now.Before(t.savingTill)
			restart := t.liveRestart
			t.liveRestart = false
			skip := t.loseFrames > 0
			if skip {
				t.loseFrames--
			}
			t.mu.Unlock()
			if restart {
				ts, sinceKey, pos = 0, keyEvery, 0
			}
			if off || saving {
				continue
			}
			var au []byte
			var key bool
			if len(clip) > 0 {
				au, key = clip[pos].au, clip[pos].key
				pos = (pos + 1) % len(clip)
			} else {
				key = sinceKey >= keyEvery-1 || n == 0
				au = liveAU(key, n+1)
			}
			if key {
				sinceKey = 0
			} else {
				sinceKey++
			}
			n++
			fts := ts
			ts += uint32(every / time.Millisecond)
			if skip {
				lost++
				decodable = false
				continue
			}
			if key {
				decodable = true
			}
			if l.req.Frame != nil {
				l.req.Frame(osmo.LiveFrame{AU: au, Keyframe: key, Decodable: decodable,
					Timestamp: fts, Arrived: now, Lost: lost})
			}
			lost = 0
		}
	}
}

// clipFrame is one access unit of a LiveClip, in the camera's form.
type clipFrame struct {
	au  []byte
	key bool
}

// splitClip cuts an Annex B stream into access units at its delimiters and puts
// each in the camera's form: SPS and PPS before every IDR slice, the slices, then
// an SEI and a delimiter. Its own SEIs are left out. A stream that does not start
// with a keyframe is cut to its first one.
func splitClip(b []byte) []clipFrame {
	var frames []clipFrame
	var sps, pps []byte
	var cur [][]byte
	key := false
	flush := func() {
		if len(cur) == 0 || len(frames) == 0 && !key {
			cur, key = nil, false
			return
		}
		var au []byte
		nal := func(n []byte) { au = append(append(au, 0, 0, 0, 1), n...) }
		if key {
			nal(sps)
			nal(pps)
		}
		for _, n := range cur {
			nal(n)
		}
		nal([]byte{0x06, 0x00, 0x01, 0x80})
		nal([]byte{0x09, 0xf0})
		frames = append(frames, clipFrame{au: au, key: key})
		cur, key = nil, false
	}
	for _, n := range h264.NALs(b) {
		switch h264.Type(n) {
		case h264.TypeAUD:
			flush()
		case h264.TypeSPS:
			sps = n
		case h264.TypePPS:
			pps = n
		case h264.TypeIDR:
			key = sps != nil && pps != nil
			cur = append(cur, n)
		case h264.TypeSlice:
			cur = append(cur, n)
		}
	}
	flush()
	return frames
}

// liveAU is a frame's access unit as the camera sends it: SPS, PPS and an IDR slice
// (or a P slice), then an SEI and a delimiter.
func liveAU(key bool, n int) []byte {
	var au []byte
	nal := func(b ...byte) { au = append(append(au, 0, 0, 0, 1), b...) }
	if key {
		nal(liveSPS...)
		nal(livePPS...)
		nal(0x65, 0x88, 0x84, byte(n))
	} else {
		nal(0x41, 0x9a, 0x02, byte(n))
	}
	nal(0x06, 0x00, 0x01, 0x80)
	nal(0x09, 0xf0)
	return au
}

// liveStatus is the status as the datalink carries it during live view.
func (t *Transport) liveStatus() osmo.LiveStatus {
	t.mu.Lock()
	defer t.mu.Unlock()
	st := t.status
	st.ModeName, st.ModeParams, st.Overheat, st.Asleep = "", "", 0, false // not in 0x02/0x80
	if st.StorageTotalMB == 0 {
		st.StorageTotalMB = 128000 // 0x02/0x80 has the capacity
	}
	return osmo.LiveStatus{CameraStatus: st, SavingPhoto: time.Now().Before(t.savingTill) && st.State != osmo.StateCapturing, At: time.Now()}
}

// command records cmd and answers as Camera says; apply changes the status.
func (l *liveSession) command(ctx context.Context, cmd string, apply func()) error {
	l.cmd.Lock()
	defer l.cmd.Unlock()
	select {
	case <-l.done:
		return fmt.Errorf("fake camera: %w: the live-view datalink is closed", osmo.ErrDatalink)
	default:
	}
	r := &remote{t: l.t, control: true}
	return r.command(ctx, cmd, apply)
}

func (l *liveSession) Record(ctx context.Context, action osmo.RecordAction) error {
	return l.command(ctx, "record "+action.String(), func() { l.t.applyRecord(action) })
}

func (l *liveSession) Photo(ctx context.Context) error {
	return l.command(ctx, "photo", func() { l.t.applyRecord(osmo.RecordStart) })
}

func (l *liveSession) SetMode(ctx context.Context, mode osmo.CameraMode) error {
	for _, m := range osmo.LiveViewModes() {
		if m == mode {
			return l.command(ctx, "mode "+mode.String(), func() { l.t.applyMode(mode) })
		}
	}
	return fmt.Errorf("fake camera: mode %s is not in the live-view control profile", mode)
}

func (l *liveSession) Done() <-chan struct{} { return l.done }

func (l *liveSession) Err() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.err
}

func (l *liveSession) Close() error {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return nil
	}
	l.closed = true
	l.mu.Unlock()
	close(l.stop)
	<-l.done
	l.t.mu.Lock()
	l.t.live--
	l.t.mu.Unlock()
	return nil
}
