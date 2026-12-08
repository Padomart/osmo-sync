package safety

import (
	"errors"
	"testing"

	"osmo-sync/internal/docframes"
	"osmo-sync/internal/duml"
)

// Every capture in MEDIA_PROTOCOL.md, classified: which ones osmo-sync may send, on
// which transport, under which flags. Anything that changes camera state must be refused.
func TestDocFramesClassification(t *testing.T) {
	type verdict struct {
		tr   Transport
		pol  Policy
		ok   bool
		note string
	}
	none := Policy{}
	want := map[int][]verdict{
		149:  {{UDP, none, true, "list query SD"}, {BLE, none, false, "list over BLE"}},
		236:  {{UDP, none, true, "release ctr 1"}},
		237:  {{UDP, none, true, "next page"}},
		238:  {{UDP, none, true, "page after"}},
		569:  {{UDP, none, false, "DELETE"}, {UDP, Policy{true, true}, false, "DELETE even with every flag"}},
		596:  {{UDP, none, false, "favourite"}},
		627:  {{UDP, none, true, "enter playback"}},
		689:  {{UDP, none, true, "device info"}},
		694:  {{UDP, none, true, "register (doc 15-byte variant)"}},
		699:  {{UDP, none, true, "gimbal init"}},
		715:  {{UDP, none, false, "0x00/0x99 subscription — skipped by design"}},
		740:  {{UDP, none, false, "get version — not needed"}},
		775:  {{UDP, none, false, "start recording"}, {BLE, none, false, "start recording over BLE"}},
		783:  {{UDP, none, false, "stop recording"}},
		800:  {{UDP, none, false, "shooting mode"}},
		801:  {{UDP, none, false, "shooting mode"}},
		802:  {{UDP, none, false, "shooting mode"}},
		803:  {{UDP, none, false, "shooting mode"}},
		804:  {{UDP, none, false, "shooting mode"}},
		805:  {{UDP, none, false, "shooting mode"}},
		806:  {{UDP, none, false, "shooting mode"}},
		841:  {{UDP, none, false, "param GET"}},
		842:  {{UDP, none, false, "param SET"}, {BLE, Policy{true, true}, false, "param SET with flags"}},
		843:  {{UDP, none, false, "param SET"}},
		844:  {{UDP, none, false, "param SET"}},
		845:  {{UDP, none, false, "param SET"}},
		846:  {{UDP, none, false, "param GET"}},
		851:  {{UDP, none, false, "state query"}},
		855:  {{UDP, none, false, "status poll"}},
		871:  {{UDP, none, false, "set time without flag"}, {UDP, Policy{SyncTime: true}, true, "set time with --sync-time"}, {BLE, Policy{SyncTime: true}, false, "set time over BLE"}},
		985:  {{BLE, none, true, "session open"}, {UDP, none, false, "session open over UDP"}},
		986:  {{BLE, none, false, "keepalive without flag"}, {BLE, Policy{Keepalive: true}, true, "keepalive with --keepalive"}},
		995:  {{BLE, none, true, "pair"}, {TCPPoke, none, true, "poke"}, {UDP, none, false, "pair over UDP"}},
		1020: {{BLE, none, false, "ConnectToWiFi — removed, code never sends it to a camera with creds"}},
		1025: {{BLE, none, true, "get SSID"}},
		1030: {{BLE, none, true, "get password"}},
		1038: {{BLE, none, false, "get MAC — not needed"}},
		1072: {{UDP, none, false, "drone session open"}},
		1107: {{UDP, none, false, "drone list template"}},
	}
	for _, v := range docframes.Vectors {
		vs, ok := want[v.Line]
		if !ok {
			t.Errorf("MP:%d (%s) has no expected verdict — classify it", v.Line, v.Note)
			continue
		}
		for _, w := range vs {
			err := w.pol.CheckRaw(w.tr, v.Bytes())
			if (err == nil) != w.ok {
				t.Errorf("MP:%d %s on %s %+v: allowed=%v, want %v (err: %v)", v.Line, w.note, w.tr, w.pol, err == nil, w.ok, err)
			}
			if err != nil && !errors.Is(err, ErrBlocked) {
				t.Errorf("MP:%d: error does not wrap ErrBlocked: %v", v.Line, err)
			}
		}
	}
}

func frame(set, id, recv, flags uint8, payload []byte) duml.Frame {
	return duml.Frame{Sender: duml.AddrApp, Receiver: recv, Seq: 0xA000, Flags: flags, CmdSet: set, CmdID: id, Payload: payload}
}

func hexb(t *testing.T, s string) []byte {
	t.Helper()
	f := docframes.Vector{Hex: s}
	return f.Bytes()
}

// The frames osmo-sync builds itself, byte-for-byte as the reference code.
func TestReferencePayloadsAllowed(t *testing.T) {
	p := Policy{}
	cases := []struct {
		name string
		tr   Transport
		f    duml.Frame
	}{
		{"presence (code, 14 B) CameraSession.kt:100", UDP, frame(0x00, 0x88, duml.AddrDM368, duml.FlagRequest, hexb(t, "170046237c415050000000000002"))},
		{"device info OsmoCommands.kt:106", UDP, frame(0x00, 0x81, duml.AddrDM368ID2, duml.FlagCmdType4, appDeviceInfo)},
		{"exit playback", UDP, frame(0x02, 0x0C, duml.AddrCamera, duml.FlagRequest, []byte{1, 1, 0, 0})},
		{"release ctr 2", UDP, frame(0x00, 0x26, duml.AddrCamera, duml.FlagRequest, hexb(t, "4a040e1002000000000001000000"))},
		{"proceed ctr 1 CameraSession.kt:273", UDP, frame(0x00, 0x26, duml.AddrCamera, duml.FlagRequest, hexb(t, "4a020f100100000000000000000000"))},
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
		// CameraSession.kt:678 — the raw group template, counter still 0x19 (every call site sets 1).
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

// The group-expand query (MP:272-298, CameraSession.kt:677-686) is allowed with any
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
