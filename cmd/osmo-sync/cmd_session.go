package main

import (
	"context"
	"flag"
	"fmt"
	"time"
)

func init() {
	var hold time.Duration
	commands = append(commands, &command{
		name:    "session",
		summary: "diagnostics: wake, join the camera Wi-Fi, open the datalink, hold playback mode, then undo it all",
		setup: func(fs *flag.FlagSet) {
			fs.DurationVar(&hold, "hold", 15*time.Second, "how long to hold playback mode")
		},
		run: func(ctx context.Context, a *app, _ []string) (err error) {
			c, err := a.client(0)
			if err != nil {
				return err
			}
			if err := c.Connect(ctx); err != nil {
				return err
			}
			defer func() {
				if rerr := c.Disconnect(); rerr != nil && err == nil {
					err = rerr
				}
			}()
			a.say("holding playback mode for %s...", hold)
			end := time.After(hold)
			tick := time.NewTicker(5 * time.Second) // about every 10 hold-loop ticks
			defer tick.Stop()
			for {
				if st, ok := c.SessionStatus(); ok {
					a.result("session", st)
					pb := "unknown"
					if st.PlaybackKnown {
						pb = fmt.Sprint(st.Playback)
					}
					bat := ""
					if st.Battery != nil {
						bat = ", " + st.Battery.String()
					}
					a.say("  status: playback=%s, storage %d / %d MiB free%s", pb, st.StorageFree>>20, st.StorageTotal>>20, bat)
				}
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-end:
					return nil
				case <-tick.C:
				}
			}
		},
	})
}
