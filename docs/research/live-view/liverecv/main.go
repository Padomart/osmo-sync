// Command liverecv is a research tool, never shipped: it opens the camera's datalink
// the way osmo-sync does, but never asks for playback mode, and records what the
// camera streams (pktType 0x02, presumably the live view) for a while.
//
// See docs/research/LIVE_VIEW.md, "Spike plan", step 1.
//
// It sends only frames osmo-sync already sends and internal/safety already allows:
// the TCP 7001 poke, the datalink handshake, ACKs, registration (0x00/0x81,
// 0x00/0x88, 0x03/0xDA) and the 0x00/0x88 presence beat. It never sends 0x02/0x0c
// (playback) or anything else. The Bluetooth wake, the Wi-Fi join and restore, the
// pairing identity and the camera lock come from pkg/osmo, through a Transport of
// its own; that Transport uses internal/ packages, which is why this lives in the
// module and not as a separate program.
//
// Output (in --out, default ./liverecv-<time>):
//
//	capture.pcap  every datagram received, wrapped in Ethernet/IPv4/UDP headers so
//	              Wireshark and stream_probe.py read it
//	stream.bin    the 0x02 payloads in arrival order, --skip bytes dropped from each
//	stream.h264   the H.264 elementary stream (Annex B): the 0x02 datagrams put back
//	              together into frames by their fragment header; incomplete frames
//	              are dropped
//	frames.csv    one line per frame: id, fragments, bytes, arrival of its first and
//	              last datagram, whether it carries an IDR slice
//	rate.csv      per-second packets and bytes of the 0x02 stream
//
// Each 0x02 datagram is the 8-byte datalink header, a 12-byte fragment header and
// up to 1452 bytes of the frame (LIVE_VIEW.md, "Step 1 results"):
//
//	8..9    varies, meaning unknown
//	10..11  the datalink seq again
//	12..15  zero
//	16      frame id (u8, +1 per frame)
//	17..18  u16 LE: bits 0-6 fragment count, bits 7-12 fragment index, bits 13-15
//	        constant within a frame, meaning unknown
//	19      constant within a frame, meaning unknown
//
// With --pipe the complete frames also go to stdout, for example into ffplay, to
// watch the stream live and measure latency (LIVE_VIEW.md, step 3): from the first
// IDR on, and without the DJI metadata NAL (header byte 0xff) and the SEI, which
// only make decoders complain (--pipe-raw keeps them). The pipe never holds up the
// receive loop: frames it cannot take at once are dropped and counted.
package main

import (
	"context"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"sync"
	"syscall"
	"time"

	"github.com/Padomart/osmo-sync/internal/ble"
	"github.com/Padomart/osmo-sync/internal/datalink"
	"github.com/Padomart/osmo-sync/internal/debuglog"
	"github.com/Padomart/osmo-sync/internal/duml"
	"github.com/Padomart/osmo-sync/internal/safety"
	"github.com/Padomart/osmo-sync/internal/wifi"
	"github.com/Padomart/osmo-sync/pkg/osmo"
)

const typeStream = 0x02 // docs/PROTOCOL.md §4.2

