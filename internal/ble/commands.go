package ble

import "osmo-sync/internal/duml"

// Message ids the reference uses for BLE commands. The camera echoes them, so
// fixed values are fine. $SRC/duml/OsmoCommands.kt.
const (
	SeqSessionPing uint16 = 0x802B // OsmoCommands.kt:87 sessionPing(id = 0x802B)
)

// SessionOpen is 0x00/0x2b [04 00] → 0xF0: the first frame Mimo sends, before
// pairing, on a sleeping camera. MP:985, $SRC/duml/OsmoCommands.kt:83-91,
// $SRC/ui/MainActivity.kt:2195-2196.
func SessionOpen() duml.Frame {
	return duml.Frame{
		Sender: duml.AddrApp, Receiver: duml.AddrSessionF0, Seq: SeqSessionPing,
		Flags: duml.FlagRequest, CmdSet: 0x00, CmdID: 0x2B, Payload: []byte{0x04, 0x00},
	}
}
