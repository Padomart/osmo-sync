package ble

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"tinygo.org/x/bluetooth"

	"github.com/Padomart/osmo-sync/internal/debuglog"
	"github.com/Padomart/osmo-sync/internal/duml"
	"github.com/Padomart/osmo-sync/internal/safety"
)

// GATT UUIDs.
var (
	ServiceFFF0 = bluetooth.New16BitUUID(0xFFF0)
	CharFFF4    = bluetooth.New16BitUUID(0xFFF4) // notifications from the camera; also takes the 01 00 arm write
	CharFFF5    = bluetooth.New16BitUUID(0xFFF5) // DUML writes, WRITE_NO_RSP (props 0x36)
)

const (
	// armSettle: "write 01 00 to the fff4 characteristic value … settle ~200 ms".
	armSettle = 200 * time.Millisecond
	// minWriteGap: at least 10 ms between fff5 writes, 100-500 ms is safe.
	minWriteGap = 20 * time.Millisecond
	// longestFrame: SetPairingPIN, 51 bytes.
	longestFrame = 51
)

// armValue is written to the fff4 value (not its CCCD), with response, after the
// CCCDs are on. It is a GATT write, not a DUML frame.
var armValue = []byte{0x01, 0x00}

var adapter = bluetooth.DefaultAdapter

var (
	enableOnce sync.Once
	enableErr  error
)

// Errors from Enable. The returned error keeps the OS's message and matches one of
// these with errors.Is.
var (
	ErrNotAuthorized = errors.New("bluetooth: access not authorized")
	ErrUnavailable   = errors.New("bluetooth: adapter unavailable")
)

// kindError carries a sentinel without changing the message.
type kindError struct{ kind, err error }

func (e kindError) Error() string   { return e.err.Error() }
func (e kindError) Unwrap() []error { return []error{e.kind, e.err} }

// Enable powers up the Bluetooth adapter once per process.
func Enable() error {
	enableOnce.Do(func() {
		err := adapter.Enable()
		switch {
		case err != nil && strings.Contains(err.Error(), "not authorized"):
			enableErr = kindError{ErrNotAuthorized, err}
		case err != nil:
			enableErr = kindError{ErrUnavailable, err}
		}
	})
	return enableErr
}

// Found is one camera seen during a scan.
type Found struct {
	Address bluetooth.Address // on macOS a per-host UUID, elsewhere the MAC address
	Name    string
	RSSI    int
	DJI     bool   // DJI manufacturer company id present
	Mfr     string // "cid=08aa <payload hex>" for the debug log
	Advert  Advert
}

// ID is the stable identifier used on the command line (--camera).
func (f Found) ID() string { return f.Address.String() }

