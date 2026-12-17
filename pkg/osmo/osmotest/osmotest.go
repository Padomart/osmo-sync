// Package osmotest provides a fake camera for testing code built on package osmo.
//
// A Transport plays the camera's part in an osmo.Client: it is found by scans, pairs,
// hands out Wi-Fi credentials, "joins" a fake Wi-Fi network, lists Camera.Files and
// serves their contents from a local HTTP server. File contents are generated, so large
// files cost nothing until they are downloaded.
package osmotest

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/Padomart/osmo-sync/pkg/osmo"
)

// Camera describes the fake camera. Zero fields get the defaults noted.
type Camera struct {
	// Camera is how it appears in scans (default: "OsmoAction", an Osmo Action 5 Pro).
	osmo.Camera
	Others int // other Bluetooth devices seen in scans

	// Pair is how pairing ends (default AlreadyPaired). Approved first raises
	// ApprovalNeeded, then waits ApprovalDelay.
	Pair          osmo.PairState
	ApprovalDelay time.Duration
	SSID          string // default "OsmoAction"
	Password      string // default "fake-password"

	Files   []osmo.File
	Dump    []byte // written to ListOptions.Dump when listing, if set
	Proxies bool   // every video has a .LRF proxy (1/20 of its size)
	Battery osmo.Battery

	// ListDelay and ChunkDelay slow the camera down: before the list answer, and per
	// 64 KiB of a download (useful to test cancellation and progress).
	ListDelay  time.Duration
	ChunkDelay time.Duration
	// ScanDelay, WakeDelay, JoinDelay, OpenDelay and RestoreDelay are how long the
	// scan, the Bluetooth wake-up, joining and leaving the camera's Wi-Fi and opening
	// the datalink take. BytesPerSec caps the download speed (0: no cap). See Demo.
	ScanDelay, WakeDelay, JoinDelay, OpenDelay, RestoreDelay time.Duration
	BytesPerSec                                              int64

	// Errors to inject, returned by the corresponding step.
	ScanErr, WakeErr, JoinErr, OpenErr, ListErr error

	// Status is what the camera pushes to a remote (Client.Status, WatchStatus).
	// Zero: video mode, idle, the battery's percent, plenty of space.
	Status osmo.CameraStatus
	// StatusEvery is how often it is pushed (default 50 ms; the camera: 500 ms).
	StatusEvery time.Duration
	// RemoteDelay is how long the remote connection takes; a remote that is asked
	// to pair first raises ApprovalNeeded, then waits ApprovalDelay as well.
	RemoteDelay time.Duration
	// RemoteErr fails the remote connection; RemoteRejectReconnect refuses a remote
	// that asks to reconnect (as a camera that forgot it), so that it must pair.
	RemoteErr             error
	RemoteRejectReconnect bool

	// Control: how the camera answers record and mode commands. By default it
	// accepts them and its status follows: a recording starts or stops, a photo
	// shows as capturing for PhotoTime (default 3 status pushes) and takes one off
	// PhotosLeft, a mode switch takes ModeSwitchTime (default 0).
	ControlRefuse     uint8 // non-zero: the camera answers with this error code
	ControlSilent     bool  // the camera neither answers nor acts
	NoStatus          bool  // the remote link comes up, but no status is ever pushed
	ControlUnanswered bool  // the camera acts but does not answer (the A5P's mode switch)
	ControlIgnored    bool  // the camera accepts, but its status does not change
	PhotoTime         time.Duration
	ModeSwitchTime    time.Duration
	// PlaybackExit is how long the camera's status keeps saying playback mode after
	// a datalink session closed (it says so while one is open).
	PlaybackExit time.Duration

	// Live view (Transport.LiveView): a preview frame every LiveFrameEvery (default
	// 10 ms), a keyframe every LiveKeyEvery frames (default 10). After a photo the
	// preview pauses for PhotoTime plus LivePhotoPause, and the status says the photo
	// is being saved. The status is pushed every StatusEvery. LiveErr fails LiveView.
	// The control fields above apply to its commands as well.
	LiveFrameEvery time.Duration
	LiveKeyEvery   int
	LivePhotoPause time.Duration
	LiveErr        error
	// LiveClip, if set, is an H.264 stream in Annex B form (access units split at
	// their delimiters, an IDR slice in each keyframe) that the preview plays in a
	// loop, in the camera's form, instead of stub frames a decoder rejects. Its own
	// keyframes are the preview's (LiveKeyEvery is ignored); after a mode change it
	// restarts at its first frame. DemoClip is one.
	LiveClip []byte
}

