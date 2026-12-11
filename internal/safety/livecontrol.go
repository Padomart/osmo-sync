package safety

import (
	"fmt"

	"github.com/Padomart/osmo-sync/internal/duml"
)

// Live-view control (docs/PROTOCOL.md §8.2): the DUML commands that start and stop a
// recording, take a photo and switch the shooting mode, sent over the UDP datalink
// while the live view runs. They are refused by Policy, which the media path (scan,
// pair, list, pull, sync) uses, and stay refused there: only the live-view session
// calls CheckLiveControl.
//
// Every allowed frame is one exact template, 14 bytes:
//
//	55 0e 04 66 02 01 SS SS 40 02 <id> <arg> CC CC
//
// app (02) to camera (01), flags 40 (request, answer wanted), cmd set 02; only the
// DUML seq SS SS and the CRC16 CC CC vary. The templates are the frames DJI Mimo sends
// for these actions, and the same template for the three modes Mimo was not seen to
// select (pinned in livecontrol_test.go).

// liveControlLen is the size of every allowed frame: 13 bytes of overhead, 1 argument.
const liveControlLen = duml.Overhead + 1

// Live-view control commands (cmd set 0x02) and their arguments.
const (
	liveCmdShoot  = 0x01 // arg 01: take a photo (photo mode)
	liveCmdRecord = 0x02 // arg 01: start, 00: stop
	liveCmdMode   = 0xE1 // arg: the mode code (docs/PROTOCOL.md §10.5)
)

// liveModes are the modes a live-view mode switch may select, the same six as the
// R-SDK control profile (docs/PROTOCOL.md §8.1). Video, photo and slow motion were seen with DJI Mimo;
// all six were verified on the A5P with liverecv --dl-control (2026-12-11).
var liveModes = map[uint8]string{
	0x01: "video", 0x05: "photo", 0x00: "slow motion",
	0x02: "timelapse", 0x0A: "hyperlapse", 0x28: "SuperNight",
}

// CheckLiveControl decodes raw as exactly one DUML frame and decides whether the
// live-view session may send it on the datalink.
func CheckLiveControl(raw []byte) error {
	f, err := duml.Decode(raw)
	if err != nil {
		return fmt.Errorf("%w live control: not a single valid DUML frame: %v", ErrBlocked, err)
	}
	block := func(format string, a ...any) error {
		return fmt.Errorf("%w live control %02x/%02x: %s", ErrBlocked, f.CmdSet, f.CmdID, fmt.Sprintf(format, a...))
	}
	switch {
	case len(raw) != liveControlLen:
		return block("frame of %d bytes, want %d", len(raw), liveControlLen)
	case f.Sender != duml.AddrApp:
		return block("sender %02x is not the app (02)", f.Sender)
	case f.Receiver != duml.AddrCamera:
		return block("receiver %02x is not the camera (01)", f.Receiver)
	case f.Flags != duml.FlagRequest:
		return block("flags %02x, allowed 40", f.Flags)
	case f.CmdSet != 0x02:
		return block("not a live-view control command")
	}
	arg := f.Payload[0]
	switch f.CmdID {
	case liveCmdRecord:
		if arg != 0x00 && arg != 0x01 {
			return block("record argument %02x is neither 01 (start) nor 00 (stop)", arg)
		}
	case liveCmdShoot:
		if arg != 0x01 {
			return block("photo argument %02x, allowed 01", arg)
		}
	case liveCmdMode:
		if _, ok := liveModes[arg]; ok {
			return nil
		}
		return block("mode %02x may not be selected", arg)
	default:
		return block("not a live-view control command")
	}
	return nil
}