func main() {
	var (
		seconds = flag.Duration("for", 10*time.Second, "how long to record once the datalink is up")
		out     = flag.String("out", "", "output folder (default: ./liverecv-<time>)")
		skip    = flag.Int("skip", datalink.HeaderLen, "bytes to drop from each 0x02 datagram in stream.bin / --pipe")
		pipe    = flag.Bool("pipe", false, "also write the reassembled H.264 frames to stdout (for ffplay)")
		pipeRaw = flag.Bool("pipe-raw", false, "with --pipe: send frames as received (keep the 0xff NAL and SEI, do not wait for an IDR)")
		camera  = flag.String("camera", "", "camera to use: part of its BLE name, or its ID (default: the Action 5 Pro)")
		ack     = flag.Duration("ack", 30*time.Millisecond, "receive slice; an ACK goes out after each")
		debug   = flag.Bool("debug", false, "also write the osmo-sync hex-dump debug log (large: every 0x02 datagram)")
		replay  = flag.String("replay", "", "no camera: run a capture.pcap written earlier through the recorder into --out")
		withCtl = flag.Bool("with-control", false, "run the control-during-live-view script (LIVE_VIEW.md) instead of recording for --for")
		bleDiag = flag.Bool("ble-diag", false, "run the Bluetooth diagnostic during live view (scans and a write-free GATT connect; no frames)")
		stepDur = flag.Duration("step", 10*time.Second, "with --with-control: length of the long phases")
		short   = flag.Duration("short", 5*time.Second, "with --with-control: length of the phases around the photo")
		dlCtl   = flag.Bool("dl-control", false, "run the control-over-the-datalink test (LIVE_VIEW.md): record, photo, modes, under safety.CheckLiveControl")
		pause   = flag.Duration("pause", 3*time.Second, "with --dl-control: wait between steps")
		dlRec   = flag.Duration("dl-record", 0, "record for this long under live-view control (preview, start, wait, stop, preview); 0 = off")
	)
	flag.Parse()
	pipeClean = !*pipeRaw
	if *replay != "" {
		if err := replayPcap(*replay, *out, *skip, *pipe); err != nil {
			fmt.Fprintln(os.Stderr, "liverecv:", err)
			os.Exit(1)
		}
		return
	}
	var script func(ctx context.Context, t *transport, rec *recorder) []string
	switch {
	case btoi(*withCtl)+btoi(*bleDiag)+btoi(*dlCtl)+btoi(*dlRec > 0) > 1:
		fmt.Fprintln(os.Stderr, "liverecv: --with-control, --ble-diag, --dl-control and --dl-record are separate runs")
		os.Exit(2)
	case *dlRec > 0:
		script = func(ctx context.Context, t *transport, rec *recorder) []string {
			return runDLRecord(ctx, t, rec, *dlRec)
		}
	case *dlCtl:
		script = func(ctx context.Context, t *transport, rec *recorder) []string {
			return runDLControl(ctx, t, rec, *pause)
		}
	case *withCtl:
		script = func(ctx context.Context, t *transport, rec *recorder) []string {
			return runControlExperiment(ctx, t, rec, *stepDur, *short)
		}
	case *bleDiag:
		script = func(ctx context.Context, t *transport, rec *recorder) []string {
			return runBLEDiag(ctx, t, rec, *stepDur)
		}
	}
	if err := run(*seconds, *out, *skip, *pipe, *camera, *ack, *debug, script); err != nil {
		fmt.Fprintln(os.Stderr, "liverecv:", err)
		os.Exit(1)
	}
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

func say(format string, a ...any) {
	fmt.Fprintf(os.Stderr, time.Now().Format("15:04:05.000")+"  "+format+"\n", a...)
}

func run(dur time.Duration, out string, skip int, pipe bool, camera string, ack time.Duration, debug bool,
	script func(context.Context, *transport, *recorder) []string) error {
	if out == "" {
		out = "liverecv-" + time.Now().Format("20060102-150405")
	}
	if err := os.MkdirAll(out, 0o700); err != nil {
		return err
	}
	var log *debuglog.Logger
	if debug {
		l, err := debuglog.Open(filepath.Join(out, "debug.log"))
		if err != nil {
			return err
		}
		defer l.Close()
		log = l
	}
	rec, err := newRecorder(out, skip, pipe)
	if err != nil {
		return err
	}
	defer rec.close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	events := make(chan osmo.Event, 64)
	go func() {
		for e := range events {
			switch e := e.(type) {
			case osmo.Note:
				say("%s", e.Message)
			case osmo.Warning:
				say("warning: %s", e.Message)
			case osmo.StateChanged:
			default:
				say("%s", e.Type())
			}
		}
	}()
	t := &transport{log: log, rec: rec, ack: ack, dl: newDLState()}
	c, err := osmo.New(osmo.Options{Camera: camera, Events: events, Transport: t})
	if err != nil {
		return err
	}
	say("connecting (Bluetooth wake, camera Wi-Fi, datalink; no playback mode)...")
	if err := c.Connect(ctx); err != nil {
		return err
	}
	var steps []string
	if script != nil {
		say("running the script (Ctrl-C stops it; Wi-Fi is restored either way)...")
		steps = script(ctx, t, rec)
	} else {
		say("recording for %s (Ctrl-C to stop early)...", dur)
		select {
		case <-ctx.Done():
		case <-time.After(dur):
		}
	}
	derr := c.Disconnect() // stops the recorder, closes the datalink, restores Wi-Fi
	rec.summary(out)
	if len(steps) > 0 {
		say("script results:")
		for _, s := range steps {
			say("  %s", s)
		}
	}
	return derr
}

// transport is osmo.Transport with the real Bluetooth and Wi-Fi, and an Open that
// records instead of entering playback. It mirrors pkg/osmo's real transport.
type transport struct {
	log *debuglog.Logger
	rec *recorder
	ack time.Duration

	mu        sync.Mutex
	seen      map[string]ble.Found
	woken     ble.Found    // the camera Wake connected to
	wakeClose func() error // closes the DUML Bluetooth link of the wake, once

	dl  *dlState          // --dl-control: status and answers seen by the loop
	dls *datalink.Session // the open datalink session, for --dl-control
}

func (t *transport) dlSession() *datalink.Session {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.dls
}

func (t *transport) found() ble.Found {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.woken
}

// closeWake closes the DUML Bluetooth link kept open since the wake (KeepOpen).
func (t *transport) closeWake() {
	t.mu.Lock()
	c := t.wakeClose
	t.mu.Unlock()
	if c != nil {
		c()
	}
}

var errUnsupported = errors.New("not supported by liverecv")

func (t *transport) Scan(ctx context.Context, timeout time.Duration, stop func(osmo.Camera) bool) ([]osmo.Camera, int, error) {
	cameraOf := func(f ble.Found) osmo.Camera {
		return osmo.Camera{Name: f.Name, ID: f.ID(), RSSI: f.RSSI, ModelID: f.Advert.ModelID, Model: f.Advert.ModelName()}
	}
	var fn func(ble.Found) bool
	if stop != nil {
		fn = func(f ble.Found) bool { return stop(cameraOf(f)) }
	}
	found, others, err := ble.Scan(ctx, timeout, t.log, fn)
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.seen == nil {
		t.seen = map[string]ble.Found{}
	}
	var cams []osmo.Camera
	for _, f := range found {
		t.seen[f.ID()] = f
		cams = append(cams, cameraOf(f))
	}
	return cams, others, err
}

func (t *transport) Wake(ctx context.Context, cam osmo.Camera, req osmo.WakeRequest) (osmo.WakeResult, error) {
	t.mu.Lock()
	f, ok := t.seen[cam.ID]
	t.mu.Unlock()
	if !ok {
		return osmo.WakeResult{}, fmt.Errorf("camera %s not seen in a scan", cam.ID)
	}
	note := func(format string, a ...any) {
		if req.Note != nil {
			req.Note(fmt.Sprintf(format, a...))
		}
	}
	link, err := ble.Connect(ctx, f, ble.Options{Policy: safety.Policy{}, Log: t.log, AutoReply: true, Status: note})
	if err != nil {
		return osmo.WakeResult{}, err
	}
	res, err := ble.Wake(ctx, link, ble.WakeOptions{
		Identifier: req.Identifier, Log: t.log, Status: note,
		ApprovalNeeded: func() {
			if req.ApprovalNeeded != nil {
				req.ApprovalNeeded(ble.DefaultTimings.Approval)
			}
		},
	})
	w := osmo.WakeResult{Pair: osmo.PairState(res.Pair), SSID: res.SSID, Password: res.Password}
	if !req.KeepOpen {
		link.Close()
		return w, err
	}
	var once sync.Once
	var cerr error
	w.Close = func() error {
		once.Do(func() { cerr = link.Close(); say("DUML Bluetooth link closed") })
		return cerr
	}
	t.mu.Lock()
	t.woken, t.wakeClose = f, w.Close
	t.mu.Unlock()
	return w, err
}

func (t *transport) WiFi() (osmo.WiFi, error) {
	b, err := wifi.New(t.log)
	if err != nil {
		return nil, err
	}
	return wifiAdapter{b}, nil
}

type wifiAdapter struct{ b wifi.Backend }

func (w wifiAdapter) Prepare(ctx context.Context) error { return w.b.Prepare(ctx) }
func (w wifiAdapter) Interface() string                 { return w.b.Interface() }
func (w wifiAdapter) Connect(ctx context.Context, ssid, password string, timeout time.Duration, note func(string)) (string, error) {
	return w.b.Connect(ctx, ssid, password, timeout, wifi.Say(func(f string, a ...any) { note(fmt.Sprintf(f, a...)) }))
}
func (w wifiAdapter) Restore(cameraSSID, homeSSID string, note func(string)) error {
	return w.b.Restore(cameraSSID, homeSSID, wifi.Say(func(f string, a ...any) { note(fmt.Sprintf(f, a...)) }))
}

// Open brings the datalink up and registers, exactly as osmo-sync does, then starts
// the receive loop. It never calls EnterPlayback.
func (t *transport) Open(ctx context.Context, req osmo.OpenRequest) (osmo.Session, error) {
	opts := datalink.Options{LocalIP: req.LocalAddr, Policy: safety.Policy{}, Log: t.log, Say: say}
	s, err := datalink.Open(ctx, opts)
	if err != nil {
		return nil, err
	}
	t.rec.local = net.ParseIP(req.LocalAddr).To4()
	t.rec.port = s.T.Port()
	answered, err := s.Register()
	if err == nil && !answered {
		say("the camera did not answer register: opening a fresh datalink session")
		s.T.Close()
		if s, err = datalink.Open(ctx, opts); err != nil {
			return nil, err
		}
		answered, err = s.Register()
		if err == nil && !answered {
			say("the camera still does not answer; carrying on (the stream may still flow)")
		}
	}
	if err != nil {
		s.Close()
		return nil, err
	}
	t.mu.Lock()
	t.dls = s
	t.mu.Unlock()
	lctx, cancel := context.WithCancel(context.Background())
	r := &session{s: s, cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(r.done)
		if err := t.loop(lctx, s); err != nil && lctx.Err() == nil {
			say("receive loop: %v", err)
		}
	}()
	return r, nil
}

// presence is the 0x00/0x88 "APP" beat, byte for byte what datalink's hold loop sends.
var presence = duml.Frame{
	Receiver: duml.AddrDM368, Flags: duml.FlagRequest, CmdSet: 0x00, CmdID: 0x88,
	Payload: []byte{0x17, 0x00, 0x46, 0x23, 0x7c, 0x41, 0x50, 0x50, 0x00, 0x00, 0x00, 0x00, 0x00, 0x02},
}

// loop receives in short slices with an ACK after each (the camera streams only as
// far as its video window is acknowledged), and sends the presence beat every
// 1.5 s, as osmo-sync's hold loop does. Nothing else is sent.
func (t *transport) loop(ctx context.Context, s *datalink.Session) error {
	lastBeat := time.Now()
	for ctx.Err() == nil {
		for _, dg := range s.T.Recv(t.ack) {
			t.rec.datagram(dg)
			if t.dl != nil {
				t.dl.frames(dg)
			}
		}
		if err := s.T.Ack(); err != nil {
			return err
		}
		if time.Since(lastBeat) >= 1500*time.Millisecond {
			if err := s.T.SendDUML(presence); err != nil {
				return err
			}
			lastBeat = time.Now()
		}
	}
	return nil
}

func (t *transport) Battery(context.Context, osmo.Camera) (osmo.Battery, error) {
	return osmo.Battery{}, errUnsupported
}
func (t *transport) Probe(context.Context, osmo.Camera, osmo.ProbeRequest) (osmo.ProbeStats, error) {
	return osmo.ProbeStats{}, errUnsupported
}
func (t *transport) Remote(context.Context, osmo.Camera, osmo.RemoteRequest) (osmo.Remote, error) {
	return nil, errUnsupported
}

// session is the osmo.Session the client holds while we record.
type session struct {
	s      *datalink.Session
	cancel context.CancelFunc
	done   chan struct{}
	once   sync.Once
}

func (r *session) Playback() bool { return false }
func (r *session) List(context.Context, osmo.ListRequest) ([]osmo.File, error) {
	return nil, errUnsupported
}
func (r *session) HTTP() (string, *http.Client) { return "", nil }
func (r *session) Status() osmo.SessionStatus   { return osmo.SessionStatus{} }
func (r *session) Close() error {
	var err error
	r.once.Do(func() {
		r.cancel()
		<-r.done
		err = r.s.Close() // never in playback, so this only closes the socket
	})
	return err
}

// recorder writes what the loop receives and keeps the statistics.
type recorder struct {
	pcap, bin, csv *os.File
	h264, frames   *os.File
	pipeCh         chan []byte // complete frames for --pipe
	pipeStarted    bool        // an IDR went to the pipe (clean mode)
	pipeDone       chan struct{}
	skip           int
	local          net.IP
	port           int

	mu       sync.Mutex
	start    time.Time
	types    map[uint8]int
	n, bytes int
	first    time.Time
	last     time.Time
	maxGap   time.Duration
	sec      int // current second since first 0x02
	secN     int
	secBytes int
	perSec   []int // bytes per full second
	pktSec   []int
	seqs     map[int]int // step between consecutive 0x02 header seqs
	prevSeq  uint16
	sizes    map[int]int
	playback *bool

	asm       assembly // the frame being put together
	nFrames   int      // complete frames written
	nDropped  int      // incomplete frames dropped
	nIDR      int
	nPipeDrop int
	frameSize map[int]int // fragment count -> frames
	maxFrame  int

	ph          *phaseStats // the current phase (--with-control), nil before the first mark
	phases      []*phaseStats
	lastFrameAt time.Time
	sps         []byte // the last SPS seen
	spsChanges  int
	resolution  string // from the last SPS
}

// phaseStats is what the stream did during one step of the control experiment.
type phaseStats struct {
	name               string
	start, end         time.Time
	frames, idr, bytes int
	maxGap             time.Duration // longest time between two complete frames
	status, replies    int           // 0x01 and 0x03 datagrams
	sps                int           // SPS changes
	resolution         string
}

// assembly collects the fragments of one frame.
type assembly struct {
	active      bool
	id          uint8
	count       int
	have        int
	parts       [][]byte
	first, last time.Time
}

// fragment parses the 12-byte fragment header after the datalink header.
func fragment(raw []byte) (id uint8, count, index int, ok bool) {
	const h = datalink.HeaderLen
	if len(raw) < h+12 {
		return 0, 0, 0, false
	}
	v := binary.LittleEndian.Uint16(raw[h+9:])
	count, index = int(v&0x7f), int(v>>7&0x3f)
	return raw[h+8], count, index, count > 0 && index < count
}

// hasIDR reports whether an Annex B frame contains an IDR slice (NAL type 5).
func hasIDR(b []byte) bool {
	for i := 0; i+3 < len(b); i++ {
		if b[i] == 0 && b[i+1] == 0 && b[i+2] == 1 && b[i+3]&0x1f == 5 {
			return true
		}
	}
	return false
}

func newRecorder(dir string, skip int, pipe bool) (*recorder, error) {
	r := &recorder{skip: skip, types: map[uint8]int{}, seqs: map[int]int{}, sizes: map[int]int{}, start: time.Now()}
	var err error
	open := func(name string) *os.File {
		if err != nil {
			return nil
		}
		var f *os.File
		f, err = os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		return f
	}
	r.pcap, r.bin, r.csv = open("capture.pcap"), open("stream.bin"), open("rate.csv")
	r.h264, r.frames = open("stream.h264"), open("frames.csv")
	if err != nil {
		return nil, err
	}
	r.frameSize = map[int]int{}
	fmt.Fprintln(r.frames, "frame,id,fragments,bytes,first_ms,last_ms,idr,phase")
	if pipe {
		r.pipeCh, r.pipeDone = make(chan []byte, 64), make(chan struct{})
		go func() {
			defer close(r.pipeDone)
			for f := range r.pipeCh {
				os.Stdout.Write(f)
			}
		}()
	}
	gh := make([]byte, 24) // classic pcap, microseconds, Ethernet
	binary.LittleEndian.PutUint32(gh[0:], 0xa1b2c3d4)
	binary.LittleEndian.PutUint16(gh[4:], 2)
	binary.LittleEndian.PutUint16(gh[6:], 4)
	binary.LittleEndian.PutUint32(gh[16:], 65535)
	binary.LittleEndian.PutUint32(gh[20:], 1)
	r.pcap.Write(gh)
	fmt.Fprintln(r.csv, "second,packets,bytes,mbit_per_s")
	return r, nil
}

func (r *recorder) datagram(dg datalink.Datagram) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.writePcap(dg)
	if len(dg.Raw) < datalink.HeaderLen {
		return
	}
	typ := dg.Raw[6]
	r.types[typ]++
	if r.ph != nil {
		switch typ {
		case datalink.TypeData:
			r.ph.status++
		case 0x03:
			r.ph.replies++
		}
	}
	for _, f := range dg.Frames {
		if f.CmdSet == 0x02 && f.CmdID == 0x80 && len(f.Payload) >= 4 {
			in := binary.LittleEndian.Uint32(f.Payload)&0x40000000 != 0
			if r.playback == nil || *r.playback != in {
				say("camera reports playback mode: %v", in)
			}
			r.playback = &in
		}
	}
	if typ != typeStream {
		return
	}
	seq := binary.LittleEndian.Uint16(dg.Raw[4:6])
	if r.n == 0 {
		r.first = dg.At
		say("first 0x02 datagram (%d bytes)", len(dg.Raw))
	} else {
		r.seqs[int(seq-r.prevSeq)]++
		if g := dg.At.Sub(r.last); g > r.maxGap {
			r.maxGap = g
		}
	}
	r.prevSeq, r.last = seq, dg.At
	r.n++
	r.bytes += len(dg.Raw)
	r.sizes[len(dg.Raw)]++
	sec := int(dg.At.Sub(r.first) / time.Second)
	for r.sec < sec {
		r.flushSecond()
	}
	r.secN++
	r.secBytes += len(dg.Raw)
	if r.ph != nil {
		r.ph.bytes += len(dg.Raw)
	}
	if len(dg.Raw) > r.skip {
		r.bin.Write(dg.Raw[r.skip:])
	}
	r.reassemble(dg)
}

