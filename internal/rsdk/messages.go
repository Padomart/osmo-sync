package rsdk

import (
	"bytes"
	"encoding/binary"
	"fmt"
)

// Command sets and ids (docs/PROTOCOL.md §10).
const (
	SetGeneral   = 0x00
	IDConnection = 0x19 // connection request / response, both directions

	SetCamera    = 0x1D
	IDStatus     = 0x02 // camera status push
	IDRecord     = 0x03 // recording control (control profile)
	IDModeSwitch = 0x04 // shooting mode (control profile)
	IDSubscribe  = 0x05 // camera status subscription
	IDStatusText = 0x06 // mode name and parameters as text
)

// Identity is this install's remote identity, presented in every frame that names
// the remote. Both parts are random, minted once and kept in the config file; they
// identify this computer to the camera, so they are masked in the debug log.
type Identity struct {
	DeviceID uint32
	MAC      [6]byte
}

// Verify modes of the connection request.
const (
	VerifyReconnect = 0 // a remote the camera knows
	VerifyPair      = 1 // a new remote: the camera asks the user to confirm on screen
	VerifyCamera    = 2 // the camera's own request, carrying its verdict
)

// MaxVerifyData bounds the verification code sent with a request (DJI sends a
// random number below 10000).
const MaxVerifyData = 9999

// ConnectionRequestLen is the size of a connection request payload.
const ConnectionRequestLen = 33

// ConnectionRequest is the 0x00/0x19 payload:
//
//	device_id u32 | mac_len u8 = 6 | mac[16] (6 used) | fw u32 = 0 | conidx u8 = 0 |
//	verify_mode u8 | verify_data u16 | reserved[4] = 0
func ConnectionRequest(id Identity, verifyMode uint8, verifyData uint16) []byte {
	b := make([]byte, ConnectionRequestLen)
	binary.LittleEndian.PutUint32(b[0:4], id.DeviceID)
	b[4] = byte(len(id.MAC))
	copy(b[5:11], id.MAC[:])
	b[26] = verifyMode
	binary.LittleEndian.PutUint16(b[27:29], verifyData)
	return b
}

// ConnectionAckLen is the size of our answer to the camera's connection request.
const ConnectionAckLen = 9

// ConnectionAck is our answer to the camera's verdict: device_id u32 | ret 0 |
// reserved[4] = 0 (byte 0 would number the camera among several; we use one).
func ConnectionAck(id Identity) []byte {
	b := make([]byte, ConnectionAckLen)
	binary.LittleEndian.PutUint32(b[0:4], id.DeviceID)
	return b
}

// Subscription values: push periodically and on every change, at the one frequency
// the camera takes (20 = 2 Hz, in units of 0.1 Hz).
const (
	PushPeriodicAndOnChange = 3
	PushFreq2Hz             = 20
)

// Subscribe is the 0x1D/0x05 payload: push mode, frequency, reserved[4].
func Subscribe() []byte {
	return []byte{PushPeriodicAndOnChange, PushFreq2Hz, 0, 0, 0, 0}
}

// CameraRequest is the camera's own 0x00/0x19 frame after our request: the same
// layout, with verify_mode 2 and verify_data 0 if the user approved.
type CameraRequest struct {
	DeviceID   uint32
	VerifyMode uint8
	VerifyData uint16
}

// Approved reports whether the camera accepted this remote.
func (r CameraRequest) Approved() bool { return r.VerifyMode == VerifyCamera && r.VerifyData == 0 }

// DecodeCameraRequest parses the camera's 0x00/0x19 command frame.
func DecodeCameraRequest(p []byte) (CameraRequest, bool) {
	if len(p) < 29 {
		return CameraRequest{}, false
	}
	return CameraRequest{
		DeviceID:   binary.LittleEndian.Uint32(p[0:4]),
		VerifyMode: p[26],
		VerifyData: binary.LittleEndian.Uint16(p[27:29]),
	}, true
}

// DecodeConnectionResponse returns the ret code of the camera's response to our
// connection request (device_id u32 | ret u8 | reserved[4]); 0 = accepted.
func DecodeConnectionResponse(p []byte) (uint8, bool) {
	if len(p) < 5 {
		return 0, false
	}
	return p[4], true
}

