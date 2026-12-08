// Package ble talks to the camera over Bluetooth LE (CoreBluetooth via
// tinygo.org/x/bluetooth).
//
// Protocol per Osmosis (MIT, Konrad Iturbe), https://github.com/KonradIT/osmosis;
// see THIRD_PARTY_LICENSES and docs/protocol-notes.md §2.
// $SRC below = reference/osmosis/app/src/main/java/dev/konraditurbe/osmosis.
package ble

import (
	"fmt"
	"strings"
)

// DJI manufacturer company IDs as CoreBluetooth reports them (little-endian on air).
// $SRC/ble/BleConstants.kt:13-22.
const (
	CompanyDJI     uint16 = 0x08AA
	CompanyDJIAlt  uint16 = 0xF7AA
	CompanyDJIE5C0 uint16 = 0xE5C0
)

// IsDJICompany reports whether cid is one of DJI's manufacturer ids.
func IsDJICompany(cid uint16) bool {
	return cid == CompanyDJI || cid == CompanyDJIAlt || cid == CompanyDJIE5C0
}

// ModelAction5Pro is the classic advert model id of the Osmo Action 5 Pro.
// $SRC/ble/BleConstants.kt:33, MEDIA_PROTOCOL.md:69.
const ModelAction5Pro = 0x0015

// modelNames: $SRC/ble/BleConstants.kt:28-44.
var modelNames = map[int]string{
	0x0006: "OsmoAction", 0x0010: "OsmoAction2", 0x0012: "OsmoAction3", 0x0014: "OsmoAction4",
	0x0015: "OsmoAction5Pro", 0x0017: "Osmo360", 0x0018: "OsmoAction6", 0x0019: "OsmoNano",
	0x0020: "OsmoPocket3", 0x0021: "OsmoPocket4", 0x0022: "OsmoPocket4Pro",
}

// productTypeToModel maps the new-format 16-bit product type onto the classic id.
// $SRC/ble/BleAdvert.kt:48-61 (235 = AC204 = Action 5 Pro).
var productTypeToModel = map[int]int{
	40: 0x0006, 143: 0x0010, 231: 0x0012, 203: 0x0014, 235: 0x0015, 224: 0x0017,
	223: 0x0018, 222: 0x0019, 145: 0x0020, 219: 0x0021, 218: 0x0022, 229: 0x0087,
}

// Advert is what we learned from a DJI manufacturer-data payload (company id stripped).
type Advert struct {
	ModelID     int  // classic model id, 0 if unknown
	NewFormat   bool // product type present (payload[5] bit 2)
	ProductType int  // raw product type, -1 if absent
}

// DecodeAdvert implements $SRC/ble/BleAdvert.kt:70-106:
//   - if payload[5] & 0x04 and len ≥ 12: product type = u16-LE @10, mapped to a model id;
//   - otherwise the classic model id is payload[0] (one byte; 0 means "none").
func DecodeAdvert(payload []byte) Advert {
	a := Advert{ProductType: -1}
	legacy := 0
	if len(payload) > 0 {
		legacy = int(payload[0])
	}
	if len(payload) > 5 && payload[5]&0x04 != 0 && len(payload) >= 12 {
		a.ProductType = int(payload[10]) | int(payload[11])<<8
		if m, ok := productTypeToModel[a.ProductType]; ok || legacy == 0 {
			a.ModelID, a.NewFormat = m, true
			return a
		}
	}
	a.ModelID = legacy
	return a
}

// ModelName returns a display name for the advert.
func (a Advert) ModelName() string {
	if n, ok := modelNames[a.ModelID]; ok {
		return n
	}
	if a.ModelID != 0 {
		return fmt.Sprintf("unknown(0x%04x)", a.ModelID)
	}
	if a.NewFormat {
		return fmt.Sprintf("unknown(productType=%d)", a.ProductType)
	}
	return "?"
}

// LooksLikeCamera: DJI company id, or a name containing osmo/nano/dji.
// $SRC/ble/OsmoScanner.kt:99-102, $SRC/ble/Brand.kt:20-27.
func LooksLikeCamera(name string, djiCompany bool) bool {
	if djiCompany {
		return true
	}
	n := strings.ToLower(name)
	return strings.Contains(n, "osmo") || strings.Contains(n, "nano") || strings.Contains(n, "dji")
}
