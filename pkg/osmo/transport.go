package osmo

import (
	"context"
	"io"
	"net/http"
	"time"
)

// Transport reaches the camera. A Client drives it; New uses the real one (Bluetooth
// LE, the system's Wi-Fi tools, the UDP datalink and HTTP) unless Options.Transport
// is set. Package osmotest implements a fake camera.
//
// Implementations report detail lines through the Note functions of the requests;
// they must not print.
type Transport interface {
	// Scan reports the DJI cameras seen within timeout and how many other Bluetooth
	// devices were seen. It returns early once stop (if non-nil) accepts a camera.
	Scan(ctx context.Context, timeout time.Duration, stop func(Camera) bool) (cams []Camera, others int, err error)
	// Wake connects to cam over Bluetooth LE, pairs with req.Identifier, wakes the
	// camera and reads its Wi-Fi credentials. On error the result still tells how far
	// pairing got.
	Wake(ctx context.Context, cam Camera, req WakeRequest) (WakeResult, error)
	// Battery reads the battery over Bluetooth LE.
	Battery(ctx context.Context, cam Camera) (Battery, error)
	// WiFi returns this computer's Wi-Fi switcher.
	WiFi() (WiFi, error)
	// Open opens the camera's datalink from req.LocalAddr and puts the camera in
	// playback mode, which the Session holds until Close.
	Open(ctx context.Context, req OpenRequest) (Session, error)
	// Probe connects to cam over Bluetooth LE and reports every frame it receives for
	// req.Listen. It is a diagnostic: nothing is paired or changed.
	Probe(ctx context.Context, cam Camera, req ProbeRequest) (ProbeStats, error)
	// Remote connects to cam over Bluetooth LE as a remote (R-SDK), on a link of its
	// own: the camera must have accepted it (on its screen, the first time) before
	// Remote returns. No Wi-Fi is involved. The link must not be open while a Session
	// is (docs/PROTOCOL.md §10).
	Remote(ctx context.Context, cam Camera, req RemoteRequest) (Remote, error)
}

// RemoteRequest configures Transport.Remote.
type RemoteRequest struct {
	// DeviceID and MAC are this install's remote identity (random, kept in the
	// config file, never logged).
	DeviceID uint32
	MAC      [6]byte
	// Pair asks the camera to pair a new remote; otherwise to reconnect a known one.
	Pair bool
	// Code is the verification number sent with the request (0–9999); the camera
	// shows it when it asks the user to confirm.
	Code uint16
	// Control opens the link under the control profile: Remote.Record and
	// Remote.SetMode work only then. Otherwise only the status can be read.
	Control bool
	Note    func(string)
	// ApprovalNeeded is called once if the camera waits for the user to confirm on
	// its screen, for up to timeout.
	ApprovalNeeded func(timeout time.Duration)
}

// Remote is an open remote link with the camera.
type Remote interface {
	// Watch calls fn with every status the camera pushes, until ctx ends (it then
	// returns ctx.Err()) or the link drops. It may run while a command is sent.
	Watch(ctx context.Context, fn func(CameraStatus)) error
	// Record sends the record command (in photo mode, RecordStart takes a photo) and
	// waits for the camera's answer: nil if it accepted it, ErrNotAcked if it refused
	// it, ErrNoAnswer (also an ErrNotAcked) if no answer came in time. It does not
	// wait for the status to change. Control links only.
	Record(ctx context.Context, action RecordAction) error
	// SetMode sends a mode switch and waits for the camera's answer, like Record.
	SetMode(ctx context.Context, mode CameraMode) error
	// Close disconnects.
	Close() error
}

// WakeRequest configures Transport.Wake.
type WakeRequest struct {
	Identifier string
	Keepalive  bool // send the Bluetooth keepalive once a second while the link is open
	KeepOpen   bool // keep the link up after Wake until WakeResult.Close
	Note       func(string)
	// ApprovalNeeded is called once if the camera asks the user to confirm on its
	// screen; the camera then waits up to timeout.
	ApprovalNeeded func(timeout time.Duration)
}

// WakeResult is what the Bluetooth phase produced.
type WakeResult struct {
	Pair     PairState
	SSID     string
	Password string
	// Close releases the Bluetooth link kept open by KeepOpen. It may be nil.
	Close func() error
}

// WiFi moves this computer onto the camera's access point and back.
type WiFi interface {
	// Prepare finds the Wi-Fi adapter and records the state Restore returns to.
	Prepare(ctx context.Context) error
	// Interface names the adapter, after Prepare.
	Interface() string
	// Connect joins ssid, retrying for up to timeout while the access point comes
	// up, and returns this computer's address on it.
	Connect(ctx context.Context, ssid, password string, timeout time.Duration, note func(string)) (string, error)
	// Restore leaves the camera network and returns to the recorded state, or joins
	// homeSSID if set. It must work after ctx of Connect is cancelled.
	Restore(cameraSSID, homeSSID string, note func(string)) error
}

// OpenRequest configures Transport.Open.
type OpenRequest struct {
	LocalAddr string // this computer's address on the camera network
	// SyncTime sets the camera clock to Now in zone TimeZone (an IANA name).
	SyncTime bool
	Now      time.Time
	TimeZone string
	Note     func(string)
	Warn     func(string)
}

// Session is an open datalink with the camera held in playback mode.
type Session interface {
	// Playback reports whether the camera confirmed playback mode.
	Playback() bool
	// List reads the media list of both storages and expands series into their
	// files. On error it may still return what was listed.
	List(ctx context.Context, req ListRequest) ([]File, error)
	// HTTP returns the base URL of the camera's file server and a client to reach it.
	HTTP() (base string, client *http.Client)
	// Status is the latest state the camera reported.
	Status() SessionStatus
	// Close leaves playback mode and closes the datalink.
	Close() error
}

// ListRequest configures Session.List.
type ListRequest struct {
	Dump      io.Writer // if set, receives the raw list frames (see DecodeDump)
	Note      func(string)
	Warn      func(string)
	Page      func(n int, label string)
	Expanding func(series int)
}

// ProbeRequest configures Transport.Probe.
type ProbeRequest struct {
	Listen    time.Duration
	NoPing    bool // do not open a session; only listen
	Note      func(string)
	Listening func(d time.Duration)
	Frame     func(ProbeFrame)
}

// ProbeStats summarises a probe.
type ProbeStats struct {
	Received         int  `json:"received"`
	Replies          int  `json:"replies"`        // camera requests answered automatically
	Invalid          int  `json:"invalid"`        // notifications without a valid frame
	SessionOpenReply bool `json:"session_reply"`  // the camera answered our session open
	Pinged           bool `json:"session_opened"` // we sent a session open
}