// Scan listens for advertisements for up to d (or until ctx ends, or stop returns
// true for a camera). Only devices that look like cameras are returned or logged;
// everything else is merely counted (never log the neighbours' devices).
func Scan(ctx context.Context, d time.Duration, log *debuglog.Logger, stop func(Found) bool) (cams []Found, others int, err error) {
	if err := Enable(); err != nil {
		return nil, 0, err
	}
	var (
		mu       sync.Mutex
		byID     = map[string]*Found{}
		otherIDs = map[string]bool{}
		stopOnce sync.Once
		done     = make(chan struct{})
	)
	halt := func() { stopOnce.Do(func() { _ = adapter.StopScan() }) }

	scanErr := make(chan error, 1)
	go func() {
		scanErr <- adapter.Scan(func(_ *bluetooth.Adapter, r bluetooth.ScanResult) {
			f := Found{Address: r.Address, Name: r.LocalName(), RSSI: int(r.RSSI)}
			for _, m := range r.ManufacturerData() {
				if IsDJICompany(m.CompanyID) {
					f.DJI = true
					f.Mfr = fmt.Sprintf("cid=%04x %s", m.CompanyID, hex.EncodeToString(m.Data))
					f.Advert = DecodeAdvert(m.Data)
				}
			}
			id := f.ID()
			mu.Lock()
			if !LooksLikeCamera(f.Name, f.DJI) {
				otherIDs[id] = true
				mu.Unlock()
				return
			}
			prev, seen := byID[id]
			if seen {
				// Keep the richest view: a later advert or scan response may add the name or mfr data.
				if f.Name == "" {
					f.Name = prev.Name
				}
				if !f.DJI {
					f.DJI, f.Mfr, f.Advert = prev.DJI, prev.Mfr, prev.Advert
				}
			}
			byID[id] = &f
			mu.Unlock()
			if !seen || f.Name != prev.Name || f.Mfr != prev.Mfr {
				log.Eventf("scan: HIT id=%s name=%q rssi=%d model=%s mfr[%s]", id, f.Name, f.RSSI, f.Advert.ModelName(), f.Mfr)
			}
			if stop != nil && stop(f) {
				halt()
			}
		})
		close(done)
	}()

	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		halt()
	case <-timer.C:
		halt()
	case <-done:
	}
	<-done
	err = <-scanErr

	mu.Lock()
	defer mu.Unlock()
	for _, f := range byID {
		cams = append(cams, *f)
	}
	sort.Slice(cams, func(i, j int) bool { return cams[i].RSSI > cams[j].RSSI })
	for id := range otherIDs {
		if byID[id] == nil { // a camera first seen without its name is still a camera
			others++
		}
	}
	log.Eventf("scan: stopped, %d camera(s), %d other BLE device(s) seen, not logged", len(cams), others)
	return cams, others, err
}

// Inbound is one DUML frame received from the camera.
type Inbound struct {
	At    time.Time
	Char  string // "fff4" or "fff5"
	Frame duml.Frame
}

// Options configure a Link.
type Options struct {
	Policy    safety.Policy
	Log       *debuglog.Logger
	AutoReply bool // answer camera requests (flags 0x40); without it the camera drops us after ~6 s
	// Status receives human-readable progress lines (may be nil).
	Status func(format string, a ...any)
}

// Link is a connected camera with the DUML channel up.
type Link struct {
	opt     Options
	dev     bluetooth.Device
	fff4    bluetooth.DeviceCharacteristic
	fff5    bluetooth.DeviceCharacteristic
	MaxLen  int // the OS's maximum write length for fff5 (ATT MTU − 3)
	Frames  chan Inbound
	raw     chan rawNote
	gone    chan struct{}
	goneErr error
	goneMu  sync.Once

	wmu       sync.Mutex
	lastWrite time.Time

	statsMu  sync.Mutex
	nRx      int
	nReplies int
	nBad     int
}

type rawNote struct {
	at   time.Time
	char string
	b    []byte
}

func (o Options) status(format string, a ...any) {
	o.Log.Eventf(format, a...)
	if o.Status != nil {
		o.Status(format, a...)
	}
}

// gattConn is a connected camera with fff4 and fff5 found and notifications on.
type gattConn struct {
	dev    bluetooth.Device
	fff4   bluetooth.DeviceCharacteristic
	fff5   bluetooth.DeviceCharacteristic
	maxLen int // the OS's maximum write length for fff5 (ATT MTU − 3)
}