// Transport is a fake osmo.Transport. Close it when done.
type Transport struct {
	cam Camera
	srv *httptest.Server

	mu        sync.Mutex
	onCamera  bool
	joins     int
	restores  int
	sessions  int
	open      int
	requests  []string
	remotes   []bool   // Pair of every remote connection the camera accepted
	commands  []string // control commands received: "record start", "mode video", …
	remote    int      // remote links open
	status    osmo.CameraStatus
	before    osmo.CameraState // the state before playback mode
	exitGen   int              // the playback exit to apply (a newer session cancels an older exit)
	remoteErr error            // see SetRemoteErr
	statusGen int              // bumped by SetStatus and each photo

	live        int       // live-view sessions open
	liveViews   int       // live-view sessions opened
	savingTill  time.Time // a photo is being saved: the preview pauses
	liveRestart bool      // the mode changed: the next frame is a keyframe at timestamp 0
	videoOff    bool      // StopVideo: no preview frames
	loseFrames  int       // LoseFrames: frame ids to skip
	liveDrops   []chan error
}

// SetRemoteErr makes the next remote connections fail with err (nil: succeed).
func (t *Transport) SetRemoteErr(err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.remoteErr = err
}

// New starts a fake camera.
func New(cam Camera) *Transport {
	if cam.Name == "" {
		cam.Name = "OsmoAction"
	}
	if cam.ID == "" {
		cam.ID = "00000000-0000-0000-0000-0000000000a5"
	}
	if cam.ModelID == 0 && cam.Model == "" {
		cam.ModelID, cam.Model = osmo.ModelAction5Pro, "OsmoAction5Pro"
	}
	if cam.RSSI == 0 {
		cam.RSSI = -50
	}
	if cam.Pair == osmo.NotPaired {
		cam.Pair = osmo.AlreadyPaired
	}
	if cam.SSID == "" {
		cam.SSID = "OsmoAction"
	}
	if cam.Password == "" {
		cam.Password = "fake-password"
	}
	if cam.Battery == (osmo.Battery{}) {
		cam.Battery = osmo.Battery{Percent: 87, MilliVolts: 4120, MilliAmps: -350}
	}
	if cam.Status == (osmo.CameraStatus{}) {
		cam.Status = osmo.CameraStatus{Mode: osmo.ModeVideo, ModeCode: uint8(osmo.ModeVideo), ModeName: "VIDEO", ModeParams: "4K 60fps",
			State: osmo.StateIdle, Battery: cam.Battery.Percent, StorageFreeMB: 98000, PhotosLeft: 9000, TimeLeft: 3 * time.Hour}
	}
	if cam.StatusEvery == 0 {
		cam.StatusEvery = 50 * time.Millisecond
	}
	t := &Transport{cam: cam, status: cam.Status}
	t.srv = httptest.NewServer(http.HandlerFunc(t.serve))
	return t
}

// LoadDump reads a raw list dump (osmo-sync list --dump-manifest) and returns its
// files, for Camera.Files.
func LoadDump(path string) ([]osmo.File, []byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	return osmo.DecodeDump(raw), raw, nil
}

// Close stops the HTTP server.
func (t *Transport) Close() { t.srv.Close() }

// OnCameraNetwork reports whether the fake Wi-Fi is on the camera's network.
func (t *Transport) OnCameraNetwork() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.onCamera
}

// Restores counts Wi-Fi restores.
func (t *Transport) Restores() int { t.mu.Lock(); defer t.mu.Unlock(); return t.restores }

