package manifest

import (
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"time"

	"osmo-sync/internal/datalink"
	"osmo-sync/internal/duml"
)

// Stores and their query counters. $CS:143-147, 264-268.
const (
	StoreSD       = 0
	StoreInternal = 1

	CtrSD       = 1
	CtrInternal = 2

	NewestSD       uint32 = 0x00000001
	NewestInternal uint32 = 0x40000001

	PageSize = 45 // Mimo's mCount, $CS:149-156
)

// Transfer limits in keep-alive ticks (the inline page path). $CS:436-443, 2572-2600.
const (
	quietTicks       = 5
	proceedWaitTicks = 15
	sdSilentTicks    = 15
	intSilentTicks   = 6
	unansweredLimit  = 2
	pageTimeout      = 16 * time.Second
	maxPages         = 400 // our own bound: 18000 files
)

// StoreName is "SD" or "internal".
func StoreName(s int) string {
	if s == StoreSD {
		return "SD"
	}
	return "internal"
}

func ctrOf(store int) int {
	if store == StoreSD {
		return CtrSD
	}
	return CtrInternal
}

func newest(store int) uint32 {
	if store == StoreSD {
		return NewestSD
	}
	return NewestInternal
}

// QueryPayload is the 42-byte 0x00/0x26 list query. $CS:532-540, MP:146-162.
func QueryPayload(ctr int, cursor uint32) []byte {
	b, _ := hex.DecodeString("4a002a10010000000000010000002d000d0100ffffffffffffffff000100000000000000000000000000")
	b[4] = byte(ctr)
	binary.LittleEndian.PutUint32(b[10:], cursor)
	b[14] = PageSize
	return b
}

// ReleasePayload and ProceedPayload are the transfer control frames. $CS:269-276.
func ReleasePayload(ctr int) []byte {
	b, _ := hex.DecodeString("4a040e1001000000000001000000")
	b[4] = byte(ctr)
	return b
}

func ProceedPayload(ctr int) []byte {
	b, _ := hex.DecodeString("4a020f100100000000000000000000")
	b[4] = byte(ctr)
	return b
}

func listFrame(p []byte) duml.Frame {
	return duml.Frame{Receiver: duml.AddrCamera, Flags: duml.FlagRequest, CmdSet: 0x00, CmdID: 0x26, Payload: p}
}

type action int

const (
	actWait action = iota
	actProceed
	actRelease
)

// transfer decides when to release one query's transfer. $CS:203-261 (ListTransfer).
type transfer struct {
	ctr, minStep, quietSteps, proceedWait, maxSteps int
	hold                                            bool

	released    bool
	proceededAt int
	lastRecords int
	quiet       int
}

func newTransfer(ctr int, hold bool) *transfer {
	max := intSilentTicks
	if ctr == CtrSD {
		max = sdSilentTicks
	}
	return &transfer{ctr: ctr, minStep: 1, quietSteps: quietTicks, proceedWait: proceedWaitTicks,
		maxSteps: max, hold: hold, proceededAt: -1, lastRecords: -1}
}

func (t *transfer) next(step int, a Answer, records int) action {
	if t.released {
		return actWait
	}
	if records == t.lastRecords {
		t.quiet++
	} else {
		t.quiet = 0
	}
	t.lastRecords = records
	if t.hold && a == Waiting && t.proceededAt < 0 {
		t.proceededAt = step
		return actProceed
	}
	due := !t.hold
	if !due {
		switch a {
		case Done, Empty:
			due = true
		case Streaming:
			due = t.quiet >= t.quietSteps
		case Waiting:
			due = step-t.proceededAt >= t.proceedWait
		case Silent:
			due = step >= t.maxSteps
		}
	}
	if step < t.minStep || !due {
		return actWait
	}
	t.released = true
	return actRelease
}

type query struct {
	store  int
	cursor uint32
	hold   bool
}

