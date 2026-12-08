package ble

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Padomart/osmo-sync/internal/config"
	"github.com/Padomart/osmo-sync/internal/duml"
	"github.com/Padomart/osmo-sync/internal/safety"
)

var fast = Timings{
	PairDelay:   5 * time.Millisecond,
	PairRetries: []time.Duration{30 * time.Millisecond, 60 * time.Millisecond},
	PairTimeout: 200 * time.Millisecond,
	Approval:    300 * time.Millisecond,
	WakeDelay:   2 * time.Millisecond,
	SSIDDelay:   10 * time.Millisecond,
	PassDelay:   15 * time.Millisecond,
	CredsWait:   60 * time.Millisecond,
	QueryRetry:  60 * time.Millisecond,
	Keepalive:   10 * time.Millisecond,
}

// fakeCam answers like an Action 5 Pro. Every frame it receives
// must pass the safety policy, exactly as on the real link.
type fakeCam struct {
	t      *testing.T
	policy safety.Policy
	rx     chan Inbound
	gone   chan struct{}

	mu   sync.Mutex
	sent []duml.Frame

	needApproval  bool
	dropPairs     int  // ignore this many SetPairingPIN frames
	silent        bool // never answer SetPairingPIN
	dropFirstPass bool
	disconnectAt  string // "pair": disconnect instead of answering pairing
}

func newFake(t *testing.T) *fakeCam {
	return &fakeCam{t: t, rx: make(chan Inbound, 64), gone: make(chan struct{})}
}

func (c *fakeCam) Recv() <-chan Inbound  { return c.rx }
func (c *fakeCam) Gone() <-chan struct{} { return c.gone }

func (c *fakeCam) push(f duml.Frame) { c.rx <- Inbound{At: time.Now(), Char: "fff4", Frame: f} }

func (c *fakeCam) Send(f duml.Frame) error {
	raw := f.MustEncode()
	if err := c.policy.CheckRaw(safety.BLE, raw); err != nil {
		c.t.Errorf("Wake sent a frame the safety policy refuses: %v", err)
		return err
	}
	c.mu.Lock()
	c.sent = append(c.sent, f)
	nPass := 0
	nPair := 0
	for _, s := range c.sent {
		if s.Cmd() == "07/0e" {
			nPass++
		}
		if s.Cmd() == "07/45" {
			nPair++
		}
	}
	c.mu.Unlock()

	go func() {
		time.Sleep(time.Millisecond)
		switch f.Cmd() {
		case "07/45":
			if c.disconnectAt == "pair" {
				close(c.gone)
				return
			}
			if c.silent || nPair <= c.dropPairs {
				return
			}
			if c.needApproval {
				c.push(f.Reply([]byte{0x00, 0x02}))
				time.Sleep(20 * time.Millisecond)
				c.push(duml.Frame{Sender: duml.AddrWiFi, Receiver: duml.AddrApp, Seq: 0x0101, Flags: duml.FlagRequest, CmdSet: 0x07, CmdID: 0x46, Payload: []byte{0x01}})
				return
			}
			c.push(f.Reply([]byte{0x00, 0x01}))
		case "53/10":
			c.push(f.Reply([]byte{0x01, 0, 0, 0}))
		case "07/07":
			s, _ := duml.PackString("OsmoAction5Pro-ABCD")
			c.push(f.Reply(append([]byte{0}, s...)))
		case "07/0e":
			if c.dropFirstPass && nPass == 1 {
				return
			}
			s, _ := duml.PackString("12345678")
			c.push(f.Reply(append([]byte{0}, s...)))
		}
	}()
	return nil
}

func (c *fakeCam) cmds() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, f := range c.sent {
		out = append(out, f.Cmd())
	}
	return out
}

