package manifest

import (
	"bytes"
	"encoding/binary"
	"os"
	"testing"
	"time"

	"github.com/Padomart/osmo-sync/internal/datalink"
	"github.com/Padomart/osmo-sync/internal/duml"
	"github.com/Padomart/osmo-sync/internal/safety"
)

func TestExpanderLoopRecording(t *testing.T) {
	raw, _ := os.ReadFile("testdata/models/nano_loop_internal_37.bin")
	files := Decode(Merged(raw), StoreInternal)
	leads := Leads(files)
	if len(files) != 37 || len(leads) != 1 {
		t.Fatalf("%d files, %d leads", len(files), len(leads))
	}
	reply, _ := os.ReadFile("testdata/models/nano_loop_expand.bin")
	manifest := Merged(reply)

	cam := &fakeCam{t: t}
	var sent []string
	var dump bytes.Buffer
	now := time.Unix(0, 0)
	e := NewExpander(leads)
	e.Now = func() time.Time { return now }
	e.Log = t.Logf
	e.Dump = &dump
	done := false
	for tick := 0; tick < 50 && !done; tick++ {
		var out []duml.Frame
		out, done = e.Tick(tick, cam.datagrams())
		for _, f := range out {
			f.Sender, f.Seq = duml.AddrApp, uint16(tick)
			raw := f.MustEncode()
			if err := (safety.Policy{}).CheckRaw(safety.UDP, raw); err != nil {
				t.Fatalf("refused: %v", err)
			}
			e.Sent(raw)
			p := f.Payload
			switch {
			case isGroupQuery(p):
				sent = append(sent, "group")
				if h := binary.LittleEndian.Uint32(p[10:]); h != 0x40100940 || p[14] != GroupExpandLimit || p[4] != 1 {
					t.Fatalf("group query %x", p)
				}
				cam.pending = append(cam.pending, cam.chunk(SubStart, 1, 0, 0, 0, nil))
				for i, seq := 0, 0; i < len(manifest); i, seq = i+400, seq+1 {
					end := min(i+400, len(manifest))
					var fl uint16
					if end == len(manifest) {
						fl = lastChunk
					}
					cam.pending = append(cam.pending, cam.chunk(SubData, 1, end-i, fl, seq, manifest[i:end]))
				}
			case p[1] == 0x04:
				sent = append(sent, "release")
				cam.pending = append(cam.pending, cam.chunk(SubState, 1, 0, 0, 0, nil))
			}
		}
		now = now.Add(500 * time.Millisecond)
	}
	if !done || len(sent) != 2 || sent[0] != "group" || sent[1] != "release" {
		t.Fatalf("done=%v sent=%v", done, sent)
	}
	all := e.Apply(files)
	if len(all) != 42 {
		t.Fatalf("%d files after expand, want 42", len(all))
	}
	n := 0
	for _, f := range all {
		if f.GroupKey() == leads[0].GroupKey() {
			n++
		}
	}
	if n != 6 {
		t.Fatalf("%d chapters", n)
	}
	if !bytes.Contains(dump.Bytes(), GroupPayload(0x40100940, GroupExpandLimit)) {
		t.Fatal("group query missing from the dump")
	}
}

func TestStreamsEnded(t *testing.T) {
	c := &fakeCam{t: t}
	f := func(raw []byte) duml.Frame { fr, _ := duml.Decode(raw); return fr }
	start, data, state := f(c.chunk(SubStart, 1, 0, 0, 0, nil)), f(c.chunk(SubData, 1, 3, 0, 0, []byte{1, 2, 3})), f(c.chunk(SubState, 1, 0, 0, 0, nil))
	empty2 := f(c.chunk(SubStart, 2, 0, 0, 0, nil))
	for _, tc := range []struct {
		frames []duml.Frame
		want   bool
	}{
		{[]duml.Frame{start, data}, false},
		{[]duml.Frame{start, data, state}, true},
		{[]duml.Frame{start, data, state, empty2}, true}, // a store with nothing on it is closed
		{[]duml.Frame{start}, false},                     // no data anywhere
	} {
		if got := StreamsEnded(tc.frames); got != tc.want {
			t.Errorf("%v: got %v", len(tc.frames), got)
		}
	}
}

var _ = datalink.HeaderLen