// openGATT connects to cam, finds fff4 and fff5 and turns their notifications on:
// connect → discover fff0 → notifications on fff4 and fff5. onGone is called when
// the camera disconnects; notify receives every notification, on the OS's goroutine.
func openGATT(cam Found, opt Options, longest int, onGone func(error), notify func(char string, b []byte)) (*gattConn, error) {
	if err := Enable(); err != nil {
		return nil, err
	}
	adapter.SetConnectionStateHandler(func(d bluetooth.Device, st bluetooth.ConnectionState) {
		if d.Address.String() != cam.ID() || st.Connected {
			return
		}
		onGone(st.Err)
	})

	opt.status("connecting to %s (%s)", cam.Name, cam.ID())
	dev, err := adapter.Connect(cam.Address, bluetooth.ConnectionParams{
		ConnectionTimeout: bluetooth.NewDuration(15 * time.Second),
	})
	if err != nil {
		return nil, fmt.Errorf("connect: %w", err)
	}
	g := &gattConn{dev: dev}
	ok := false
	defer func() {
		if !ok {
			_ = dev.Disconnect()
		}
	}()
	opt.status("connected")

	svcs, err := dev.DiscoverServices([]bluetooth.UUID{ServiceFFF0})
	if err != nil {
		return nil, fmt.Errorf("service fff0 not found: %w", err)
	}
	// Discover all characteristics so the log shows what the camera exposes (the A5P has fff3, fff4, fff5).
	chars, err := svcs[0].DiscoverCharacteristics(nil)
	if err != nil {
		return nil, fmt.Errorf("discover characteristics: %w", err)
	}
	var names []string
	for _, c := range chars {
		names = append(names, shortUUID(c.UUID()))
		switch c.UUID() {
		case CharFFF4:
			g.fff4 = c
		case CharFFF5:
			g.fff5 = c
		}
	}
	opt.status("service fff0: characteristics %s", strings.Join(names, ", "))
	if g.fff4.UUID() != CharFFF4 || g.fff5.UUID() != CharFFF5 {
		return nil, errors.New("fff4/fff5 characteristic missing")
	}

	if mtu, err := g.fff5.GetMTU(); err == nil {
		g.maxLen = int(mtu)
		verdict := "ok"
		if g.maxLen < longest {
			verdict = fmt.Sprintf("TOO SMALL: the longest frame needs %d", longest)
		}
		opt.status("max write length (ATT MTU-3): %d bytes [%s]", g.maxLen, verdict)
	}

	for _, c := range []struct {
		ch   bluetooth.DeviceCharacteristic
		name string
	}{{g.fff4, "fff4"}, {g.fff5, "fff5"}} {
		name := c.name
		if err := c.ch.EnableNotifications(func(buf []byte) {
			notify(name, append([]byte(nil), buf...))
		}); err != nil {
			// A characteristic without a CCCD is skipped; the link may still work.
			if name == "fff4" {
				return nil, fmt.Errorf("enable notifications on fff4: %w", err)
			}
			opt.status("notifications on %s: FAILED (%v), continuing", name, err)
			continue
		}
		opt.status("notifications on %s: enabled", name)
	}
	ok = true
	return g, nil
}

// Connect connects to the camera and brings up the DUML channel: openGATT, then
// write 01 00 to fff4 with response and settle 200 ms.
func Connect(ctx context.Context, cam Found, opt Options) (*Link, error) {
	l := &Link{
		opt:    opt,
		Frames: make(chan Inbound, 256),
		raw:    make(chan rawNote, 256),
		gone:   make(chan struct{}),
	}
	g, err := openGATT(cam, opt, longestFrame, l.markGone, func(name string, b []byte) {
		select {
		case l.raw <- rawNote{time.Now(), name, b}:
		default:
			opt.Log.Eventf("BLE< %s: receive queue full, dropped %d bytes", name, len(b))
		}
	})
	if err != nil {
		return nil, err
	}
	l.dev, l.fff4, l.fff5, l.MaxLen = g.dev, g.fff4, g.fff5, g.maxLen
	go l.pump()

	opt.Log.Bytes("BLE>", "fff4 (GATT write with response, not DUML)", armValue)
	if _, err := l.fff4.Write(armValue); err != nil {
		// Not fatal here: carry on and let the pairing step show whether the link works.
		opt.status("write 01 00 to fff4: FAILED (%v), continuing", err)
	} else {
		opt.status("write 01 00 to fff4: ok")
	}
	select {
	case <-time.After(armSettle):
	case <-ctx.Done():
		l.Close()
		return nil, ctx.Err()
	}
	return l, nil
}