func wake(t *testing.T, c *fakeCam, keepalive bool, approval func()) (WakeResult, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return Wake(ctx, c, WakeOptions{Identifier: "0123456789abcdef0123456789abcdef", Keepalive: keepalive, Timings: fast, ApprovalNeeded: approval})
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestWakeAlreadyPaired(t *testing.T) {
	c := newFake(t)
	res, err := wake(t, c, false, func() { t.Error("approval requested for an already-paired camera") })
	if err != nil {
		t.Fatal(err)
	}
	if res.Pair != PairAlready || res.SSID != "OsmoAction5Pro-ABCD" || res.Password != "12345678" || !bytes.Equal(res.WakeReply, []byte{1, 0, 0, 0}) {
		t.Fatalf("result %+v", res)
	}
	// The order: 2b → 45 → 53/10 → 07/07 → 07/0e, nothing else.
	if got := c.cmds(); !equal(got, []string{"00/2b", "07/45", "53/10", "07/07", "07/0e"}) {
		t.Fatalf("sent %v", got)
	}
	// Exact bytes of what goes out first.
	if c.sent[0].Seq != 0x802B || !bytes.Equal(c.sent[0].Payload, []byte{4, 0}) || c.sent[1].Seq != 0x8092 {
		t.Fatalf("first frames %v / %v", c.sent[0], c.sent[1])
	}
	id, rest, _ := duml.ReadPackString(c.sent[1].Payload)
	pin, _, _ := duml.ReadPackString(rest)
	if id != "0123456789abcdef0123456789abcdef" || pin != "osmo" {
		t.Fatalf("pair payload id=%q pin=%q", id, pin)
	}
}

func TestWakeNeedsApproval(t *testing.T) {
	c := newFake(t)
	c.needApproval = true
	asked := 0
	res, err := wake(t, c, false, func() { asked++ })
	if err != nil {
		t.Fatal(err)
	}
	if asked != 1 || res.Pair != PairApproved || res.Password == "" {
		t.Fatalf("asked=%d result %+v", asked, res)
	}
}

func TestWakeRetriesDroppedPairWithSameIdentifier(t *testing.T) {
	c := newFake(t)
	c.dropPairs = 1
	res, err := wake(t, c, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	var pairs []duml.Frame
	for _, f := range c.sent {
		if f.Cmd() == "07/45" {
			pairs = append(pairs, f)
		}
	}
	if len(pairs) != 2 || !bytes.Equal(pairs[0].Payload, pairs[1].Payload) || res.Pair != PairAlready {
		t.Fatalf("pairs=%d result=%+v", len(pairs), res)
	}
}

func TestWakeNoPairReply(t *testing.T) {
	c := newFake(t)
	c.silent = true
	_, err := wake(t, c, false, nil)
	if !errors.Is(err, ErrNoPairReply) {
		t.Fatalf("err = %v", err)
	}
	n := 0
	for _, s := range c.cmds() {
		if s == "07/45" {
			n++
		}
	}
	if n != 3 { // first + two retries
		t.Fatalf("SetPairingPIN sent %d times, want 3", n)
	}
}

func TestWakeReasksMissingPassword(t *testing.T) {
	c := newFake(t)
	c.dropFirstPass = true
	res, err := wake(t, c, false, nil)
	if err != nil || res.Password != "12345678" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
}

func TestWakeLinkLost(t *testing.T) {
	c := newFake(t)
	c.disconnectAt = "pair"
	if _, err := wake(t, c, false, nil); !errors.Is(err, ErrLinkLost) {
		t.Fatalf("err = %v", err)
	}
}

func TestKeepaliveOnlyWhenEnabled(t *testing.T) {
	count := func(keep bool) int {
		c := newFake(t)
		c.policy = safety.Policy{Keepalive: keep}
		c.dropFirstPass = true // keeps Wake running long enough for several ticks
		if _, err := wake(t, c, keep, nil); err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, f := range c.sent {
			if f.Cmd() == "00/2b" && bytes.Equal(f.Payload, []byte{1, 1}) {
				n++
			}
		}
		return n
	}
	if n := count(false); n != 0 {
		t.Fatalf("keepalive sent %d times without --keepalive", n)
	}
	if n := count(true); n == 0 {
		t.Fatal("no keepalive with --keepalive")
	}
}

// A captured pairing frame is what SetPairingPIN builds for the shared identifier,
// byte for byte apart from the message id.
func TestSetPairingPINMatchesCapture(t *testing.T) {
	f, err := SetPairingPIN(config.SharedIdentifier)
	if err != nil {
		t.Fatal(err)
	}
	f.Seq = 0xA000 // the capture's id
	want := "553304c2020700a0400745203238346165356238643736623333373561303461363431376164373162656133046f736d6f8c02"
	if got := f.MustEncode(); hexs(got) != want {
		t.Fatalf("got  %s\nwant %s", hexs(got), want)
	}
}

func hexs(b []byte) string {
	const d = "0123456789abcdef"
	out := make([]byte, 0, 2*len(b))
	for _, x := range b {
		out = append(out, d[x>>4], d[x&15])
	}
	return string(out)
}
