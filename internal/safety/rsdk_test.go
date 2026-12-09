package safety

import (
	"encoding/binary"
	"errors"
	"testing"

	"github.com/Padomart/osmo-sync/internal/rsdk"
)

var rid = rsdk.Identity{DeviceID: 0x0BADCAFE, MAC: [6]byte{2, 0x11, 0x22, 0x33, 0x44, 0x55}}

func rframe(t *testing.T, typ, set, id uint8, payload []byte) []byte {
	t.Helper()
	b, err := rsdk.Frame{CmdType: typ, Seq: 0x0102, CmdSet: set, CmdID: id, Payload: payload}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// recrc fixes both checksums after a header byte was changed by hand.
func recrc(b []byte) []byte {
	binary.LittleEndian.PutUint16(b[10:12], rsdk.CRC16(b[:10]))
	binary.LittleEndian.PutUint32(b[len(b)-4:], rsdk.CRC32(b[:len(b)-4]))
	return b
}

// The frames the status profile sends, as the code builds them.
func statusFrames(t *testing.T) map[string][]byte {
	return map[string][]byte{
		"request, reconnect": rframe(t, rsdk.CmdWaitResult, 0x00, 0x19, rsdk.ConnectionRequest(rid, rsdk.VerifyReconnect, 0)),
		"request, pair":      rframe(t, rsdk.CmdWaitResult, 0x00, 0x19, rsdk.ConnectionRequest(rid, rsdk.VerifyPair, 9999)),
		"ack":                rframe(t, rsdk.AckNoResponse, 0x00, 0x19, rsdk.ConnectionAck(rid)),
		"subscribe":          rframe(t, rsdk.CmdNoResponse, 0x1D, 0x05, rsdk.Subscribe()),
	}
}

func TestRSDKStatusFramesAllowed(t *testing.T) {
	for name, raw := range statusFrames(t) {
		if err := CheckRSDK(ProfileStatus, rid, raw); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The read-only path is unchanged: no R-SDK frame passes Policy, under any flag.
func TestRSDKNeverPassesTheDUMLPolicy(t *testing.T) {
	for name, raw := range statusFrames(t) {
		for _, p := range []Policy{{}, {Keepalive: true, SyncTime: true}} {
			if err := p.CheckRaw(BLE, raw); !errors.Is(err, ErrBlocked) {
				t.Errorf("%s through Policy%+v: %v", name, p, err)
			}
		}
	}
	// And no DUML frame passes CheckRSDK.
	for name, raw := range capturedFrames(t) {
		if err := CheckRSDK(ProfileStatus, rid, raw); !errors.Is(err, ErrBlocked) {
			t.Errorf("DUML %s through CheckRSDK: %v", name, err)
		}
	}
}

// Every single-byte change of an allowed payload is refused, except the two fields
// that vary by design: the verify mode (0 or 1) and the verify data (up to 9999).
func TestRSDKAnyOtherPayloadRefused(t *testing.T) {
	type shape struct {
		typ, set, id uint8
		payload      []byte
		varies       func(p []byte) bool // whether a changed payload is still allowed
	}
	never := func([]byte) bool { return false }
	shapes := map[string]shape{
		"request": {rsdk.CmdWaitResult, 0x00, 0x19, rsdk.ConnectionRequest(rid, rsdk.VerifyReconnect, 1234), func(p []byte) bool {
			return (p[26] == 0 || p[26] == 1) && binary.LittleEndian.Uint16(p[27:29]) <= 9999 &&
				binary.LittleEndian.Uint32(p[0:4]) == rid.DeviceID && string(p[5:11]) == string(rid.MAC[:]) && p[4] == 6 &&
				allZero(p[11:26]) && allZero(p[29:])
		}},
		"ack":       {rsdk.AckNoResponse, 0x00, 0x19, rsdk.ConnectionAck(rid), never},
		"subscribe": {rsdk.CmdNoResponse, 0x1D, 0x05, rsdk.Subscribe(), never},
	}
	for name, s := range shapes {
		for i := range s.payload {
			for _, v := range []byte{0x00, 0x01, 0x02, 0x06, 0x0F, 0x27, 0x28, 0x80, 0xFF} {
				p := append([]byte(nil), s.payload...)
				if p[i] == v {
					continue
				}
				p[i] = v
				err := CheckRSDK(ProfileStatus, rid, rframe(t, s.typ, s.set, s.id, p))
				if want := s.varies(p); (err == nil) != want {
					t.Errorf("%s byte %d = %02x: allowed=%v, want %v (%v)", name, i, v, err == nil, want, err)
				}
			}
		}
		// Shorter and longer.
		for _, p := range [][]byte{s.payload[:len(s.payload)-1], append(append([]byte(nil), s.payload...), 0)} {
			if err := CheckRSDK(ProfileStatus, rid, rframe(t, s.typ, s.set, s.id, p)); err == nil {
				t.Errorf("%s with %d bytes allowed", name, len(p))
			}
		}
		// Every other cmd type.
		for typ := range 256 {
			if uint8(typ) == s.typ || (name == "request" && typ == rsdk.AckNoResponse) || (name == "ack" && typ == rsdk.CmdWaitResult) {
				continue
			}
			if err := CheckRSDK(ProfileStatus, rid, rframe(t, uint8(typ), s.set, s.id, s.payload)); err == nil {
				t.Errorf("%s with cmd type %02x allowed", name, typ)
			}
		}
	}
}

func TestRSDKRefused(t *testing.T) {
	other := rsdk.Identity{DeviceID: 0x0BADCAFF, MAC: rid.MAC}
	otherMAC := rsdk.Identity{DeviceID: rid.DeviceID, MAC: [6]byte{2, 0x11, 0x22, 0x33, 0x44, 0x56}}
	enc := func(raw []byte, i int, v byte) []byte { b := append([]byte(nil), raw...); b[i] = v; return recrc(b) }
	sub := rframe(t, rsdk.CmdNoResponse, 0x1D, 0x05, rsdk.Subscribe())
	cases := map[string][]byte{
		"another device id":   rframe(t, rsdk.CmdWaitResult, 0x00, 0x19, rsdk.ConnectionRequest(other, 0, 0)),
		"another MAC":         rframe(t, rsdk.CmdWaitResult, 0x00, 0x19, rsdk.ConnectionRequest(otherMAC, 0, 0)),
		"ack, another id":     rframe(t, rsdk.AckNoResponse, 0x00, 0x19, rsdk.ConnectionAck(other)),
		"verify mode 2":       rframe(t, rsdk.CmdWaitResult, 0x00, 0x19, rsdk.ConnectionRequest(rid, 2, 0)),
		"verify data 10000":   rframe(t, rsdk.CmdWaitResult, 0x00, 0x19, rsdk.ConnectionRequest(rid, 0, 10000)),
		"subscribe off":       rframe(t, rsdk.CmdNoResponse, 0x1D, 0x05, []byte{0, 20, 0, 0, 0, 0}),
		"subscribe once":      rframe(t, rsdk.CmdNoResponse, 0x1D, 0x05, []byte{1, 20, 0, 0, 0, 0}),
		"version 1":           enc(sub, 2, sub[2]|0x04),
		"encrypted":           enc(sub, 4, 1),
		"reserved header":     enc(sub, 6, 1),
		"GPS push":            rframe(t, rsdk.CmdNoResponse, 0x00, 0x17, make([]byte, 48)),
		"sleep":               rframe(t, rsdk.CmdWaitResult, 0x00, 0x1A, []byte{3}),
		"wake":                rframe(t, rsdk.CmdWaitResult, 0x00, 0x1A, []byte{0}),
		"quick switch key":    rframe(t, rsdk.CmdResponseOK, 0x00, 0x11, []byte{2, 1, 0, 0}),
		"snapshot key":        rframe(t, rsdk.CmdNoResponse, 0x00, 0x11, []byte{3, 1, 0, 0}),
		"record start":        rframe(t, rsdk.CmdWaitResult, 0x1D, 0x03, append(rsdk.ConnectionAck(rid)[:4], 0, 0, 0, 0, 0)),
		"mode switch":         rframe(t, rsdk.CmdWaitResult, 0x1D, 0x04, append(rsdk.ConnectionAck(rid)[:4], 1, 1, 0x47, 0x39, 0x36)),
		"status push":         rframe(t, rsdk.CmdNoResponse, 0x1D, 0x02, make([]byte, 38)),
		"text push":           rframe(t, rsdk.CmdNoResponse, 0x1D, 0x06, make([]byte, 46)),
		"version query":       rframe(t, rsdk.CmdWaitResult, 0x00, 0x00, nil),
		"two frames in one":   append(append([]byte(nil), sub...), sub...),
		"truncated":           sub[:len(sub)-1],
		"bad crc":             append(append([]byte(nil), sub[:len(sub)-1]...), sub[len(sub)-1]^1),
		"unknown cmd 1d/07":   rframe(t, rsdk.CmdWaitResult, 0x1D, 0x07, nil),
		"unknown cmd ff/ff":   rframe(t, rsdk.CmdWaitResult, 0xFF, 0xFF, nil),
		"empty subscribe":     rframe(t, rsdk.CmdNoResponse, 0x1D, 0x05, nil),
		"request, no payload": rframe(t, rsdk.CmdWaitResult, 0x00, 0x19, nil),
	}
	for name, raw := range cases {
		if err := CheckRSDK(ProfileStatus, rid, raw); !errors.Is(err, ErrBlocked) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// No profile, or no identity: nothing passes.
	for name, raw := range statusFrames(t) {
		if err := CheckRSDK(Profile(0), rid, raw); err == nil {
			t.Errorf("%s under no profile allowed", name)
		}
		if name != "subscribe" {
			if err := CheckRSDK(ProfileStatus, rsdk.Identity{}, raw); err == nil {
				t.Errorf("%s without an identity allowed", name)
			}
		}
	}
}
