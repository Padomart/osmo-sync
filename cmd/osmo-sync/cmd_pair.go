package main

import (
	"context"
	"flag"
	"time"
)

func init() {
	var scanFor time.Duration
	commands = append(commands, &command{
		name:    "pair",
		summary: "pair with the camera (confirm on its screen the first time) and save its Wi-Fi credentials",
		setup: func(fs *flag.FlagSet) {
			fs.DurationVar(&scanFor, "timeout", 10*time.Second, "how long to scan for the camera")
		},
		run: func(ctx context.Context, a *app, _ []string) error {
			c, err := a.client(scanFor)
			if err != nil {
				return err
			}
			res, err := c.Pair(ctx)
			if err != nil {
				return err
			}
			a.result("pair", res)
			a.say("paired: %s", res.State)
			a.say("Wi-Fi:  %s (password: %d chars)", res.SSID, res.PasswordLength)
			a.say("saved to %s", res.ConfigPath)
			return nil
		},
	})
}
