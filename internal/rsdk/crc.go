package rsdk

// The R-SDK checksums are reflected CRCs with the initial value 0x3AA3 and no final
// XOR: CRC16 with polynomial 0x8005 (reflected 0xA001), CRC32 with 0x04C11DB7
// (reflected 0xEDB88320). The tables are generated from these parameters.
const (
	crcInit     = 0x3AA3
	crc16Poly   = 0xA001
	crc32Poly   = 0xEDB88320
	crcTableLen = 256
)

var (
	crc16Table [crcTableLen]uint16
	crc32Table [crcTableLen]uint32
)

func init() {
	for i := range crcTableLen {
		c16, c32 := uint16(i), uint32(i)
		for range 8 {
			if c16&1 != 0 {
				c16 = c16>>1 ^ crc16Poly
			} else {
				c16 >>= 1
			}
			if c32&1 != 0 {
				c32 = c32>>1 ^ crc32Poly
			} else {
				c32 >>= 1
			}
		}
		crc16Table[i], crc32Table[i] = c16, c32
	}
}

// CRC16 is the header checksum.
func CRC16(b []byte) uint16 {
	c := uint16(crcInit)
	for _, x := range b {
		c = crc16Table[byte(c)^x] ^ c>>8
	}
	return c
}

// CRC32 is the frame checksum.
func CRC32(b []byte) uint32 {
	c := uint32(crcInit)
	for _, x := range b {
		c = crc32Table[byte(c)^x] ^ c>>8
	}
	return c
}
