package osmo

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/Padomart/osmo-sync/internal/ble"
	"github.com/Padomart/osmo-sync/internal/datalink"
	"github.com/Padomart/osmo-sync/internal/debuglog"
	"github.com/Padomart/osmo-sync/internal/download"
	"github.com/Padomart/osmo-sync/internal/duml"
	"github.com/Padomart/osmo-sync/internal/manifest"
	"github.com/Padomart/osmo-sync/internal/safety"
	"github.com/Padomart/osmo-sync/internal/wifi"
)

// realTransport reaches a real camera.
type realTransport struct {
	log    *debuglog.Logger
	policy safety.Policy

	mu   sync.Mutex
	seen map[string]ble.Found // by ID, from the last scans
}

func newRealTransport(log *debuglog.Logger, policy safety.Policy) *realTransport {
	return &realTransport{log: log, policy: policy, seen: map[string]ble.Found{}}
}

func cameraOf(f ble.Found) Camera {
	return Camera{Name: f.Name, ID: f.ID(), RSSI: f.RSSI, ModelID: f.Advert.ModelID, Model: f.Advert.ModelName()}
}

func (t *realTransport) Scan(ctx context.Context, timeout time.Duration, stop func(Camera) bool) ([]Camera, int, error) {
	var fn func(ble.Found) bool
	if stop != nil {
		fn = func(f ble.Found) bool { return stop(cameraOf(f)) }
	}
	found, others, err := ble.Scan(ctx, timeout, t.log, fn)
	t.mu.Lock()
	defer t.mu.Unlock()
	cams := make([]Camera, 0, len(found))
	for _, f := range found {
		t.seen[f.ID()] = f
		cams = append(cams, cameraOf(f))
	}
	return cams, others, err
}

func (t *realTransport) found(cam Camera) (ble.Found, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	f, ok := t.seen[cam.ID]
	if !ok {
		return ble.Found{}, withKind(ErrCameraNotFound, fmt.Errorf("camera %s has not been seen in a scan", cam.ID))
	}
	return f, nil
}

func batteryOf(b ble.Battery) Battery {
	return Battery{Percent: b.Percent, MilliVolts: b.MilliVolts, MilliAmps: b.MilliAmps}
}

func sayTo(note func(string)) func(format string, a ...any) {
	return func(format string, a ...any) {
		if note != nil {
			note(fmt.Sprintf(format, a...))
		}
	}
}

func (t *realTransport) Wake(ctx context.Context, cam Camera, req WakeRequest) (WakeResult, error) {
	f, err := t.found(cam)
	if err != nil {
		return WakeResult{}, err
	}
	say := sayTo(req.Note)
	link, err := ble.Connect(ctx, f, ble.Options{Policy: t.policy, Log: t.log, AutoReply: true, Status: say})
	if err != nil {
		return WakeResult{}, err
	}
	res, err := ble.Wake(ctx, link, ble.WakeOptions{
		Identifier: req.Identifier, Keepalive: req.Keepalive, Log: t.log, Status: say,
		ApprovalNeeded: func() {
			if req.ApprovalNeeded != nil {
				req.ApprovalNeeded(ble.DefaultTimings.Approval)
			}
		},
	})
	out := WakeResult{Pair: PairState(res.Pair), SSID: res.SSID, Password: res.Password}
	if !req.KeepOpen {
		link.Close()
		return out, err
	}
	stop := func() {}
	if req.Keepalive {
		kctx, cancel := context.WithCancel(context.Background())
		ble.StartKeepalive(kctx, link, time.Second)
		stop = cancel
	}
	out.Close = func() error {
		stop()
		return link.Close()
	}
	return out, err
}

func (t *realTransport) Battery(ctx context.Context, cam Camera) (Battery, error) {
	f, err := t.found(cam)
	if err != nil {
		return Battery{}, err
	}
	link, err := ble.Connect(ctx, f, ble.Options{Policy: t.policy, Log: t.log, AutoReply: true})
	if err != nil {
		return Battery{}, err
	}
	defer link.Close()
	// The camera pushes 0x0d/0x02 about once a second (docs/PROTOCOL.md §2.7).
	deadline := time.After(4 * time.Second)
	for {
		select {
		case in := <-link.Frames:
			if in.Frame.CmdSet == 0x0D && in.Frame.CmdID == 0x02 {
				if b, ok := ble.DecodeBattery(in.Frame.Payload); ok {
					return batteryOf(b), nil
				}
			}
		case <-link.Gone():
			return Battery{}, withKind(ErrCameraDisconnected, fmt.Errorf("camera disconnected (%v)", link.GoneErr()))
		case <-deadline:
			return Battery{}, errors.New("the camera did not report its battery within 4 s")
		case <-ctx.Done():
			return Battery{}, ctx.Err()
		}
	}
}