// Joins counts joins of the camera network.
func (t *Transport) Joins() int { t.mu.Lock(); defer t.mu.Unlock(); return t.joins }

// OpenSessions is the number of sessions opened and not yet closed.
func (t *Transport) OpenSessions() int { t.mu.Lock(); defer t.mu.Unlock(); return t.open }

// Requests lists the HTTP requests served, as "METHOD path".
func (t *Transport) Requests() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]string(nil), t.requests...)
}

// SetFiles replaces the files on the camera, as if some were shot or deleted.
func (t *Transport) SetFiles(files []osmo.File) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.cam.Files = append([]osmo.File(nil), files...)
}

func (t *Transport) files() []osmo.File {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]osmo.File(nil), t.cam.Files...)
}

// Server is the base URL and client of the fake camera's HTTP file server, for tests
// that pair it with another datalink.
func (t *Transport) Server() (string, *http.Client) { return t.srv.URL, t.srv.Client() }

// Content returns the bytes the fake camera serves for a file of the given size.
func Content(name string, size int64) []byte {
	b, _ := io.ReadAll(io.NewSectionReader(content{name: name, size: size}, 0, size))
	return b
}

func sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// Scan always sees the camera (or fails with Camera.ScanErr).
func (t *Transport) Scan(ctx context.Context, timeout time.Duration, stop func(osmo.Camera) bool) ([]osmo.Camera, int, error) {
	if t.cam.ScanErr != nil {
		return nil, 0, t.cam.ScanErr
	}
	if err := sleep(ctx, t.cam.ScanDelay); err != nil {
		return nil, 0, err
	}
	return []osmo.Camera{t.cam.Camera}, t.cam.Others, ctx.Err()
}

// Wake pairs as Camera.Pair says, raising ApprovalNeeded for Approved.
func (t *Transport) Wake(ctx context.Context, cam osmo.Camera, req osmo.WakeRequest) (osmo.WakeResult, error) {
	note := func(s string) {
		if req.Note != nil {
			req.Note(s)
		}
	}
	if err := sleep(ctx, t.cam.WakeDelay/2); err != nil {
		return osmo.WakeResult{}, err
	}
	note("connected (fake)")
	if t.cam.Pair == osmo.Approved && req.ApprovalNeeded != nil {
		req.ApprovalNeeded(90 * time.Second)
		if err := sleep(ctx, t.cam.ApprovalDelay); err != nil {
			return osmo.WakeResult{}, err
		}
	}
	if t.cam.WakeErr != nil {
		return osmo.WakeResult{}, t.cam.WakeErr
	}
	if err := sleep(ctx, t.cam.WakeDelay/2); err != nil {
		return osmo.WakeResult{}, err
	}
	note(fmt.Sprintf("paired (%s)", t.cam.Pair))
	return osmo.WakeResult{Pair: t.cam.Pair, SSID: t.cam.SSID, Password: t.cam.Password, Close: func() error { return nil }}, nil
}

// Battery returns Camera.Battery.
func (t *Transport) Battery(ctx context.Context, cam osmo.Camera) (osmo.Battery, error) {
	return t.cam.Battery, ctx.Err()
}

// WiFi returns a fake Wi-Fi that only records whether it is on the camera network.
func (t *Transport) WiFi() (osmo.WiFi, error) { return fakeWiFi{t}, nil }

type fakeWiFi struct{ t *Transport }

func (w fakeWiFi) Prepare(ctx context.Context) error { return ctx.Err() }
func (w fakeWiFi) Interface() string                 { return "fake0" }

