package osmo

import "time"

// Event is a progress or state report from a Client. The concrete types below are the
// only implementations. Type is the event's name in the newline-delimited JSON stream
// of `osmo-sync --json` (docs/EVENTS.md).
//
// Events are sent on Options.Events while an operation runs. The send blocks, so the
// receiver must keep reading until the operation returns.
type Event interface {
	Type() string
}

// OpRef names the operation an event belongs to: its id, as in State.Op.ID, and its
// kind. Every event of a Client carries it, so that, say, an ApprovalNeeded of the
// control link and one of a sync can be told apart. It is zero for an event that
// came before the operation got an id (a refused start).
type OpRef struct {
	OpID   uint64 `json:"op_id,omitempty"`
	OpKind OpKind `json:"op_kind,omitempty"`
}

// Origin is the operation the event belongs to.
func (r OpRef) Origin() OpRef { return r }

// OriginOf is the operation e belongs to; zero for an event that does not carry one.
func OriginOf(e Event) OpRef {
	if o, ok := e.(interface{ Origin() OpRef }); ok {
		return o.Origin()
	}
	return OpRef{}
}

// ScanStarted: a Bluetooth scan began. Find is true when the scan looks for the one
// camera to use (Pair, Connect and the operations that connect), false for Scan.
type ScanStarted struct {
	OpRef
	Timeout time.Duration `json:"timeout_ns"`
	Find    bool          `json:"find"`
}

// CameraFound: a camera was seen. Selected marks the camera an operation will use;
// Identified is false if it was selected only because it was the only camera seen.
type CameraFound struct {
	OpRef
	Camera     Camera `json:"camera"`
	Selected   bool   `json:"selected"`
	Identified bool   `json:"identified"`
}

// PairingStarted: Bluetooth pairing and wake-up began. Identity is "own identifier"
// or "shared identifier". Explicit is true for Pair, false when connecting.
type PairingStarted struct {
	OpRef
	Identity string `json:"identity"`
	Explicit bool   `json:"explicit"`
}

// ApprovalNeeded: the camera asks the user to confirm pairing on its screen, and
// waits up to Timeout.
type ApprovalNeeded struct {
	OpRef
	Timeout time.Duration `json:"timeout_ns"`
	// Code is the number the camera shows with the request, when connecting as a
	// remote (status); 0 otherwise.
	Code int `json:"code,omitempty"`
}

// Paired: pairing concluded. SSID is the camera's Wi-Fi network; the password is
// never part of an event.
type Paired struct {
	OpRef
	Camera Camera    `json:"camera"`
	State  PairState `json:"state"`
	SSID   string    `json:"ssid,omitempty"`
}

// WiFiConnecting: joining the camera's access point began.
type WiFiConnecting struct {
	OpRef
	SSID      string `json:"ssid"`
	Interface string `json:"interface"`
}

// WiFiConnected: this computer is on the camera's network, as Address. It has no
// internet access until WiFiRestored.
type WiFiConnected struct {
	OpRef
	SSID    string `json:"ssid"`
	Address string `json:"address"`
}

// WiFiRestoring: leaving the camera's network began.
type WiFiRestoring struct{ OpRef }

// WiFiRestored: Wi-Fi is back to its previous state, or Err says why not.
type WiFiRestored struct {
	OpRef
	Err string `json:"error,omitempty"`
}

// DatalinkOpening: the camera's UDP datalink is being opened.
type DatalinkOpening struct{ OpRef }

// Connected: the camera is in playback mode and ready for List and Pull.
type Connected struct {
	OpRef
	Camera   Camera `json:"camera"`
	Playback bool   `json:"playback"` // the camera confirmed playback mode
}

// Disconnected: the session is closed and Wi-Fi restored (see WiFiRestored).
type Disconnected struct{ OpRef }

// ListStarted: reading the media list began.
type ListStarted struct{ OpRef }

// ListPage: page Page of the media list was requested.
type ListPage struct {
	OpRef
	Page  int    `json:"page"`
	Label string `json:"label"`
}

// SeriesExpanding: Count series (bursts, interval shots, looping recordings) are
// being expanded into their files.
type SeriesExpanding struct {
	OpRef
	Count int `json:"count"`
}

// Listed: the media list is complete.
type Listed struct {
	OpRef
	Files        []File `json:"files"`
	StorageTotal int64  `json:"storage_total"` // active storage, bytes; 0 if unknown
	StorageFree  int64  `json:"storage_free"`
}

// PullPlanned: Considered of the OnCamera files are candidates for Dest (after the
// date filter, with proxies added).
type PullPlanned struct {
	OpRef
	OnCamera   int    `json:"on_camera"`
	Considered int    `json:"considered"`
	Dest       string `json:"dest"`
	// ToDownload is how many files will be fetched (FileStarted.Count): Considered
	// less those skipped (FileSkipped, sent before this event). TotalBytes is their
	// size, of those whose size is known.
	ToDownload int   `json:"to_download"`
	TotalBytes int64 `json:"total_bytes"`
}

