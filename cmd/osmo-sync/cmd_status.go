package main

import (
	"context"
	"flag"
	"time"

	"github.com/Padomart/osmo-sync/pkg/osmo"
)

func init() {
	var (
		statusScan time.Duration
		watch      bool
	)
	commands = append(commands, &command{
		name:    "status",
		summary: "the camera's status over Bluetooth (mode, recording, battery, space); no Wi-Fi",
		setup: func(fs *flag.FlagSet) {
			fs.DurationVar(&statusScan, "timeout", 15*time.Second, "how long to look for the camera")
			fs.BoolVar(&watch, "watch", false, "keep printing the status as it changes, until Ctrl-C")
		},
		run: func(ctx context.Context, a *app, _ []string) error {
			c, err := a.client(statusScan)
			if err != nil {
				return err
			}
			if watch {
				a.out.watch = true
				return c.WatchStatus(ctx)
			}
			st, err := c.Status(ctx)
			if err != nil {
				return err
			}
			a.result("status", st)
			a.say("mode:      %s", st.ModeLabel())
			state := st.State.String()
			if st.Recording {
				state += ", recording " + osmo.Clock(st.RecordTime)
			}
			if st.Asleep {
				state += ", asleep"
			}
			a.say("state:     %s", state)
			a.say("battery:   %d%%", st.Battery)
			a.say("storage:   %d MB free, %s of video or %d photos left", st.StorageFreeMB, osmo.Clock(st.TimeLeft), st.PhotosLeft)
			if st.Overheat > 0 {
				a.say("overheat:  level %d", st.Overheat)
			}
			return nil
		},
	})
}
