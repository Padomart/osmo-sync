package osmo

import (
	"context"
	"reflect"
	"strings"
	"time"
)

// State is a snapshot of what the client and the camera are doing: enough for a user
// interface opened in the middle of an operation to draw itself. Client.State returns
// it at any time without waiting; StateChanged reports its changes.
//
// The string enums (Link, WiFiState, ControlState, OpKind, Phase) are open: new values
// may be added, and consumers must tolerate values they do not know.
type State struct {
	// Version grows by one with every change that is reported by StateChanged; of
	// two snapshots, the one with the higher Version is newer.
	Version uint64 `json:"version"`
	// Camera is the camera in use, else the one Options.Camera names, else the known
	// camera used last; nil if none is known.
	Camera  *CameraInfo  `json:"camera,omitempty"`
	Link    Link         `json:"link"`
	WiFi    WiFiState    `json:"wifi"`
	Control ControlState `json:"control"`
	// Op is what runs now: an operation, or else the open control link; nil if idle.
	Op *Operation `json:"op,omitempty"`
	// Status is the camera's last known status: live from an open control link, else
	// the one seen last (possibly by an earlier run, see Seen).
	Status *KnownStatus `json:"status,omitempty"`
	// LiveView is the live view's state (StartLiveView).
	LiveView LiveState `json:"live_view"`
}

// Link is the connection to the camera.
type Link string

const (
	LinkNone    Link = "none"
	LinkControl Link = "ble_control"   // the Bluetooth remote link (status, control)
	LinkMedia   Link = "media_session" // Wi-Fi and the datalink (list, pull, sync)
	LinkLive    Link = "live_view"     // Wi-Fi and the datalink out of playback (live view)
)

// LiveState is the state of the live view (StartLiveView).
type LiveState string

const (
	LiveOff             LiveState = "off"
	LiveStarting        LiveState = "starting"         // waking the camera, joining its Wi-Fi
	LiveWaitingKeyframe LiveState = "waiting_keyframe" // the datalink is up; no picture yet
	LiveRunning         LiveState = "live"             // frames are coming
	LiveStalled         LiveState = "stalled"          // no frame for a second, for no known reason
	LiveSaving          LiveState = "saving"           // no frame for a second while the camera takes or saves a photo, or finishes a video
	LiveSwitching       LiveState = "switching"        // no frame for a second after a mode change
	LiveEnding          LiveState = "ending"           // closing the datalink, restoring Wi-Fi
)

// WiFiState is where this computer's Wi-Fi is.
type WiFiState string

const (
	WiFiStateUsual     WiFiState = "usual"     // on its own network
	WiFiStateJoining   WiFiState = "joining"   // leaving it for the camera's
	WiFiStateCamera    WiFiState = "camera"    // on the camera's network: no internet
	WiFiStateRestoring WiFiState = "restoring" // going back
	WiFiStateUnknown   WiFiState = "unknown"   // putting it back failed: check the network
)

// ControlState is the state of a control link (Client.OpenControl).
type ControlState string

const (
	ControlClosed    ControlState = "closed"
	ControlOpening   ControlState = "opening"   // connecting, or reconnecting after a media operation
	ControlLive      ControlState = "live"      // commands can be sent
	ControlSuspended ControlState = "suspended" // closed for a media operation; it reopens afterwards
)

// OpKind is the kind of an operation.
type OpKind string

const (
	OpScan    OpKind = "scan"
	OpPair    OpKind = "pair"
	OpConnect OpKind = "connect"
	OpList    OpKind = "list"
	OpPull    OpKind = "pull"
	OpSync    OpKind = "sync"
	OpStatus  OpKind = "status"
	OpControl OpKind = "control"
	OpProbe   OpKind = "probe"
	OpBattery OpKind = "battery"
	// OpLiveView is a live view (StartLiveView), for as long as it runs.
	OpLiveView OpKind = "live_view"
	// OpDisconnect ends an idle media session (Options.IdleDisconnect).
	OpDisconnect OpKind = "disconnect"
)

// media reports whether the kind opens a media session (Wi-Fi and the datalink).
func (k OpKind) media() bool {
	return k == OpConnect || k == OpList || k == OpPull || k == OpSync
}

// Phase is the step an operation is at.
type Phase string

const (
	PhaseStarting          Phase = "starting"
	PhaseFinding           Phase = "finding"
	PhasePairing           Phase = "pairing"
	PhaseJoiningWiFi       Phase = "joining_wifi"
	PhaseOpeningDatalink   Phase = "opening_datalink"
	PhaseConnected         Phase = "connected"
	PhaseListing           Phase = "listing"
	PhaseDownloading       Phase = "downloading"
	PhaseRestoringWiFi     Phase = "restoring_wifi"
	PhaseSuspendingControl Phase = "suspending_control"
	PhaseResumingControl   Phase = "resuming_control"
	PhaseConnectingRemote  Phase = "connecting_remote"
	PhaseLive              Phase = "live"
	PhaseCommand           Phase = "command"
)

