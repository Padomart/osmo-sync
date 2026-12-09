package osmo

import (
	"fmt"
	"strings"
	"time"
)

// ModelAction5Pro is the Bluetooth model id of the DJI Osmo Action 5 Pro.
const ModelAction5Pro = 0x15

// Camera is a DJI camera seen over Bluetooth LE.
type Camera struct {
	Name    string `json:"name"`     // advertised name, e.g. "OsmoAction"
	ID      string `json:"id"`       // OS address: a per-host UUID on macOS, the MAC elsewhere
	RSSI    int    `json:"rssi"`     // signal strength, dBm
	ModelID int    `json:"model_id"` // model id from the advertisement, 0 if unknown
	Model   string `json:"model"`    // model name, e.g. "OsmoAction5Pro"
}

// IsAction5Pro reports whether the camera identifies itself as an Osmo Action 5 Pro.
func (c Camera) IsAction5Pro() bool { return c.ModelID == ModelAction5Pro }

// Matches reports whether c is the camera named by want: a case-insensitive part of
// its name or a prefix of its ID.
func (c Camera) Matches(want string) bool {
	w := strings.ToLower(want)
	return strings.Contains(strings.ToLower(c.Name), w) || strings.HasPrefix(strings.ToLower(c.ID), w)
}

// PairState is how pairing concluded.
type PairState int

const (
	NotPaired     PairState = iota // the camera did not confirm pairing
	AlreadyPaired                  // the camera knew this computer
	Approved                       // the user confirmed the request on the camera screen
)

// String describes the state in words.
func (p PairState) String() string {
	switch p {
	case AlreadyPaired:
		return "already paired"
	case Approved:
		return "approved on the camera"
	}
	return "not paired"
}

// MarshalText encodes the state as already_paired, approved or not_paired.
func (p PairState) MarshalText() ([]byte, error) {
	return []byte(strings.ReplaceAll(strings.TrimSuffix(p.String(), " on the camera"), " ", "_")), nil
}

// Storage is where a file lives on the camera.
type Storage int

const (
	StorageUnknown  Storage = -1 // the list did not say
	StorageSD       Storage = 0  // the microSD card
	StorageInternal Storage = 1  // the camera's internal storage
)

// String is "SD", "internal" or "?".
func (s Storage) String() string {
	switch s {
	case StorageSD:
		return "SD"
	case StorageInternal:
		return "internal"
	}
	return "?"
}

// MarshalText encodes the storage as sd, internal or unknown.
func (s Storage) MarshalText() ([]byte, error) {
	switch s {
	case StorageSD:
		return []byte("sd"), nil
	case StorageInternal:
		return []byte("internal"), nil
	}
	return []byte("unknown"), nil
}

// Kind is the type of a media file.
type Kind int

const (
	KindUnknown  Kind = iota // not a known media type
	KindPhoto                // a still photo (JPEG)
	KindVideo                // a video (MP4)
	KindPanorama             // a panorama
)

// String is "photo", "video", "panorama" or "unknown".
func (k Kind) String() string {
	switch k {
	case KindPhoto:
		return "photo"
	case KindVideo:
		return "video"
	case KindPanorama:
		return "panorama"
	}
	return "unknown"
}

// MarshalText encodes the kind as photo, video, panorama or unknown.
func (k Kind) MarshalText() ([]byte, error) { return []byte(k.String()), nil }

// File is one media file on the camera.
type File struct {
	Name     string  `json:"name"`                // file name, e.g. DJI_20261204144000_0118_D.MP4
	Path     string  `json:"path"`                // path on the camera, e.g. DCIM/DJI_001/<name>
	Ext      string  `json:"ext"`                 // upper-case extension, "" if unknown
	Kind     Kind    `json:"kind"`                //
	Storage  Storage `json:"storage"`             //
	Size     int64   `json:"size"`                // bytes; 0 if the list does not give it (files over 4 GiB)
	SizeHint int64   `json:"size_hint,omitempty"` // a candidate size for files over 4 GiB, only cross-checked
	// Duration of a video, whole seconds.
	Duration time.Duration `json:"duration_ns,omitempty"`
	// Taken is the capture time: from the name if it carries one, else the file time.
	// It follows the camera's clock. Zero if neither is known.
	Taken    time.Time `json:"taken,omitempty"`
	Modified time.Time `json:"modified,omitempty"` // the file time from the camera's list
	ProxyExt string    `json:"proxy_ext,omitempty"`
	// Resolution ("2688x1512") and frame rate (whole fps; 119.88 is 120) of a video,
	// when the list gives them.
	Resolution string `json:"resolution,omitempty"`
	FPS        int    `json:"fps,omitempty"`
	// Series is the common base name of a burst, interval series or looping recording
	// (…_0135_D for …_0135_D_001.JPG), "" for a single file; SeriesIndex is its NNN.
	Series      string `json:"series,omitempty"`
	SeriesIndex int    `json:"series_index,omitempty"`
}

// Date is the capture date as YYYY-MM-DD, the folder Pull puts the file in, or
// "unknown-date".
func (f File) Date() string {
	if f.Taken.IsZero() {
		return "unknown-date"
	}
	return f.Taken.Format("2006-01-02")
}

// Battery is the camera's battery state.
type Battery struct {
	Percent    int `json:"percent"`
	MilliVolts int `json:"millivolts"`
	MilliAmps  int `json:"milliamps"` // negative while discharging
}

// String is e.g. "battery 87%, 4.120 V, -350 mA".
func (b Battery) String() string {
	return fmt.Sprintf("battery %d%%, %.3f V, %d mA", b.Percent, float64(b.MilliVolts)/1000, b.MilliAmps)
}

// SessionStatus is what the camera reports while connected.
type SessionStatus struct {
	PlaybackKnown bool     `json:"playback_known"`
	Playback      bool     `json:"playback"`      // the camera is in playback mode
	StorageTotal  int64    `json:"storage_total"` // bytes on the active storage, 0 if unknown
	StorageFree   int64    `json:"storage_free"`
	Battery       *Battery `json:"battery,omitempty"`
}

// HumanBytes formats a byte count with binary units: 512 B, 3.2 MiB, 5.0 GiB.
func HumanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