// reassemble adds a 0x02 datagram to the frame being put together and writes the
// frame once all its fragments are in. A datagram of another frame ends the current
// one: complete or not, it is never continued.
func (r *recorder) reassemble(dg datalink.Datagram) {
	id, count, index, ok := fragment(dg.Raw)
	if !ok {
		return
	}
	a := &r.asm
	if a.active && (id != a.id || count != a.count) {
		r.nDropped++
		a.active = false
	}
	if !a.active {
		*a = assembly{active: true, id: id, count: count, parts: make([][]byte, count), first: dg.At}
	}
	if a.parts[index] == nil {
		a.parts[index] = dg.Raw[datalink.HeaderLen+12:]
		a.have++
	}
	a.last = dg.At
	if a.have < a.count {
		return
	}
	var frame []byte
	for _, p := range a.parts {
		frame = append(frame, p...)
	}
	idr := hasIDR(frame)
	if idr {
		r.nIDR++
		r.checkSPS(frame, a.last)
	}
	if r.ph != nil {
		r.ph.frames++
		if idr {
			r.ph.idr++
		}
		if !r.lastFrameAt.IsZero() && a.last.Sub(r.lastFrameAt) > r.ph.maxGap && r.lastFrameAt.After(r.ph.start) {
			r.ph.maxGap = a.last.Sub(r.lastFrameAt)
		}
	}
	r.lastFrameAt = a.last
	r.frameSize[a.count]++
	r.maxFrame = max(r.maxFrame, len(frame))
	ms := func(t time.Time) float64 { return float64(t.Sub(r.first).Microseconds()) / 1000 }
	phase := ""
	if r.ph != nil {
		phase = r.ph.name
	}
	fmt.Fprintf(r.frames, "%d,%d,%d,%d,%.3f,%.3f,%v,%s\n", r.nFrames, a.id, a.count, len(frame), ms(a.first), ms(a.last), idr, phase)
	r.h264.Write(frame)
	r.nFrames++
	if r.pipeCh != nil && (!pipeClean || r.pipeStarted || idr) {
		out := frame
		if pipeClean {
			r.pipeStarted = true
			out = cleanAU(frame)
		}
		select {
		case r.pipeCh <- out:
		default:
			r.nPipeDrop++
		}
	}
	a.active = false
}

