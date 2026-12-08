package main

import (
	"context"
	"flag"
	"fmt"
	"time"

	"osmo-sync/internal/datalink"
	"osmo-sync/internal/debuglog"
	"osmo-sync/internal/duml"
)

func init() {
	var hold time.Duration
	commands = append(commands, &command{
		name:    "session",
		summary: "diagnostics: wake, join the camera Wi-Fi, open the datalink, hold playback mode, then undo it all",
		setup: func(fs *flag.FlagSet) {
			fs.DurationVar(&hold, "hold", 15*time.Second, "how long to hold playback mode")
		},
		run: func(ctx context.Context, g *globals, log *debuglog.Logger, _ []string) error {
			return withCamera(ctx, g, log, func(ctx context.Context, s *datalink.Session) error {
				fmt.Printf("holding playback mode for %s...\n", hold)
				end := time.Now().Add(hold)
				return s.Hold(ctx, func(tick int, _ []datalink.Datagram) ([]duml.Frame, bool) {
					if tick%10 == 0 {
						st := s.Status
						pb := "unknown"
						if st.Playback != nil {
							pb = fmt.Sprint(*st.Playback)
						}
						bat := ""
						if st.HaveBattery {
							bat = ", " + st.Battery.String()
						}
						fmt.Printf("  status: playback=%s, storage %d / %d MiB free%s\n", pb, st.StorageFree, st.StorageTotal, bat)
					}
					return nil, time.Now().After(end)
				})
			})
		},
	})
}
