// Package safety is the last gate before any byte goes to the camera.
//
// osmo-sync is read-only: it must never delete, format, shoot, or change settings.
// Every outgoing DUML frame is passed through Policy.CheckRaw right before it is
// written to the BLE characteristic, TCP poke socket or UDP datalink. Anything not
// explicitly listed here is refused.
//
// The allowlist mirrors docs/protocol-notes.md §6; each rule cites the reference
// (Osmosis, MIT, Konrad Iturbe — see THIRD_PARTY_LICENSES).
package safety

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"

	"osmo-sync/internal/duml"
)

// Transport is the channel a frame is about to be sent on.
type Transport int

const (
	BLE     Transport = iota // GATT fff5 write
	TCPPoke                  // the one-shot frame to TCP 7001 before the UDP handshake
	UDP                      // DUML over the UDP datalink
)

func (t Transport) String() string {
	switch t {
	case BLE:
		return "BLE"
	case TCPPoke:
		return "TCP-poke"
	case UDP:
		return "UDP"
	}
	return fmt.Sprintf("Transport(%d)", int(t))
}

// Policy carries the opt-in flags that widen the allowlist.
type Policy struct {
	Keepalive bool // --keepalive: allow BLE 0x00/0x2b [01 01]
	SyncTime  bool // --sync-time: allow UDP 0x00/0x6A SetTime
}

// ErrBlocked is wrapped by every refusal.
var ErrBlocked = errors.New("safety: refusing to send")

type cmd struct{ set, id uint8 }

func (c cmd) String() string { return fmt.Sprintf("%02x/%02x", c.set, c.id) }

// denied are commands that change camera state. They are refused in any direction,
// including as 0xC0 responses. References: docs/protocol-notes.md §6, MEDIA_PROTOCOL.md.
var denied = map[cmd]string{
	{0x00, 0x28}: "delete files (MP:565-591)",
	{0x02, 0xBF}: "set favourite (MP:592-603)",
	{0x02, 0x01}: "shoot photo (MP:765-771)",
	{0x02, 0x02}: "start/stop recording, work mode (MP:772-794)",
	{0x02, 0xE1}: "shooting mode (MP:795-810)",
	{0x02, 0x8E}: "camera parameters GET/SET; polling it also knocks the camera out of playback (MP:825-847, CameraSession.kt:80-84)",
	{0x00, 0x6A}: "set camera clock (MP:857-873); allowed only with --sync-time",
	{0x01, 0x01}: "Pocket 3 playback control (MP:811-824)",
	{0x08, 0x78}: "RTMP livestream (OsmoCommands.kt:110-118)",
	// ConnectToWiFi: not in Mimo's flow, and on a sleeping camera it correlated with the link
	// dropping; the reference only sends it when it has no password at all
	// ($SRC/ui/MainActivity.kt:1284-1291, OsmoCommands.kt:60-61). Not needed for a read-only client.
	{0x07, 0x47}: "ConnectToWiFi (MP:1016-1020); unused by osmo-sync",
}

type rule struct {
	recv       uint8
	flags      uint8
	transports []Transport
	check      func(p Policy, payload []byte) error
	ref        string
}

func exact(want ...[]byte) func(Policy, []byte) error {
	return func(_ Policy, b []byte) error {
		for _, w := range want {
			if bytes.Equal(b, w) {
				return nil
			}
		}
		return fmt.Errorf("payload %x is not one of the allowed values", b)
	}
}

// twoPackStrings accepts exactly [len][bytes][len][bytes].
func twoPackStrings(_ Policy, b []byte) error {
	_, rest, err := duml.ReadPackString(b)
	if err != nil {
		return err
	}
	_, rest, err = duml.ReadPackString(rest)
	if err != nil {
		return err
	}
	if len(rest) != 0 {
		return fmt.Errorf("%d trailing bytes after two PackStrings", len(rest))
	}
	return nil
}