func (r *recorder) flushSecond() {
	fmt.Fprintf(r.csv, "%d,%d,%d,%.3f\n", r.sec, r.secN, r.secBytes, float64(r.secBytes)*8/1e6)
	say("0x02: second %d: %d packets, %d bytes = %.2f Mbit/s", r.sec, r.secN, r.secBytes, float64(r.secBytes)*8/1e6)
	r.perSec = append(r.perSec, r.secBytes)
	r.pktSec = append(r.pktSec, r.secN)
	r.sec++
	r.secN, r.secBytes = 0, 0
}

// writePcap wraps dg in Ethernet + IPv4 + UDP headers: camera:port -> us:port.
func (r *recorder) writePcap(dg datalink.Datagram) {
	const hl = 14 + 20 + 8
	fr := make([]byte, hl+len(dg.Raw))
	fr[12], fr[13] = 0x08, 0x00
	ip := fr[14:34]
	ip[0] = 0x45
	binary.BigEndian.PutUint16(ip[2:], uint16(20+8+len(dg.Raw)))
	ip[8], ip[9] = 64, 17
	copy(ip[12:16], net.ParseIP(datalink.CameraIP).To4())
	if r.local != nil {
		copy(ip[16:20], r.local)
	}
	var sum uint32
	for i := 0; i < 20; i += 2 {
		sum += uint32(binary.BigEndian.Uint16(ip[i:]))
	}
	for sum > 0xffff {
		sum = sum&0xffff + sum>>16
	}
	binary.BigEndian.PutUint16(ip[10:], ^uint16(sum))
	udp := fr[34:42]
	binary.BigEndian.PutUint16(udp[0:], uint16(r.port))
	binary.BigEndian.PutUint16(udp[2:], uint16(r.port))
	binary.BigEndian.PutUint16(udp[4:], uint16(8+len(dg.Raw)))
	copy(fr[hl:], dg.Raw)
	rh := make([]byte, 16)
	binary.LittleEndian.PutUint32(rh[0:], uint32(dg.At.Unix()))
	binary.LittleEndian.PutUint32(rh[4:], uint32(dg.At.Nanosecond()/1000))
	binary.LittleEndian.PutUint32(rh[8:], uint32(len(fr)))
	binary.LittleEndian.PutUint32(rh[12:], uint32(len(fr)))
	r.pcap.Write(rh)
	r.pcap.Write(fr)
}

