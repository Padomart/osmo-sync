package ble

import (
	"encoding/binary"
	"fmt"
)

// Battery is the 0x0D/0x02 push from the battery (0x05) at ~1 Hz. MP:928-936.
type Battery struct {
	MilliVolts int // u16-LE @1
	MilliAmps  int // i32-LE @5, negative = discharging
	Percent    int // u8 @20
}

// DecodeBattery parses a 0x0D/0x02 payload (34 bytes on the Action 5 Pro).
func DecodeBattery(p []byte) (Battery, bool) {
	if len(p) < 21 {
		return Battery{}, false
	}
	return Battery{
		MilliVolts: int(binary.LittleEndian.Uint16(p[1:3])),
		MilliAmps:  int(int32(binary.LittleEndian.Uint32(p[5:9]))),
		Percent:    int(p[20]),
	}, true
}

func (b Battery) String() string {
	return fmt.Sprintf("battery %d%%, %.3f V, %d mA", b.Percent, float64(b.MilliVolts)/1000, b.MilliAmps)
}
