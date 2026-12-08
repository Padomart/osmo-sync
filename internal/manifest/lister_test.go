package manifest

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"testing"
	"time"

	"github.com/Padomart/osmo-sync/internal/datalink"
	"github.com/Padomart/osmo-sync/internal/duml"
	"github.com/Padomart/osmo-sync/internal/safety"
)

// record builds one Action-5-Pro-shaped CompositePack record:
// size · handle · dur · fps · res · 03 ff 19 06 · 5 bytes · 1a media path · 0d name.
func record(handle uint32, size uint32, seq int, last bool) []byte {
	base := fmt.Sprintf("DJI_20261201%06d_%04d_D_DOA5", 100000+seq, seq)
	path := "DCIM/DJI_001_OA5/" + base
	var b []byte
	b = binary.LittleEndian.AppendUint32(b, size)
	b = binary.LittleEndian.AppendUint32(b, handle)
	b = append(b, 0x0a, 0x00, 0x03, 0x10, 0x03, 0xff, 0x19, 0x06, 0x00, 0x00, 0x00, 0x4b, 0x01)
	b = append(b, 0x1a, byte(6+len(path)), 0, 0, 0, 0x01)
	b = append(b, path...)
	if last {
		b = append(b, 0x0c, 0x01)
	}
	name := base + ".MP4"
	b = append(b, 0x0d, byte(len(name)))
	return append(b, name...)
}

// fakeCam answers list queries over a store of handles (newest first), 45 per page,
// starting at the cursor (inclusive, so pages overlap by one record).
type fakeCam struct {
	t        *testing.T
	internal []uint32 // handles, descending
	pending  [][]byte // DUML frames to deliver on the next tick
	queries  []string
	seq      uint16
}

func (c *fakeCam) frame(payload []byte, id uint8) []byte {
	c.seq++
	return duml.Frame{Sender: 0x01, Receiver: 0x02, Seq: c.seq, Flags: 0x00, CmdSet: 0x00, CmdID: id, Payload: payload}.MustEncode()
}

func (c *fakeCam) chunk(sub byte, ctr int, n int, flags uint16, seq int, data []byte) []byte {
	h := []byte{0x4a, sub, 0, 0, byte(ctr), 0, byte(seq), byte(seq >> 8), 0, 0}
	binary.LittleEndian.PutUint16(h[2:], uint16(n)|flags)
	return c.frame(append(h, data...), 0x27)
}

func (c *fakeCam) answer(ctr int, cursor uint32) {
	c.pending = append(c.pending, c.frame([]byte{0x00}, 0x26))
	if ctr == CtrSD { // no card: a start frame and nothing else
		c.pending = append(c.pending, c.chunk(SubStart, ctr, 0, 0, 0, nil))
		return
	}
	var sel []uint32
	for _, h := range c.internal {
		if (cursor == NewestInternal || h <= cursor) && len(sel) < PageSize {
			sel = append(sel, h)
		}
	}
	var m []byte
	m = binary.LittleEndian.AppendUint32(m, 0) // A5P writes no count
	m = append(m, make([]byte, 24)...)
	for i, h := range sel {
		last := h == c.internal[len(c.internal)-1]
		m = append(m, record(h, 1000000+uint32(h&0xFFFF), int((h-0x40040000)/0x10), last && i == len(sel)-1)...)
	}
	c.pending = append(c.pending, c.chunk(SubStart, ctr, 0, 0, 0, nil))
	for i, seq := 0, 0; i < len(m); i, seq = i+300, seq+1 {
		end := min(i+300, len(m))
		var fl uint16
		if end == len(m) {
			fl = lastChunk
		}
		c.pending = append(c.pending, c.chunk(SubData, ctr, end-i, fl, seq, m[i:end]))
	}
}

func (c *fakeCam) receive(f duml.Frame) {
	raw := f.MustEncode()
	if err := (safety.Policy{}).CheckRaw(safety.UDP, raw); err != nil {
		c.t.Fatalf("refused frame sent to the camera: %v", err)
	}
	p := f.Payload
	switch p[1] {
	case 0x00:
		cur := binary.LittleEndian.Uint32(p[10:])
		c.queries = append(c.queries, fmt.Sprintf("q%d@%08x", p[4], cur))
		c.answer(int(p[4]), cur)
	case 0x04:
		c.queries = append(c.queries, fmt.Sprintf("r%d", p[4]))
	case 0x02:
		c.queries = append(c.queries, fmt.Sprintf("p%d", p[4]))
	}
}

func (c *fakeCam) datagrams() []datalink.Datagram {
	var out []datalink.Datagram
	for _, f := range c.pending {
		raw := append(make([]byte, datalink.HeaderLen+datalink.RoutingLen), f...)
		out = append(out, datalink.Datagram{Raw: raw})
	}
	c.pending = nil
	return out
}