func (r *recorder) summary(dir string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.secN > 0 {
		r.flushSecond() // the last, partial second
	}
	say("datagrams by pktType: %v", r.types)
	if r.n == 0 {
		say("no 0x02 datagrams: the camera did not stream (see LIVE_VIEW.md, step 2)")
	} else {
		span := r.last.Sub(r.first).Seconds()
		rate := 0.0
		if span > 0 {
			rate = float64(r.bytes) * 8 / span / 1e6
		}
		say("0x02: %d datagrams, %d bytes in %.2f s = %.2f Mbit/s, %.0f packets/s; longest gap %s",
			r.n, r.bytes, span, rate, float64(r.n)/max(span, 1e-9), r.maxGap.Round(time.Millisecond))
		full := r.perSec
		if len(full) > 2 { // drop the first and last, partial, seconds
			full = full[1 : len(full)-1]
		}
		if len(full) > 0 {
			s := append([]int(nil), full...)
			sort.Ints(s)
			say("0x02 per full second: min %.2f, median %.2f, max %.2f Mbit/s",
				mbit(s[0]), mbit(s[len(s)/2]), mbit(s[len(s)-1]))
		}
		say("0x02 sizes: %v; seq steps: %v", top(r.sizes, 5), top(r.seqs, 5))
		say("frames: %d complete (%.1f/s), %d incomplete dropped, %d with an IDR slice; largest %d bytes; fragments per frame: %v",
			r.nFrames, float64(r.nFrames)/max(span, 1e-9), r.nDropped, r.nIDR, r.maxFrame, top(r.frameSize, 5))
		if r.pipeCh != nil {
			say("--pipe: %d frames dropped because the reader was slow", r.nPipeDrop)
		}
	}
	if r.ph != nil {
		r.closePhase(time.Now())
	}
	if len(r.phases) > 0 {
		say("phases:")
		say("  %-16s %6s %6s %6s %8s %7s %6s %6s %4s  %s", "phase", "secs", "frames", "fps", "Mbit/s", "maxgap", "0x01", "0x03", "SPS", "resolution")
		for _, p := range r.phases {
			say("  %s", p.row())
		}
	}
	r.flushFiles()
	say("wrote %s/{capture.pcap,stream.bin,stream.h264,frames.csv,rate.csv}", dir)
}

