package rsdk

import "encoding/binary"

// RecordControl is the action byte of a 0x1D/0x03 record command.
//
// R-SDK numbers it the other way round from DUML: here 0x00 starts and 0x01 stops.
// Use these names; never write the bytes.
type RecordControl uint8

const (
	RecordCtrlStart RecordControl = 0x00 // start recording; in photo mode, take a photo
	RecordCtrlStop  RecordControl = 0x01 // stop recording
)

// RecordLen and ModeSwitchLen are the sizes of the control payloads.
const (
	RecordLen     = 9
	ModeSwitchLen = 9
)

// Record is the 0x1D/0x03 payload: device_id u32 | record_ctrl | reserved[4] = 0.
func Record(id Identity, ctrl RecordControl) []byte {
	b := make([]byte, RecordLen)
	binary.LittleEndian.PutUint32(b[0:4], id.DeviceID)
	b[4] = byte(ctrl)
	return b
}

// ModeSwitchTrailer is the fixed "reserved" tail of a mode switch, as every
// reference remote sends it.
var ModeSwitchTrailer = [4]byte{0x01, 0x47, 0x39, 0x36}

// ModeSwitch is the 0x1D/0x04 payload: device_id u32 | mode | 01 47 39 36.
func ModeSwitch(id Identity, mode uint8) []byte {
	b := make([]byte, ModeSwitchLen)
	binary.LittleEndian.PutUint32(b[0:4], id.DeviceID)
	b[4] = mode
	copy(b[5:], ModeSwitchTrailer[:])
	return b
}

// SwitchableModes are the modes a mode switch may select: the shooting modes. Live
// streaming and UVC (webcam) are not among them.
var SwitchableModes = []uint8{ModeVideo, ModePhoto, ModeSlowMotion, ModeTimelapse, ModeHyperlapse, ModeSuperNight}

// Switchable reports whether mode is in SwitchableModes.
func Switchable(mode uint8) bool {
	for _, m := range SwitchableModes {
		if m == mode {
			return true
		}
	}
	return false
}

// DecodeControlResponse reads the ret code of a 0x1D/0x03 or 0x1D/0x04 response
// (byte 0; 0 means accepted).
func DecodeControlResponse(p []byte) (ret uint8, ok bool) {
	if len(p) < 1 {
		return 0, false
	}
	return p[0], true
}