func (t *realTransport) Probe(ctx context.Context, cam Camera, req ProbeRequest) (ProbeStats, error) {
	var st ProbeStats
	f, err := t.found(cam)
	if err != nil {
		return st, err
	}
	t0 := time.Now()
	say := sayTo(req.Note)
	link, err := ble.Connect(ctx, f, ble.Options{Policy: t.policy, Log: t.log, AutoReply: true, Status: say})
	if err != nil {
		return st, err
	}
	defer link.Close()
	if !req.NoPing {
		fr := ble.SessionOpen()
		say("send 0x00/0x2b [04 00] -> 0xF0 (session open, seq %04x)", fr.Seq)
		if err := link.Send(fr); err != nil {
			return st, err
		}
		st.Pinged = true
	}
	if req.Listening != nil {
		req.Listening(req.Listen)
	}
	deadline := time.After(req.Listen)
loop:
	for {
		select {
		case in := <-link.Frames:
			fr := in.Frame
			desc := fr.String()
			if debuglog.Secret(fr) {
				desc = fmt.Sprintf("%02x->%02x seq=%04x flags=%02x cmd=%s len=%d payload=<redacted>", fr.Sender, fr.Receiver, fr.Seq, fr.Flags, fr.Cmd(), len(fr.Payload))
			}
			note := ""
			switch {
			case fr.CmdSet == 0x0D && fr.CmdID == 0x02:
				if b, ok := ble.DecodeBattery(fr.Payload); ok {
					note = "<- " + b.String()
				}
			case fr.Flags == 0x40:
				note = "<- camera request, auto-replied"
			case fr.CmdSet == 0x00 && fr.CmdID == 0x2B && fr.Seq == ble.SeqSessionPing && fr.Flags&0x80 != 0:
				note = "<- reply to our session open"
				st.SessionOpenReply = true
			}
			if req.Frame != nil {
				req.Frame(ProbeFrame{At: in.At.Sub(t0), Char: in.Char, Desc: desc, Note: note})
			}
		case <-link.Gone():
			say("camera disconnected (%v)", link.GoneErr())
			break loop
		case <-deadline:
			break loop
		case <-ctx.Done():
			break loop
		}
	}
	st.Received, st.Replies, st.Invalid = link.Stats()
	return st, ctx.Err()
}

func (t *realTransport) WiFi() (WiFi, error) {
	b, err := wifi.New(t.log)
	if err != nil {
		return nil, err
	}
	return wifiAdapter{b}, nil
}

// wifiAdapter turns a wifi.Backend into a WiFi.
type wifiAdapter struct{ b wifi.Backend }

func (w wifiAdapter) Prepare(ctx context.Context) error { return w.b.Prepare(ctx) }
func (w wifiAdapter) Interface() string                 { return w.b.Interface() }
func (w wifiAdapter) Connect(ctx context.Context, ssid, password string, timeout time.Duration, note func(string)) (string, error) {
	return w.b.Connect(ctx, ssid, password, timeout, wifi.Say(sayTo(note)))
}
func (w wifiAdapter) Restore(cameraSSID, homeSSID string, note func(string)) error {
	return w.b.Restore(cameraSSID, homeSSID, wifi.Say(sayTo(note)))
}

func (t *realTransport) Open(ctx context.Context, req OpenRequest) (Session, error) {
	say := sayTo(req.Note)
	opts := datalink.Options{LocalIP: req.LocalAddr, Policy: t.policy, Log: t.log, Say: say, SyncTime: req.SyncTime}
	s, err := datalink.Open(ctx, opts)
	if err != nil {
		return nil, err
	}
	answered, err := s.Register()
	if err == nil && !answered {
		// A session the camera does not answer stays deaf: it drops our writes for good.
		// A fresh one, with a new session id and base, starts a clean receive window.
		say("the camera did not answer register: opening a fresh datalink session")
		s.T.Close()
		if s, err = datalink.Open(ctx, opts); err != nil {
			return nil, err
		}
		answered, err = s.Register()
		if err == nil && !answered && req.Warn != nil {
			req.Warn("the camera still does not answer; carrying on")
		}
	}
	if err == nil && req.SyncTime {
		err = s.SyncTime(req.Now, req.TimeZone)
	}
	held := false
	if err == nil {
		held, err = s.EnterPlayback(ctx)
	}
	if err != nil {
		s.Close()
		return nil, err
	}
	if !held && req.Warn != nil {
		req.Warn("the camera did not confirm playback mode; listing may be incomplete")
	}
	return startSession(dlHolder{s}, t.log, held, req.Warn), nil
}

// holder is the part of a datalink session the hold loop uses (a seam for tests).
type holder interface {
	Hold(ctx context.Context, fn datalink.TickFunc) error
	SetOnSend(func([]byte))
	Status() datalink.Status
	LocalIP() string
	Close() error
}

type dlHolder struct{ s *datalink.Session }

func (h dlHolder) Hold(ctx context.Context, fn datalink.TickFunc) error { return h.s.Hold(ctx, fn) }
func (h dlHolder) SetOnSend(f func([]byte))                             { h.s.T.OnSend = f }
func (h dlHolder) Status() datalink.Status                              { return h.s.Status }
func (h dlHolder) LocalIP() string                                      { return h.s.T.LocalIP() }
func (h dlHolder) Close() error                                         { return h.s.Close() }

