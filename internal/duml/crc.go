package duml

// DUML checksums. Both are reflected (LSB-first) CRCs with no final XOR.
// Parameters: $SRC/duml/DjiCrc.kt:7-31 (protocol per Osmosis, MIT, Konrad Iturbe).
//
//	CRC8  reflected init 0x77,   poly 0x8C   (= spec poly 0x31,   init 0xEE,   refin/refout)
//	CRC16 reflected init 0x3692, poly 0x8408 (= spec poly 0x1021, init 0x496C, refin/refout)
const (
	crc8Init  = 0x77   // DjiCrc.kt:9
	crc8Poly  = 0x8C   // DjiCrc.kt:9
	crc16Init = 0x3692 // DjiCrc.kt:21
	crc16Poly = 0x8408 // DjiCrc.kt:21
)

var (
	crc8Table  [256]uint8
	crc16Table [256]uint16
)

func init() {
	for i := 0; i < 256; i++ {
		c8 := uint8(i)
		c16 := uint16(i)
		for k := 0; k < 8; k++ {
			if c8&1 != 0 {
				c8 = c8>>1 ^ crc8Poly
			} else {
				c8 >>= 1
			}
			if c16&1 != 0 {
				c16 = c16>>1 ^ crc16Poly
			} else {
				c16 >>= 1
			}
		}
		crc8Table[i] = c8
		crc16Table[i] = c16
	}
}

// CRC8 is the DUML header checksum, computed over frame bytes 0..2.
func CRC8(data []byte) uint8 {
	c := uint8(crc8Init)
	for _, b := range data {
		c = crc8Table[c^b]
	}
	return c
}

// CRC16 is the DUML frame checksum, computed over every byte before the trailing two.
func CRC16(data []byte) uint16 {
	c := uint16(crc16Init)
	for _, b := range data {
		c = c>>8 ^ crc16Table[uint8(c)^b]
	}
	return c
}
