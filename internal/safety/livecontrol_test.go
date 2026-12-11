package safety

import (
	"errors"
	"strings"
	"testing"

	"github.com/Padomart/osmo-sync/internal/duml"
)

// The six frames DJI Mimo sent over the datalink in our capture of 2026-12-11
// (LIVE_VIEW.md, "DJI Mimo capture"), byte for byte. They are the templates of the
// live-view control profile.
var mimoLiveControl = map[string]string{
	"record start":     "550e046602 0196f8 4002 0201 66de",
	"record stop":      "550e046602 0125f9 4002 0200 a40a",
	"photo":            "550e046602 018ffc 4002 0101 ddbe",
	"mode video":       "550e046602 0101fd 4002 e101 0060",
	"mode photo":       "550e046602 010bfc 4002 e105 6e04",
	"mode slow motion": "550e046602 0187fd 4002 e100 d16c",
}

// The three modes Mimo was not seen to select, as liverecv --dl-control sent them on
// 2026-12-11 (each answered 00 and confirmed by the status).
var ownLiveControl = map[string]string{
	"mode timelapse":  "550e046602 011fa0 4002 e102 9f20",
	"mode hyperlapse": "550e046602 0126a0 4002 e10a 744e",
	"mode SuperNight": "550e046602 012da0 4002 e128 4161",
}

func TestLiveControlAllowsVerifiedFrames(t *testing.T) {
	all := map[string]string{}
	for k, v := range mimoLiveControl {
		all[k] = v
	}
	for k, v := range ownLiveControl {
		all[k] = v
	}
	for name, h := range all {
		raw := hexb(t, strings.ReplaceAll(h, " ", ""))
		if err := CheckLiveControl(raw); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		// The media path's Policy stays as it was: it refuses every one of them.
		for _, p := range []Policy{{}, {Keepalive: true, SyncTime: true}} {
			for _, tr := range []Transport{UDP, BLE, TCPPoke} {
				if err := p.CheckRaw(tr, raw); !errors.Is(err, ErrBlocked) {
					t.Errorf("%s: Policy%+v on %s: err = %v, want ErrBlocked", name, p, tr, err)
				}
			}
		}
	}
}

// Any DUML seq is fine: it is the one field (with the CRC16) the profile lets vary.
func TestLiveControlAnySeq(t *testing.T) {
	for _, seq := range []uint16{0, 1, 0xA000, 0xFFFF} {
		for _, c := range []struct{ id, arg uint8 }{{0x02, 1}, {0x02, 0}, {0x01, 1}, {0xE1, 1}, {0xE1, 5}, {0xE1, 0}, {0xE1, 2}, {0xE1, 0x0A}, {0xE1, 0x28}} {
			raw := liveFrame(seq, c.id, c.arg)
			if err := CheckLiveControl(raw); err != nil {
				t.Errorf("seq %04x %02x/%02x: %v", seq, c.id, c.arg, err)
			}
		}
	}
}