func startSession(h holder, log *debuglog.Logger, held bool, warn func(string)) *realSession {
	rs := &realSession{s: h, log: log, held: held, warn: warn, jobs: make(chan *job), stopped: make(chan struct{})}
	rs.status = h.Status()
	ctx, cancel := context.WithCancel(context.Background())
	rs.cancel = cancel
	go rs.loop(ctx)
	return rs
}

// job is work for the hold loop: fn runs on every tick until it reports done.
type job struct {
	ctx    context.Context
	fn     datalink.TickFunc
	onSend func([]byte)
	done   chan error
}

// realSession keeps the camera in playback with one goroutine running the datalink's
// hold loop for as long as the session is open (the datalink is single-goroutine).
// List runs its work as jobs inside that loop; HTTP downloads need no datalink traffic
// and run beside it.
type realSession struct {
	s      holder
	log    *debuglog.Logger
	held   bool
	warn   func(string)
	jobs   chan *job
	cancel context.CancelFunc

	stopped chan struct{} // closed when the loop has ended
	loopErr error         // why it ended; read after stopped

	mu     sync.Mutex
	status datalink.Status
}

func (r *realSession) loop(ctx context.Context) {
	defer close(r.stopped)
	var cur *job
	finished := false // cur reported done; its last frames went out at the end of that tick
	finish := func(err error) {
		r.s.SetOnSend(nil)
		cur.done <- err
		cur, finished = nil, false
	}
	err := r.s.Hold(ctx, func(tick int, dgs []datalink.Datagram) ([]duml.Frame, bool) {
		r.mu.Lock()
		r.status = r.s.Status()
		r.mu.Unlock()
		if cur != nil && finished {
			finish(nil)
		}
		if cur == nil {
			select {
			case cur = <-r.jobs:
				r.s.SetOnSend(cur.onSend)
			default:
				return nil, false
			}
		}
		if err := cur.ctx.Err(); err != nil {
			finish(err)
			return nil, false
		}
		send, done := cur.fn(tick, dgs)
		finished = done
		return send, false
	})
	if cur != nil {
		if finished {
			err = nil
		}
		finish(err)
	}
	r.loopErr = err
	if ctx.Err() == nil && r.warn != nil {
		// HTTP does not need the datalink to move bytes; downloads carry on.
		r.warn(fmt.Sprintf("datalink hold stopped (%v); downloads continue", err))
	}
}

// run hands fn to the hold loop and waits for it.
func (r *realSession) run(ctx context.Context, fn datalink.TickFunc, onSend func([]byte)) error {
	j := &job{ctx: ctx, fn: fn, onSend: onSend, done: make(chan error, 1)}
	select {
	case r.jobs <- j:
	case <-r.stopped:
		return withKind(ErrSessionExpired, fmt.Errorf("the datalink is closed (%v)", r.loopErr))
	case <-ctx.Done():
		return ctx.Err()
	}
	return <-j.done
}

func (r *realSession) Playback() bool { return r.held }

func (r *realSession) Status() SessionStatus {
	r.mu.Lock()
	st := r.status
	r.mu.Unlock()
	out := SessionStatus{StorageTotal: int64(st.StorageTotal) << 20, StorageFree: int64(st.StorageFree) << 20}
	if st.Playback != nil {
		out.PlaybackKnown, out.Playback = true, *st.Playback
	}
	if st.HaveBattery {
		b := batteryOf(st.Battery)
		out.Battery = &b
	}
	return out
}

func (r *realSession) HTTP() (string, *http.Client) {
	c := download.NewClient(datalink.CameraIP, r.s.LocalIP(), r.log)
	return c.Base, c.HTTP
}

func (r *realSession) List(ctx context.Context, req ListRequest) ([]File, error) {
	say := func(format string, a ...any) {
		r.log.Eventf("list: "+format, a...)
		sayTo(req.Note)(format, a...)
	}
	l := manifest.NewLister()
	l.Log = say
	l.Page = req.Page
	var onSend func([]byte)
	if req.Dump != nil {
		l.Dump = req.Dump
		onSend = l.Sent
	}
	if err := r.run(ctx, l.Tick, onSend); err != nil {
		return fromManifest(l.Files()), err
	}
	if l.NoAnswer() {
		return nil, withKind(ErrSessionExpired, errors.New("the camera did not answer the list request at all (not even \"empty\"); "+
			"nothing was listed or downloaded"))
	}
	if l.Truncated && req.Warn != nil {
		req.Warn("a page did not finish in time; the list may be incomplete")
	}
	files := l.Files()
	// Bursts, interval series and looping recordings are listed by their first member
	// only; expand each into all of its files.
	if leads := manifest.Leads(files); len(leads) > 0 {
		e := manifest.NewExpander(leads)
		e.Log = say
		var onSend func([]byte)
		if req.Dump != nil {
			e.Dump = req.Dump
			onSend = e.Sent
		}
		if req.Expanding != nil {
			req.Expanding(len(leads))
		}
		if err := r.run(ctx, e.Tick, onSend); err != nil {
			return fromManifest(e.Apply(files)), err
		}
		files = e.Apply(files)
	}
	return fromManifest(files), nil
}

func (r *realSession) Close() error {
	r.cancel()
	<-r.stopped
	return r.s.Close()
}