func (r *recorder) flushFiles() {
	for _, f := range []*os.File{r.pcap, r.bin, r.csv, r.h264, r.frames} {
		f.Sync()
	}
}

func (r *recorder) close() {
	if r.pipeCh != nil {
		close(r.pipeCh)
		<-r.pipeDone
		r.pipeCh = nil
	}
	for _, f := range []*os.File{r.pcap, r.bin, r.csv, r.h264, r.frames} {
		f.Close()
	}
}

func mbit(b int) float64 { return float64(b) * 8 / 1e6 }

// top formats the n most frequent keys of m as "key×count".
func top(m map[int]int, n int) []string {
	keys := make([]int, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return m[keys[i]] > m[keys[j]] })
	var out []string
	for i, k := range keys {
		if i == n {
			break
		}
		out = append(out, fmt.Sprintf("%d×%d", k, m[k]))
	}
	return out
}

// replayPcap feeds the datagrams of a capture.pcap written by liverecv (classic
// pcap, Ethernet + IPv4 + UDP) through a new recorder in out.
func replayPcap(path, out string, skip int, pipe bool) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if len(b) < 24 || binary.LittleEndian.Uint32(b) != 0xa1b2c3d4 {
		return fmt.Errorf("%s: not a little-endian classic pcap", path)
	}
	if out == "" {
		out = "liverecv-replay-" + time.Now().Format("20060102-150405")
	}
	if err := os.MkdirAll(out, 0o700); err != nil {
		return err
	}
	rec, err := newRecorder(out, skip, pipe)
	if err != nil {
		return err
	}
	defer rec.close()
	const hl = 14 + 20 + 8
	for off := 24; off+16 <= len(b); {
		sec, usec := binary.LittleEndian.Uint32(b[off:]), binary.LittleEndian.Uint32(b[off+4:])
		n := int(binary.LittleEndian.Uint32(b[off+8:]))
		off += 16
		if off+n > len(b) {
			break
		}
		if n > hl {
			rec.datagram(datalink.Datagram{At: time.Unix(int64(sec), int64(usec)*1000), Raw: b[off+hl : off+n]})
		}
		off += n
	}
	rec.summary(out)
	return nil
}

