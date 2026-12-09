package rsdk

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

var testID = Identity{DeviceID: 0x12345678, MAC: [6]byte{0x38, 0x34, 0x56, 0x78, 0x9A, 0xBC}}

// Frames as DJI's reference framing code builds them (checked against frames that
// code produced; see docs/PROTOCOL.md §10.1).
func TestEncodeKnownFrames(t *testing.T) {
	cases := []struct {
		name string
		f    Frame
		want string
	}{
		{"connection request", Frame{CmdType: CmdWaitResult, Seq: 1, CmdSet: SetGeneral, CmdID: IDConnection, Payload: ConnectionRequest(testID, VerifyReconnect, 1234)},
			"aa330002000000000100982f00197856341206383456789abc00000000000000000000000000000000d20400000000a70f381b"},
	}
	for _, c := range cases {
		got, err := c.f.Encode()
		if err != nil {
			t.Fatal(err)
		}
		if hex.EncodeToString(got) != c.want {
			t.Errorf("%s:\n got %x\nwant %s", c.name, got, c.want)
		}
		back, err := Decode(got)
		if err != nil || back.Cmd() != c.f.Cmd() || back.Seq != c.f.Seq || !bytes.Equal(back.Payload, c.f.Payload) {
			t.Errorf("%s: decode %+v, %v", c.name, back, err)
		}
	}
}

func TestDecodeRejects(t *testing.T) {
	good, _ := Frame{CmdType: CmdNoResponse, Seq: 7, CmdSet: SetCamera, CmdID: IDSubscribe, Payload: Subscribe()}.Encode()
	flip := func(i int) []byte { b := append([]byte(nil), good...); b[i] ^= 1; return b }
	for name, b := range map[string][]byte{
		"short":         good[:10],
		"sof":           flip(0),
		"length":        flip(1),
		"header crc":    flip(10),
		"payload bit":   flip(15),
		"frame crc":     flip(len(good) - 1),
		"trailing byte": append(append([]byte(nil), good...), 0),
		"DUML":          mustHex(t, "550e046602010204400202014e61"),
	} {
		if _, err := Decode(b); err == nil {
			t.Errorf("%s: decoded", name)
		}
	}
}

func TestScanAndAssembler(t *testing.T) {
	a, _ := Frame{CmdType: CmdNoResponse, Seq: 1, CmdSet: SetCamera, CmdID: IDSubscribe, Payload: Subscribe()}.Encode()
	st := make([]byte, StatusLen)
	b, _ := Frame{CmdType: CmdNoResponse, Seq: 2, CmdSet: SetCamera, CmdID: IDStatus, Payload: st}.Encode()
	buf := append(append(append([]byte{0x55, 0xAA, 0x01}, a...), 0xAA), b...)
	if got := Scan(buf); len(got) != 2 || got[0].Seq != 1 || got[1].Seq != 2 {
		t.Fatalf("scan: %+v", got)
	}
	// Split anywhere, the assembler returns both frames once.
	for cut := 1; cut < len(buf); cut++ {
		var as Assembler
		got := append(as.Add(buf[:cut]), as.Add(buf[cut:])...)
		if len(got) != 2 || got[0].Seq != 1 || got[1].Seq != 2 {
			t.Fatalf("cut %d: %d frames", cut, len(got))
		}
	}
}

func TestDecodeStatus(t *testing.T) {
	p := make([]byte, StatusLen)
	p[0], p[1] = ModeVideo, StateCapturing
	p[5], p[6] = 0x2C, 0x01                  // 300 s
	copy(p[15:19], []byte{0x10, 0x27, 0, 0}) // 10000 MB
	copy(p[19:23], []byte{0xE8, 0x03, 0, 0}) // 1000 photos
	copy(p[23:27], []byte{0x20, 0x1C, 0, 0}) // 7200 s
	p[28], p[29], p[30], p[37] = PowerWorking, ModeVideo, 1, 77
	s, ok := DecodeStatus(p)
	want := Status{Mode: ModeVideo, State: StateCapturing, RecordSeconds: 300, RemainingMB: 10000, RemainingPhotos: 1000,
		RemainingSeconds: 7200, PowerMode: PowerWorking, NextMode: ModeVideo, Overheat: 1, Battery: 77}
	if !ok || s != want {
		t.Fatalf("got %+v", s)
	}
	if _, ok := DecodeStatus(p[:StatusLen-1]); ok {
		t.Error("37 bytes decoded")
	}
}