// FileStarted: a download began. Index counts from 1 up to Count.
type FileStarted struct {
	OpRef
	Index int    `json:"index"`
	Count int    `json:"count"`
	Name  string `json:"name"`
	Dest  string `json:"dest"`
	Size  int64  `json:"size"` // 0 if unknown
}

// FileProgress: a download moved on. Sent at most every 200 ms per file.
type FileProgress struct {
	OpRef
	Index       int     `json:"index"`
	Count       int     `json:"count"`
	Name        string  `json:"name"`
	Done        int64   `json:"done"`
	Size        int64   `json:"size"`
	BytesPerSec float64 `json:"bytes_per_sec"`
	AllDone     int64   `json:"all_done"`
	AllTotal    int64   `json:"all_total"`
}

// FileDone: a file was saved to Dest.
type FileDone struct {
	OpRef
	Index   int           `json:"index"`
	Count   int           `json:"count"`
	Name    string        `json:"name"`
	Dest    string        `json:"dest"`
	Bytes   int64         `json:"bytes"`
	Elapsed time.Duration `json:"elapsed_ns"`
}

// Reasons in FileSkipped.
const (
	SkipSameSize    = "same_size"    // already downloaded: same name and size
	SkipUnknownSize = "unknown_size" // a local copy exists and the camera gives no size
	SkipNoProxy     = "no_proxy"     // the video has no .LRF proxy on the camera
)

// FileSkipped: a file was not downloaded, for Reason (one of the Skip* constants).
type FileSkipped struct {
	OpRef
	Name   string `json:"name"`
	Dest   string `json:"dest"`
	Reason string `json:"reason"`
}

// FileFailed: a download stalled; its partial file is kept as <dest>.part and resumes
// on the next pull.
type FileFailed struct {
	OpRef
	Index int    `json:"index"`
	Count int    `json:"count"`
	Name  string `json:"name"`
	Err   string `json:"error"`
}

// PullDone: a pull finished.
type PullDone struct {
	OpRef
	Summary PullSummary `json:"summary"`
}

// Note: a detail line about what is happening, for logs and verbose output.
type Note struct {
	OpRef
	Message string `json:"message"`
}

// Warning: something went wrong but the operation goes on.
type Warning struct {
	OpRef
	Message string `json:"message"`
}

// Failure: an operation failed with Err; Kind is ErrorKind(err) and Hint is Hint(err).
type Failure struct {
	OpRef
	Op   string `json:"op"`
	Err  string `json:"error"`
	Kind string `json:"kind"`
	Hint string `json:"hint,omitempty"`
}

// BatteryRead: the camera reported its battery.
type BatteryRead struct {
	OpRef
	Battery Battery `json:"battery"`
}

// ProbeListening: Probe is listening for Duration.
type ProbeListening struct {
	OpRef
	Duration time.Duration `json:"duration_ns"`
}

// ProbeFrame: Probe received a frame. At is the time since the link came up; Char is
// the characteristic (fff4 or fff5); Desc describes the frame with any Wi-Fi password
// redacted; Note explains it, if it is a known frame.
type ProbeFrame struct {
	OpRef
	At   time.Duration `json:"at_ns"`
	Char string        `json:"char"`
	Desc string        `json:"desc"`
	Note string        `json:"note,omitempty"`
}

// SyncSince: Sync takes the files taken from Since on (in the camera's clock); zero
// means every file. With ByNumber, also those numbered after the last sync (see
// SyncHistory). LastSync and Through are the recorded history (zero if none).
type SyncSince struct {
	OpRef
	Camera   Camera    `json:"camera"`
	Since    time.Time `json:"since,omitzero"`
	ByNumber bool      `json:"by_number,omitempty"`
	LastSync time.Time `json:"last_sync,omitzero"`
	Through  time.Time `json:"through,omitzero"`
}

// RemoteConnecting: connecting to the camera as a Bluetooth remote began. Pair is
// true when the camera has not accepted this install before: it then asks the user
// to confirm on its screen (see ApprovalNeeded).
type RemoteConnecting struct {
	OpRef
	Camera Camera `json:"camera"`
	Pair   bool   `json:"pair"`
}

// RemoteConnected: the camera accepted the remote and pushes its status.
type RemoteConnected struct {
	OpRef
	Camera Camera `json:"camera"`
}

// RemoteDisconnected: the remote link is closed.
type RemoteDisconnected struct{ OpRef }

// StatusReport: the camera's status, from Client.Status, or from
// Client.WatchStatus whenever it changes.
type StatusReport struct {
	OpRef
	Status CameraStatus `json:"status"`
}

// ControlAcked: the camera accepted a control command (record, photo, mode).
// Command is "record_start", "record_stop", "photo" or "mode"; Mode is the mode
// selected, for "mode".
type ControlAcked struct {
	OpRef
	Command string `json:"command"`
	Mode    string `json:"mode,omitempty"`
}

