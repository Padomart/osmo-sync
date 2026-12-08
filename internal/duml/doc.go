// Package duml implements DJI's DUML frame format as spoken by Osmo cameras over
// both BLE (GATT fff5/fff4) and the UDP datalink.
//
// Attribution: the protocol knowledge used here comes from Osmosis
// (MIT, © 2026 Konrad Iturbe, https://github.com/KonradIT/osmosis), whose CRC and
// frame classes were in turn vendored from dimadesu/dji-remote (MIT). This is an
// independent Go implementation; see THIRD_PARTY_LICENSES.
//
// Wire layout (docs/protocol-notes.md §1; $SRC = reference/osmosis/app/src/main/java/dev/konraditurbe/osmosis):
//
//	off size field
//	0   1    SOF 0x55
//	1   2    u16-LE: bits 0-9 = total length L = 13+N, bits 10-15 = version (1)
//	3   1    CRC8 over bytes 0..2
//	4   1    sender   = (id<<5)|type
//	5   1    receiver = (id<<5)|type
//	6   2    seq / message id, u16-LE (echoed by the peer)
//	8   1    cmd flags (cmd_type<<5): 0x40 request, 0xC0 response, 0x00 push
//	9   1    CmdSet
//	10  1    CmdId
//	11  N    payload
//	11+N 2   CRC16-LE over bytes 0..11+N-1
//
// Sources: $SRC/duml/DjiMessage.kt:38-62 (encode, type-field layout),
// $SRC/net/DumlTransport.kt:342-366 (10-bit length + version, scanFrames),
// reference/osmosis/MEDIA_PROTOCOL.md:32-44 (addressing).
package duml
