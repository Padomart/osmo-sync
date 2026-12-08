package main

import (
	"context"
	"flag"
	"fmt"
	"time"

	"github.com/Padomart/osmo-sync/pkg/osmo"
)

func init() {
	var scanFor time.Duration
	commands = append(commands, &command{
		name:    "scan",
		summary: "list nearby DJI cameras (name, RSSI, model)",
		setup:   func(fs *flag.FlagSet) { fs.DurationVar(&scanFor, "timeout", 8*time.Second, "how long to scan") },
		run: func(ctx context.Context, a *app, _ []string) error {
			c, err := a.client(scanFor)
			if err != nil {
				return err
			}
			res, err := c.Scan(ctx, scanFor)
			if err != nil {
				return err
			}
			a.result("scan", res)
			if len(res.Cameras) == 0 {
				a.say("no DJI camera found (%d other BLE devices seen). Is the camera on and its Bluetooth enabled?", res.Others)
				return ctx.Err()
			}
			a.say("%-24s %5s  %-16s %s", "NAME", "RSSI", "MODEL", "ID")
			for _, cam := range res.Cameras {
				name := cam.Name
				if name == "" {
					name = "(no name)"
				}
				a.say("%-24s %5d  %-16s %s", name, cam.RSSI, cam.Model, cam.ID)
			}
			a.say("(%d other BLE devices seen, not listed)", res.Others)
			return ctx.Err()
		},
	})

	var (
		probeScan, listen time.Duration
		noPing            bool
	)
	commands = append(commands, &command{
		name:    "probe",
		summary: "diagnostics: connect over BLE, subscribe, open a session and print what the camera sends",
		setup: func(fs *flag.FlagSet) {
			fs.DurationVar(&probeScan, "timeout", 10*time.Second, "how long to scan for the camera")
			fs.DurationVar(&listen, "listen", 15*time.Second, "how long to listen after connecting")
			fs.BoolVar(&noPing, "no-ping", false, "do not send 0x00/0x2b [04 00]; only listen")
		},
		run: func(ctx context.Context, a *app, _ []string) error {
			c, err := a.client(probeScan)
			if err != nil {
				return err
			}
			st, err := c.Probe(ctx, osmo.ProbeOptions{Listen: listen, NoPing: noPing})
			if st.Received == 0 && err != nil && ctx.Err() == nil {
				return err
			}
			a.result("probe", st)
			msg := fmt.Sprintf("summary: %d frame(s) received, %d auto-repl(ies) sent, %d notification(s) without a valid frame", st.Received, st.Replies, st.Invalid)
			if st.Pinged {
				// The A5P never answers session-open (2026-12-08); nothing waits for it. Informational.
				msg += fmt.Sprintf(", session-open reply: %v (none expected)", yesNo(st.SessionOpenReply))
			}
			a.say("%s", msg)
			return ctx.Err()
		},
	})
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}
