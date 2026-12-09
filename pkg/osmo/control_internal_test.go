package osmo

import (
	"testing"

	"github.com/Padomart/osmo-sync/internal/rsdk"
)

// The API's RecordStart and RecordStop map to R-SDK's inverted bytes (0x00 starts,
// 0x01 stops), and to nothing else.
func TestRecordActionEncoding(t *testing.T) {
	id := rsdk.Identity{DeviceID: 1}
	for _, c := range []struct {
		a    RecordAction
		want byte
	}{{RecordStart, 0x00}, {RecordStop, 0x01}} {
		ctrl, err := recordControl(c.a)
		if err != nil || rsdk.Record(id, ctrl)[4] != c.want {
			t.Errorf("%s: control %v, %v", c.a, ctrl, err)
		}
	}
	for _, a := range []RecordAction{0, 3, -1} {
		if _, err := recordControl(a); err == nil {
			t.Errorf("action %d encoded", a)
		}
	}
}