// ControlDone: a control command is over. Confirmed: the camera's status shows it
// took effect (a photo may leave no trace in the status: then Confirmed is false
// and a warning follows). Status is the camera's status at that point.
type ControlDone struct {
	OpRef
	Command   string       `json:"command"`
	Mode      string       `json:"mode,omitempty"`
	Confirmed bool         `json:"confirmed"`
	Status    CameraStatus `json:"status"`
}

// LiveViewStarted: the live view's datalink is up (StartLiveView); frames follow.
// This computer has no internet until wifi_restored.
type LiveViewStarted struct {
	OpRef
	Camera      Camera        `json:"camera"`
	SSID        string        `json:"ssid"`
	Interface   string        `json:"interface"`
	NoInternet  bool          `json:"no_internet"`
	IdleTimeout time.Duration `json:"idle_timeout_ns"`
	MaxDuration time.Duration `json:"max_duration_ns"`
}

// LiveViewState: the live view moved to State: waiting_keyframe (no picture yet),
// live, or no frame for a second: saving (a photo being taken or saved, or a
// video finished), switching (a mode change) or stalled (no known cause).
type LiveViewState struct {
	OpRef
	State LiveState `json:"state"`
}

// LiveViewEnded: the live view is over, for Reason; Wi-Fi was restored before it
// (wifi_restored). Recording: the camera's last status said it was recording (a
// recording goes on). Frames were delivered, Dropped were received but not
// delivered (before a keyframe, or the reader was slow), Lost never arrived whole.
type LiveViewEnded struct {
	OpRef
	Reason    EndReason     `json:"reason"`
	Err       string        `json:"error,omitempty"`
	Duration  time.Duration `json:"duration_ns"`
	Frames    int           `json:"frames"`
	Dropped   int           `json:"dropped"`
	Lost      int           `json:"lost"`
	Recording bool          `json:"recording"`
}

// Type is "live_view_started".
func (LiveViewStarted) Type() string { return "live_view_started" }

// Type is "live_view_state".
func (LiveViewState) Type() string { return "live_view_state" }

// Type is "live_view_ended".
func (LiveViewEnded) Type() string { return "live_view_ended" }

// Type is "control_acked".
func (ControlAcked) Type() string { return "control_acked" }

// Type is "control_done".
func (ControlDone) Type() string { return "control_done" }

// Type is "remote_connecting".
func (RemoteConnecting) Type() string { return "remote_connecting" }

// Type is "remote_connected".
func (RemoteConnected) Type() string { return "remote_connected" }

// Type is "remote_disconnected".
func (RemoteDisconnected) Type() string { return "remote_disconnected" }

// Type is "camera_status".
func (StatusReport) Type() string { return "camera_status" }

// Type is "scan_started".
func (ScanStarted) Type() string { return "scan_started" }

// Type is "camera_found".
func (CameraFound) Type() string { return "camera_found" }

// Type is "pairing_started".
func (PairingStarted) Type() string { return "pairing_started" }

// Type is "pairing_approval_needed".
func (ApprovalNeeded) Type() string { return "pairing_approval_needed" }

// Type is "paired".
func (Paired) Type() string { return "paired" }

// Type is "wifi_connecting".
func (WiFiConnecting) Type() string { return "wifi_connecting" }

// Type is "wifi_connected".
func (WiFiConnected) Type() string { return "wifi_connected" }

// Type is "wifi_restoring".
func (WiFiRestoring) Type() string { return "wifi_restoring" }

// Type is "wifi_restored".
func (WiFiRestored) Type() string { return "wifi_restored" }

// Type is "datalink_opening".
func (DatalinkOpening) Type() string { return "datalink_opening" }

// Type is "connected".
func (Connected) Type() string { return "connected" }

// Type is "disconnected".
func (Disconnected) Type() string { return "disconnected" }

// Type is "list_started".
func (ListStarted) Type() string { return "list_started" }

// Type is "list_page".
func (ListPage) Type() string { return "list_page" }

// Type is "series_expanding".
func (SeriesExpanding) Type() string { return "series_expanding" }

// Type is "listed".
func (Listed) Type() string { return "listed" }

// Type is "sync_since".
func (SyncSince) Type() string { return "sync_since" }

// Type is "pull_planned".
func (PullPlanned) Type() string { return "pull_planned" }

// Type is "file_started".
func (FileStarted) Type() string { return "file_started" }

// Type is "file_progress".
func (FileProgress) Type() string { return "file_progress" }

// Type is "file_done".
func (FileDone) Type() string { return "file_done" }

// Type is "file_skipped".
func (FileSkipped) Type() string { return "file_skipped" }

// Type is "file_failed".
func (FileFailed) Type() string { return "file_failed" }

// Type is "pull_done".
func (PullDone) Type() string { return "pull_done" }

// Type is "note".
func (Note) Type() string { return "note" }

// Type is "warning".
func (Warning) Type() string { return "warning" }

// Type is "error".
func (Failure) Type() string { return "error" }

// Type is "battery".
func (BatteryRead) Type() string { return "battery" }

// Type is "probe_listening".
func (ProbeListening) Type() string { return "probe_listening" }

// Type is "probe_frame".
func (ProbeFrame) Type() string { return "probe_frame" }