// Status is the 0x1D/0x02 camera status push (38 bytes).
type Status struct {
	Mode             uint8  // @0 shooting mode (Mode* below); others: see the text push
	State            uint8  // @1 State* below
	Resolution       uint8  // @2 video resolution code (photo size in photo mode)
	FPS              uint8  // @3 frame rate code (burst count in photo mode)
	EIS              uint8  // @4 stabilisation
	RecordSeconds    uint16 // @5 time recorded, including pre-recording
	TimelapseSecs    uint16 // @13
	RemainingMB      uint32 // @15 free space, MB
	RemainingPhotos  uint32 // @19
	RemainingSeconds uint32 // @23 recording time left
	PowerMode        uint8  // @28 0 = working, 3 = asleep
	NextMode         uint8  // @29 the mode a quick switch is about to enter; = Mode otherwise
	Overheat         uint8  // @30 0 normal, 1 warm (can record), 2 too hot to record, 3 shutting down
	Battery          uint8  // @37 percent
}

// StatusLen is the size of the status push.
const StatusLen = 38

// Shooting modes in the status push (and in a mode switch).
const (
	ModeSlowMotion = 0x00
	ModeVideo      = 0x01
	ModeTimelapse  = 0x02
	ModePhoto      = 0x05
	ModeHyperlapse = 0x0A
	ModeLive       = 0x1A
	ModeUVC        = 0x23
	ModeSuperNight = 0x28
	ModeTracking   = 0x34
)

// Camera states in the status push.
const (
	StateScreenOff    = 0x00
	StateLiveView     = 0x01 // idle, screen on
	StatePlayback     = 0x02
	StateCapturing    = 0x03 // recording, or taking a photo
	StatePreRecording = 0x05
)

// Power modes.
const (
	PowerWorking = 0
	PowerAsleep  = 3
)

// DecodeStatus parses a 0x1D/0x02 payload.
func DecodeStatus(p []byte) (Status, bool) {
	if len(p) < StatusLen {
		return Status{}, false
	}
	le := binary.LittleEndian
	return Status{
		Mode: p[0], State: p[1], Resolution: p[2], FPS: p[3], EIS: p[4],
		RecordSeconds:    le.Uint16(p[5:7]),
		TimelapseSecs:    le.Uint16(p[13:15]),
		RemainingMB:      le.Uint32(p[15:19]),
		RemainingPhotos:  le.Uint32(p[19:23]),
		RemainingSeconds: le.Uint32(p[23:27]),
		PowerMode:        p[28],
		NextMode:         p[29],
		Overheat:         p[30],
		Battery:          p[37],
	}, true
}

// StatusText is the 0x1D/0x06 push: the mode's name and parameters as the camera
// shows them, e.g. "VIDEO" and "4K 60fps".
type StatusText struct {
	Name, Params string
}

// StatusTextLen is the size of the text push: [01][len][21 B][02][len][21 B].
const StatusTextLen = 46

// DecodeStatusText parses a 0x1D/0x06 payload. The two type bytes are checked, so
// that a different layout is not read as text.
func DecodeStatusText(p []byte) (StatusText, bool) {
	if len(p) < StatusTextLen || p[0] != 0x01 || p[23] != 0x02 {
		return StatusText{}, false
	}
	field := func(at int, n byte) string {
		s := p[at : at+min(int(n), 21)]
		if i := bytes.IndexByte(s, 0); i >= 0 {
			s = s[:i]
		}
		return string(bytes.TrimSpace(s))
	}
	return StatusText{Name: field(2, p[1]), Params: field(25, p[24])}, true
}

func (s Status) String() string {
	return fmt.Sprintf("mode=%02x state=%02x rec=%ds left=%dMB/%d photos/%ds power=%d overheat=%d battery=%d%%",
		s.Mode, s.State, s.RecordSeconds, s.RemainingMB, s.RemainingPhotos, s.RemainingSeconds, s.PowerMode, s.Overheat, s.Battery)
}