func TestDecodeStatusText(t *testing.T) {
	p := make([]byte, StatusTextLen)
	p[0], p[1] = 0x01, 5
	copy(p[2:], "VIDEO")
	p[23], p[24] = 0x02, 8
	copy(p[25:], "4K 60fps")
	got, ok := DecodeStatusText(p)
	if !ok || got != (StatusText{"VIDEO", "4K 60fps"}) {
		t.Fatalf("got %+v %v", got, ok)
	}
	p[23] = 0x03
	if _, ok := DecodeStatusText(p); ok {
		t.Error("wrong type byte decoded")
	}
}

// fakeConn is a camera on the other end of Conn.
type fakeConn struct {
	mu     sync.Mutex
	sent   []Frame
	frames chan Frame
	gone   chan struct{}
	onSend func(Frame)
}

func newFake() *fakeConn {
	return &fakeConn{frames: make(chan Frame, 16), gone: make(chan struct{})}
}

func (c *fakeConn) Send(f Frame) error {
	c.mu.Lock()
	c.sent = append(c.sent, f)
	c.mu.Unlock()
	if c.onSend != nil {
		c.onSend(f)
	}
	return nil
}
func (c *fakeConn) Frames() <-chan Frame  { return c.frames }
func (c *fakeConn) Gone() <-chan struct{} { return c.gone }
func (c *fakeConn) sentCmds() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, f := range c.sent {
		out = append(out, f.Cmd())
	}
	return out
}

var fast = Timings{Reply: 200 * time.Millisecond, Prompt: 50 * time.Millisecond, Approval: 500 * time.Millisecond, Quiet: 60 * time.Millisecond, Poll: 20 * time.Millisecond}

// camera answers the request, then sends its verdict.
func camera(c *fakeConn, verdict uint16, delay time.Duration) {
	c.onSend = func(f Frame) {
		if f.Cmd() != "00/19" || f.IsResponse() {
			return
		}
		resp := make([]byte, 9)
		c.frames <- Frame{CmdType: AckNoResponse, Seq: f.Seq, CmdSet: SetGeneral, CmdID: IDConnection, Payload: resp}
		go func() {
			time.Sleep(delay)
			req := ConnectionRequest(Identity{DeviceID: 0xCAFE}, VerifyCamera, verdict)
			c.frames <- Frame{CmdType: CmdWaitResult, Seq: 0x4242, CmdSet: SetGeneral, CmdID: IDConnection, Payload: req}
		}()
	}
}

func TestConnectApproved(t *testing.T) {
	c := newFake()
	camera(c, 0, 120*time.Millisecond) // past Prompt: the user is asked
	asked := 0
	s, err := Connect(context.Background(), c, testID, ConnectOptions{Pair: false, VerifyData: 42, Timings: fast, ApprovalNeeded: func(time.Duration) { asked++ }})
	if err != nil {
		t.Fatal(err)
	}
	if asked != 1 {
		t.Errorf("approval asked %d times", asked)
	}
	got := c.sentCmds()
	if len(got) != 3 || got[0] != "00/19" || got[1] != "00/19" || got[2] != "1d/05" {
		t.Fatalf("sent %v", got)
	}
	c.mu.Lock()
	ack := c.sent[1]
	c.mu.Unlock()
	if ack.CmdType != AckNoResponse || ack.Seq != 0x4242 || !bytes.Equal(ack.Payload, ConnectionAck(testID)) {
		t.Errorf("ack %+v", ack)
	}
	if req, _ := Decode(must(c.sent[0].Encode())); req.Payload[26] != VerifyReconnect {
		t.Errorf("verify mode %d", req.Payload[26])
	}

	// Status, then silence: Watch subscribes again.
	st := make([]byte, StatusLen)
	st[37] = 50
	c.frames <- Frame{CmdType: CmdNoResponse, CmdSet: SetCamera, CmdID: IDStatus, Payload: st}
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	var seen []Status
	var resp []Frame
	var cmdSeq uint16
	err = s.Watch(ctx, Handlers{
		Status: func(st Status) {
			seen = append(seen, st)
			if len(seen) == 1 { // a command while watching; its answer comes back by seq
				cmdSeq, _ = s.Command(SetCamera, IDRecord, Record(testID, RecordCtrlStart))
				c.frames <- Frame{CmdType: AckNoResponse, Seq: cmdSeq, CmdSet: SetCamera, CmdID: IDRecord, Payload: []byte{0}}
			}
		},
		Response: func(f Frame) { resp = append(resp, f) },
	})
	if len(resp) != 1 || resp[0].Seq != cmdSeq {
		t.Errorf("responses %+v, command seq %d", resp, cmdSeq)
	}
	if !errors.Is(err, context.DeadlineExceeded) || len(seen) != 1 || seen[0].Battery != 50 {
		t.Fatalf("watch: %v, %+v", err, seen)
	}
	subs := 0
	for _, cmd := range c.sentCmds() {
		if cmd == "1d/05" {
			subs++
		}
	}
	if subs < 2 {
		t.Logf("sent %v", c.sentCmds())
		t.Errorf("%d subscriptions after silence", subs)
	}
}