// CameraInfo is the camera State is about.
type CameraInfo struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Model string `json:"model,omitempty"`
	// Paired: this computer is paired with it for syncing (Bluetooth DUML).
	Paired bool `json:"paired"`
	// RemoteApproved: the camera accepted this computer as a remote (control).
	RemoteApproved bool      `json:"remote_approved"`
	LastSync       time.Time `json:"last_sync,omitzero"`
}

// Operation is a running operation, or the open control link.
type Operation struct {
	ID       uint64    `json:"id"`
	Kind     OpKind    `json:"kind"`
	Phase    Phase     `json:"phase"`
	Started  time.Time `json:"started"`
	Progress *Progress `json:"progress,omitempty"`
	// Approval: the camera waits for the user to confirm on its screen.
	Approval *Approval `json:"approval,omitempty"`
}

// Approval is a pending confirmation on the camera screen.
type Approval struct {
	Code  int       `json:"code,omitempty"` // the number the camera shows, when connecting as a remote
	Until time.Time `json:"until"`
}

// Progress is how far a list or a download got.
type Progress struct {
	ListPage    int     `json:"list_page,omitempty"`
	FilesDone   int     `json:"files_done"`
	FilesTotal  int     `json:"files_total"` // files to download (skipped ones not counted)
	BytesDone   int64   `json:"bytes_done"`
	BytesTotal  int64   `json:"bytes_total"`
	File        string  `json:"file,omitempty"`
	FileDone    int64   `json:"file_done"`
	FileSize    int64   `json:"file_size"`
	BytesPerSec float64 `json:"bytes_per_sec"`
}

// KnownStatus is a camera status and when it was seen.
type KnownStatus struct {
	CameraStatus
	Seen time.Time `json:"seen"`
	// Live: from the open control link right now; false for a status seen earlier,
	// by this process or another (each camera's last status is kept in the config
	// directory). How old it is: time.Since(Seen).
	Live bool `json:"live"`
}

// StateChanged reports a change of Client.State: of the link, Wi-Fi, the control
// link, the operation or its phase, the camera, or the camera's status. Download
// progress alone does not send it (FileProgress does); State().Op.Progress always has
// the latest.
type StateChanged struct {
	State State `json:"state"`
}

func (StateChanged) Type() string { return "state_changed" }

// clone returns a deep copy.
func (s State) clone() State {
	if s.Camera != nil {
		c := *s.Camera
		s.Camera = &c
	}
	if s.Op != nil {
		o := *s.Op
		if o.Progress != nil {
			p := *o.Progress
			o.Progress = &p
		}
		if o.Approval != nil {
			a := *o.Approval
			o.Approval = &a
		}
		s.Op = &o
	}
	if s.Status != nil {
		k := *s.Status
		s.Status = &k
	}
	return s
}

// coarse is State without what changes all the time (progress, Version), for
// deciding whether a change is reported.
func (s State) coarse() State {
	s = s.clone()
	s.Version = 0
	if s.Op != nil {
		s.Op.Progress = nil
	}
	if s.Status != nil {
		s.Status.Seen = time.Time{}
	}
	return s
}

func (s State) sameCoarse(o State) bool {
	a, b := s.coarse(), o.coarse()
	return ptrEq(a.Camera, b.Camera) && a.Link == b.Link && a.WiFi == b.WiFi && a.Control == b.Control &&
		opEq(a.Op, b.Op) && ptrEq(a.Status, b.Status) && a.LiveView == b.LiveView
}

func ptrEq[T comparable](a, b *T) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func opEq(a, b *Operation) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.ID == b.ID && a.Kind == b.Kind && a.Phase == b.Phase && a.Started.Equal(b.Started) && ptrEq(a.Approval, b.Approval)
}

