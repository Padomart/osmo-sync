package duml

import "testing"

// Bit-by-bit CRCs exactly as in $SRC/duml/DjiCrc.kt:9-31, used to cross-check the
// table-driven versions.
func bitCRC8(data []byte) uint8 {
	c := uint8(0x77)
	for _, b := range data {
		c ^= b
		for i := 0; i < 8; i++ {
			if c&1 != 0 {
				c = c>>1 ^ 0x8C
			} else {
				c >>= 1
			}
		}
	}
	return c
}

func bitCRC16(data []byte) uint16 {
	c := uint16(0x3692)
	for _, b := range data {
		c ^= uint16(b)
		for i := 0; i < 8; i++ {
			if c&1 != 0 {
				c = c>>1 ^ 0x8408
			} else {
				c >>= 1
			}
		}
	}
	return c
}

func ramp(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i)
	}
	return b
}

// Known value: $TEST/java/dev/konraditurbe/osmosis/duml/DjiCrcTest.kt:118-121.
func TestCRC8KnownValue(t *testing.T) {
	if got := CRC8([]byte{0x55, 0x33, 0x04}); got != 0xC2 {
		t.Fatalf("CRC8(55 33 04) = %#02x, want 0xC2", got)
	}
}

// Spot entries from the lookup tables in DjiCrcTest.kt:12-80 (from the osmo-download
// Python reference). Our tables are generated from the polynomial; these pin them.
func TestCRCTablesMatchReference(t *testing.T) {
	want8 := map[int]uint8{0: 0x00, 1: 0x5E, 2: 0xBC, 8: 0xC2, 0x10: 0x9D, 0x80: 0x8C, 0xC0: 0xCA, 0xFF: 0x35}
	for i, w := range want8 {
		if crc8Table[i] != w {
			t.Errorf("crc8Table[%#x] = %#02x, want %#02x", i, crc8Table[i], w)
		}
	}
	want16 := map[int]uint16{0: 0x0000, 1: 0x1189, 2: 0x2312, 8: 0x8C48, 0x10: 0x1081, 0x80: 0x8408, 0xC0: 0xC60C, 0xFF: 0x0F78}
	for i, w := range want16 {
		if crc16Table[i] != w {
			t.Errorf("crc16Table[%#x] = %#04x, want %#04x", i, crc16Table[i], w)
		}
	}
}

// Cross-verification vectors: DjiCrcTest.kt:96-116.
func TestCRCMatchesBitwiseReference(t *testing.T) {
	vectors := [][]byte{
		{0x55, 0x33, 0x04},
		{0x55, 0x0D, 0x04},
		{0x00},
		{0xFF},
		{0x01, 0x02, 0x03, 0x04, 0x05},
		{0x55, 0x0D, 0x04, 0x69, 0x02, 0x08, 0x2C, 0x8C, 0x40, 0x08, 0x78},
		ramp(256),
		{},
	}
	for _, v := range vectors {
		if a, b := CRC8(v), bitCRC8(v); a != b {
			t.Errorf("CRC8(% x) = %#02x, bitwise %#02x", v, a, b)
		}
		if a, b := CRC16(v), bitCRC16(v); a != b {
			t.Errorf("CRC16(% x) = %#04x, bitwise %#04x", v, a, b)
		}
	}
}
