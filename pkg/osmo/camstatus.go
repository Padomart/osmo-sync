package osmo

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// CameraMode is the camera's shooting mode as its status reports it. The values are
// the camera's own codes; only the named ones are known (docs/PROTOCOL.md §10.5).
type CameraMode uint8

// Shooting modes.
const (
	ModeSlowMotion CameraMode = 0x00
	ModeVideo      CameraMode = 0x01
	ModeTimelapse  CameraMode = 0x02
	ModePhoto      CameraMode = 0x05
	ModeHyperlapse CameraMode = 0x0A
	ModeLive       CameraMode = 0x1A
	ModeUVC        CameraMode = 0x23
	ModeSuperNight CameraMode = 0x28 // "low light video" on the Action 5 Pro
	ModeTracking   CameraMode = 0x34
)

var modeNames = map[CameraMode]string{
	ModeSlowMotion: "slow_motion", ModeVideo: "video", ModeTimelapse: "timelapse", ModePhoto: "photo",
	ModeHyperlapse: "hyperlapse", ModeLive: "live", ModeUVC: "uvc", ModeSuperNight: "supernight",
	ModeTracking: "tracking",
}

// String is the mode's name, e.g. "video", or "mode_0x3f" for a code without one.
func (m CameraMode) String() string {
	if s, ok := modeNames[m]; ok {
		return s
	}
	return fmt.Sprintf("mode_0x%02x", uint8(m))
}

// MarshalText makes the JSON form the name.
func (m CameraMode) MarshalText() ([]byte, error) { return []byte(m.String()), nil }

// UnmarshalText reads what MarshalText wrote.
func (m *CameraMode) UnmarshalText(b []byte) error {
	v, err := parseNamed(string(b), modeNames, "mode_0x")
	*m = CameraMode(v)
	return err
}

// CameraState is what the camera is doing.
type CameraState uint8

// Camera states.
const (
	StateScreenOff    CameraState = 0x00
	StateIdle         CameraState = 0x01 // live view, not recording
	StatePlayback     CameraState = 0x02
	StateCapturing    CameraState = 0x03 // recording, or taking a photo
	StatePreRecording CameraState = 0x05
)

var stateNames = map[CameraState]string{
	StateScreenOff: "screen_off", StateIdle: "idle", StatePlayback: "playback",
	StateCapturing: "capturing", StatePreRecording: "pre_recording",
}

func (s CameraState) String() string {
	if n, ok := stateNames[s]; ok {
		return n
	}
	return fmt.Sprintf("state_0x%02x", uint8(s))
}

// MarshalText makes the JSON form the name.
func (s CameraState) MarshalText() ([]byte, error) { return []byte(s.String()), nil }

// UnmarshalText reads what MarshalText wrote.
func (s *CameraState) UnmarshalText(b []byte) error {
	v, err := parseNamed(string(b), stateNames, "state_0x")
	*s = CameraState(v)
	return err
}

// parseNamed finds name among names, or reads it as prefix followed by two hex digits.
func parseNamed[K ~uint8](name string, names map[K]string, prefix string) (uint8, error) {
	for k, n := range names {
		if n == name {
			return uint8(k), nil
		}
	}
	if hex, ok := strings.CutPrefix(name, prefix); ok {
		if v, err := strconv.ParseUint(hex, 16, 8); err == nil {
			return uint8(v), nil
		}
	}
	return 0, fmt.Errorf("unknown %q", name)
}

// CameraStatus is the camera's status as it pushes it over Bluetooth LE (about twice
// a second), read by Client.Status and Client.WatchStatus.
type CameraStatus struct {
	Mode       CameraMode  `json:"mode"`
	ModeCode   uint8       `json:"mode_code"`
	ModeName   string      `json:"mode_name,omitempty"`   // as the camera shows it, e.g. "VIDEO"
	ModeParams string      `json:"mode_params,omitempty"` // e.g. "4K 60fps"
	State      CameraState `json:"state"`
	// Recording: capturing or pre-recording in a mode other than Photo.
	Recording bool `json:"recording"`
	// RecordTime: how long the current recording runs, pre-recording included.
	RecordTime time.Duration `json:"record_time_ns"`
	// Battery is 0 while not known yet (during a live view, until the battery's
	// first push, within a second).
	Battery       int `json:"battery_percent"`
	StorageFreeMB int `json:"storage_free_mb"`
	// StorageTotalMB: the capacity of the storage StorageFreeMB is about; 0 if
	// not known (known during a live view).
	StorageTotalMB int `json:"storage_total_mb,omitempty"`
	// PhotosLeft and TimeLeft: the camera reports only the one for its mode (photos
	// in photo mode, recording time in the others); the other is 0.
	PhotosLeft int           `json:"photos_left"`
	TimeLeft   time.Duration `json:"time_left_ns"` // recording time left
	Asleep     bool          `json:"asleep"`
	// Overheat: 0 normal, 1 warm (can record), 2 too hot to record, 3 shutting down.
	Overheat int `json:"overheat"`
}

// CountsPhotos reports whether the camera counts what is left in photos (photo
// mode) rather than in recording time.
func (s CameraStatus) CountsPhotos() bool { return s.Mode == ModePhoto }

// Left is what is left on the card in the mode's unit: "3013 photos" or
// "0:21:14 of video".
func (s CameraStatus) Left() string {
	if s.CountsPhotos() {
		return fmt.Sprintf("%d photos", s.PhotosLeft)
	}
	return Clock(s.TimeLeft) + " of video"
}

// Busy reports whether the camera is capturing (a recording, or a photo being taken)
// or pre-recording.
func (s CameraStatus) Busy() bool { return s.State == StateCapturing || s.State == StatePreRecording }

// Summary is a one-line description, e.g.
// "video, recording 0:01:05, battery 87%, 12345 MB free, 1:02:00 of video left".
func (s CameraStatus) Summary() string {
	var b strings.Builder
	b.WriteString(s.ModeLabel())
	switch {
	case s.Asleep:
		b.WriteString(", asleep")
	case s.Recording:
		fmt.Fprintf(&b, ", recording %s", Clock(s.RecordTime))
	case s.Busy():
		b.WriteString(", taking a photo")
	default:
		b.WriteString(", " + strings.ReplaceAll(s.State.String(), "_", " "))
	}
	if s.Battery > 0 {
		fmt.Fprintf(&b, ", battery %d%%", s.Battery)
	}
	fmt.Fprintf(&b, ", %d MB free, %s left", s.StorageFreeMB, s.Left())
	if s.Overheat > 0 {
		b.WriteString(", " + []string{"", "warm", "too hot to record", "overheating"}[min(s.Overheat, 3)])
	}
	return b.String()
}

// ModeLabel is the mode with the camera's own parameters, e.g. "video (4K 60fps)".
func (s CameraStatus) ModeLabel() string {
	if s.ModeParams != "" {
		return fmt.Sprintf("%s (%s)", s.Mode, s.ModeParams)
	}
	return s.Mode.String()
}

// Clock formats d as h:mm:ss.
func Clock(d time.Duration) string {
	sec := int(d.Round(time.Second) / time.Second)
	return fmt.Sprintf("%d:%02d:%02d", sec/3600, sec/60%60, sec%60)
}