// reduce applies an event to the state. It runs for every event before it is sent,
// so that State agrees with the events a receiver has seen.
//
// An event of another operation than the one State shows (the control link's,
// while a media operation runs) changes the camera, link and status, but not the
// shown operation's phase, progress or approval.
func (s *State) reduce(e Event, ref OpRef, now time.Time) {
	if s.Op != nil && ref.OpID != 0 && ref.OpID != s.Op.ID {
		shown := s.Op
		s.Op = nil
		defer func() { s.Op = shown }()
	}
	phase := func(p Phase) {
		if s.Op == nil {
			return
		}
		if s.Op.Phase == PhaseResumingControl && p != PhaseLive { // a resume says so until it is live
			return
		}
		s.Op.Phase = p
	}
	progress := func() *Progress {
		if s.Op == nil {
			return &Progress{} // discarded
		}
		if s.Op.Progress == nil {
			s.Op.Progress = &Progress{}
		}
		return s.Op.Progress
	}
	approved := func() {
		if s.Op != nil {
			s.Op.Approval = nil
		}
	}
	switch e := e.(type) {
	case ScanStarted:
		if e.Find {
			phase(PhaseFinding)
		}
	case CameraFound:
		if e.Selected {
			s.useCamera(e.Camera)
		}
	case PairingStarted:
		phase(PhasePairing)
	case ApprovalNeeded:
		if s.Op != nil {
			s.Op.Approval = &Approval{Code: e.Code, Until: now.Add(e.Timeout)}
		}
	case Paired:
		approved()
		s.useCamera(e.Camera)
		s.Camera.Paired = true
	case WiFiConnecting:
		s.WiFi = WiFiStateJoining
		phase(PhaseJoiningWiFi)
	case WiFiConnected:
		s.WiFi = WiFiStateCamera
	case DatalinkOpening:
		phase(PhaseOpeningDatalink)
	case Connected:
		s.Link = LinkMedia
		s.useCamera(e.Camera)
		phase(PhaseConnected)
	case ListStarted:
		phase(PhaseListing)
	case ListPage:
		phase(PhaseListing)
		progress().ListPage = e.Page
	case PullPlanned:
		phase(PhaseDownloading)
		p := progress()
		*p = Progress{FilesTotal: e.ToDownload, BytesTotal: e.TotalBytes}
	case FileStarted:
		p := progress()
		p.FilesDone, p.File, p.FileDone, p.FileSize = e.Index-1, e.Name, 0, e.Size
		if e.Count > p.FilesTotal {
			p.FilesTotal = e.Count
		}
	case FileProgress:
		p := progress()
		p.File, p.FileDone, p.FileSize, p.BytesPerSec = e.Name, e.Done, e.Size, e.BytesPerSec
		p.BytesDone = e.AllDone
		if e.AllTotal > 0 {
			p.BytesTotal = e.AllTotal
		}
	case FileDone:
		p := progress()
		p.FilesDone, p.FileDone = e.Index, e.Bytes
	case FileFailed:
		progress().FilesDone = e.Index
	case WiFiRestoring:
		s.WiFi = WiFiStateRestoring
		phase(PhaseRestoringWiFi)
	case WiFiRestored:
		s.WiFi = WiFiStateUsual
		if e.Err != "" {
			s.WiFi = WiFiStateUnknown
		}
	case Disconnected:
		if s.Link == LinkMedia {
			s.Link = LinkNone
		}
	case RemoteConnecting:
		s.useCamera(e.Camera)
		phase(PhaseConnectingRemote)
	case RemoteConnected:
		approved()
		s.Link = LinkControl
		s.useCamera(e.Camera)
		s.Camera.RemoteApproved = true
	case RemoteDisconnected:
		if s.Link == LinkControl {
			s.Link = LinkNone
		}
		if s.Status != nil {
			s.Status.Live = false
		}
	case StatusReport:
		s.Status = &KnownStatus{CameraStatus: e.Status, Seen: now, Live: true}
	case LiveViewStarted:
		s.Link = LinkLive
		s.LiveView = LiveWaitingKeyframe
		phase(PhaseLive)
	case LiveViewState:
		s.LiveView = e.State
	case LiveViewEnded:
		s.LiveView = LiveOff
		if s.Link == LinkLive {
			s.Link = LinkNone
		}
		if s.Status != nil {
			s.Status.Live = false
		}
	case Failure:
		approved()
	}
}

// useCamera makes cam the camera State is about, keeping what is known of it.
func (s *State) useCamera(cam Camera) {
	if cam.ID == "" {
		return
	}
	if s.Camera == nil || s.Camera.ID != cam.ID {
		if s.Camera != nil {
			s.Status = nil // another camera's
		}
		s.Camera = &CameraInfo{ID: cam.ID}
	}
	if cam.Name != "" {
		s.Camera.Name = cam.Name
	}
	if cam.Model != "" {
		s.Camera.Model = cam.Model
	}
}

// matchesCamera reports whether a known camera (id, name) fits Options.Camera, as
// Camera.Matches does for a camera seen in a scan.
func matchesCamera(want, id, name string) bool {
	return strings.HasPrefix(strings.ToLower(id), strings.ToLower(want)) ||
		strings.Contains(strings.ToLower(name), strings.ToLower(want))
}

// detached marks events that belong to no operation (Disconnect of a held session):
// they carry no OpRef and change no operation's phase.
var detached = OpRef{OpID: ^uint64(0)}

type originKey struct{}

// withOrigin makes the events sent under ctx (through emitCtx) belong to ref.
func withOrigin(ctx context.Context, ref OpRef) context.Context {
	return context.WithValue(ctx, originKey{}, ref)
}

func originOf(ctx context.Context) OpRef {
	ref, _ := ctx.Value(originKey{}).(OpRef)
	return ref
}

// tag sets the OpRef of e to ref, unless it carries one already.
func tag(e Event, ref OpRef) Event {
	if ref.OpID == 0 || OriginOf(e).OpID != 0 {
		return e
	}
	v := reflect.ValueOf(e)
	if v.Kind() != reflect.Struct {
		return e
	}
	c := reflect.New(v.Type()).Elem()
	c.Set(v)
	f := c.FieldByName("OpRef")
	if !f.IsValid() || f.Type() != reflect.TypeFor[OpRef]() || !f.CanSet() {
		return e
	}
	f.Set(reflect.ValueOf(ref))
	return c.Interface().(Event)
}