func (w fakeWiFi) Connect(ctx context.Context, ssid, password string, timeout time.Duration, note func(string)) (string, error) {
	if err := sleep(ctx, w.t.cam.JoinDelay); err != nil {
		return "", err
	}
	w.t.mu.Lock()
	defer w.t.mu.Unlock()
	w.t.joins++
	if ssid != w.t.cam.SSID || password != w.t.cam.Password {
		return "", fmt.Errorf("could not join %q: wrong credentials", ssid)
	}
	w.t.onCamera = true // a failed join may leave the computer half-way; restore must undo it
	if w.t.cam.JoinErr != nil {
		return "", w.t.cam.JoinErr
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return "192.168.2.20", nil
}

func (w fakeWiFi) Restore(cameraSSID, homeSSID string, note func(string)) error {
	time.Sleep(w.t.cam.RestoreDelay)
	w.t.mu.Lock()
	defer w.t.mu.Unlock()
	w.t.onCamera = false
	w.t.restores++
	if note != nil {
		note("back on the previous network (fake)")
	}
	return nil
}

// Open starts a session; it fails unless the fake Wi-Fi joined the camera network.
func (t *Transport) Open(ctx context.Context, req osmo.OpenRequest) (osmo.Session, error) {
	if t.cam.OpenErr != nil {
		return nil, t.cam.OpenErr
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
	t.mu.Lock()
	t.sessions++
	t.open++
	if t.status.State != osmo.StatePlayback {
		t.before = t.status.State
	}
	t.status.State = osmo.StatePlayback
	t.exitGen++
	t.mu.Unlock()
	return &session{t: t}, ctx.Err()
}

// Probe reports one battery frame.
func (t *Transport) Probe(ctx context.Context, cam osmo.Camera, req osmo.ProbeRequest) (osmo.ProbeStats, error) {
	if req.Listening != nil {
		req.Listening(req.Listen)
	}
	if req.Frame != nil {
		req.Frame(osmo.ProbeFrame{At: 100 * time.Millisecond, Char: "fff4", Desc: "05->02 cmd=0d/02 (fake)", Note: "<- " + t.cam.Battery.String()})
	}
	return osmo.ProbeStats{Received: 1, Pinged: !req.NoPing}, ctx.Err()
}

type session struct {
	t      *Transport
	closed bool
}

func (s *session) Playback() bool { return true }

func (s *session) List(ctx context.Context, req osmo.ListRequest) ([]osmo.File, error) {
	if req.Page != nil {
		req.Page(1, "newest page")
	}
	if err := sleep(ctx, s.t.cam.ListDelay); err != nil {
		return nil, err
	}
	if s.t.cam.ListErr != nil {
		return nil, s.t.cam.ListErr
	}
	if req.Dump != nil && s.t.cam.Dump != nil {
		req.Dump.Write(s.t.cam.Dump)
	}
	files := s.t.files()
	series := map[string]bool{}
	for _, f := range files {
		if f.Series != "" {
			series[f.Series] = true
		}
	}
	if len(series) > 0 && req.Expanding != nil {
		req.Expanding(len(series))
	}
	return files, nil
}

func (s *session) HTTP() (string, *http.Client) { return s.t.Server() }

func (s *session) Status() osmo.SessionStatus {
	b := s.t.cam.Battery
	return osmo.SessionStatus{PlaybackKnown: true, Playback: true, StorageTotal: 128 << 30, StorageFree: 100 << 30, Battery: &b}
}

func (s *session) Close() error {
	s.t.mu.Lock()
	defer s.t.mu.Unlock()
	if !s.closed {
		s.closed = true
		s.t.open--
		t := s.t
		gen := t.exitGen
		leave := func() {
			t.mu.Lock()
			defer t.mu.Unlock()
			if t.exitGen == gen && t.open == 0 && t.status.State == osmo.StatePlayback {
				t.status.State = t.before
			}
		}
		if t.cam.PlaybackExit > 0 {
			time.AfterFunc(t.cam.PlaybackExit, leave)
		} else {
			defer func() { go leave() }() // after s.t.mu is released
		}
	}
	return nil
}

// sizeOf finds the size of path among the camera's files and their proxies.
func (t *Transport) sizeOf(path string) (int64, bool) {
	for _, f := range t.files() {
		size := f.Size
		if size == 0 {
			size = f.SizeHint
		}
		if f.Path == path {
			return size, true
		}
		if t.cam.Proxies && f.Kind == osmo.KindVideo && strings.TrimSuffix(f.Path, "."+f.Ext)+".LRF" == path {
			return max(size/20, 1), true
		}
	}
	return 0, false
}

func (t *Transport) serve(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	t.mu.Lock()
	t.requests = append(t.requests, r.Method+" "+path)
	t.mu.Unlock()
	size, ok := t.sizeOf(path)
	if r.URL.Path != "/v2" || !ok {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	var rs io.ReadSeeker = io.NewSectionReader(content{name: path, size: size}, 0, size)
	if t.cam.ChunkDelay > 0 || t.cam.BytesPerSec > 0 {
		rs = &slow{ReadSeeker: rs, ctx: r.Context(), d: t.cam.ChunkDelay, rate: t.cam.BytesPerSec}
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeContent(w, r, "", time.Time{}, rs)
}

// content is a file of size bytes whose byte at offset i depends on name and i.
type content struct {
	name string
	size int64
}

func (c content) ReadAt(p []byte, off int64) (int, error) {
	if off >= c.size {
		return 0, io.EOF
	}
	h := byte(len(c.name))
	for i := range c.name {
		h = h*31 + c.name[i]
	}
	n := int(min(int64(len(p)), c.size-off))
	for i := 0; i < n; i++ {
		p[i] = h ^ byte((off+int64(i))*7)
	}
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

// slow pauses d per 64 KiB read, and keeps the reads under rate bytes per second.
type slow struct {
	io.ReadSeeker
	ctx  context.Context
	d    time.Duration
	rate int64

	start time.Time
	n     int64
}

func (s *slow) Read(p []byte) (int, error) {
	if len(p) > 64<<10 {
		p = p[:64<<10]
	}
	if s.start.IsZero() {
		s.start = time.Now()
	}
	wait := s.d
	if s.rate > 0 {
		wait = max(wait, time.Until(s.start.Add(time.Duration(float64(s.n)/float64(s.rate)*float64(time.Second)))))
	}
	if err := sleep(s.ctx, wait); err != nil {
		return 0, err
	}
	n, err := s.ReadSeeker.Read(p)
	s.n += int64(n)
	return n, err
}

// Remote connects as a remote: the camera pushes Camera.Status (see SetStatus).
func (t *Transport) Remote(ctx context.Context, cam osmo.Camera, req osmo.RemoteRequest) (osmo.Remote, error) {
	if t.cam.RemoteErr != nil {
		return nil, t.cam.RemoteErr
	}
	t.mu.Lock()
	rerr := t.remoteErr
	t.mu.Unlock()
	if rerr != nil {
		return nil, rerr
	}
	if t.OpenSessions() > 0 || t.LiveSessions() > 0 {
		return nil, fmt.Errorf("fake camera: remote link opened while a datalink session is open")
	}
	if req.DeviceID == 0 {
		return nil, fmt.Errorf("fake camera: no remote identity")
	}
	if err := sleep(ctx, t.cam.RemoteDelay); err != nil {
		return nil, err
	}
	if !req.Pair && t.cam.RemoteRejectReconnect {
		return nil, errRemoteRejected
	}
	if req.Pair {
		if req.ApprovalNeeded != nil {
			req.ApprovalNeeded(40 * time.Second)
		}
		if err := sleep(ctx, t.cam.ApprovalDelay); err != nil {
			return nil, err
		}
	}
	if req.Note != nil {
		req.Note("remote accepted (fake)")
	}
	t.mu.Lock()
	t.remotes = append(t.remotes, req.Pair)
	t.remote++
	t.mu.Unlock()
	return &remote{t: t, control: req.Control}, nil
}

// errRemoteRejected matches osmo.ErrRemoteRejected.
var errRemoteRejected = fmt.Errorf("fake camera: %w", osmo.ErrRemoteRejected)

// RemoteConnections lists the remote connections the camera accepted: true for one
// that paired, false for a reconnection.
func (t *Transport) RemoteConnections() []bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]bool(nil), t.remotes...)
}

// RemotesOpen is the number of remote links open.
func (t *Transport) RemotesOpen() int { t.mu.Lock(); defer t.mu.Unlock(); return t.remote }

// SetStatus changes what the camera pushes.
func (t *Transport) SetStatus(st osmo.CameraStatus) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.status = st
	t.statusGen++ // a pending photo's end leaves it alone
}

// CameraStatus is what the camera pushes now.
func (t *Transport) CameraStatus() osmo.CameraStatus {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.status
}

// Commands lists the control commands the camera received, in order: "record
// start", "record stop", "mode photo"…
func (t *Transport) Commands() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]string(nil), t.commands...)
}

