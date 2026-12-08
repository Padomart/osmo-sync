package ble

import "github.com/Padomart/osmo-sync/internal/duml"

// Message ids for BLE commands. The camera echoes them, so fixed values are fine.
const (
	SeqSessionPing uint16 = 0x802B
)

// SessionOpen is 0x00/0x2b [04 00] → 0xF0: the first frame Mimo sends, before
// pairing, on a sleeping camera.
func SessionOpen() duml.Frame {
	return duml.Frame{
		Sender: duml.AddrApp, Receiver: duml.AddrSessionF0, Seq: SeqSessionPing,
		Flags: duml.FlagRequest, CmdSet: 0x00, CmdID: 0x2B, Payload: []byte{0x04, 0x00},
	}
}