// pipeClean: --pipe sends cleaned frames from the first IDR on (not --pipe-raw).
var pipeClean = true

// cleanAU returns an Annex B access unit without its SEI NAL units and without NAL
// units whose forbidden bit is set (the DJI metadata NAL, header byte 0xff). Every
// NAL unit kept gets a 4-byte start code.
func cleanAU(b []byte) []byte {
	var starts []int // index of the first byte after each 00 00 01
	for i := 0; i+2 < len(b); i++ {
		if b[i] == 0 && b[i+1] == 0 && b[i+2] == 1 {
			starts = append(starts, i+3)
			i += 2
		}
	}
	out := make([]byte, 0, len(b))
	for k, s := range starts {
		e := len(b)
		if k+1 < len(starts) {
			e = starts[k+1] - 3
			for e > s && b[e-1] == 0 { // trailing zeros belong to the next start code
				e--
			}
		}
		if s >= e || b[s]&0x80 != 0 || b[s]&0x1f == 6 {
			continue
		}
		out = append(out, 0, 0, 0, 1)
		out = append(out, b[s:e]...)
	}
	return out
}

// mark ends the current phase (logging what the stream did in it) and starts name.
func (r *recorder) mark(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	if r.ph != nil {
		r.closePhase(now)
	}
	r.ph = &phaseStats{name: name, start: now, resolution: r.resolution}
	say("── phase %s", name)
}