type remote struct {
	t       *Transport
	control bool
	mu      sync.Mutex
	closed  bool
}

// command records cmd and answers as Camera says; apply changes the status.
func (r *remote) command(ctx context.Context, cmd string, apply func()) error {
	if !r.control {
		return fmt.Errorf("fake camera: %s sent on a link without the control profile", cmd)
	}
	r.t.mu.Lock()
	r.t.commands = append(r.t.commands, cmd)
	r.t.mu.Unlock()
	switch {
	case r.t.cam.ControlSilent:
		return noAnswer(ctx)
	case r.t.cam.ControlUnanswered:
		apply()
		return noAnswer(ctx)
	case r.t.cam.ControlRefuse != 0:
		return fmt.Errorf("fake camera: code %d: %w", r.t.cam.ControlRefuse, osmo.ErrNotAcked)
	}
	if !r.t.cam.ControlIgnored {
		apply()
	}
	return ctx.Err()
}

// noAnswer waits as long as a real link waits for an answer (or until the caller
// stops waiting), then says none came.
func noAnswer(ctx context.Context) error {
	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
	}
	return fmt.Errorf("fake camera: %w", osmo.ErrNoAnswer)
}

func (r *remote) Record(ctx context.Context, action osmo.RecordAction) error {
	return r.command(ctx, "record "+action.String(), func() { r.t.applyRecord(action) })
}