type page struct {
	queries []query
	idx     int
	t       *transfer
	sendAt  int // tick on which queries[idx] goes out; -1 once sent
	askedAt int
	from    int // frames before this index belong to earlier queries of the page
	frames  []duml.Frame
	start   time.Time
	label   string
	first   bool // newest page or its SD retry: no "new files" requirement to go on
}

// Lister walks both stores page by page inside the datalink's hold loop
// (datalink.Session.Hold), the way the reference's inline pagination does
// ($CS:553-597, 1184-1240): query SD, release its transfer once answered, query internal,
// release, then step the per-store cursors ($CS:886-930) until no store has older files.
type Lister struct {
	Log  func(format string, a ...any)
	Dump io.Writer // if set: every 0x00/0x26 and 0x00/0x27 frame, raw, in order
	Now  func() time.Time

	files      []File
	seen       map[string]bool
	cursor     [2]uint32
	ended      [2]bool
	hasOlder   [2]bool
	lastAnswer [2]Answer
	sdRetried  bool
	unanswered int
	pages      int
	cur        *page
	done       bool
	Truncated  bool // a page hit its deadline
}

// NewLister starts at the newest page of both stores.
func NewLister() *Lister {
	return &Lister{seen: map[string]bool{}, cursor: [2]uint32{NewestSD, NewestInternal}}
}

func (l *Lister) log(format string, a ...any) {
	if l.Log != nil {
		l.Log(format, a...)
	}
}

func (l *Lister) now() time.Time {
	if l.Now != nil {
		return l.Now()
	}
	return time.Now()
}

// Files is what was listed so far: internal first, then SD, each newest first as sent.
func (l *Lister) Files() []File { return l.files }

// NoAnswer: neither store sent anything under its counter, not even an empty answer.
// An empty camera answers Empty; silence means the session is not being heard.
func (l *Lister) NoAnswer() bool {
	return len(l.files) == 0 && l.lastAnswer[StoreSD] == Silent && l.lastAnswer[StoreInternal] == Silent
}

// Pages is the number of pages fetched.
func (l *Lister) Pages() int { return l.pages }

// Sent records a frame we sent (the dump's page markers). Wire it to Transport.OnSend.
func (l *Lister) Sent(raw []byte) {
	if l.Dump == nil || len(raw) < 11 || raw[9] != 0x00 || (raw[10] != 0x26 && raw[10] != 0x27) {
		return
	}
	l.Dump.Write(raw)
}

func (l *Lister) startPage(tick int, qs []query, label string, first bool) {
	l.pages++
	l.cur = &page{queries: qs, sendAt: tick, start: l.now(), label: label, first: first}
}

