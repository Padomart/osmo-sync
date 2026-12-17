// Package video decodes the live view's frames (osmo.Frame) into pictures, with
// the platform's decoder: VideoToolbox on macOS. Other systems have none yet
// (ErrNoDecoder).
//
// Frames must be fed in decoding order, as LiveView.Frames delivers them. A
// display that redraws at its own pace takes Latest: the newest picture wins and
// older ones that were never shown are discarded, which is safe because decoding
// itself has already happened in order.
package video

import (
	"errors"
	"time"

	"github.com/Padomart/osmo-sync/pkg/osmo"
)

// ErrNoDecoder: this system has no H.264 decoder osmo-sync can use (yet).
var ErrNoDecoder = errors.New("no H.264 decoder on this system")

// Format is a picture's pixel layout.
type Format int

const (
	// NV12: 4:2:0, a full-size luma plane, then one half-size plane of interleaved
	// Cb and Cr; video range (16–235), BT.709.
	NV12 Format = iota + 1
)

// Picture is one decoded frame.
type Picture struct {
	Width, Height int
	Format        Format
	// Planes and Strides: luma, then chroma (NV12 uses two planes). Each plane is
	// Strides[i] bytes per row; it is the receiver's to keep (or to give back to
	// DecodeInto).
	Planes  [3][]byte
	Strides [3]int
	// From the frame: Seq, Timestamp (the camera's clock), Arrived.
	Seq       uint64
	Timestamp time.Duration
	Arrived   time.Time
}

// Decoder turns frames, fed in decoding order, into pictures.
type Decoder interface {
	// Decode decodes f. It returns no picture (and no error) until a keyframe has
	// set the decoder up. A new picture size in an SPS is followed without a call.
	Decode(f osmo.Frame) (Picture, bool, error)
	// DecodeInto is Decode into dst's planes when they are large enough (else it
	// allocates new ones and puts them in dst), so that a caller can recycle a few
	// pictures instead of leaving about 1.4 MB a frame to the garbage collector. It
	// reports whether dst holds a new picture; with false and no error, dst is
	// unchanged; after an error, dst's pixels are undefined.
	DecodeInto(f osmo.Frame, dst *Picture) (bool, error)
	// Latest is the newest decoded picture. Its planes are shared with the picture
	// Decode or DecodeInto returned: a caller that recycles pictures with
	// DecodeInto should not use Latest.
	Latest() (Picture, bool)
	Close() error
}

// NewDecoder returns the platform's decoder, or ErrNoDecoder.
func NewDecoder() (Decoder, error) { return newDecoder() }