func TestLiveControlRefused(t *testing.T) {
	enc := func(f duml.Frame) []byte { f.Seq = 0x1234; return f.MustEncode() }
	req := func(set, id uint8, payload ...byte) []byte {
		return enc(duml.Frame{Sender: duml.AddrApp, Receiver: duml.AddrCamera, Flags: duml.FlagRequest, CmdSet: set, CmdID: id, Payload: payload})
	}
	two := append(liveFrame(1, 0x02, 1), liveFrame(2, 0x02, 0)...)
	cases := map[string][]byte{
		"record arg 02":            req(0x02, 0x02, 0x02),
		"record arg ff":            req(0x02, 0x02, 0xff),
		"record, two bytes":        req(0x02, 0x02, 0x01, 0x00),
		"record, no payload":       req(0x02, 0x02),
		"photo arg 00":             req(0x02, 0x01, 0x00),
		"photo arg 02":             req(0x02, 0x01, 0x02),
		"mode live (1a)":           req(0x02, 0xE1, 0x1A),
		"mode UVC (23)":            req(0x02, 0xE1, 0x23),
		"mode tracking (34)":       req(0x02, 0xE1, 0x34),
		"mode 03":                  req(0x02, 0xE1, 0x03),
		"video format (02/18)":     req(0x02, 0x18, 0x10, 0x06, 0, 0, 0),
		"video format, short":      req(0x02, 0x18, 0x10),
		"param GET/SET (02/8e)":    req(0x02, 0x8E, 0x00, 0x01, 0x14, 0x00),
		"app state (02/68)":        req(0x02, 0x68, 0x08),
		"playback (02/0c)":         req(0x02, 0x0C, 1, 1, 0, 1),
		"favourite (02/bf)":        req(0x02, 0xBF, 0x01),
		"delete (00/28)":           req(0x00, 0x28, 0x01),
		"record in cmd set 00":     req(0x00, 0x02, 0x01),
		"record to DM368":          enc(duml.Frame{Sender: duml.AddrApp, Receiver: duml.AddrDM368, Flags: duml.FlagRequest, CmdSet: 0x02, CmdID: 0x02, Payload: []byte{1}}),
		"record from the camera":   enc(duml.Frame{Sender: duml.AddrCamera, Receiver: duml.AddrCamera, Flags: duml.FlagRequest, CmdSet: 0x02, CmdID: 0x02, Payload: []byte{1}}),
		"record as a push":         enc(duml.Frame{Sender: duml.AddrApp, Receiver: duml.AddrCamera, Flags: duml.FlagPush, CmdSet: 0x02, CmdID: 0x02, Payload: []byte{1}}),
		"record as a response":     enc(duml.Frame{Sender: duml.AddrApp, Receiver: duml.AddrCamera, Flags: duml.FlagResponse, CmdSet: 0x02, CmdID: 0x02, Payload: []byte{1}}),
		"record, cmd type 4":       enc(duml.Frame{Sender: duml.AddrApp, Receiver: duml.AddrCamera, Flags: duml.FlagCmdType4, CmdSet: 0x02, CmdID: 0x02, Payload: []byte{1}}),
		"two frames back to back":  two,
		"bad CRC16":                func() []byte { b := liveFrame(1, 0x02, 1); b[13] ^= 1; return b }(),
		"trailing byte":            append(liveFrame(1, 0x02, 1), 0x00),
		"garbage":                  {0x55, 0x00},
		"empty":                    {},
		"R-SDK frame (0xAA start)": hexb(t, "aa1a000200000000010023ee1d0300000000000000000000"),
	}
	for name, raw := range cases {
		if err := CheckLiveControl(raw); !errors.Is(err, ErrBlocked) {
			t.Errorf("%s: err = %v, want ErrBlocked", name, err)
		}
	}
}

func liveFrame(seq uint16, id, arg uint8) []byte {
	return duml.Frame{Sender: duml.AddrApp, Receiver: duml.AddrCamera, Seq: seq, Flags: duml.FlagRequest,
		CmdSet: 0x02, CmdID: id, Payload: []byte{arg}}.MustEncode()
}

// Every field of the frame, at every value: only the listed commands and arguments
// pass, from the app to the camera, as requests. (Length and CRCs are covered by
// TestLiveControlRefused; the seq may take any value.)
func TestLiveControlEveryFieldValue(t *testing.T) {
	allowed := func(snd, rcv, flags, set, id, arg uint8) bool {
		if snd != duml.AddrApp || rcv != duml.AddrCamera || flags != duml.FlagRequest || set != 0x02 {
			return false
		}
		switch id {
		case 0x02:
			return arg == 0x00 || arg == 0x01
		case 0x01:
			return arg == 0x01
		case 0xE1:
			return arg == 0x01 || arg == 0x05 || arg == 0x00 || arg == 0x02 || arg == 0x0A || arg == 0x28
		}
		return false
	}
	base := [6]uint8{duml.AddrApp, duml.AddrCamera, duml.FlagRequest, 0x02, 0x02, 0x01}
	for field := range base {
		for v := 0; v < 256; v++ {
			x := base
			x[field] = uint8(v)
			for _, id := range []uint8{0x01, 0x02, 0xE1} {
				y := x
				if field != 4 {
					y[4] = id
				}
				raw := duml.Frame{Sender: y[0], Receiver: y[1], Seq: 0x4242, Flags: y[2], CmdSet: y[3], CmdID: y[4], Payload: []byte{y[5]}}.MustEncode()
				err := CheckLiveControl(raw)
				if want := allowed(y[0], y[1], y[2], y[3], y[4], y[5]); (err == nil) != want {
					t.Errorf("%x: err = %v, want allowed=%v", raw, err, want)
				}
			}
		}
	}
}