var allowed = map[cmd]rule{
	// BLE session open; [01 01] is the keepalive, opt-in. MP:976-989, OsmoCommands.kt:66-72.
	{0x00, 0x2B}: {duml.AddrSessionF0, duml.FlagRequest, []Transport{BLE}, func(p Policy, b []byte) error {
		if bytes.Equal(b, []byte{0x04, 0x00}) {
			return nil
		}
		if bytes.Equal(b, []byte{0x01, 0x01}) {
			if p.Keepalive {
				return nil
			}
			return errors.New("keepalive 01 01 needs --keepalive")
		}
		return fmt.Errorf("payload %x is not 04 00 / 01 01", b)
	}, "MP:985-986"},
	// Pairing: PackString(identifier) + PackString(pin). MP:995, Payloads.kt:52-62, DumlSession.kt:101.
	{0x07, 0x45}: {duml.AddrWiFi, duml.FlagRequest, []Transport{BLE, TCPPoke}, twoPackStrings, "MP:995"},
	// Wake. OsmoCommands.kt:66-72, SessionCommandsTest.kt:14.
	{0x53, 0x10}: {duml.AddrSession1C, duml.FlagRequest, []Transport{BLE}, exact([]byte{0, 0, 0, 0}), "SessionCommandsTest.kt:14"},
	// Wi-Fi SSID / password queries, empty payload. MP:1025, MP:1030.
	{0x07, 0x07}: {duml.AddrWiFi, duml.FlagRequest, []Transport{BLE}, exact([]byte{}), "MP:1025"},
	{0x07, 0x0E}: {duml.AddrWiFi, duml.FlagRequest, []Transport{BLE}, exact([]byte{}), "MP:1030"},

	// Registration, byte-for-byte as the reference. CameraSession.kt:297-305.
	{0x00, 0x81}: {duml.AddrDM368ID2, duml.FlagCmdType4, []Transport{UDP}, exact(appDeviceInfo), "MP:687-689, OsmoCommands.kt:106-108"},
	{0x00, 0x88}: {duml.AddrDM368, duml.FlagRequest, []Transport{UDP}, func(_ Policy, b []byte) error {
		// "Presence" sub-command 0x17 with ASCII APP at bytes 5-7. Code sends 14 bytes
		// (CameraSession.kt:91-100), the doc capture has 15 (MP:694); both are this one
		// sub-command, bytes 2-4 vary between Mimo's own sends.
		if (len(b) == 14 || len(b) == 15) && b[0] == 0x17 && string(b[5:8]) == "APP" {
			return nil
		}
		return fmt.Errorf("payload %x is not the 0x17 APP presence", b)
	}, "CameraSession.kt:77-100"},
	{0x03, 0xDA}: {duml.AddrGimbal, duml.FlagRequest, []Transport{UDP}, exact([]byte{0x05, 0xFF, 0xFF, 0xFF, 0xFF}), "MP:699, CameraSession.kt:305"},

	// Enter / exit playback only — 0x02/0x0c takes other mode values we never send. MP:615-648.
	{0x02, 0x0C}: {duml.AddrCamera, duml.FlagRequest, []Transport{UDP}, exact([]byte{1, 1, 0, 1}, []byte{1, 1, 0, 0}), "MP:627"},

	// Media list: query / proceed / release only. MP:146-240, CameraSession.kt:268-275.
	{0x00, 0x26}: {duml.AddrCamera, duml.FlagRequest, []Transport{UDP}, listPayload, "MP:149, MP:236"},

	// SetTime, only with --sync-time. MP:858-871, CameraSession.kt:2518-2539.
	{0x00, 0x6A}: {duml.AddrDM368, duml.FlagRequest, []Transport{UDP}, func(p Policy, b []byte) error {
		if !p.SyncTime {
			return errors.New("set-time needs --sync-time")
		}
		// 01 00 | u64 seconds | i16 offset | len | tz
		if len(b) < 13 || b[0] != 0x01 || b[1] != 0x00 || int(b[12]) != len(b)-13 {
			return fmt.Errorf("malformed SetTime payload %x", b)
		}
		return nil
	}, "MP:871"},
}

// appDeviceInfo is the 62-byte 0x00/0x81 payload: 00 "APP" 00×37 02 00×8 02 08 00×10.
// $SRC/duml/OsmoCommands.kt:106-108, MP:688.
var appDeviceInfo = func() []byte {
	b := make([]byte, 62)
	copy(b[1:4], "APP")
	b[41], b[50], b[51] = 0x02, 0x02, 0x08
	return b
}()

