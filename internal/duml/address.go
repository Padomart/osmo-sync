package duml

// Addr builds an address byte: (id << 5) | type.
func Addr(id, typ uint8) uint8 { return id<<5 | typ&0x1F }

// Address bytes used by osmo-sync. All are listed in docs/PROTOCOL.md §1.
const (
	AddrCamera    uint8 = 0x01 // type 0x01 id 0 — 0x02/0x0c, 0x00/0x26
	AddrApp       uint8 = 0x02 // type 0x02 id 0 — sender of every frame we originate
	AddrGimbal    uint8 = 0x03 // type 0x03 id 0 — 0x03/0xDA
	AddrBattery   uint8 = 0x05 // type 0x05 id 0 — sender of the 0x0D/0x02 push
	AddrWiFi      uint8 = 0x07 // type 0x07 id 0 — 0x07/0x45,07,0e,47
	AddrDM368     uint8 = 0x28 // type 0x08 id 1 — 0x00/0x88, 0x00/0x6A
	AddrDM368ID2  uint8 = 0x48 // type 0x08 id 2 — 0x00/0x81
	AddrSessionF0 uint8 = 0xF0 // type 0x10 id 7 — 0x00/0x2b
	AddrSession1C uint8 = 0x1C // type 0x1C id 0 — 0x53/0x10
)

// Command flag byte values (cmd_type << 5).
const (
	FlagPush     uint8 = 0x00 // unsolicited push from the camera
	FlagRequest  uint8 = 0x40 // request, response wanted
	FlagCmdType4 uint8 = 0x80 // cmd_type 4 — used by 0x00/0x81 device info
	FlagResponse uint8 = 0xC0 // response
)