func TestListerPagesThroughInternal(t *testing.T) {
	cam := &fakeCam{t: t}
	for i := 50; i >= 1; i-- {
		cam.internal = append(cam.internal, 0x40040000+uint32(i)*0x10)
	}
	var dump bytes.Buffer
	now := time.Unix(0, 0)
	l := NewLister()
	l.Dump = &dump
	l.Now = func() time.Time { return now }
	l.Log = t.Logf
	done := false
	for tick := 0; tick < 200 && !done; tick++ {
		var send []duml.Frame
		send, done = l.Tick(tick, cam.datagrams())
		for _, f := range send {
			f.Sender, f.Seq = duml.AddrApp, uint16(tick)
			l.Sent(f.MustEncode())
			cam.receive(f)
		}
		now = now.Add(500 * time.Millisecond)
	}
	if !done {
		t.Fatal("lister never finished")
	}
	files := l.Files()
	if len(files) != 50 {
		t.Fatalf("%d files, want 50; queries %v", len(files), cam.queries)
	}
	for _, f := range files {
		if f.Store != StoreInternal || f.Size == 0 || f.Ext != "MP4" {
			t.Fatalf("bad file %+v", f)
		}
	}
	// Newest page (SD, release, internal, release), SD retry, then page 3 from the oldest
	// handle of the internal slice; SD stays at its newest selector, not held.
	want := []string{"q1@00000001", "r1", "q2@40000001", "r2", "q1@00000001", "r1",
		"q1@00000001", "r1", "q2@40040060", "r2"}
	if fmt.Sprint(cam.queries) != fmt.Sprint(want) {
		t.Fatalf("queries %v\nwant    %v", cam.queries, want)
	}
	if l.Truncated {
		t.Fatal("a page hit its deadline")
	}
	// The dump replays to the same list.
	if r := Replay(dump.Bytes()); len(r) != 50 {
		t.Fatalf("replay: %d files", len(r))
	}
}

func TestTransferProceedThenRelease(t *testing.T) {
	tr := newTransfer(CtrSD, true)
	if a := tr.next(1, Waiting, 0); a != actProceed {
		t.Fatalf("got %v, want proceed", a)
	}
	for step := 2; step < 16; step++ {
		if a := tr.next(step, Waiting, 0); a != actWait {
			t.Fatalf("step %d: %v", step, a)
		}
	}
	if a := tr.next(16, Waiting, 0); a != actRelease {
		t.Fatalf("no release after proceed wait: %v", a)
	}
	if a := newTransfer(CtrInternal, false).next(1, Silent, 0); a != actRelease {
		t.Fatalf("unheld transfer not released on step 1: %v", a)
	}
	if a := newTransfer(CtrInternal, true).next(0, Done, 3); a != actWait {
		t.Fatalf("released before minStep: %v", a)
	}
}

func TestQueryPayloadsPassTheAllowlist(t *testing.T) {
	for _, p := range [][]byte{QueryPayload(1, NewestSD), QueryPayload(2, 0x40040020), ReleasePayload(2), ProceedPayload(1)} {
		f := listFrame(p)
		f.Sender = duml.AddrApp
		if err := (safety.Policy{}).CheckRaw(safety.UDP, f.MustEncode()); err != nil {
			t.Errorf("%x: %v", p, err)
		}
	}
	// The newest-page internal query: cursor 0x40000001.
	if got := fmt.Sprintf("%x", QueryPayload(2, NewestInternal)); got != "4a002a10020000000000010000402d000d0100ffffffffffffffff000100000000000000000000000000" {
		t.Fatalf("query %s", got)
	}
}

// A camera that hears nothing vs. a camera with nothing on it (docs §4.8).
func TestListerNoAnswer(t *testing.T) {
	run := func(deaf bool) *Lister {
		cam := &fakeCam{t: t}
		now := time.Unix(0, 0)
		l := NewLister()
		l.Now = func() time.Time { return now }
		done := false
		for tick := 0; tick < 400 && !done; tick++ {
			var send []duml.Frame
			send, done = l.Tick(tick, cam.datagrams())
			for _, f := range send {
				f.Sender, f.Seq = duml.AddrApp, uint16(tick)
				if !deaf {
					cam.receive(f)
				}
			}
			now = now.Add(500 * time.Millisecond)
		}
		if !done {
			t.Fatalf("deaf=%v: lister never finished", deaf)
		}
		return l
	}
	if l := run(true); !l.NoAnswer() {
		t.Error("silent camera not reported")
	}
	if l := run(false); l.NoAnswer() {
		t.Error("empty camera reported as silent")
	}
}
