package osmo

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Padomart/osmo-sync/internal/config"
	"github.com/Padomart/osmo-sync/internal/download"
	"github.com/Padomart/osmo-sync/internal/proclock"
	"github.com/Padomart/osmo-sync/internal/pull"
	"github.com/Padomart/osmo-sync/internal/safety"
)

// Options configure a Client. The zero value works: it finds the first Osmo Action 5
// Pro nearby, pairs with this install's own identifier and reports no events.
type Options struct {
	// Camera picks the camera by a case-insensitive part of its name or a prefix of
	// its ID. Empty: the first Osmo Action 5 Pro, or else the only camera seen.
	Camera string
	// ScanTimeout bounds the search for the camera (default 10 s).
	ScanTimeout time.Duration
	// WiFiTimeout bounds joining the camera's access point (default 45 s).
	WiFiTimeout time.Duration
	// HomeWiFi is the network to rejoin afterwards. Empty: the previous one, or the
	// one the OS picks.
	HomeWiFi string
	// SharedIdentifier pairs with the well-known shared identifier instead of this
	// install's own (a fallback for when pairing fails).
	SharedIdentifier bool
	// Keepalive sends the Bluetooth keepalive once a second; the link holds without it.
	Keepalive bool
	// SyncTime sets the camera clock and time zone to this computer's when
	// connecting. It is the only command that changes camera state.
	SyncTime bool

	// Events receives progress reports (see Event). Sends block, and some come
	// from the background: a control link's statuses, its reopening after an
	// operation, Options.IdleDisconnect. Keep reading for as long as the Client is
	// used, and at least until every Control is closed; never close the channel
	// before that. Nil discards them.
	Events chan<- Event
	// DebugLog receives a hex dump of every frame. Nil: no log.
	DebugLog *DebugLog
	// Transport reaches the camera. Nil: the real camera.
	Transport Transport
	// IdleDisconnect, if set, ends a media session held open with Connect after this
	// long without an operation. A held session keeps this computer off its own
	// network and a control link suspended; user interfaces should Disconnect when the
	// user leaves the file view, and may set this as a safety net.
	IdleDisconnect time.Duration

	// ConfigDir holds config.json (the pairing identity and the cameras' Wi-Fi
	// credentials, mode 0600). Empty: <user config dir>/osmo-sync, the directory the
	// osmo-sync command uses.
	ConfigDir string
}

// PairResult is what Pair saved.
type PairResult struct {
	Camera         Camera    `json:"camera"`
	State          PairState `json:"state"`
	SSID           string    `json:"ssid"`
	PasswordLength int       `json:"password_length"`
	ConfigPath     string    `json:"config_path"`
}

// ScanResult lists the cameras found by Scan.
type ScanResult struct {
	Cameras []Camera `json:"cameras"`
	Others  int      `json:"others"` // other Bluetooth devices seen, never named
}

// ListOptions configure List.
type ListOptions struct {
	// Dump receives the raw list frames, for debugging; see DecodeDump.
	Dump io.Writer
	// EndLiveView ends a running live view (reason media_operation) instead of
	// failing with ErrLiveViewActive. Front ends set it only after asking the user.
	// While the camera records, the operation fails with ErrCameraBusy and the live
	// view keeps running.
	EndLiveView bool
}

// PullOptions configure Pull.
type PullOptions struct {
	// Dest is the folder files go to, in YYYY-MM-DD subfolders. A leading ~ is the
	// home directory.
	Dest string
	// Files to download. Nil: list the camera and take every file not already in Dest.
	Files []File
	// Since drops files taken before it. Zero: no date filter.
	Since time.Time
	// WithProxies also fetches each video's .LRF low-resolution proxy.
	WithProxies bool
	// DryRun reports what would be downloaded and downloads nothing.
	DryRun bool
	// Dump: as in ListOptions, when Files is nil.
	Dump io.Writer
	// EndLiveView: as in ListOptions.
	EndLiveView bool
}

// PullSummary counts the outcome of a pull.
type PullSummary struct {
	Saved      int      `json:"saved"`
	SavedBytes int64    `json:"saved_bytes"`
	Skipped    int      `json:"skipped"`  // already downloaded
	NoProxy    int      `json:"no_proxy"` // videos without a proxy on the camera
	Failed     []string `json:"failed,omitempty"`
}

// Client talks to one camera. One operation runs at a time: another one started
// meanwhile fails with ErrBusy, and another osmo-sync process using the camera makes
// it fail with ErrInUse. State, Status, Connected and Disconnect may be called at
// any time.
//
// A control link (OpenControl) is not an operation: an operation that needs the
// camera's Bluetooth or a media session suspends it and it reopens afterwards (see
// Control).
//
// List and Pull connect on their own and disconnect afterwards, unless the client is
// already connected: then they use the open connection, which stays open until
// Disconnect. A connection held this way keeps a control link suspended.
type Client struct {
	opts Options
	t    Transport
	cfg  *config.Config
	log  *DebugLog

	// smu guards the scheduling: the running operation, the control link, the
	// cross-process lock. Taken before mu, never while sending an event.
	smu     sync.Mutex
	op      *opRun   // the running operation, nil if none
	ctl     *Control // the control link, nil if none
	nextID  uint64
	plock   *proclock.Lock // keeps other osmo-sync processes away while anything here uses the camera
	tearing int            // Disconnects still undoing a connection (Wi-Fi restore): plock stays
	idle    *time.Timer    // Options.IdleDisconnect, while a held session is idle
	lastUse time.Time      // when the last operation (other than an idle disconnect) ended

	// emitMu serializes the events, so that they and the StateChanged snapshots go
	// out in the order the state changed. stmu guards state, ctlOp and mediaOp.
	emitMu sync.Mutex
	stmu   sync.Mutex
	state  State
	// btFormat: the last status with a mode name or parameters this client got
	// over Bluetooth (not from a live view, whose datalink lacks them), and when.
	btFormat   CameraStatus
	btFormatAt time.Time
	cache      *statusCache // each camera's last status, on disk
	ctlOp      *Operation   // the control link's operation, while it is open
	mediaOp    *Operation   // the running operation's, in State
	live       *LiveView    // the running live view (it holds op), guarded by smu

	mu   sync.Mutex // guards conn and writes to cfg
	conn *connection
}

