package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"time"

	"osmo-sync/internal/ble"
	"osmo-sync/internal/config"
	"osmo-sync/internal/debuglog"
)

func init() {
	var scanFor time.Duration
	commands = append(commands, &command{
		name:    "pair",
		summary: "pair with the camera (confirm on its screen the first time) and save its Wi-Fi credentials",
		setup: func(fs *flag.FlagSet) {
			fs.DurationVar(&scanFor, "timeout", 10*time.Second, "how long to scan for the camera")
		},
		run: func(ctx context.Context, g *globals, log *debuglog.Logger, _ []string) error {
			cfg, err := config.Load()
			if err != nil {
				return err
			}
			cam, err := findCamera(ctx, g.camera, scanFor, log)
			if err != nil {
				return err
			}
			res, ident, err := wakeCamera(ctx, g, log, cfg, cam)
			if err != nil {
				return err
			}
			fmt.Printf("paired: %s\n", res.Pair)
			fmt.Printf("Wi-Fi:  %s (password: %d chars)\n", res.SSID, len(res.Password))
			saveCamera(cfg, cam, ident, res)
			if err := cfg.Save(); err != nil {
				return err
			}
			fmt.Printf("saved to %s\n", cfg.Path())
			return nil
		},
	})
}

// identifier picks the pairing identity: our own, or the shared one with --shared-identifier.
func identifier(g *globals, cfg *config.Config) (id, label string) {
	if g.sharedIdentifier {
		return config.SharedIdentifier, "shared identifier"
	}
	return cfg.Identifier, "own identifier"
}

// wakeCamera connects over BLE, pairs, wakes the camera and reads its Wi-Fi
// credentials. The BLE link is closed before returning.
func wakeCamera(ctx context.Context, g *globals, log *debuglog.Logger, cfg *config.Config, cam ble.Found) (ble.WakeResult, string, error) {
	ident, label := identifier(g, cfg)
	log.Eventf("pairing identifier: %s (%s…)", label, ident[:8])
	say := func(format string, a ...any) { fmt.Printf("  "+format+"\n", a...) }
	link, err := ble.Connect(ctx, cam, ble.Options{Policy: g.policy(), Log: log, AutoReply: true, Status: say})
	if err != nil {
		return ble.WakeResult{}, ident, err
	}
	defer link.Close()
	fmt.Printf("pairing with the %s...\n", label)
	res, err := ble.Wake(ctx, link, ble.WakeOptions{
		Identifier: ident,
		Keepalive:  g.keepalive,
		Log:        log,
		Status:     say,
		ApprovalNeeded: func() {
			fmt.Println()
			fmt.Println("  >>> Confirm the pairing request on the camera screen (waiting up to 90 s) <<<")
			fmt.Println()
		},
	})
	switch {
	case errors.Is(err, ble.ErrNoPairReply) && !g.sharedIdentifier:
		err = fmt.Errorf("%w; try again, or with --shared-identifier", err)
	case errors.Is(err, ble.ErrNoCreds) && res.Pair != ble.PairNone:
		// Paired but no credentials: remember the pairing anyway.
		saveCamera(cfg, cam, ident, res)
		_ = cfg.Save()
	}
	return res, ident, err
}

func saveCamera(cfg *config.Config, cam ble.Found, ident string, res ble.WakeResult) {
	c := cfg.Camera(cam.ID())
	c.Name = cam.Name
	c.Identifier = ident
	if res.Pair != ble.PairNone {
		c.PairedAt = time.Now()
	}
	if res.SSID != "" {
		c.SSID = res.SSID
	}
	if res.Password != "" {
		c.Password = res.Password
	}
}
