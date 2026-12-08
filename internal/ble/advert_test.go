package ble

import (
	"encoding/hex"
	"testing"
)

func TestDecodeAdvert(t *testing.T) {
	cases := []struct {
		name, hex string
		model     int
		newFmt    bool
		pt        int
		display   string
	}{
		// $SRC/ble/BleAdvert.kt:17-23: OsmoPocket4P, new format, product type 218.
		{"pocket4p", "000000ee0004bd6e5620da000010", 0x22, true, 218, "OsmoPocket4Pro"},
		// Classic format, model byte 0x15 (Action 5 Pro), flag clear.
		{"a5p classic", "150000000000000000000000", 0x15, false, -1, "OsmoAction5Pro"},
		// New format with product type 235 (AC204 = Action 5 Pro), BleAdvert.kt:53.
		{"a5p new", "000000000004000000" + "00eb00", 0x15, true, 235, "OsmoAction5Pro"},
		// Action 6 firmware sets byte 1 = 0x01; the id is byte 0 alone (BleAdvert.kt:97-100).
		{"oa6 byte1", "1801", 0x18, false, -1, "OsmoAction6"},
		// New format, unmapped product type, classic byte zero → report the number.
		{"unknown pt", "0000000000040000000000fe01", 0, true, 0xfe00, "unknown(productType=65024)"},
		{"empty", "", 0, false, -1, "?"},
	}
	for _, c := range cases {
		b, err := hex.DecodeString(c.hex)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		a := DecodeAdvert(b)
		if a.ModelID != c.model || a.NewFormat != c.newFmt || a.ProductType != c.pt || a.ModelName() != c.display {
			t.Errorf("%s: got %+v (%s), want model=%#x new=%v pt=%d (%s)", c.name, a, a.ModelName(), c.model, c.newFmt, c.pt, c.display)
		}
	}
}

func TestLooksLikeCamera(t *testing.T) {
	if !LooksLikeCamera("OsmoAction5Pro-1A2B", false) || !LooksLikeCamera("", true) || LooksLikeCamera("Living Room TV", false) {
		t.Fatal("LooksLikeCamera misclassified")
	}
}
