package safety

import (
	"encoding/hex"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/Padomart/osmo-sync/internal/duml"
)

// Every captured frame, classified: which ones osmo-sync may send, on
// which transport, under which flags. Anything that changes camera state must be refused.
func TestCapturedFramesClassification(t *testing.T) {
	type verdict struct {
		tr   Transport
		pol  Policy
		ok   bool
		note string
	}
	none := Policy{}
	want := map[string][]verdict{
		"list-query-sd":              {{UDP, none, true, "list query SD"}, {BLE, none, false, "list over BLE"}},
		"list-release-sd":            {{UDP, none, true, "release ctr 1"}},
		"list-query-page-2":          {{UDP, none, true, "next page"}},
		"list-query-page-3":          {{UDP, none, true, "page after"}},
		"delete":                     {{UDP, none, false, "DELETE"}, {UDP, Policy{true, true}, false, "DELETE even with every flag"}},
		"favourite":                  {{UDP, none, false, "favourite"}},
		"playback-enter":             {{UDP, none, true, "enter playback"}},
		"device-info":                {{UDP, none, true, "device info"}},
		"register-15b":               {{UDP, none, true, "register (doc 15-byte variant)"}},
		"gimbal-init":                {{UDP, none, true, "gimbal init"}},
		"subscribe-cam-status":       {{UDP, none, false, "0x00/0x99 subscription — skipped by design"}},
		"get-version":                {{UDP, none, false, "get version — not needed"}},
		"record-start":               {{UDP, none, false, "start recording"}, {BLE, none, false, "start recording over BLE"}},
		"record-stop":                {{UDP, none, false, "stop recording"}},
		"mode-slowmo":                {{UDP, none, false, "shooting mode"}},
		"mode-video":                 {{UDP, none, false, "shooting mode"}},
		"mode-timelapse":             {{UDP, none, false, "shooting mode"}},
		"mode-photo":                 {{UDP, none, false, "shooting mode"}},
		"mode-hyperlapse":            {{UDP, none, false, "shooting mode"}},
		"mode-supernight":            {{UDP, none, false, "shooting mode"}},
		"mode-panorama":              {{UDP, none, false, "shooting mode"}},
		"param-get-fov":              {{UDP, none, false, "param GET"}},
		"param-set-fov-wide":         {{UDP, none, false, "param SET"}, {BLE, Policy{true, true}, false, "param SET with flags"}},
		"param-set-fov-natural-wide": {{UDP, none, false, "param SET"}},
		"param-set-iso-800":          {{UDP, none, false, "param SET"}},
		"param-set-iso-1600":         {{UDP, none, false, "param SET"}},
		"param-get-0014":             {{UDP, none, false, "param GET"}},
		"state-query":                {{UDP, none, false, "state query"}},
		"status-poll":                {{UDP, none, false, "status poll"}},
		"set-time":                   {{UDP, none, false, "set time without flag"}, {UDP, Policy{SyncTime: true}, true, "set time with --sync-time"}, {BLE, Policy{SyncTime: true}, false, "set time over BLE"}},
		"ble-session-open":           {{BLE, none, true, "session open"}, {UDP, none, false, "session open over UDP"}},
		"ble-keepalive":              {{BLE, none, false, "keepalive without flag"}, {BLE, Policy{Keepalive: true}, true, "keepalive with --keepalive"}},
		"ble-pair":                   {{BLE, none, true, "pair"}, {TCPPoke, none, true, "poke"}, {UDP, none, false, "pair over UDP"}},
		"ble-connect-wifi":           {{BLE, none, false, "ConnectToWiFi — removed, code never sends it to a camera with creds"}},
		"ble-get-ssid":               {{BLE, none, true, "get SSID"}},
		"ble-get-password":           {{BLE, none, true, "get password"}},
		"ble-get-mac":                {{BLE, none, false, "get MAC — not needed"}},
		"drone-session-open":         {{UDP, none, false, "drone session open"}},
		"drone-list-query":           {{UDP, none, false, "drone list template"}},
	}
	frames := capturedFrames(t)
	if len(frames) != len(want) {
		t.Errorf("%d captured frames, %d verdicts", len(frames), len(want))
	}
	for name, raw := range frames {
		vs, ok := want[name]
		if !ok {
			t.Errorf("%s has no expected verdict — classify it", name)
			continue
		}
		for _, w := range vs {
			err := w.pol.CheckRaw(w.tr, raw)
			if (err == nil) != w.ok {
				t.Errorf("%s (%s) on %s %+v: allowed=%v, want %v (err: %v)", name, w.note, w.tr, w.pol, err == nil, w.ok, err)
			}
			if err != nil && !errors.Is(err, ErrBlocked) {
				t.Errorf("%s: error does not wrap ErrBlocked: %v", name, err)
			}
		}
	}
}

