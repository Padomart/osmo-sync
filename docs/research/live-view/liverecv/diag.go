package main

// The --ble-diag run (LIVE_VIEW.md, "Control during live view", run 2): why a second
// Bluetooth connection timed out during the Wi-Fi session. It sends the camera no
// frame of any protocol: it scans (listening for advertisements), and makes one plain
// GATT connection that only discovers the fff0 service and disconnects, with no
// write at all (not even the notification descriptors).

import (
	"context"
	"fmt"
	"time"

	"tinygo.org/x/bluetooth"

	"github.com/Padomart/osmo-sync/internal/ble"
)

// scanFor listens for d and reports how often the camera advertised, its signal and
// its manufacturer data.
func (e *experiment) scanFor(name string, d time.Duration, want ble.Found) (ble.Found, bool) {
	e.rec.mark(name)
	adverts := 0
	cams, others, err := ble.Scan(e.ctx, d, e.t.log, func(f ble.Found) bool {
		if f.ID() == want.ID() {
			adverts++
		}
		return false
	})
	if err != nil {
		e.result("%s: scan error: %v", name, err)
		return ble.Found{}, false
	}
	for _, f := range cams {
		if f.ID() == want.ID() {
			same := "same as at the start"
			if f.Mfr != want.Mfr {
				same = fmt.Sprintf("CHANGED from the start [%s]", want.Mfr)
			}
			e.result("%s: camera SEEN, %d advertisements in %s, RSSI %d, name %q, manufacturer data [%s] %s",
				name, adverts, d, f.RSSI, f.Name, f.Mfr, same)
			return f, true
		}
	}
	e.result("%s: camera NOT seen in %s (%d camera(s) of any kind, %d other device(s))", name, d, len(cams), others)
	return ble.Found{}, false
}

// gattOnly connects, discovers fff0 and disconnects. Nothing is written.
func (e *experiment) gattOnly(name string, f ble.Found) {
	e.rec.mark(name)
	if err := ble.Enable(); err != nil {
		e.result("%s: %v", name, err)
		return
	}
	t0 := time.Now()
	dev, err := bluetooth.DefaultAdapter.Connect(f.Address, bluetooth.ConnectionParams{
		ConnectionTimeout: bluetooth.NewDuration(15 * time.Second),
	})
	if err != nil {
		e.result("%s: connect FAILED after %s: %v", name, time.Since(t0).Round(time.Millisecond), err)
		return
	}
	took := time.Since(t0).Round(time.Millisecond)
	svcs, err := dev.DiscoverServices([]bluetooth.UUID{ble.ServiceFFF0})
	switch {
	case err != nil:
		e.result("%s: connected in %s; service discovery FAILED: %v", name, took, err)
	default:
		e.result("%s: connected in %s; fff0 found (%d service(s))", name, took, len(svcs))
	}
	dev.Disconnect()
	e.wait(2*time.Second, nil)
}

// runBLEDiag is the script of run 2.
func runBLEDiag(ctx context.Context, t *transport, rec *recorder, stepDur time.Duration) []string {
	e := &experiment{ctx: ctx, t: t, rec: rec}
	fail := func(err error) []string {
		e.result("STOPPED: %v", err)
		return e.steps
	}
	start := t.found()
	e.result("at the start: camera %q, manufacturer data [%s]", start.Name, start.Mfr)
	if err := e.phase("preview-before", stepDur); err != nil {
		return fail(err)
	}
	// While the wake's DUML link is still connected.
	e.scanFor("scan-connected", 5*time.Second, start)
	if _, err := e.wait(0, nil); err != nil {
		return fail(err)
	}

	e.rec.mark("ble-handoff")
	t.closeWake()
	e.result("DUML Bluetooth link closed (the datalink keeps running)")
	if _, err := e.wait(time.Second, nil); err != nil {
		return fail(err)
	}

	fresh, seen := e.scanFor("scan-after-handoff", stepDur, start)
	if _, err := e.wait(0, nil); err != nil {
		return fail(err)
	}
	if !seen {
		fresh = start // try anyway, with the identifier from the start
	}
	e.gattOnly("gatt-connect", fresh)
	if _, err := e.wait(0, nil); err != nil {
		return fail(err)
	}

	if err := e.phase("preview-after", stepDur); err != nil {
		return fail(err)
	}
	e.rec.mark("done")
	e.result("diagnostic complete")
	return e.steps
}
