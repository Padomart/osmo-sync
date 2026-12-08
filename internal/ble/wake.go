package ble

import (
	"context"
	"errors"
	"fmt"
	"time"

	"osmo-sync/internal/debuglog"
	"osmo-sync/internal/duml"
)

// Conn is the part of a Link the wake sequence needs; tests substitute a fake camera.
type Conn interface {
	Send(duml.Frame) error
	Recv() <-chan Inbound
	Gone() <-chan struct{}
}

// Recv returns the stream of frames from the camera.
func (l *Link) Recv() <-chan Inbound { return l.Frames }

// Message ids, all from the reference so the camera sees exactly what it sees from Osmosis.
const (
	SeqPair      uint16 = 0x8092 // $SRC/duml/OsmoCommands.kt:11 PAIR_MSG_ID
	SeqWake5310  uint16 = 0x8053 // OsmoCommands.kt:98 session5310(id = 0x8053)
	SeqGetSSID   uint16 = 0x8007 // $SRC/ui/MainActivity.kt:1251 wifiQuery(0x07, id = 0x8007)
	SeqGetPass   uint16 = 0x800E // MainActivity.kt:1252 wifiQuery(0x0E, id = 0x800E)
	SeqKeepalive uint16 = 0x802B // sessionPing default id, OsmoCommands.kt:87
)

// PairPIN is the token sent with the identifier; any value pairs a camera. MP:1000.
const PairPIN = "osmo"

// SetPairingPIN is 0x07/0x45 → 0x07: PackString(identifier) + PackString(pin).
// MP:991-1000, $SRC/duml/OsmoCommands.kt:26-33, $SRC/duml/Payloads.kt.
func SetPairingPIN(identifier string) (duml.Frame, error) {
	a, err := duml.PackString(identifier)
	if err != nil {
		return duml.Frame{}, err
	}
	b, _ := duml.PackString(PairPIN)
	return duml.Frame{Sender: duml.AddrApp, Receiver: duml.AddrWiFi, Seq: SeqPair, Flags: duml.FlagRequest,
		CmdSet: 0x07, CmdID: 0x45, Payload: append(a, b...)}, nil
}

// Wake5310 is 0x53/0x10 [00 00 00 00] → 0x1C; the camera answers 01 00 00 00 and
// wakes. OsmoCommands.kt:93-99, SessionCommandsTest.kt:14.
func Wake5310() duml.Frame {
	return duml.Frame{Sender: duml.AddrApp, Receiver: duml.AddrSession1C, Seq: SeqWake5310, Flags: duml.FlagRequest,
		CmdSet: 0x53, CmdID: 0x10, Payload: []byte{0, 0, 0, 0}}
}

// WiFiQuery is 0x07/<id> with an empty payload → 0x07 (0x07 SSID, 0x0e password).
// OsmoCommands.kt:45-49, MP:1022-1033.
func WiFiQuery(cmdID uint8, seq uint16) duml.Frame {
	return duml.Frame{Sender: duml.AddrApp, Receiver: duml.AddrWiFi, Seq: seq, Flags: duml.FlagRequest,
		CmdSet: 0x07, CmdID: cmdID, Payload: []byte{}}
}

// Keepalive is 0x00/0x2b [01 01] → 0xF0 (only with --keepalive). MP:986.
func Keepalive() duml.Frame {
	f := SessionOpen()
	f.Seq, f.Payload = SeqKeepalive, []byte{0x01, 0x01}
	return f
}

// Timings of the wake sequence. Defaults mirror the reference; tests shrink them.
type Timings struct {
	PairDelay   time.Duration   // after 0x00/0x2b, before SetPairingPIN: MainActivity.kt:2200-2204 (120 ms)
	PairRetries []time.Duration // re-send SetPairingPIN if no reply: MainActivity.kt:2208 (2.5 s, 5 s)
	PairTimeout time.Duration   // give up waiting for any 0x07/0x45 reply
	Approval    time.Duration   // how long the user has to approve on the camera
	WakeDelay   time.Duration   // paired → 0x53/0x10: MainActivity.kt:1245 (100 ms)
	SSIDDelay   time.Duration   // paired → 0x07/0x07: MainActivity.kt:1251 (900 ms)
	PassDelay   time.Duration   // paired → 0x07/0x0e: MainActivity.kt:1252 (1400 ms)
	CredsWait   time.Duration   // paired → give up on creds: MainActivity.kt:1253-1268 (4.5 s)
	QueryRetry  time.Duration   // extra wait after re-asking for missing creds once (ours; read-only)
	Keepalive   time.Duration   // 0x00/0x2b [01 01] period: MP:976 (~1 Hz)
}

// DefaultTimings are the reference's.
var DefaultTimings = Timings{
	PairDelay:   120 * time.Millisecond,
	PairRetries: []time.Duration{2500 * time.Millisecond, 5 * time.Second},
	PairTimeout: 8 * time.Second,
	Approval:    90 * time.Second,
	WakeDelay:   100 * time.Millisecond,
	SSIDDelay:   900 * time.Millisecond,
	PassDelay:   1400 * time.Millisecond,
	CredsWait:   4500 * time.Millisecond,
	QueryRetry:  3 * time.Second,
	Keepalive:   time.Second,
}

