package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"osmo-sync/internal/ble"
	"osmo-sync/internal/config"
	"osmo-sync/internal/datalink"
	"osmo-sync/internal/debuglog"
	"osmo-sync/internal/wifi"
)

// withCamera runs fn with a registered datalink session in playback mode:
// BLE wake (and credentials) → join the camera Wi-Fi → datalink → registration →
// playback. Everything is undone afterwards, including on Ctrl-C: leave playback,
// close the socket, drop BLE, put the Mac back on its previous Wi-Fi.
func withCamera(ctx context.Context, g *globals, log *debuglog.Logger, fn func(ctx context.Context, s *datalink.Session) error) (err error) {
	say := func(format string, a ...any) { fmt.Printf("  "+format+"\n", a...) }
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	cam, err := findCamera(ctx, g.camera, 10*time.Second, log)
	if err != nil {
		return err
	}

	// 1. BLE: pair (silently, if already approved), wake, credentials.
	ident, label := identifier(g, cfg)
	link, err := ble.Connect(ctx, cam, ble.Options{Policy: g.policy(), Log: log, AutoReply: true, Status: say})
	if err != nil {
		return err
	}
	// The BLE link stays up for the whole session, answering the camera's requests,
	// as the reference's phone does. A drop after the Wi-Fi handoff is normal
	// ($SRC/ui/MainActivity.kt:2340) and not an error.
	defer link.Close()
	fmt.Printf("waking the camera over BLE (%s)...\n", label)
	res, err := ble.Wake(ctx, link, ble.WakeOptions{
		Identifier: ident, Keepalive: g.keepalive, Log: log, Status: say,
		ApprovalNeeded: func() {
			fmt.Print("\n  >>> Confirm the pairing request on the camera screen (waiting up to 90 s) <<<\n\n")
		},
	})
	saved := cfg.Camera(cam.ID())
	switch {
	case err == nil:
		saveCamera(cfg, cam, ident, res)
		if err := cfg.Save(); err != nil {
			return err
		}
	case errors.Is(err, ble.ErrNoCreds) && saved.SSID != "" && saved.Password != "":
		say("no credentials over BLE; using the saved ones")
		res.SSID, res.Password = saved.SSID, saved.Password
	default:
		return err
	}
	if g.keepalive {
		kctx, stop := context.WithCancel(ctx)
		defer stop()
		ble.StartKeepalive(kctx, link, time.Second)
	}

	// 2. Wi-Fi.
	mac := &wifi.Mac{Log: log}
	iface, err := mac.Interface(ctx)
	if err != nil {
		return err
	}
	snap, err := mac.Take(ctx, iface)
	if err != nil {
		return err
	}
	fmt.Printf("joining the camera's Wi-Fi %q on %s...\n", res.SSID, iface)
	addr, err := mac.Join(ctx, snap, res.SSID, res.Password, g.wifiTimeout, say)
	defer func() {
		fmt.Println("restoring Wi-Fi...")
		if rerr := mac.Restore(snap, res.SSID, g.homeWiFi, say); rerr != nil {
			fmt.Fprintf(os.Stderr, "warning: %v\n", rerr)
			if err == nil {
				err = rerr
			}
		}
	}()
	if err != nil {
		return err
	}
	say("on the camera network as %s", addr)

	// 3. Datalink.
	fmt.Println("opening the datalink...")
	opts := datalink.Options{LocalIP: addr, Policy: g.policy(), Log: log, Say: say, SyncTime: g.syncTime}
	s, err := datalink.Open(ctx, opts)
	if err != nil {
		return err
	}
	answered, err := s.Register()
	if err == nil && !answered {
		// A session the camera does not answer stays deaf (DumlTransport.kt:17-20); a fresh
		// one, with a new session id and base, is the reference's recovery (DumlSession.kt:145-148).
		say("the camera did not answer register: opening a fresh datalink session")
		s.T.Close()
		if s, err = datalink.Open(ctx, opts); err != nil {
			return err
		}
		answered, err = s.Register()
		if err == nil && !answered {
			say("WARNING: the camera still does not answer; carrying on")
		}
	}
	defer s.Close()
	if err != nil {
		return err
	}
	if g.syncTime {
		if err := s.SyncTime(time.Now(), localZoneName()); err != nil {
			return err
		}
	}
	held, err := s.EnterPlayback(ctx)
	if err != nil {
		return err
	}
	if !held {
		say("WARNING: the camera did not confirm playback mode; listing may be incomplete")
	}
	return fn(ctx, s)
}

// localZoneName is the IANA name of this Mac's zone, from the /etc/localtime link.
func localZoneName() string {
	if p, err := os.Readlink("/etc/localtime"); err == nil {
		if i := strings.Index(p, "zoneinfo/"); i >= 0 {
			return p[i+len("zoneinfo/"):]
		}
	}
	return time.Local.String()
}