// listPayload accepts the three 0x00/0x26 shapes osmo-sync sends, and nothing else:
//
//	query   4a 00 2a 10 <ctr u16> 00×4 <cursor u32> 2d 00 0d 01 00 ff×8 00 01 00×13   (42 B, MP:149)
//	release 4a 04 0e 10 <ctr u16> 00 00 00 00 01 00 00 00                              (14 B, MP:236, CameraSession.kt:272)
//	proceed 4a 02 0f 10 <ctr u16> 00 00 00 00 00 00 00 00 00                           (15 B, CameraSession.kt:273)
//
// plus the group-expand query, which lists the frames of a burst / interval series or the
// chapters of a looping recording (MP:272-298, CameraSession.kt:677-686):
//
//	group   4a 00 2a 10 01 00 00 00 00 00 <handle u32> <limit> 00 10 01 00 ff×8 00 01 00×11 01 00 00   (42 B)
//
// It differs from the list query only in @10–13 (group handle), @14 (frame limit), @16
// (0x10, group mode) and @39 (0x01). Counter 1 only, as the reference sends it.
func listPayload(_ Policy, b []byte) error {
	if len(b) < 6 || b[0] != 0x4A {
		return fmt.Errorf("0x00/0x26 payload %x does not start with 4a", b)
	}
	ctr := b[4]
	if b[5] != 0 || (ctr != 1 && ctr != 2) {
		return fmt.Errorf("0x00/0x26 counter %02x%02x is not 1 (SD) or 2 (internal)", b[4], b[5])
	}
	switch b[1] {
	case 0x00:
		tmpl := listQueryTemplate
		if len(b) == len(groupQueryTemplate) && b[16] == 0x10 {
			if ctr != 1 {
				return fmt.Errorf("group query counter %d, want 1", ctr)
			}
			tmpl = groupQueryTemplate
		}
		if len(b) != len(tmpl) {
			return fmt.Errorf("list query is %d bytes, want %d", len(b), len(tmpl))
		}
		for i := range tmpl {
			if i == 4 || (i >= 10 && i <= 14) { // counter, cursor, page size
				continue
			}
			if b[i] != tmpl[i] {
				return fmt.Errorf("list query byte @%d = %02x, want %02x", i, b[i], tmpl[i])
			}
		}
		return nil
	case 0x04:
		if len(b) == 14 && bytes.Equal(b[:4], []byte{0x4A, 0x04, 0x0E, 0x10}) &&
			bytes.Equal(b[6:], []byte{0, 0, 0, 0, 1, 0, 0, 0}) {
			return nil
		}
	case 0x02:
		if len(b) == 15 && bytes.Equal(b[:4], []byte{0x4A, 0x02, 0x0F, 0x10}) &&
			bytes.Equal(b[6:], make([]byte, 9)) {
			return nil
		}
	}
	return fmt.Errorf("0x00/0x26 payload %x is not query/group/proceed/release", b)
}

// listQueryTemplate: the MP:149 capture = CameraSession.kt:533. Bytes @4 (counter),
// @10-13 (cursor) and @14 (page size) vary.
var listQueryTemplate = []byte{
	0x4a, 0x00, 0x2a, 0x10, 0x01, 0x00, 0x00, 0x00, 0x00, 0x00,
	0x01, 0x00, 0x00, 0x00, 0x2d, 0x00, 0x0d, 0x01, 0x00, 0xff,
	0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x00, 0x01, 0x00,
	0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
	0x00, 0x00,
}

// Check decides whether f may be sent on tr.
func (p Policy) Check(tr Transport, f duml.Frame) error {
	c := cmd{f.CmdSet, f.CmdID}
	block := func(format string, a ...any) error {
		return fmt.Errorf("%w %s %s on %s: %s", ErrBlocked, c, flagName(f.Flags), tr, fmt.Sprintf(format, a...))
	}
	if why, bad := denied[c]; bad && !(c == cmd{0x00, 0x6A} && p.SyncTime) {
		return block("%s", why)
	}

	// Responses to the camera's own requests (BLE only): $SRC/ui/MainActivity.kt:2223-2233.
	// Addresses are the request's, swapped, so the sender need not be the app.
	if f.Flags == duml.FlagResponse {
		if tr != BLE {
			return block("responses are only sent over BLE")
		}
		return nil
	}

	r, ok := allowed[c]
	if !ok {
		return block("not on the allowlist")
	}
	if f.Sender != duml.AddrApp {
		return block("sender %02x is not the app (02)", f.Sender)
	}
	if f.Receiver != r.recv {
		return block("receiver %02x, allowed %02x", f.Receiver, r.recv)
	}
	if f.Flags != r.flags {
		return block("flags %02x, allowed %02x", f.Flags, r.flags)
	}
	okTr := false
	for _, t := range r.transports {
		okTr = okTr || t == tr
	}
	if !okTr {
		return block("not allowed on this transport")
	}
	if err := r.check(p, f.Payload); err != nil {
		return block("%v", err)
	}
	return nil
}

// CheckRaw decodes raw as exactly one DUML frame and checks it. This is what the
// transports call on the bytes they are about to write.
func (p Policy) CheckRaw(tr Transport, raw []byte) error {
	f, err := duml.Decode(raw)
	if err != nil {
		return fmt.Errorf("%w: not a single valid DUML frame: %v", ErrBlocked, err)
	}
	return p.Check(tr, f)
}

func flagName(fl uint8) string {
	switch fl {
	case duml.FlagRequest:
		return "req"
	case duml.FlagResponse:
		return "resp"
	case duml.FlagPush:
		return "push"
	case duml.FlagCmdType4:
		return "type4"
	}
	return fmt.Sprintf("flags=%02x", fl)
}

// groupQueryTemplate: CameraSession.kt:678, with the counter at @4 set to 1 as every
// call site does (:656, :694). @10–14 vary.
var groupQueryTemplate = func() []byte {
	b, _ := hex.DecodeString("4a002a10010000000000804710400600100100ffffffffffffffff000100000000000000000000010000")
	return b
}()