func (r *recorder) closePhase(now time.Time) {
	p := r.ph
	p.end = now
	if p.resolution == "" {
		p.resolution = r.resolution
	}
	r.phases = append(r.phases, p)
	r.ph = nil
	say("   %s", p.row())
}

func (p *phaseStats) row() string {
	secs := p.end.Sub(p.start).Seconds()
	return fmt.Sprintf("%-16s %6.1f %6d %6.1f %8.2f %7s %6d %6d %4d  %s", p.name, secs, p.frames,
		float64(p.frames)/max(secs, 1e-9), float64(p.bytes)*8/1e6/max(secs, 1e-9),
		p.maxGap.Round(time.Millisecond), p.status, p.replies, p.sps, p.resolution)
}

// sinceFrame is how long ago the last complete frame arrived (0 before the first).
func (r *recorder) sinceFrame() time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.lastFrameAt.IsZero() {
		return 0
	}
	return time.Since(r.lastFrameAt)
}

// checkSPS notes the first SPS and every change of it, with the picture size.
func (r *recorder) checkSPS(frame []byte, at time.Time) {
	sps := nalOfType(frame, 7)
	if sps == nil || string(sps) == string(r.sps) {
		return
	}
	first := r.sps == nil
	r.sps = append([]byte(nil), sps...)
	w, h, ok := spsSize(sps)
	r.resolution = "?"
	if ok {
		r.resolution = fmt.Sprintf("%dx%d", w, h)
	}
	if r.ph != nil {
		r.ph.resolution = r.resolution
	}
	if first {
		say("SPS: %s (% x)", r.resolution, sps[:min(len(sps), 8)])
		return
	}
	r.spsChanges++
	if r.ph != nil {
		r.ph.sps++
	}
	say("SPS CHANGED at frame %d: %s (% x)", r.nFrames, r.resolution, sps[:min(len(sps), 8)])
}

// nalOfType returns the first NAL unit of type t in an Annex B access unit (from its
// header byte to the next start code), nil if none.
func nalOfType(b []byte, t byte) []byte {
	for i := 0; i+3 < len(b); i++ {
		if b[i] == 0 && b[i+1] == 0 && b[i+2] == 1 && b[i+3]&0x1f == t {
			s, e := i+3, len(b)
			for j := s; j+2 < len(b); j++ {
				if b[j] == 0 && b[j+1] == 0 && (b[j+2] == 1 || b[j+2] == 0) {
					e = j
					break
				}
			}
			return b[s:e]
		}
	}
	return nil
}

// spsSize reads the picture size from an H.264 SPS NAL unit (header byte included).
// It handles what this camera sends (no scaling matrices, POC type 0 or 2) and
// reports !ok otherwise.
func spsSize(nal []byte) (w, h int, ok bool) {
	var rb []byte // without emulation-prevention bytes
	for i := 1; i < len(nal); i++ {
		if i >= 3 && nal[i] == 3 && nal[i-1] == 0 && nal[i-2] == 0 {
			continue
		}
		rb = append(rb, nal[i])
	}
	pos := 0
	bad := false
	bit := func() int {
		if pos >= len(rb)*8 {
			bad = true
			return 0
		}
		v := int(rb[pos/8]>>(7-pos%8)) & 1
		pos++
		return v
	}
	bits := func(n int) int {
		v := 0
		for range n {
			v = v<<1 | bit()
		}
		return v
	}
	ue := func() int {
		z := 0
		for bit() == 0 && !bad && z < 32 {
			z++
		}
		return 1<<z - 1 + bits(z)
	}
	profile := bits(8)
	bits(16) // constraint flags, level
	ue()     // sps id
	chroma := 1
	switch profile {
	case 100, 110, 122, 244, 44, 83, 86, 118, 128, 138, 139, 134, 135:
		if chroma = ue(); chroma == 3 {
			bit()
		}
		ue()
		ue()
		bit()
		if bit() == 1 { // scaling matrices: not handled
			return 0, 0, false
		}
	}
	ue() // log2_max_frame_num
	switch ue() {
	case 0:
		ue()
	case 1:
		return 0, 0, false
	}
	ue()  // max_num_ref_frames
	bit() // gaps allowed
	wmbs, hmaps := ue()+1, ue()+1
	frameMbsOnly := bit()
	if frameMbsOnly == 0 {
		bit()
	}
	bit() // direct_8x8
	var cl, cr, ct, cb int
	if bit() == 1 {
		cl, cr, ct, cb = ue(), ue(), ue(), ue()
	}
	if bad {
		return 0, 0, false
	}
	cx, cy := 1, 2-frameMbsOnly
	if chroma == 1 {
		cx, cy = 2, 2*(2-frameMbsOnly)
	}
	return wmbs*16 - cx*(cl+cr), (2-frameMbsOnly)*hmaps*16 - cy*(ct+cb), true
}