// connection is everything Connect set up, in the order Disconnect undoes it.
type connection struct {
	cam      Camera
	sess     Session
	wifi     WiFi
	ssid     string
	closeBLE func() error
}

// New creates a client. It loads (or creates) the config file holding the pairing
// identity and the cameras' Wi-Fi credentials.
func New(opts Options) (*Client, error) {
	load := config.Load
	if opts.ConfigDir != "" {
		load = func() (*config.Config, error) { return config.LoadDir(opts.ConfigDir) }
	}
	cfg, err := load()
	if err != nil {
		return nil, err
	}
	if opts.ScanTimeout == 0 {
		opts.ScanTimeout = 10 * time.Second
	}
	if opts.WiFiTimeout == 0 {
		opts.WiFiTimeout = 45 * time.Second
	}
	t := opts.Transport
	if t == nil {
		t = newRealTransport(opts.DebugLog.logger(), safety.Policy{Keepalive: opts.Keepalive, SyncTime: opts.SyncTime})
	}
	c := &Client{opts: opts, t: t, cfg: cfg, log: opts.DebugLog}
	c.state = State{Link: LinkNone, WiFi: WiFiStateUsual, Control: ControlClosed, LiveView: LiveOff}
	c.cache = newStatusCache(filepath.Dir(cfg.Path()))
	return c, nil
}

// DefaultDest is the destination folder when none is set.
const DefaultDest = "~/Movies/Osmo"

// Settings are the user's preferences, kept in the config file next to the pairing
// data. The terminal UI edits them; the osmo-sync command uses Dest as its default.
type Settings struct {
	// Dest is the destination folder; "" means DefaultDest.
	Dest string `json:"dest,omitempty"`
	// Storage is the storage to show first: "" (all), "sd" or "internal".
	Storage string `json:"storage,omitempty"`
	// Debug asks for a debug log (OpenDebugLog); the front end opens it.
	Debug bool `json:"debug,omitempty"`
}

// DestOrDefault is Dest, or DefaultDest if it is empty.
func (s Settings) DestOrDefault() string {
	if s.Dest == "" {
		return DefaultDest
	}
	return s.Dest
}

// Settings returns the saved settings.
func (c *Client) Settings() Settings {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.cfg.Settings
	return Settings{Dest: st.Dest, Storage: st.Storage, Debug: st.Debug}
}

// SaveSettings validates s and writes it to the config file.
func (c *Client) SaveSettings(s Settings) error {
	switch s.Storage {
	case "", "sd", "internal":
	default:
		return fmt.Errorf("storage %q: want \"\", \"sd\" or \"internal\"", s.Storage)
	}
	s.Dest = strings.TrimSpace(s.Dest)
	if _, err := ExpandHome(s.Dest); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cfg.Settings = config.Settings{Dest: s.Dest, Storage: s.Storage, Debug: s.Debug}
	return c.cfg.Save()
}

// KnownCamera is a camera this computer has paired with.
type KnownCamera struct {
	ID       string      `json:"id"`
	Name     string      `json:"name"`
	PairedAt time.Time   `json:"paired_at,omitzero"`
	History  SyncHistory `json:"history"`
}

