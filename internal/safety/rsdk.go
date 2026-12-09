package safety

import (
	"bytes"
	"encoding/binary"
	"fmt"

	"github.com/Padomart/osmo-sync/internal/rsdk"
)

// Profile says which R-SDK frames a front end may send (docs/PROTOCOL.md §8.1).
// sync, pull, list, scan and pair send no R-SDK frame at all: they use Policy, whose
// CheckRaw refuses anything that is not DUML.
type Profile int

const (
	// ProfileStatus: connect as a remote and subscribe to the camera status. It
	// changes nothing on the camera beyond remembering the remote (the first
	// connection is confirmed on the camera screen).
	ProfileStatus Profile = iota + 1
)

func (p Profile) String() string {
	switch p {
	case ProfileStatus:
		return "status"
	}
	return fmt.Sprintf("Profile(%d)", int(p))
}

type rcmd struct{ set, id uint8 }

func (c rcmd) String() string { return fmt.Sprintf("%02x/%02x", c.set, c.id) }

// rsdkDenied are R-SDK commands that are never sent, under any profile.
var rsdkDenied = map[rcmd]string{
	{0x00, 0x17}: "GPS data push",
	{0x00, 0x1A}: "sleep / wake",
	{0x00, 0x11}: "key report (quick switch, snapshot, highlight)",
}

// rsdkRule is one allowed frame shape: the exact cmd type and a payload check.
type rsdkRule struct {
	cmdType  uint8
	profiles []Profile
	check    func(id rsdk.Identity, p []byte) error
}

// rsdkAllowed: every R-SDK frame osmo-sync sends. A command has one shape per
// cmd type at most.
var rsdkAllowed = map[rcmd][]rsdkRule{
	{rsdk.SetGeneral, rsdk.IDConnection}: {
		{rsdk.CmdWaitResult, []Profile{ProfileStatus}, connectionRequest},
		{rsdk.AckNoResponse, []Profile{ProfileStatus}, connectionAck},
	},
	{rsdk.SetCamera, rsdk.IDSubscribe}: {
		{rsdk.CmdNoResponse, []Profile{ProfileStatus}, func(_ rsdk.Identity, p []byte) error {
			return exactly(p, rsdk.Subscribe())
		}},
	},
}

func exactly(p, want []byte) error {
	if !bytes.Equal(p, want) {
		return fmt.Errorf("payload %x, allowed only %x", p, want)
	}
	return nil
}

// ours checks the device id at p[0:4].
func ours(id rsdk.Identity, p []byte) error {
	if id.DeviceID == 0 {
		return fmt.Errorf("no remote identity configured")
	}
	if got := binary.LittleEndian.Uint32(p[0:4]); got != id.DeviceID {
		return fmt.Errorf("device id is not this install's")
	}
	return nil
}

// connectionRequest: device_id | 06 | mac[6] | 00×10 | fw 00×4 | conidx 00 |
// verify mode 0 or 1 | verify data ≤ 9999 | 00×4 (33 bytes).
func connectionRequest(id rsdk.Identity, p []byte) error {
	if len(p) != rsdk.ConnectionRequestLen {
		return fmt.Errorf("connection request of %d bytes, want %d", len(p), rsdk.ConnectionRequestLen)
	}
	if err := ours(id, p); err != nil {
		return err
	}
	if p[4] != 6 || !bytes.Equal(p[5:11], id.MAC[:]) {
		return fmt.Errorf("MAC is not this install's")
	}
	if !allZero(p[11:26]) || !allZero(p[29:33]) {
		return fmt.Errorf("non-zero padding, firmware, conidx or reserved bytes")
	}
	if p[26] != rsdk.VerifyReconnect && p[26] != rsdk.VerifyPair {
		return fmt.Errorf("verify mode %d, allowed 0 or 1", p[26])
	}
	if v := binary.LittleEndian.Uint16(p[27:29]); v > rsdk.MaxVerifyData {
		return fmt.Errorf("verify data %d over %d", v, rsdk.MaxVerifyData)
	}
	return nil
}

// connectionAck: device_id | ret 00 | 00×4 (9 bytes).
func connectionAck(id rsdk.Identity, p []byte) error {
	if len(p) != rsdk.ConnectionAckLen {
		return fmt.Errorf("connection response of %d bytes, want %d", len(p), rsdk.ConnectionAckLen)
	}
	if err := ours(id, p); err != nil {
		return err
	}
	if !allZero(p[4:]) {
		return fmt.Errorf("ret code or reserved bytes not zero")
	}
	return nil
}

func allZero(b []byte) bool {
	for _, x := range b {
		if x != 0 {
			return false
		}
	}
	return true
}

// CheckRSDK decodes raw as exactly one R-SDK frame and decides whether it may be
// sent under prof by the remote id. This is what the Bluetooth link calls on the
// bytes it is about to write.
func CheckRSDK(prof Profile, id rsdk.Identity, raw []byte) error {
	f, err := rsdk.Decode(raw)
	if err != nil {
		return fmt.Errorf("%w: not a single valid R-SDK frame: %v", ErrBlocked, err)
	}
	c := rcmd{f.CmdSet, f.CmdID}
	block := func(format string, a ...any) error {
		return fmt.Errorf("%w R-SDK %s type %02x under the %s profile: %s", ErrBlocked, c, f.CmdType, prof, fmt.Sprintf(format, a...))
	}
	// Header fields Encode always leaves zero: version, encryption, reserved.
	if raw[2]>>2 != 0 || !allZero(raw[4:8]) {
		return block("non-zero version, encryption or reserved header bytes")
	}
	if why, bad := rsdkDenied[c]; bad {
		return block("%s", why)
	}
	rules, ok := rsdkAllowed[c]
	if !ok {
		return block("not on the allowlist")
	}
	for _, r := range rules {
		if r.cmdType != f.CmdType {
			continue
		}
		in := false
		for _, p := range r.profiles {
			in = in || p == prof
		}
		if !in {
			return block("not allowed under this profile")
		}
		if err := r.check(id, f.Payload); err != nil {
			return block("%v", err)
		}
		return nil
	}
	return block("cmd type not allowed")
}