// Tick is a datalink.TickFunc.
func (l *Lister) Tick(tick int, dgs []datalink.Datagram) ([]duml.Frame, bool) {
	if l.done {
		return nil, true
	}
	if l.cur == nil {
		l.startPage(tick, []query{{StoreSD, NewestSD, true}, {StoreInternal, NewestInternal, true}}, "newest page", true)
	}
	p := l.cur
	for _, dg := range dgs {
		if len(dg.Raw) <= datalink.HeaderLen {
			continue
		}
		// Walked like the reference (skip by length), not dg.Frames, which also reports
		// frames nested inside payloads.
		for _, f := range Walk(dg.Raw[datalink.HeaderLen:]) {
			if f.CmdSet != 0x00 || (f.CmdID != 0x26 && f.CmdID != 0x27) {
				continue
			}
			if l.Dump != nil {
				l.Dump.Write(f.Raw)
			}
			if f.CmdID == 0x26 && f.Flags&0x80 != 0 && len(f.Payload) > 0 && f.Payload[0] != 0x00 {
				l.log("list query answered %x (d8 = not ready, MP:756-763)", f.Payload)
			}
			if IsList(f.Frame) {
				p.frames = append(p.frames, f.Frame)
			}
		}
	}

	var send []duml.Frame
	if p.idx < len(p.queries) {
		q := p.queries[p.idx]
		ctr := ctrOf(q.store)
		switch {
		case p.sendAt >= 0 && tick >= p.sendAt:
			send = append(send, listFrame(QueryPayload(ctr, q.cursor)))
			p.t = newTransfer(ctr, q.hold)
			p.askedAt, p.sendAt, p.from = tick, -1, len(p.frames)
		case p.sendAt < 0:
			// $CS:452-473 stepTransfer: records over the page's frames, the answer over this query's own.
			b := Bytes(p.frames, ctr)
			records := CountPaths(b)
			a := State(p.frames[p.from:], ctr)
			if d := Declared(b); a == Streaming && d >= 1 && d <= countMax && records >= d {
				a = Done
			}
			switch p.t.next(tick-p.askedAt, a, records) {
			case actProceed:
				l.log("%s list raised a state frame before any data: sending proceed (4A 02)", StoreName(q.store))
				send = append(send, listFrame(ProceedPayload(ctr)))
			case actRelease:
				if a == Waiting || a == Silent {
					l.log("%s list still %s: releasing its transfer unanswered", StoreName(q.store), a)
				}
				send = append(send, listFrame(ReleasePayload(ctr)))
				p.idx++
				p.sendAt = tick + 1 // the next query goes out on the following tick ($CS:1210-1214)
			}
		}
	}
	if p.idx >= len(p.queries) || l.now().Sub(p.start) > pageTimeout {
		if p.idx < len(p.queries) {
			l.log("%s: deadline after %s; taking what arrived", p.label, pageTimeout)
			l.Truncated = true
			if p.sendAt < 0 { // release the transfer we leave open
				send = append(send, listFrame(ReleasePayload(ctrOf(p.queries[p.idx].store))))
			}
		}
		l.finish(tick)
	}
	return send, l.done
}

// finish takes one page's answers per store and decides the next page.
func (l *Lister) finish(tick int) {
	p := l.cur
	l.cur = nil
	l.log("%s: reply frames %s", p.label, Census(p.frames))
	fresh := 0
	var unanswered []int
	for _, q := range p.queries {
		s, ctr := q.store, ctrOf(q.store)
		b := Bytes(p.frames, ctr)
		slice := Decode(b, s)
		info := SliceInfo{Declared: Declared(b), Records: CountPaths(b), EndMarker: HasEndMarker(b), Answer: State(p.frames, ctr)}
		l.lastAnswer[s] = info.Answer
		if info.Incomplete() {
			l.log("%s slice TRUNCATED: header declares %d records, %d arrived", StoreName(s), info.Declared, info.Records)
		}
		n := 0
		for _, f := range slice {
			key := fmt.Sprintf("%d:%s", s, f.Path) // $CS:893
			if !l.seen[key] {
				l.seen[key] = true
				l.files = append(l.files, f)
				n++
			}
		}
		fresh += n
		// Next cursor: the oldest non-zero handle below the current one. $CS:886-889, 909-930.
		// On the newest page there is no bound ($CS:334-335, below = Long.MAX_VALUE).
		below := q.cursor
		if below == newest(s) {
			below = ^uint32(0)
		}
		var oldest uint32
		for _, f := range slice {
			if f.Handle != 0 && f.Handle < below && (oldest == 0 || f.Handle < oldest) {
				oldest = f.Handle
			}
		}
		moved := oldest != 0
		older := storeHasOlderPage(len(slice), moved, info)
		if moved {
			l.cursor[s] = oldest
		}
		l.hasOlder[s] = older
		if len(slice) > 0 && !older { // $CS:490-496
			l.ended[s] = true
		}
		l.log("%s: %s %d records (+%d new, answer %s, end marker %v), cursor 0x%08x, older pages: %v",
			p.label, StoreName(s), len(slice), n, info.Answer, info.EndMarker, l.cursor[s], older)
		// $CS:482-488: a store with older files that answered nothing is to be asked again.
		if l.cursor[s] != newest(s) && !l.ended[s] && len(slice) == 0 && info.Answer != Done && info.Answer != Empty {
			unanswered = append(unanswered, s)
		}
	}

	// The first SD answer may come before the card is mounted: ask once more. $CS:500-530.
	if !l.sdRetried && p.queries[0].store == StoreSD && p.queries[0].cursor == NewestSD && len(Bytes(p.frames, CtrSD)) == 0 {
		l.sdRetried = true
		l.log("SD store answered empty: re-asking once (it may not have been mounted yet)")
		l.startPage(tick+1, []query{{StoreSD, NewestSD, true}}, "SD retry", true)
		return
	}

	if len(unanswered) == 0 {
		l.unanswered = 0
	} else if l.unanswered++; l.unanswered >= unansweredLimit { // $CS:606-611
		for _, s := range unanswered {
			l.log("%s went unanswered %d pages running: giving up on it", StoreName(s), l.unanswered)
			l.ended[s] = true
		}
		unanswered, l.unanswered = nil, 0
	}
	more := (fresh > 0 || p.first) && (l.hasOlder[StoreSD] || l.hasOlder[StoreInternal])
	if !more && len(unanswered) == 0 || l.pages >= maxPages {
		l.done = true
		return
	}
	// Both stores every page, holding only those with older files left. $CS:498-499, 553-597.
	holds := func(s int) bool { return !l.ended[s] && l.cursor[s] != newest(s) }
	l.startPage(tick+1, []query{
		{StoreSD, l.cursor[StoreSD], holds(StoreSD)},
		{StoreInternal, l.cursor[StoreInternal], holds(StoreInternal)},
	}, fmt.Sprintf("page %d", l.pages+1), false)
}

