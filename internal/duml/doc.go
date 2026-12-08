// Package duml implements DJI's DUML frame format as spoken by Osmo cameras over
// both BLE (GATT fff5/fff4) and the UDP datalink.
//
// Wire layout (docs/protocol-notes.md §1):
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
package duml
