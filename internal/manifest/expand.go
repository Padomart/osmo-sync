package manifest

import (
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"osmo-sync/internal/datalink"
	"osmo-sync/internal/duml"
)

// Group expand: a burst / interval series or a looping recording is listed by one lead
// record; a 0x00/0x26 in group mode on its handle returns every member.
// MP:272-298, $CS:640-713.
const (
	GroupExpandLimit = 120             // $CS:284
	groupQuiet       = quietTicks      // STREAM_QUIET_TICKS, $CS:1255-1262
	groupTimeout     = 4 * time.Second // runManifestQuery's default timeoutMs, $CS:976
)

// GroupPayload is the group-expand query. $CS:677-686; counter 1 as at $CS:656.
func GroupPayload(handle uint32, limit int) []byte {
	b, _ := hex.DecodeString("4a002a10190000000000804710400600100100ffffffffffffffff000100000000000000000000010000")
	b[4] = CtrSD
	binary.LittleEndian.PutUint32(b[10:], handle)
	b[14] = byte(limit)
	return b
}

// isGroupQuery tells a group query from a list query (@16 = 0x10, MP:282).
func isGroupQuery(p []byte) bool { return len(p) == 42 && p[16] == 0x10 }

// StreamsEnded: every counter seen is closed (a 4A 03 frame, or a start with no data),
// and at least one carried data. $CS:1729-1747.
func StreamsEnded(frames []duml.Frame) bool {
	type tally struct{ start, data, state int }
	t := map[byte]*tally{}
	for _, f := range frames {
		if !IsList(f) {
			continue
		}
		c := t[f.Payload[4]]
		if c == nil {
			c = &tally{}
			t[f.Payload[4]] = c
		}
		switch f.Payload[1] {
		case SubStart:
			c.start++
		case SubData:
			c.data++
		case SubState:
			c.state++
		}
	}
	anyData := false
	for _, c := range t {
		anyData = anyData || c.data > 0
		if !(c.state > 0 || (c.start > 0 && c.data == 0)) {
			return false
		}
	}
	return anyData
}

// Leads are the files that head a series and have a handle to expand with.
func Leads(files []File) []File {
	var out []File
	for _, f := range files {
		if f.GroupKey() != "" && groupHandle(f) != 0 {
			out = append(out, f)
		}
	}
	return out
}

// groupHandle: the fitted handle, as the reference uses (lead.cmdHandle, $CS:650-653).
func groupHandle(f File) uint32 { return f.CmdHandle }

// GroupFrames keeps the members of lead's series from a group-expand reply (the reply can
// spill into other files and repeats looping chapters up to the limit, MP:293), in
// sub-index order, on the lead's store. $CS:658-660.
func GroupFrames(reply []File, lead File) []File {
	base := lead.GroupKey()
	seen := map[string]bool{}
	var out []File
	for _, f := range reply {
		if strings.HasPrefix(f.Name(), base) && !seen[f.Path] {
			seen[f.Path] = true
			f.Store = lead.Store
			out = append(out, f)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].SubIndex() < out[j].SubIndex() })
	return out
}

// Expander expands each lead in turn inside the datalink hold loop, the way the
// reference's inline runManifestQuery does ($CS:976-996, 1196-1240): query, then the
// release frame on the next tick, then collect until every stream closed, the path count
// sat still for five ticks, or the deadline.
type Expander struct {
	Log  func(format string, a ...any)
	Dump io.Writer
	Now  func() time.Time

	leads   []File
	i       int
	sendAt  int
	askedAt int
	start   time.Time
	frames  []duml.Frame
	last    int
	stable  int
	members map[string][]File // "store:path" of the lead -> members
}

// NewExpander prepares to expand leads.
func NewExpander(leads []File) *Expander {
	return &Expander{leads: leads, sendAt: -2, members: map[string][]File{}}
}

func (e *Expander) log(format string, a ...any) {
	if e.Log != nil {
		e.Log(format, a...)
	}
}

func (e *Expander) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

// Sent records our frames in the dump (wire to Transport.OnSend).
func (e *Expander) Sent(raw []byte) {
	if e.Dump != nil && len(raw) >= 11 && raw[9] == 0x00 && raw[10] == 0x26 {
		e.Dump.Write(raw)
	}
}

// Tick is a datalink.TickFunc.
func (e *Expander) Tick(tick int, dgs []datalink.Datagram) ([]duml.Frame, bool) {
	if e.i >= len(e.leads) {
		return nil, true
	}
	for _, dg := range dgs {
		if len(dg.Raw) <= datalink.HeaderLen {
			continue
		}
		for _, f := range Walk(dg.Raw[datalink.HeaderLen:]) {
			if f.CmdSet != 0x00 || (f.CmdID != 0x26 && f.CmdID != 0x27) {
				continue
			}
			if e.Dump != nil {
				e.Dump.Write(f.Raw)
			}
			if IsList(f.Frame) {
				e.frames = append(e.frames, f.Frame)
			}
		}
	}
	lead := e.leads[e.i]
	if e.sendAt == -2 { // first lead: go now
		e.sendAt = tick
	}
	if e.sendAt >= 0 && tick >= e.sendAt {
		e.askedAt, e.sendAt, e.start = tick, -1, e.now()
		e.frames, e.last, e.stable = nil, -1, 0
		return []duml.Frame{listFrame(GroupPayload(groupHandle(lead), GroupExpandLimit))}, false
	}
	n := tick - e.askedAt
	if n == 1 { // the prime frame, one tick after the query ($CS:1210-1214)
		return []duml.Frame{listFrame(ReleasePayload(CtrSD))}, false
	}
	b := Bytes(e.frames, -1)
	cnt := CountPaths(b)
	done := false
	switch {
	case n >= 2 && cnt > 0 && StreamsEnded(e.frames):
		done = true
	case n >= 2 && cnt > 0 && cnt == e.last:
		e.stable++
		done = e.stable >= groupQuiet
	default:
		e.stable = 0
	}
	e.last = cnt
	if !done && e.now().Sub(e.start) > groupTimeout {
		e.log("group %s: deadline after %d ticks, %d paths; may be incomplete", lead.GroupKey(), n, cnt)
		done = true
	}
	if !done {
		return nil, false
	}
	frames := GroupFrames(Decode(b, lead.Store), lead)
	e.log("series %s: %d frames (of %d records returned)", lead.GroupKey(), len(frames), CountPaths(b))
	if len(frames) > 0 {
		e.members[fmt.Sprintf("%d:%s", lead.Store, lead.Path)] = frames
	}
	e.i++
	e.sendAt = tick + 1
	return nil, e.i >= len(e.leads)
}

// Apply replaces each expanded lead in files by its series members.
func (e *Expander) Apply(files []File) []File {
	return applyMembers(files, e.members)
}

func applyMembers(files []File, members map[string][]File) []File {
	var out []File
	seen := map[string]bool{}
	add := func(f File) {
		if key := fmt.Sprintf("%d:%s", f.Store, f.Path); !seen[key] {
			seen[key] = true
			out = append(out, f)
		}
	}
	for _, f := range files {
		if m, ok := members[fmt.Sprintf("%d:%s", f.Store, f.Path)]; ok {
			for _, x := range m {
				add(x)
			}
			continue
		}
		add(f)
	}
	return out
}