func frame(set, id, recv, flags uint8, payload []byte) duml.Frame {
	return duml.Frame{Sender: duml.AddrApp, Receiver: recv, Seq: 0xA000, Flags: flags, CmdSet: set, CmdID: id, Payload: payload}
}

func hexb(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// capturedFrames reads the duml package's captured frames ("<name> <hex>" per line).
func capturedFrames(t *testing.T) map[string][]byte {
	t.Helper()
	data, err := os.ReadFile("../duml/testdata/frames.txt")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]byte{}
	for _, ln := range strings.Split(string(data), "\n") {
		if f := strings.Fields(ln); len(f) == 2 && !strings.HasPrefix(f[0], "#") {
			out[f[0]] = hexb(t, f[1])
		}
	}
	return out
}

// The frames osmo-sync builds itself.
func TestOwnPayloadsAllowed(t *testing.T) {
	p := Policy{}
	cases := []struct {
		name string
		tr   Transport
		f    duml.Frame
	}{
		{"presence (14 B)", UDP, frame(0x00, 0x88, duml.AddrDM368, duml.FlagRequest, hexb(t, "170046237c415050000000000002"))},
		{"device info", UDP, frame(0x00, 0x81, duml.AddrDM368ID2, duml.FlagCmdType4, appDeviceInfo)},
		{"exit playback", UDP, frame(0x02, 0x0C, duml.AddrCamera, duml.FlagRequest, []byte{1, 1, 0, 0})},
		{"release ctr 2", UDP, frame(0x00, 0x26, duml.AddrCamera, duml.FlagRequest, hexb(t, "4a040e1002000000000001000000"))},
		{"proceed ctr 1", UDP, frame(0x00, 0x26, duml.AddrCamera, duml.FlagRequest, hexb(t, "4a020f100100000000000000000000"))},
		{"internal query, cursor 0x40000001", UDP, frame(0x00, 0x26, duml.AddrCamera, duml.FlagRequest, hexb(t, "4a002a10020000000000010000402d000d0100ffffffffffffffff000100000000000000000000000000"))},
		{"wake 53/10", BLE, frame(0x53, 0x10, duml.AddrSession1C, duml.FlagRequest, []byte{0, 0, 0, 0})},
		{"reply to camera request", BLE, duml.Frame{Sender: duml.AddrWiFi, Receiver: duml.AddrApp, Flags: duml.FlagResponse, CmdSet: 0x07, CmdID: 0x46, Payload: []byte{1}}},
	}
	for _, c := range cases {
		if err := p.Check(c.tr, c.f); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

func TestRefused(t *testing.T) {
	all := Policy{Keepalive: true, SyncTime: true}
	cases := []struct {
		name string
		tr   Transport
		f    duml.Frame
	}{
		// The raw group template with counter 0x19: only counter 1 is allowed.
		{"group expand with ctr 0x19", UDP, frame(0x00, 0x26, duml.AddrCamera, duml.FlagRequest, hexb(t, "4a002a10190000000000804710400600100100ffffffffffffffff000100000000000000000000010000"))},
		{"query with @16=0x10", UDP, frame(0x00, 0x26, duml.AddrCamera, duml.FlagRequest, hexb(t, "4a002a10010000000000010000002d00100100ffffffffffffffff000100000000000000000000000000"))},
		{"query ctr 3", UDP, frame(0x00, 0x26, duml.AddrCamera, duml.FlagRequest, hexb(t, "4a002a10030000000000010000002d000d0100ffffffffffffffff000100000000000000000000000000"))},
		{"list subtype 01", UDP, frame(0x00, 0x26, duml.AddrCamera, duml.FlagRequest, hexb(t, "4a010e1001000000000001000000"))},
		{"playback other mode", UDP, frame(0x02, 0x0C, duml.AddrCamera, duml.FlagRequest, []byte{1, 1, 0, 2})},
		{"playback wrong receiver", UDP, frame(0x02, 0x0C, duml.AddrDM368, duml.FlagRequest, []byte{1, 1, 0, 1})},
		{"wake wrong receiver (camera rejects e0)", BLE, frame(0x53, 0x10, duml.AddrCamera, duml.FlagRequest, []byte{0, 0, 0, 0})},
		{"wrong sender", BLE, duml.Frame{Sender: 0x01, Receiver: duml.AddrWiFi, Flags: duml.FlagRequest, CmdSet: 0x07, CmdID: 0x07}},
		{"push flags", BLE, frame(0x07, 0x07, duml.AddrWiFi, duml.FlagPush, nil)},
		{"pair with trailing byte", BLE, frame(0x07, 0x45, duml.AddrWiFi, duml.FlagRequest, []byte{1, 'a', 1, 'b', 0})},
		{"delete as a response", BLE, duml.Frame{Sender: duml.AddrCamera, Receiver: duml.AddrApp, Flags: duml.FlagResponse, CmdSet: 0x00, CmdID: 0x28}},
		{"response over UDP", UDP, duml.Frame{Sender: duml.AddrCamera, Receiver: duml.AddrApp, Flags: duml.FlagResponse, CmdSet: 0x00, CmdID: 0x81}},
		{"format-ish unknown command", UDP, frame(0x00, 0x4D, duml.AddrCamera, duml.FlagRequest, nil)},
		{"param GET (0x8E) on BLE", BLE, frame(0x02, 0x8E, duml.AddrCamera, duml.FlagRequest, []byte{0, 1, 9, 0})},
		{"set time malformed", UDP, frame(0x00, 0x6A, duml.AddrDM368, duml.FlagRequest, []byte{1, 0, 0})},
		{"set time to camera receiver", UDP, frame(0x00, 0x6A, duml.AddrCamera, duml.FlagRequest, hexb(t, "0100ce2a666a0000000078000d4575726f70652f4d6164726964"))},
	}
	for _, c := range cases {
		if err := all.Check(c.tr, c.f); !errors.Is(err, ErrBlocked) {
			t.Errorf("%s: err = %v, want ErrBlocked", c.name, err)
		}
	}
	if err := (Policy{}).CheckRaw(BLE, []byte{0x55, 0x00}); !errors.Is(err, ErrBlocked) {
		t.Errorf("garbage bytes: err = %v", err)
	}
}

// The group-expand query is allowed with any
// handle and limit, counter 1 only, and nothing else may change.
func TestGroupExpandQuery(t *testing.T) {
	mk := func(edit func(b []byte)) duml.Frame {
		b := append([]byte(nil), groupQueryTemplate...)
		b[10], b[11], b[12], b[13], b[14] = 0x70, 0x08, 0x04, 0x40, 120 // handle 0x40040870, limit 120
		if edit != nil {
			edit(b)
		}
		return duml.Frame{Sender: duml.AddrApp, Receiver: duml.AddrCamera, Flags: duml.FlagRequest, CmdSet: 0x00, CmdID: 0x26, Payload: b}
	}
	if err := (Policy{}).Check(UDP, mk(nil)); err != nil {
		t.Fatalf("group query refused: %v", err)
	}
	for name, edit := range map[string]func([]byte){
		"counter 2":    func(b []byte) { b[4] = 2 },
		"byte 15":      func(b []byte) { b[15] = 1 },
		"byte 39 off":  func(b []byte) { b[39] = 0 },
		"byte 40":      func(b []byte) { b[40] = 1 },
		"subtype 0x05": func(b []byte) { b[1] = 0x05 },
	} {
		if err := (Policy{}).Check(UDP, mk(edit)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := (Policy{}).Check(BLE, mk(nil)); err == nil {
		t.Error("group query allowed over BLE")
	}
}
