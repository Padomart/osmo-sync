package datalink

import (
	"encoding/binary"
	"time"
)

// LiveStatus is what the camera's 60-byte 0x02/0x80 push (about 10 a second) says
// while the live view runs (docs/PROTOCOL.md §4.6, §4.7, §8.2).
type LiveStatus struct {
	// State is byte 0: 0x01 idle; + 0x40 recording start requested, + 0x80 recording,
	// 0xC0 together stopping; + 0x08 taking a photo.
	State uint8
	// Busy is byte 2: 0x80 idle, 0x88 finishing a video, 0x84 saving a photo.
	Busy       uint8
	Playback   bool  // bit 30 of the u32 at 0
	StorageMiB int   // free, @9
	TotalMiB   int   // capacity, @5 (the active storage, as StorageMiB)
	PhotosLeft int   // @13, photo mode only
	RecordLeft int   // @17, seconds of recording left (video modes)
	Recorded   int   // @29, seconds recorded
	Mode       uint8 // @57, the mode code (docs/PROTOCOL.md §10.5)
	At         time.Time
}

// Record states, State & 0xC0.
const (
	RecIdle     = 0x00
	RecStarting = 0x40
	RecActive   = 0x80
	RecStopping = 0xC0
)

// ParseLiveStatus reads a 0x02/0x80 payload.
func ParseLiveStatus(p []byte, at time.Time) (LiveStatus, bool) {
	if len(p) < 58 {
		return LiveStatus{}, false
	}
	s := LiveStatus{
		State: p[0], Busy: p[2],
		Playback:   binary.LittleEndian.Uint32(p)&0x40000000 != 0,
		PhotosLeft: int(binary.LittleEndian.Uint16(p[13:])),
		RecordLeft: int(binary.LittleEndian.Uint16(p[17:])),
		Recorded:   int(binary.LittleEndian.Uint16(p[29:])),
		Mode:       p[57], At: at,
	}
	if free := int(binary.LittleEndian.Uint32(p[9:])); free <= 50_000_000 {
		s.StorageMiB = free
	}
	if total := int(binary.LittleEndian.Uint32(p[5:])); total <= 50_000_000 {
		s.TotalMiB = total
	}
	return s, true
}

// RecordState is State & 0xC0: RecIdle, RecStarting, RecActive or RecStopping.
func (s LiveStatus) RecordState() uint8 { return s.State & 0xC0 }

// Recording reports a recording starting, running or stopping.
func (s LiveStatus) Recording() bool { return s.State&0xC0 != 0 }

// Capturing reports a photo being taken.
func (s LiveStatus) Capturing() bool { return s.State&0x08 != 0 }

// SavingPhoto reports the camera writing a photo: the preview pauses meanwhile
// (about 2 s on the A5P).
func (s LiveStatus) SavingPhoto() bool { return s.Busy&0x04 != 0 }

// FinishingVideo reports the camera closing a recording's file.
func (s LiveStatus) FinishingVideo() bool { return s.Busy&0x08 != 0 }