// applyRecord acts out a record command (in photo mode, record start takes a photo).
func (t *Transport) applyRecord(action osmo.RecordAction) {
	t.mu.Lock()
	defer t.mu.Unlock()
	st := &t.status
	switch {
	case action == osmo.RecordStart && st.Mode == osmo.ModePhoto:
		st.State = osmo.StateCapturing
		st.PhotosLeft--
		d := t.cam.PhotoTime
		if d == 0 {
			d = 3 * t.cam.StatusEvery
		}
		t.statusGen++
		gen := t.statusGen
		t.savingTill = time.Now().Add(d + t.cam.LivePhotoPause)
		time.AfterFunc(d, func() {
			t.mu.Lock()
			if t.statusGen == gen {
				t.status.State = osmo.StateIdle
			}
			t.mu.Unlock()
		})
	case action == osmo.RecordStart:
		st.State, st.Recording = osmo.StateCapturing, true
	case action == osmo.RecordStop:
		st.State, st.Recording, st.RecordTime = osmo.StateIdle, false, 0
	}
}

func (r *remote) SetMode(ctx context.Context, mode osmo.CameraMode) error {
	return r.command(ctx, "mode "+mode.String(), func() { r.t.applyMode(mode) })
}

// applyMode acts out a mode switch, after ModeSwitchTime.
func (t *Transport) applyMode(mode osmo.CameraMode) {
	time.AfterFunc(t.cam.ModeSwitchTime, func() {
		t.mu.Lock()
		if t.status.Mode != mode {
			t.liveRestart = true // the preview restarts its clock with a keyframe
		}
		t.status.Mode, t.status.ModeCode = mode, uint8(mode)
		t.status.ModeName, t.status.ModeParams = "", ""
		t.mu.Unlock()
	})
}

func (r *remote) Watch(ctx context.Context, fn func(osmo.CameraStatus)) error {
	if r.t.cam.NoStatus {
		<-ctx.Done()
		return ctx.Err()
	}
	tick := time.NewTicker(r.t.cam.StatusEvery)
	defer tick.Stop()
	for {
		fn(r.t.CameraStatus())
		select {
		case <-tick.C:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (r *remote) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.closed {
		r.closed = true
		r.t.mu.Lock()
		r.t.remote--
		r.t.mu.Unlock()
	}
	return nil
}