// storeHasOlderPage, $CS:738-748.
func storeHasOlderPage(sliceSize int, cursorMoved bool, info SliceInfo) bool {
	switch {
	case !cursorMoved:
		return false
	case info.Incomplete():
		return true
	case info.EndMarker:
		return false
	}
	return sliceSize >= PageSize
}

// Replay decodes a --dump-manifest file offline: every query we sent (0x00/0x26 from
// the app, sub-type 0x00) opens a new answer for its counter; list answers are decoded on
// their own and deduplicated by store and path, as during a live run, then each group
// answer replaces its lead by the series members.
func Replay(raw []byte) []File {
	type answer struct {
		store  int
		group  bool
		handle uint32
		frames []duml.Frame
	}
	var answers []*answer
	open := map[int]*answer{}
	for _, f := range Frames(raw) {
		p := f.Payload
		switch {
		case f.CmdSet == 0x00 && f.CmdID == 0x26 && f.Sender == duml.AddrApp && len(p) >= 15 && p[0] == 0x4A && p[1] == 0x00:
			a := &answer{store: StoreSD}
			if int(p[4]) == CtrInternal {
				a.store = StoreInternal
			}
			if isGroupQuery(p) {
				a.group, a.handle = true, binary.LittleEndian.Uint32(p[10:])
			}
			answers = append(answers, a)
			open[int(p[4])] = a
		case IsList(f):
			if a := open[int(p[4])]; a != nil {
				a.frames = append(a.frames, f)
			}
		}
	}
	if len(answers) == 0 { // a blob without our query markers (the Osmosis fixtures)
		return Decode(Merged(raw), -1)
	}
	seen := map[string]bool{}
	var out []File
	for _, a := range answers {
		if a.group {
			continue
		}
		for _, f := range Decode(Bytes(a.frames, ctrOf(a.store)), a.store) {
			if key := fmt.Sprintf("%d:%s", a.store, f.Path); !seen[key] {
				seen[key] = true
				out = append(out, f)
			}
		}
	}
	members := map[string][]File{}
	for _, a := range answers {
		if !a.group {
			continue
		}
		for _, lead := range Leads(out) {
			if lead.CmdHandle == a.handle {
				if m := GroupFrames(Decode(Bytes(a.frames, -1), lead.Store), lead); len(m) > 0 {
					members[fmt.Sprintf("%d:%s", lead.Store, lead.Path)] = m
				}
			}
		}
	}
	return applyMembers(out, members)
}