// Known lists the cameras in the config, most recently paired first.
func (c *Client) Known() []KnownCamera {
	c.mu.Lock()
	var ids []string
	for id := range c.cfg.Cameras {
		ids = append(ids, id)
	}
	c.mu.Unlock()
	var out []KnownCamera
	for _, id := range ids {
		c.mu.Lock()
		cc := *c.cfg.Cameras[id]
		c.mu.Unlock()
		out = append(out, KnownCamera{ID: id, Name: cc.Name, PairedAt: cc.PairedAt, History: c.History(id)})
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].PairedAt.Equal(out[j].PairedAt) {
			return out[i].PairedAt.After(out[j].PairedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// ConfigPath is the config file's location.
func (c *Client) ConfigPath() string { return c.cfg.Path() }

func (c *Client) emit(e Event) { c.emitAs(OpRef{}, e) }

// emitCtx sends e as the operation ctx belongs to (see withOrigin), else as emit.
func (c *Client) emitCtx(ctx context.Context, e Event) { c.emitAs(originOf(ctx), e) }

// emitAs sends e as part of operation ref; a zero ref means the running operation,
// else the control link.
func (c *Client) emitAs(ref OpRef, e Event) {
	c.emitMu.Lock()
	defer c.emitMu.Unlock()
	c.stmu.Lock()
	switch {
	case ref == detached:
	case ref.OpID == 0:
		switch {
		case c.mediaOp != nil:
			ref = OpRef{OpID: c.mediaOp.ID, OpKind: c.mediaOp.Kind}
		case c.ctlOp != nil:
			ref = OpRef{OpID: c.ctlOp.ID, OpKind: c.ctlOp.Kind}
		}
	}
	if ref != detached {
		e = tag(e, ref)
	}
	before := c.state.clone()
	if sr, ok := e.(StatusReport); ok && ref.OpKind != OpLiveView && (sr.Status.ModeName != "" || sr.Status.ModeParams != "") {
		c.btFormat, c.btFormatAt = sr.Status, time.Now()
	}
	c.state.reduce(e, ref, time.Now())
	snap, changed := c.settle(before)
	var cam string
	var ks KnownStatus
	if _, ok := e.(StatusReport); ok && c.state.Camera != nil && c.state.Status != nil {
		cam, ks = c.state.Camera.ID, *c.state.Status
	}
	c.stmu.Unlock()
	switch e.(type) {
	case StatusReport:
		c.cache.put(cam, ks)
	case RemoteDisconnected:
		c.cache.flush()
	}
	c.send(e)
	if changed {
		c.send(StateChanged{State: snap})
	}
}

// mutate changes the state by fn and reports the change, if any.
func (c *Client) mutate(fn func(*State)) {
	c.emitMu.Lock()
	defer c.emitMu.Unlock()
	c.stmu.Lock()
	before := c.state.clone()
	fn(&c.state)
	snap, changed := c.settle(before)
	c.stmu.Unlock()
	if changed {
		c.send(StateChanged{State: snap})
	}
}

// settle bumps the version if the state changed from before in a way StateChanged
// reports, and returns a snapshot. stmu is held.
func (c *Client) settle(before State) (State, bool) {
	if before.sameCoarse(c.state) {
		return State{}, false
	}
	c.state.Version++
	return c.snapshot(), true
}

func (c *Client) send(e Event) {
	if c.opts.Events != nil {
		c.opts.Events <- e
	}
}

// foreground points s.Op at the running operation, else the control link's. stmu
// is held.
func (c *Client) foreground(s *State) {
	switch {
	case c.mediaOp != nil:
		s.Op = c.mediaOp
	case c.ctlOp != nil:
		s.Op = c.ctlOp
	default:
		s.Op = nil
	}
}

// State returns a snapshot of what the client and the camera are doing. It never
// waits for the camera or an operation.
func (c *Client) State() State {
	c.stmu.Lock()
	defer c.stmu.Unlock()
	return c.snapshot()
}

// snapshot is a deep copy of the state with the camera filled in from the config.
// stmu is held.
func (c *Client) snapshot() State {
	s := c.state.clone()
	c.mu.Lock()
	defer c.mu.Unlock()
	id := ""
	if s.Camera != nil {
		id = s.Camera.ID
	} else {
		id = c.defaultCameraLocked()
	}
	if id == "" {
		return s
	}
	if s.Camera == nil {
		s.Camera = &CameraInfo{ID: id}
	}
	if ks, ok := c.cache.get(id); ok && (s.Status == nil || !s.Status.Live && ks.Seen.After(s.Status.Seen)) {
		s.Status = &ks // seen earlier, maybe by another process
	}
	if cc := c.cfg.Cameras[id]; cc != nil {
		if s.Camera.Name == "" {
			s.Camera.Name = cc.Name
		}
		s.Camera.Paired = s.Camera.Paired || !cc.PairedAt.IsZero()
		s.Camera.RemoteApproved = s.Camera.RemoteApproved || !cc.RemoteApprovedAt.IsZero()
		s.Camera.LastSync = cc.LastSync
	}
	return s
}

// defaultCameraLocked is the known camera State is about before one is used: the
// one Options.Camera names, else the one used last. mu is held.
func (c *Client) defaultCameraLocked() string {
	best, bestAt := "", time.Time{}
	for id, cc := range c.cfg.Cameras {
		if c.opts.Camera != "" {
			if matchesCamera(c.opts.Camera, id, cc.Name) {
				return id
			}
			continue
		}
		at := cc.PairedAt
		for _, t := range []time.Time{cc.LastSync, cc.RemoteApprovedAt} {
			if t.After(at) {
				at = t
			}
		}
		if best == "" || at.After(bestAt) || at.Equal(bestAt) && id < best {
			best, bestAt = id, at
		}
	}
	return best
}

func (c *Client) note(msg string) { c.emit(Note{Message: msg}) }
func (c *Client) warn(msg string) { c.emit(Warning{Message: msg}) }

// fail reports err as the Failure of op.
func (c *Client) fail(op OpKind, err error) { c.failAs(OpRef{}, op, err) }

// failAs is fail, as an event of operation ref.
func (c *Client) failAs(ref OpRef, op OpKind, err error) {
	err = classify(err)
	c.log.Logf("%s: error: %v", op, err)
	c.emitAs(ref, Failure{Op: string(op), Err: err.Error(), Kind: ErrorKind(err), Hint: Hint(err)})
}

// idleDisconnect ends a held media session that stayed idle for
// Options.IdleDisconnect. It runs as an operation, so it never cuts one short.
func (c *Client) idleDisconnect() {
	var err error
	end, berr := c.begin(OpDisconnect, &err)
	if berr != nil {
		return // an operation runs: it arms the timer again when it ends
	}
	defer end()
	c.smu.Lock()
	used := time.Since(c.lastUse) < c.opts.IdleDisconnect // a stale timer: used since
	c.smu.Unlock()
	if !used && c.Connected() {
		c.note(fmt.Sprintf("disconnecting: no operation for %s", c.opts.IdleDisconnect))
		err = c.Disconnect()
	}
}

// clockSkew: a status seen later than this from now is not believed.
const clockSkew = 5 * time.Second

// opRun is the running operation, as the scheduling knows it.
type opRun struct {
	id   uint64
	kind OpKind
}

// recordingAge: a media operation is refused while the camera's last status, seen
// at most this long ago, says it records.
const recordingAge = time.Minute

// begin claims the client for an operation; the returned func releases it and
// reports err. A control link is suspended for the operation, and reopened after it
// unless a media session stays connected.
func (c *Client) begin(kind OpKind, err *error) (func(), error) {
	return c.beginOp(kind, err, false)
}

// beginOp is begin; endLive lets a media operation end a running live view first
// (reason media_operation) instead of failing with ErrLiveViewActive.
func (c *Client) beginOp(kind OpKind, err *error, endLive bool) (func(), error) {
	c.smu.Lock()
	if v := c.live; v != nil {
		c.smu.Unlock()
		if !endLive || !kind.media() {
			// Like ErrBusy: the operation never started, so no Failure event.
			*err = withKind(ErrLiveViewActive, fmt.Errorf("%s: live view is running; stop it first", kind))
			return nil, *err
		}
		// Refuse before ending it what would be refused after: the live view stays.
		if st, ok := v.recordingStatus(); ok {
			*err = withKind(ErrCameraBusy, fmt.Errorf("the camera is recording (%s); stop the recording first", Clock(st.RecordTime)))
			c.fail(kind, *err)
			return nil, *err
		}
		v.end(EndMediaOperation, nil)
		<-v.Done()
		c.smu.Lock()
	}
	if c.op != nil {
		running := c.op.kind
		c.smu.Unlock()
		return nil, withKind(ErrBusy, fmt.Errorf("%s is running", running))
	}
	if lerr := c.lockProcessLocked(); lerr != nil {
		c.smu.Unlock()
		*err = lerr
		c.fail(kind, lerr)
		return nil, lerr
	}
	c.nextID++
	op := &Operation{ID: c.nextID, Kind: kind, Phase: PhaseStarting, Started: time.Now()}
	c.op = &opRun{id: op.ID, kind: kind}
	if c.idle != nil {
		c.idle.Stop()
		c.idle = nil
	}
	k := c.ctl
	connected := c.Connected()
	c.smu.Unlock()
	c.mutate(func(s *State) {
		c.mediaOp = op
		c.foreground(s)
	})
	end := func() {
		if *err != nil {
			*err = classify(*err)
			c.fail(kind, *err)
		}
		c.smu.Lock()
		c.op = nil
		k := c.ctl
		if kind != OpDisconnect {
			c.lastUse = time.Now()
		}
		if c.Connected() && c.opts.IdleDisconnect > 0 {
			c.idle = time.AfterFunc(c.opts.IdleDisconnect, c.idleDisconnect)
		}
		c.smu.Unlock()
		c.mutate(func(s *State) {
			if c.mediaOp == op { // not a newer operation's
				c.mediaOp = nil
			}
			c.foreground(s)
		})
		c.releaseIfIdle()
		if k != nil {
			k.resume() // it checks that nothing has the camera now
		}
	}
	if kind.media() && !connected {
		if st, ok := c.recentStatus(recordingAge); ok && st.Recording {
			*err = withKind(ErrCameraBusy, fmt.Errorf("the camera is recording (%s); stop the recording first", Clock(st.RecordTime)))
			end()
			return nil, *err
		}
	}
	if k != nil {
		c.mutate(func(*State) { op.Phase = PhaseSuspendingControl })
		k.suspend()
		c.mutate(func(*State) { op.Phase = PhaseStarting })
	}
	return end, nil
}

// recentStatus is the camera's last known status (live, or seen by this or another
// process) if it is live or at most maxAge old.
func (c *Client) recentStatus(maxAge time.Duration) (CameraStatus, bool) {
	c.stmu.Lock()
	ks := c.snapshot().Status
	c.stmu.Unlock()
	if ks != nil && ks.Seen.After(time.Now().Add(clockSkew)) {
		ks = nil // from the future: the clock was set back, or the file edited
	}
	if ks == nil || !ks.Live && time.Since(ks.Seen) > maxAge {
		return CameraStatus{}, false
	}
	return ks.CameraStatus, true
}

// lockPath is the lock file shared by every osmo-sync using this config directory.
func (c *Client) lockPath() string { return filepath.Join(filepath.Dir(c.cfg.Path()), "camera.lock") }

// lockProcessLocked takes the cross-process lock, unless this client holds it
// already. smu is held.
func (c *Client) lockProcessLocked() error {
	if c.plock != nil {
		return nil
	}
	l, err := proclock.Acquire(c.lockPath())
	var held *proclock.HeldError
	if errors.As(err, &held) {
		return withKind(ErrInUse, fmt.Errorf("camera is busy: %w", held))
	}
	if err != nil {
		return err
	}
	c.plock = l
	return nil
}

// releaseIfIdle drops the cross-process lock when nothing here uses the camera: no
// operation, no control link, no connection (being torn down or not).
func (c *Client) releaseIfIdle() {
	c.smu.Lock()
	defer c.smu.Unlock()
	if c.op == nil && c.ctl == nil && c.tearing == 0 && !c.Connected() && c.plock != nil {
		c.plock.Release()
		c.plock = nil
	}
}

// Scan lists the DJI cameras seen within timeout (default Options.ScanTimeout).
func (c *Client) Scan(ctx context.Context, timeout time.Duration) (res ScanResult, err error) {
	end, err := c.begin(OpScan, &err)
	if err != nil {
		return res, err
	}
	defer end()
	if timeout <= 0 {
		timeout = c.opts.ScanTimeout
	}
	c.emit(ScanStarted{Timeout: timeout})
	res.Cameras, res.Others, err = c.t.Scan(ctx, timeout, nil)
	if err != nil {
		return res, err
	}
	for _, cam := range res.Cameras {
		c.emit(CameraFound{Camera: cam})
	}
	return res, ctx.Err()
}

// find scans until it sees the camera to use.
func (c *Client) find(ctx context.Context) (Camera, error) {
	want := c.opts.Camera
	match := func(cam Camera) bool {
		if want != "" {
			return cam.Matches(want)
		}
		return cam.IsAction5Pro()
	}
	d := c.opts.ScanTimeout
	c.emitCtx(ctx, ScanStarted{Timeout: d, Find: true})
	cams, others, err := c.t.Scan(ctx, d, match)
	if err != nil {
		return Camera{}, err
	}
	if err := ctx.Err(); err != nil {
		return Camera{}, err
	}
	for _, cam := range cams {
		if match(cam) {
			c.emitCtx(ctx, CameraFound{Camera: cam, Selected: true, Identified: true})
			return cam, nil
		}
	}
	if want == "" && len(cams) == 1 {
		c.emitCtx(ctx, CameraFound{Camera: cams[0], Selected: true})
		return cams[0], nil
	}
	if len(cams) == 0 {
		return Camera{}, withKind(ErrCameraNotFound, fmt.Errorf("no DJI camera found in %s (%d other BLE devices seen); is the camera on and its Bluetooth enabled?", d, others))
	}
	var names []string
	for _, cam := range cams {
		names = append(names, fmt.Sprintf("%s (%s)", cam.Name, cam.ID))
	}
	if want != "" {
		return Camera{}, withKind(ErrCameraNotFound, fmt.Errorf("no camera matching %q found; seen: %s", want, strings.Join(names, ", ")))
	}
	return Camera{}, withKind(ErrSeveralCameras, errors.New("several cameras found: "+strings.Join(names, ", ")))
}

func (c *Client) identity() (id, label string) {
	if c.opts.SharedIdentifier {
		return config.SharedIdentifier, "shared identifier"
	}
	return c.cfg.Identifier, "own identifier"
}

func (c *Client) wakeRequest(id string, keepOpen bool) WakeRequest {
	return WakeRequest{
		Identifier: id, Keepalive: c.opts.Keepalive, KeepOpen: keepOpen, Note: c.note,
		ApprovalNeeded: func(d time.Duration) { c.emit(ApprovalNeeded{Timeout: d}) },
	}
}

func (c *Client) save(cam Camera, id string, res WakeResult) error {
	c.mu.Lock() // History reads the config at any time
	defer c.mu.Unlock()
	cc := c.cfg.Camera(cam.ID)
	cc.Name = cam.Name
	cc.Identifier = id
	if res.Pair != NotPaired {
		cc.PairedAt = time.Now()
	}
	if res.SSID != "" {
		cc.SSID = res.SSID
	}
	if res.Password != "" {
		cc.Password = res.Password
	}
	return c.cfg.Save()
}

// Pair pairs with the camera (the user confirms on the camera screen the first time)
// and saves its Wi-Fi credentials. The Bluetooth link is closed afterwards.
func (c *Client) Pair(ctx context.Context) (res PairResult, err error) {
	end, err := c.begin(OpPair, &err)
	if err != nil {
		return res, err
	}
	defer end()
	cam, err := c.find(ctx)
	if err != nil {
		return res, err
	}
	id, label := c.identity()
	c.log.Logf("pairing identifier: %s (%s…)", label, id[:8])
	c.emit(PairingStarted{Identity: label, Explicit: true})
	w, err := c.t.Wake(ctx, cam, c.wakeRequest(id, false))
	res = PairResult{Camera: cam, State: w.Pair, SSID: w.SSID, PasswordLength: len(w.Password), ConfigPath: c.cfg.Path()}
	if w.Pair != NotPaired {
		c.emit(Paired{Camera: cam, State: w.Pair, SSID: w.SSID})
	}
	switch {
	case err == nil:
		return res, c.save(cam, id, w)
	case errors.Is(classify(err), ErrNoCredentials):
		if w.Pair != NotPaired { // paired but no credentials: remember the pairing anyway
			_ = c.save(cam, id, w)
		}
	}
	return res, err
}

// Connected reports whether Connect has set up a connection.
func (c *Client) Connected() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.conn != nil
}

// SessionStatus is the latest state the connected camera reported over its datalink;
// ok is false when not connected. For the camera's own status over Bluetooth, see
// Status.
func (c *Client) SessionStatus() (st SessionStatus, ok bool) {
	c.mu.Lock()
	conn := c.conn
	c.mu.Unlock()
	if conn == nil {
		return SessionStatus{}, false
	}
	return conn.sess.Status(), true
}

// Connect finds the camera, pairs if needed, wakes it, joins its Wi-Fi and puts it in
// playback mode. From here until Disconnect this computer has no internet access.
// If Connect fails, everything it set up is undone, Wi-Fi included.
//
// List and Pull use the held session without joining again. While it is held, an
// open control link stays suspended (its commands fail with ErrControlSuspended);
// Disconnect reopens it. User interfaces should Disconnect when the user leaves the
// file view or after a while idle; Options.IdleDisconnect does the latter.
func (c *Client) Connect(ctx context.Context) (err error) {
	end, err := c.begin(OpConnect, &err)
	if err != nil {
		return err
	}
	defer end()
	return c.connect(ctx)
}

func (c *Client) connect(ctx context.Context) error {
	if c.Connected() {
		return nil
	}
	cam, err := c.find(ctx)
	if err != nil {
		return err
	}
	return c.connectTo(ctx, cam)
}

func (c *Client) connectTo(ctx context.Context, cam Camera) (err error) {
	conn := &connection{cam: cam}
	defer func() {
		if err != nil {
			c.teardown(conn, OpRef{}) // a restore error is reported by WiFiRestored
		}
	}()
	addr, err := c.wakeAndJoin(ctx, conn)
	if err != nil {
		return err
	}

	// 3. Datalink, playback mode.
	c.emit(DatalinkOpening{})
	conn.sess, err = c.t.Open(ctx, OpenRequest{
		LocalAddr: addr, SyncTime: c.opts.SyncTime, Now: time.Now(), TimeZone: localZoneName(),
		Note: c.note, Warn: c.warn,
	})
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.conn = conn
	c.mu.Unlock()
	c.emit(Connected{Camera: cam, Playback: conn.sess.Playback()})
	return nil
}

// wakeAndJoin wakes conn.cam over Bluetooth and joins its Wi-Fi, filling conn as it
// goes so that teardown undoes whatever was done. It returns this computer's address
// on the camera network.
func (c *Client) wakeAndJoin(ctx context.Context, conn *connection) (string, error) {
	cam := conn.cam
	// 1. Bluetooth: pair (silently, if already approved), wake, credentials. The
	// link stays up for the whole session and answers the camera's requests on it;
	// a drop after the Wi-Fi handoff is normal and not an error.
	id, label := c.identity()
	c.emit(PairingStarted{Identity: label})
	w, err := c.t.Wake(ctx, cam, c.wakeRequest(id, true))
	conn.closeBLE = w.Close
	if w.Pair != NotPaired {
		c.emit(Paired{Camera: cam, State: w.Pair, SSID: w.SSID})
	}
	c.mu.Lock()
	saved := *c.cfg.Camera(cam.ID)
	c.mu.Unlock()
	switch {
	case err == nil:
		if err := c.save(cam, id, w); err != nil {
			return "", err
		}
	case errors.Is(classify(err), ErrNoCredentials) && saved.SSID != "" && saved.Password != "":
		c.note("no credentials over BLE; using the saved ones")
		w.SSID, w.Password = saved.SSID, saved.Password
	default:
		return "", err
	}

	// 2. Wi-Fi.
	wf, err := c.t.WiFi()
	if err != nil {
		return "", err
	}
	if err := wf.Prepare(ctx); err != nil {
		return "", err
	}
	c.emit(WiFiConnecting{SSID: w.SSID, Interface: wf.Interface()})
	conn.wifi, conn.ssid = wf, w.SSID // restore even if joining fails halfway
	addr, err := wf.Connect(ctx, w.SSID, w.Password, c.opts.WiFiTimeout, c.note)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", withKind(ErrWiFiJoin, err)
	}
	c.emit(WiFiConnected{SSID: w.SSID, Address: addr})
	return addr, nil
}

// Disconnect leaves playback mode, closes the datalink, puts Wi-Fi back and drops the
// Bluetooth link. It does nothing if the client is not connected. It works after the
// context of a running operation was cancelled; call it after cancelling to be sure
// this computer is back on its own network.
func (c *Client) Disconnect() error {
	c.smu.Lock() // before conn goes nil: an operation ending now keeps the lock
	if c.idle != nil {
		c.idle.Stop()
		c.idle = nil
	}
	c.mu.Lock()
	conn := c.conn
	c.conn = nil
	c.mu.Unlock()
	if conn != nil {
		c.tearing++
	}
	// Outside an operation (a held session ended by the caller) its events belong
	// to no operation, not to the control link.
	ref := OpRef{}
	if c.op == nil {
		ref = detached
	}
	c.smu.Unlock()
	if conn == nil {
		return nil
	}
	err := c.teardown(conn, ref)
	c.emitAs(ref, Disconnected{})
	c.smu.Lock()
	c.tearing--
	k := c.ctl
	c.smu.Unlock()
	c.releaseIfIdle()
	if k != nil {
		k.resume() // a no-op while an operation runs: it reopens it when it ends
	}
	return err
}

// teardown undoes conn in reverse order of setup. Wi-Fi restore errors are returned.
func (c *Client) teardown(conn *connection, ref OpRef) error {
	if conn.sess != nil {
		conn.sess.Close()
	}
	var err error
	if conn.wifi != nil {
		c.emitAs(ref, WiFiRestoring{})
		note := func(m string) { c.emitAs(ref, Note{Message: m}) }
		if rerr := conn.wifi.Restore(conn.ssid, c.opts.HomeWiFi, note); rerr != nil {
			err = withKind(ErrWiFiRestore, rerr)
			c.emitAs(ref, WiFiRestored{Err: rerr.Error()})
		} else {
			c.emitAs(ref, WiFiRestored{})
		}
	}
	if conn.closeBLE != nil {
		conn.closeBLE()
	}
	return err
}

// session connects if needed. The returned func disconnects again if this call
// connected, and folds a Wi-Fi restore error into *err.
func (c *Client) session(ctx context.Context, err *error) (Session, func(), error) {
	return c.sessionTo(ctx, nil, err)
}

// sessionTo is session; cam, if set, is the camera to connect to (already found).
func (c *Client) sessionTo(ctx context.Context, cam *Camera, err *error) (Session, func(), error) {
	c.mu.Lock()
	conn := c.conn
	c.mu.Unlock()
	if conn != nil {
		return conn.sess, func() {}, nil
	}
	connect := c.connect
	if cam != nil {
		connect = func(ctx context.Context) error { return c.connectTo(ctx, *cam) }
	}
	if e := connect(ctx); e != nil {
		return nil, nil, e
	}
	c.mu.Lock()
	sess := c.conn.sess
	c.mu.Unlock()
	return sess, func() {
		if rerr := c.Disconnect(); rerr != nil && *err == nil {
			*err = rerr
		}
	}, nil
}

// Battery reads the camera's battery: from the open connection if there is one,
// otherwise over Bluetooth LE.
func (c *Client) Battery(ctx context.Context) (b Battery, err error) {
	end, err := c.begin(OpBattery, &err)
	if err != nil {
		return b, err
	}
	defer end()
	if st, ok := c.SessionStatus(); ok && st.Battery != nil {
		b = *st.Battery
	} else {
		cam, err := c.find(ctx)
		if err != nil {
			return b, err
		}
		if b, err = c.t.Battery(ctx, cam); err != nil {
			return b, err
		}
	}
	c.emit(BatteryRead{Battery: b})
	return b, nil
}

// List reads the media list of both storages, with series expanded into their files.
// On error it may still return what was listed.
func (c *Client) List(ctx context.Context, opts ListOptions) (files []File, err error) {
	end, err := c.beginOp(OpList, &err, opts.EndLiveView)
	if err != nil {
		return nil, err
	}
	defer end()
	sess, done, err := c.session(ctx, &err)
	if err != nil {
		return nil, err
	}
	defer done()
	return c.list(ctx, sess, opts.Dump)
}

func (c *Client) list(ctx context.Context, sess Session, dump io.Writer) ([]File, error) {
	c.emit(ListStarted{})
	files, err := sess.List(ctx, ListRequest{
		Dump: dump, Note: c.note, Warn: c.warn,
		Page:      func(n int, label string) { c.emit(ListPage{Page: n, Label: label}) },
		Expanding: func(n int) { c.emit(SeriesExpanding{Count: n}) },
	})
	if err != nil {
		return files, err
	}
	st := sess.Status()
	c.emit(Listed{Files: files, StorageTotal: st.StorageTotal, StorageFree: st.StorageFree})
	return files, nil
}

// Pull downloads files into opts.Dest/YYYY-MM-DD/, skipping those already there with
// the same name and size. Interrupted downloads stay as <name>.part and resume on the
// next pull. Stalled files are skipped and reported with ErrIncomplete.
func (c *Client) Pull(ctx context.Context, opts PullOptions) (sum PullSummary, err error) {
	end, err := c.beginOp(OpPull, &err, opts.EndLiveView)
	if err != nil {
		return sum, err
	}
	defer end()
	if opts.Dest == "" {
		return sum, errors.New("no destination folder")
	}
	dest, err := ExpandHome(opts.Dest)
	if err != nil {
		return sum, err
	}
	sess, done, err := c.session(ctx, &err)
	if err != nil {
		return sum, err
	}
	defer done()
	sum, _, err = c.pull(ctx, sess, dest, opts, nil)
	return sum, err
}

// pull is Pull on an open session, into the expanded dest. choose, if set, picks the
// files to consider. It also returns the files on the camera: its list when
// opts.Files is nil.
func (c *Client) pull(ctx context.Context, sess Session, dest string, opts PullOptions, choose func([]File) []File) (sum PullSummary, files []File, err error) {
	files = opts.Files
	if files == nil {
		if files, err = c.list(ctx, sess, opts.Dump); err != nil {
			return sum, files, err
		}
	}
	chosen := files
	if choose != nil {
		chosen = choose(files)
	}
	items := pull.Plan(toManifest(chosen), dest, opts.WithProxies, opts.Since)

	base, hc := sess.HTTP()
	log := c.log.logger()
	r := &pull.Runner{
		F:      &download.Fetcher{C: &download.Client{Base: base, HTTP: hc, Log: log}},
		Log:    log,
		DryRun: opts.DryRun,
		Note:   func(format string, a ...any) { c.note(fmt.Sprintf(format, a...)) },
		OnPlanned: func(todo []pull.Item, total int64) {
			c.emit(PullPlanned{OnCamera: len(files), Considered: len(items), Dest: dest, ToDownload: len(todo), TotalBytes: total})
		},
		OnSkip: func(it pull.Item, why pull.Skip) {
			reason := map[pull.Skip]string{pull.SkipSameSize: SkipSameSize, pull.SkipUnknownSize: SkipUnknownSize, pull.SkipNoProxy: SkipNoProxy}[why]
			c.emit(FileSkipped{Name: it.Name, Dest: it.Dest, Reason: reason})
		},
		OnStart: func(p pull.Progress) {
			c.emit(FileStarted{Index: p.Index, Count: p.Count, Name: p.Item.Name, Dest: p.Item.Dest, Size: p.Size})
		},
		OnProgress: func(p pull.Progress) {
			c.emit(FileProgress{Index: p.Index, Count: p.Count, Name: p.Item.Name, Done: p.Done, Size: p.Size,
				BytesPerSec: p.Rate, AllDone: p.AllDone, AllTotal: p.AllTotal})
		},
		OnDone: func(p pull.Progress, d time.Duration) {
			c.emit(FileDone{Index: p.Index, Count: p.Count, Name: p.Item.Name, Dest: p.Item.Dest, Bytes: p.Done, Elapsed: d})
		},
		OnFail: func(p pull.Progress, err error) {
			c.emit(FileFailed{Index: p.Index, Count: p.Count, Name: p.Item.Name, Err: err.Error()})
		},
	}
	s, err := r.Run(ctx, items)
	sum = PullSummary{Saved: s.Saved, SavedBytes: s.SavedBytes, Skipped: s.Skipped, NoProxy: s.NoProxy, Failed: s.Failed}
	c.emit(PullDone{Summary: sum})
	if err == nil && len(sum.Failed) > 0 {
		err = withKind(ErrIncomplete, fmt.Errorf("%d file(s) did not finish; pull again to resume them", len(sum.Failed)))
	}
	return sum, files, err
}

// SyncOptions configure Sync.
type SyncOptions struct {
	// Dest: as in PullOptions.
	Dest string
	// Since takes files taken from this time on, instead of those new since the last
	// sync.
	Since time.Time
	// All takes every file on the camera, instead of those new since the last sync.
	All bool
	// WithProxies, DryRun, Dump, EndLiveView: as in PullOptions.
	WithProxies bool
	DryRun      bool
	Dump        io.Writer
	EndLiveView bool
}

// SyncHistory is what the config remembers about the last successful sync with a
// camera. Zero if there was none.
type SyncHistory struct {
	// LastSync is when it ended, in this computer's clock.
	LastSync time.Time `json:"last_sync,omitzero"`
	// Through is the capture time of the newest file on the camera then, in the
	// camera's clock.
	Through time.Time `json:"through,omitzero"`
	// Numbers is the highest file number (the NNNN in DJI_<time>_NNNN_D.MP4) then, per
	// storage and folder ("internal:DCIM/DJI_001").
	Numbers map[string]int `json:"numbers,omitempty"`
}

// History returns the sync history of the camera with this ID (Camera.ID).
func (c *Client) History(id string) SyncHistory {
	c.mu.Lock()
	defer c.mu.Unlock()
	if cc := c.cfg.Cameras[id]; cc != nil {
		h := SyncHistory{LastSync: cc.LastSync, Through: cc.SyncedThrough}
		if len(cc.SyncedNumbers) > 0 {
			h.Numbers = map[string]int{}
			for k, v := range cc.SyncedNumbers {
				h.Numbers[k] = v
			}
		}
		return h
	}
	return SyncHistory{}
}

// Sync downloads what is new on the camera since the last successful sync with it
// and, when everything arrived, records this sync in the config. It finds, pairs,
// connects and disconnects as Pull does.
//
// New means taken at or after the capture time of the newest file the camera had at
// the last sync, by the camera's own clock, or numbered above the highest file number
// the camera had then (see SyncHistory). The number catches files shot after the
// camera clock went backwards; Sync then warns, as it does when the newest file on the
// camera is older than the last sync. Without file numbers to go by, that case takes
// every file not downloaded yet.
//
// With no history for the camera, Sync fails with ErrNoSyncHistory before joining its
// Wi-Fi, unless opts.Since or opts.All says where to start. Files already in Dest are
// skipped as in Pull, so overlap is harmless.
func (c *Client) Sync(ctx context.Context, opts SyncOptions) (sum PullSummary, err error) {
	end, err := c.beginOp(OpSync, &err, opts.EndLiveView)
	if err != nil {
		return sum, err
	}
	defer end()
	if opts.Dest == "" {
		return sum, errors.New("no destination folder")
	}
	dest, err := ExpandHome(opts.Dest)
	if err != nil {
		return sum, err
	}
	var cam Camera
	c.mu.Lock()
	if c.conn != nil {
		cam = c.conn.cam
	}
	c.mu.Unlock()
	if cam.ID == "" {
		if cam, err = c.find(ctx); err != nil {
			return sum, err
		}
	}
	hist := c.History(cam.ID)
	ev := SyncSince{Camera: cam, Since: opts.Since, LastSync: hist.LastSync, Through: hist.Through}
	var choose func([]File) []File
	switch {
	case opts.All:
		ev.Since = time.Time{}
	case !opts.Since.IsZero():
	case hist.Through.IsZero():
		return sum, withKind(ErrNoSyncHistory, fmt.Errorf("no earlier sync with %s is recorded", cam.Name))
	default:
		ev.Since, ev.ByNumber = hist.Through, len(hist.Numbers) > 0
		choose = func(files []File) []File { return c.chooseNew(files, hist) }
	}
	c.emit(ev)

	sess, done, err := c.sessionTo(ctx, &cam, &err)
	if err != nil {
		return sum, err
	}
	defer done()
	popts := PullOptions{WithProxies: opts.WithProxies, DryRun: opts.DryRun, Dump: opts.Dump}
	if choose == nil {
		popts.Since = ev.Since
	}
	sum, files, err := c.pull(ctx, sess, dest, popts, choose)
	if err != nil || opts.DryRun {
		return sum, err
	}
	newest, _ := newestTaken(files)
	c.mu.Lock()
	cc := c.cfg.Camera(cam.ID)
	if cc.Name == "" {
		cc.Name = cam.Name
	}
	cc.LastSync = time.Now()
	if newest.After(cc.SyncedThrough) {
		cc.SyncedThrough = newest
	}
	cc.SyncedNumbers = counters(cc.SyncedNumbers, files)
	serr := c.cfg.Save()
	c.mu.Unlock()
	if serr != nil {
		c.warn(fmt.Sprintf("could not record this sync (%v); the next sync starts from the previous one", serr))
	}
	return sum, nil
}

// chooseNew picks the files new since hist and warns when the camera clock seems to
// have gone backwards.
func (c *Client) chooseNew(files []File, hist SyncHistory) []File {
	const day = "2006-01-02 15:04:05"
	picked, byNumber := newSince(files, hist)
	newest, anyNumber := newestTaken(files)
	switch {
	case len(byNumber) > 0:
		f := byNumber[0]
		c.warn(fmt.Sprintf("camera clock went backwards? %d file(s) numbered after the last sync are dated before it "+
			"(%s: %s, last sync through %s); taking them. Check the camera's date and time.",
			len(byNumber), f.Name, f.Taken.Format(day), hist.Through.Format(day)))
	case len(files) > 0 && newest.Before(hist.Through) && !anyNumber:
		c.warn(fmt.Sprintf("camera clock went backwards? The newest file on the camera (%s) is older than the last sync "+
			"(%s), and the file names carry no numbers to go by; considering every file not downloaded yet.",
			newest.Format(day), hist.Through.Format(day)))
		return files
	case len(files) > 0 && newest.Before(hist.Through):
		c.warn(fmt.Sprintf("the newest file on the camera (%s) is older than the last sync (%s): files were deleted "+
			"from the camera, or its clock went backwards with nothing shot since.", newest.Format(day), hist.Through.Format(day)))
	}
	return picked
}

// ProbeOptions configure Probe.
type ProbeOptions struct {
	Listen time.Duration // how long to listen (default 15 s)
	NoPing bool          // do not open a session; only listen
}

// Probe is a Bluetooth diagnostic: it connects to the camera and reports every frame
// it sends (ProbeFrame events) for opts.Listen. Nothing is paired or changed.
func (c *Client) Probe(ctx context.Context, opts ProbeOptions) (st ProbeStats, err error) {
	end, err := c.begin(OpProbe, &err)
	if err != nil {
		return st, err
	}
	defer end()
	if opts.Listen <= 0 {
		opts.Listen = 15 * time.Second
	}
	cam, err := c.find(ctx)
	if err != nil {
		return st, err
	}
	return c.t.Probe(ctx, cam, ProbeRequest{
		Listen: opts.Listen, NoPing: opts.NoPing, Note: c.note,
		Listening: func(d time.Duration) { c.emit(ProbeListening{Duration: d}) },
		Frame:     func(f ProbeFrame) { c.emit(f) },
	})
}

// localZoneName is the IANA name of the local time zone, from the /etc/localtime link
// (macOS, Linux); elsewhere Go's name for the local zone.
func localZoneName() string {
	if p, err := os.Readlink("/etc/localtime"); err == nil {
		if i := strings.Index(p, "zoneinfo/"); i >= 0 {
			return p[i+len("zoneinfo/"):]
		}
	}
	return time.Local.String()
}