func must(b []byte, err error) []byte {
	if err != nil {
		panic(err)
	}
	return b
}

func TestConnectFailures(t *testing.T) {
	// Rejected on the camera.
	c := newFake()
	camera(c, 1, 0)
	if _, err := Connect(context.Background(), c, testID, ConnectOptions{Pair: true, Timings: fast}); !errors.Is(err, ErrRejected) {
		t.Errorf("rejected: %v", err)
	}
	// No answer at all.
	c = newFake()
	if _, err := Connect(context.Background(), c, testID, ConnectOptions{Timings: fast}); !errors.Is(err, ErrNoReply) {
		t.Errorf("silent: %v", err)
	}
	// Answered, never confirmed.
	c = newFake()
	camera(c, 0, time.Hour)
	if _, err := Connect(context.Background(), c, testID, ConnectOptions{Pair: true, Timings: fast}); !errors.Is(err, ErrApproval) {
		t.Errorf("unconfirmed: %v", err)
	}
	// Link gone.
	c = newFake()
	close(c.gone)
	if _, err := Connect(context.Background(), c, testID, ConnectOptions{Timings: fast}); !errors.Is(err, ErrLinkLost) {
		t.Errorf("gone: %v", err)
	}
	if _, err := Connect(context.Background(), newFake(), testID, ConnectOptions{VerifyData: 10000, Timings: fast}); err == nil {
		t.Error("verify data 10000 accepted")
	}
}

// R-SDK starts a recording with 0x00 and stops it with 0x01, the other way round
// from DUML: the names carry it.
// The worked example in docs/PROTOCOL.md §10.1.
func TestDocExample(t *testing.T) {
	b, err := Frame{CmdType: CmdNoResponse, Seq: 1, CmdSet: SetCamera, CmdID: IDSubscribe, Payload: Subscribe()}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if got, want := fmt.Sprintf("% x", b), "aa 18 00 00 00 00 00 00 01 00 51 1e 1d 05 03 14 00 00 00 00 5a ed 8f a5"; got != want {
		t.Errorf("frame\n got %s\nwant %s", got, want)
	}
	if CRC16(b[:10]) != 0x1E51 || CRC32(b[:20]) != 0xA58FED5A {
		t.Errorf("CRCs %04x %08x", CRC16(b[:10]), CRC32(b[:20]))
	}
}

func TestControlEncoding(t *testing.T) {
	id := Identity{DeviceID: 0x0A0B0C0D}
	if got := hex.EncodeToString(Record(id, RecordCtrlStart)); got != "0d0c0b0a0000000000" {
		t.Errorf("start %s", got)
	}
	if got := hex.EncodeToString(Record(id, RecordCtrlStop)); got != "0d0c0b0a0100000000" {
		t.Errorf("stop %s", got)
	}
	if got := hex.EncodeToString(ModeSwitch(id, ModePhoto)); got != "0d0c0b0a0501473936" {
		t.Errorf("mode %s", got)
	}
	if ret, ok := DecodeControlResponse([]byte{0}); !ok || ret != 0 {
		t.Error("response")
	}
	if _, ok := DecodeControlResponse(nil); ok {
		t.Error("empty response")
	}
}