// WakeOptions configure Wake.
type WakeOptions struct {
	Identifier string
	Keepalive  bool
	Timings    Timings
	Log        *debuglog.Logger
	// Status gets progress lines; ApprovalNeeded is called once if the camera asks
	// the user to confirm on its screen.
	Status         func(format string, a ...any)
	ApprovalNeeded func()
}

// PairState is how pairing concluded.
type PairState int

const (
	PairNone     PairState = iota
	PairAlready            // 0x07/0x45 replied 00 01
	PairApproved           // 0x07/0x46 approval request arrived after 00 02
)

func (p PairState) String() string {
	switch p {
	case PairAlready:
		return "already paired"
	case PairApproved:
		return "approved on the camera"
	}
	return "not paired"
}

// WakeResult is what the BLE phase produced.
type WakeResult struct {
	Pair      PairState
	SSID      string
	Password  string
	WakeReply []byte // payload of the 0x53/0x10 response (expect 01 00 00 00)
}

// Errors the caller may want to distinguish.
var (
	ErrNoPairReply  = errors.New("camera did not answer SetPairingPIN")
	ErrApprovalWait = errors.New("pairing was not approved on the camera in time")
	ErrPairRejected = errors.New("camera rejected pairing")
	ErrNoCreds      = errors.New("camera did not return its Wi-Fi credentials")
	ErrLinkLost     = errors.New("camera disconnected")
)