// pump logs every notification, decodes its frames, answers camera requests and
// forwards frames to l.Frames. Runs until the link is gone.
func (l *Link) pump() {
	for {
		select {
		case n := <-l.raw:
			l.opt.Log.Bytes("BLE<", n.char, n.b)
			frames := duml.Scan(n.b)
			if len(frames) == 0 {
				l.statsMu.Lock()
				l.nBad++
				l.statsMu.Unlock()
				l.opt.Log.Eventf("BLE< %s: no valid DUML frame in %d bytes", n.char, len(n.b))
				continue
			}
			for _, f := range frames {
				l.statsMu.Lock()
				l.nRx++
				l.statsMu.Unlock()
				if l.opt.AutoReply && f.Flags == duml.FlagRequest {
					l.reply(f.Frame)
				}
				select {
				case l.Frames <- Inbound{n.at, n.char, f.Frame}:
				default:
					l.opt.Log.Eventf("BLE< frame queue full, dropped %s", f.Cmd())
				}
			}
		case <-l.gone:
			return
		}
	}
}

// AppDeviceInfo is the 62-byte answer to the camera's 0x00/0x81 request:
// 00 "APP" 00×37 02 00×8 02 08 00×10.
func AppDeviceInfo() []byte {
	b := make([]byte, 62)
	copy(b[1:4], "APP")
	b[41], b[50], b[51] = 0x02, 0x02, 0x08
	return b
}

// reply answers a camera request: swapped addresses, same seq, flags 0xC0, payload
// echoed (APP_DEVICE_INFO for 0x00/0x81).
func (l *Link) reply(req duml.Frame) {
	payload := req.Payload
	if req.CmdSet == 0x00 && req.CmdID == 0x81 {
		payload = AppDeviceInfo()
	}
	if err := l.Send(req.Reply(payload)); err != nil {
		l.opt.Log.Eventf("auto-reply to %s failed: %v", req.Cmd(), err)
		return
	}
	l.statsMu.Lock()
	l.nReplies++
	l.statsMu.Unlock()
}

// Send writes one DUML frame to fff5 (write without response), after the safety
// check. Writes are spaced at least minWriteGap apart.
func (l *Link) Send(f duml.Frame) error {
	raw, err := f.Encode()
	if err != nil {
		return err
	}
	if err := l.opt.Policy.CheckRaw(safety.BLE, raw); err != nil {
		l.opt.Log.Eventf("BLOCKED %v", err)
		return err
	}
	if l.MaxLen > 0 && len(raw) > l.MaxLen {
		return fmt.Errorf("frame of %d bytes exceeds max write length %d", len(raw), l.MaxLen)
	}
	select {
	case <-l.gone:
		return errors.New("BLE link is down")
	default:
	}
	l.wmu.Lock()
	defer l.wmu.Unlock()
	if gap := time.Since(l.lastWrite); gap < minWriteGap {
		time.Sleep(minWriteGap - gap)
	}
	l.opt.Log.Bytes("BLE>", "fff5", raw)
	_, err = l.fff5.WriteWithoutResponse(raw)
	l.lastWrite = time.Now()
	return err
}

// Gone is closed when the camera disconnects.
func (l *Link) Gone() <-chan struct{} { return l.gone }

// GoneErr is the disconnect reason, if the OS gave one.
func (l *Link) GoneErr() error { return l.goneErr }

func (l *Link) markGone(err error) {
	l.goneMu.Do(func() {
		l.goneErr = err
		l.opt.Log.Eventf("BLE disconnected (err=%v)", err)
		close(l.gone)
	})
}

// Stats returns received frames, auto-replies sent, and notifications without a valid frame.
func (l *Link) Stats() (rx, replies, bad int) {
	l.statsMu.Lock()
	defer l.statsMu.Unlock()
	return l.nRx, l.nReplies, l.nBad
}

// Close disconnects.
func (l *Link) Close() error {
	l.opt.Log.Eventf("BLE: disconnecting")
	err := l.dev.Disconnect()
	l.markGone(nil)
	return err
}

func shortUUID(u bluetooth.UUID) string {
	s := u.String() // 0000fff4-0000-1000-8000-00805f9b34fb
	if len(s) == 36 && strings.HasSuffix(s, "-0000-1000-8000-00805f9b34fb") && strings.HasPrefix(s, "0000") {
		return s[4:8]
	}
	return s
}