// Wake runs the reference's BLE sequence ($SRC/ui/MainActivity.kt:2189-2222, 1220-1270,
// 2245-2290; MP:968-1033):
//
//	t0        0x00/0x2b [04 00] → 0xF0
//	+120 ms   0x07/0x45 SetPairingPIN(identifier, "osmo"); re-sent at +2.5 s and +5 s until answered
//	reply 00 01 → paired; 00 02 → wait for the camera's 0x07/0x46 approval request
//	paired +100 ms 0x53/0x10 → 0x1C (wake), +900 ms 0x07/0x07 (SSID), +1400 ms 0x07/0x0e (password)
//
// Camera requests (0x07/0x46 included) are answered by the Link's pump, not here.
func Wake(ctx context.Context, c Conn, o WakeOptions) (WakeResult, error) {
	t := o.Timings
	if t.PairDelay == 0 {
		t = DefaultTimings
	}
	status := func(format string, a ...any) {
		o.Log.Eventf("wake: "+format, a...)
		if o.Status != nil {
			o.Status(format, a...)
		}
	}
	pairFrame, err := SetPairingPIN(o.Identifier)
	if err != nil {
		return WakeResult{}, err
	}

	var res WakeResult
	t0 := time.Now()
	timer := func(d time.Duration) <-chan time.Time { return time.After(d) }

	if err := c.Send(SessionOpen()); err != nil {
		return res, err
	}
	status("sent 0x00/0x2b [04 00] (session open)")

	// Scheduled sends before pairing.
	pairAt := timer(t.PairDelay)
	retryIdx := 0
	var retryAt <-chan time.Time
	pairDeadline := timer(t.PairTimeout)
	var approvalDeadline <-chan time.Time
	pairReplied := false

	// After pairing.
	var wakeAt, ssidAt, passAt, credsDeadline, keepTick <-chan time.Time
	var keepTicker *time.Ticker
	defer func() {
		if keepTicker != nil {
			keepTicker.Stop()
		}
	}()
	retriedQueries := false

	paired := func(how PairState) {
		if res.Pair != PairNone {
			return
		}
		res.Pair = how
		status("paired (%s) after %.1fs", how, time.Since(t0).Seconds())
		pairDeadline, approvalDeadline, retryAt = nil, nil, nil
		wakeAt, ssidAt, passAt = timer(t.WakeDelay), timer(t.SSIDDelay), timer(t.PassDelay)
		credsDeadline = timer(t.CredsWait)
		if o.Keepalive {
			keepTicker = time.NewTicker(t.Keepalive)
			keepTick = keepTicker.C
		}
	}
	send := func(f duml.Frame, what string) error {
		if err := c.Send(f); err != nil {
			return fmt.Errorf("send %s: %w", what, err)
		}
		status("sent %s %s", f.Cmd(), what)
		return nil
	}

	for {
		if res.Pair != PairNone && res.SSID != "" && res.Password != "" {
			return res, nil
		}
		select {
		case <-ctx.Done():
			return res, ctx.Err()
		case <-c.Gone():
			return res, ErrLinkLost

		case <-pairAt:
			pairAt = nil
			if err := send(pairFrame, "SetPairingPIN"); err != nil {
				return res, err
			}
			if len(t.PairRetries) > 0 {
				retryAt = timer(t.PairRetries[0] - t.PairDelay)
			}
		case <-retryAt:
			retryAt = nil
			if pairReplied || res.Pair != PairNone {
				break
			}
			status("no pairing reply yet, re-sending SetPairingPIN (same identifier)")
			if err := c.Send(pairFrame); err != nil {
				return res, err
			}
			retryIdx++
			if retryIdx < len(t.PairRetries) {
				retryAt = timer(t.PairRetries[retryIdx] - t.PairRetries[retryIdx-1])
			}
		case <-pairDeadline:
			if !pairReplied {
				return res, ErrNoPairReply
			}
			pairDeadline = nil
		case <-approvalDeadline:
			return res, ErrApprovalWait

		case <-wakeAt:
			wakeAt = nil
			if err := send(Wake5310(), "(wake)"); err != nil {
				return res, err
			}
		case <-ssidAt:
			ssidAt = nil
			if err := send(WiFiQuery(0x07, SeqGetSSID), "(get SSID)"); err != nil {
				return res, err
			}
		case <-passAt:
			passAt = nil
			if err := send(WiFiQuery(0x0E, SeqGetPass), "(get password)"); err != nil {
				return res, err
			}
		case <-keepTick:
			if err := c.Send(Keepalive()); err != nil {
				return res, err
			}
		case <-credsDeadline:
			if retriedQueries {
				return res, ErrNoCreds
			}
			retriedQueries = true
			status("credentials incomplete after %s, asking once more", t.CredsWait)
			if res.SSID == "" {
				if err := send(WiFiQuery(0x07, SeqGetSSID), "(get SSID, retry)"); err != nil {
					return res, err
				}
			}
			if res.Password == "" {
				if err := send(WiFiQuery(0x0E, SeqGetPass), "(get password, retry)"); err != nil {
					return res, err
				}
			}
			credsDeadline = timer(t.QueryRetry)

		case in := <-c.Recv():
			f := in.Frame
			switch {
			// 0x07/0x45 reply [00][status]: MainActivity.kt:2252-2273, OsmoCommands.kt:17-24.
			case f.CmdSet == 0x07 && f.CmdID == 0x45 && f.Flags&0x80 != 0:
				pairReplied = true
				retryAt = nil
				st := -1
				if len(f.Payload) >= 2 {
					st = int(f.Payload[1])
				}
				switch st {
				case 0x01:
					paired(PairAlready)
				case 0x02:
					if approvalDeadline == nil && res.Pair == PairNone {
						status("camera asks for approval (reply %x)", f.Payload)
						pairDeadline = nil
						approvalDeadline = timer(t.Approval)
						if o.ApprovalNeeded != nil {
							o.ApprovalNeeded()
						}
					}
				default:
					return res, fmt.Errorf("%w: 0x07/0x45 reply %x", ErrPairRejected, f.Payload)
				}
			// Approval arrives as a REQUEST 0x07/0x46 (answered by the pump). MainActivity.kt:2236-2243.
			case f.CmdSet == 0x07 && f.CmdID == 0x46 && f.Flags == duml.FlagRequest:
				status("approval received (0x07/0x46 %x)", f.Payload)
				paired(PairApproved)
			// 0x53/0x10 reply, expect 01 00 00 00. OsmoCommands.kt:93-96.
			case f.CmdSet == 0x53 && f.CmdID == 0x10 && f.Flags&0x80 != 0:
				res.WakeReply = f.Payload
				if len(f.Payload) == 1 && f.Payload[0] == 0xE0 {
					// e0 = not supported (MP:756-763). Seen on the user's A5P (2026-12-08) and
					// documented for the Pocket 3, whose AP still comes up via 0x00/0x2b (MP:130).
					status("wake reply e0 (not supported on this model; the AP comes up via the session anyway, MP:130)")
				} else {
					status("wake reply %x", f.Payload)
				}
			// [status][PackString] replies. MainActivity.kt:1273-1278, 2276-2290.
			case f.CmdSet == 0x07 && f.CmdID == 0x07 && f.Flags&0x80 != 0:
				if s, ok := statusPackString(f.Payload); ok && s != "" {
					res.SSID = s
					status("SSID %q", s)
				}
			case f.CmdSet == 0x07 && f.CmdID == 0x0E && f.Flags&0x80 != 0:
				if s, ok := statusPackString(f.Payload); ok && s != "" {
					res.Password = s
					status("password received (%d chars)", len(s)) // never the value
				}
			}
		}
	}
}

// statusPackString parses [status:u8][len:u8][ascii]. MainActivity.kt:1273-1278.
func statusPackString(p []byte) (string, bool) {
	if len(p) < 2 {
		return "", false
	}
	s, _, err := duml.ReadPackString(p[1:])
	return s, err == nil
}

// StartKeepalive sends 0x00/0x2b [01 01] every period until ctx ends (only with
// --keepalive; the reference never starts it, docs §9.2).
func StartKeepalive(ctx context.Context, c Conn, period time.Duration) {
	go func() {
		t := time.NewTicker(period)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-c.Gone():
				return
			case <-t.C:
				if err := c.Send(Keepalive()); err != nil {
					return
				}
			}
		}
	}()
}
