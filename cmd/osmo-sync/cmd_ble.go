package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"strings"
	"time"

	"osmo-sync/internal/ble"
	"osmo-sync/internal/debuglog"
)

func init() {
	var scanFor time.Duration
	commands = append(commands, &command{
		name:    "scan",
		summary: "list nearby DJI cameras (name, RSSI, model)",
		setup:   func(fs *flag.FlagSet) { fs.DurationVar(&scanFor, "timeout", 8*time.Second, "how long to scan") },
		run: func(ctx context.Context, g *globals, log *debuglog.Logger, _ []string) error {
			fmt.Printf("scanning for %s...\n", scanFor)
			cams, others, err := ble.Scan(ctx, scanFor, log, nil)
			if err != nil {
				return err
			}
			if len(cams) == 0 {
				fmt.Printf("no DJI camera found (%d other BLE devices seen). Is the camera on and its Bluetooth enabled?\n", others)
				return ctx.Err()
			}
			fmt.Printf("%-24s %5s  %-16s %s\n", "NAME", "RSSI", "MODEL", "ID")
			for _, c := range cams {
				name := c.Name
				if name == "" {
					name = "(no name)"
				}
				fmt.Printf("%-24s %5d  %-16s %s\n", name, c.RSSI, c.Advert.ModelName(), c.ID())
			}
			fmt.Printf("(%d other BLE devices seen, not listed)\n", others)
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
		run: func(ctx context.Context, g *globals, log *debuglog.Logger, _ []string) error {
			cam, err := findCamera(ctx, g.camera, probeScan, log)
			if err != nil {
				return err
			}
			t0 := time.Now()
			say := func(format string, a ...any) { fmt.Printf("  "+format+"\n", a...) }
			link, err := ble.Connect(ctx, cam, ble.Options{Policy: g.policy(), Log: log, AutoReply: true, Status: say})
			if err != nil {
				return err
			}
			defer link.Close()

			if !noPing {
				f := ble.SessionOpen()
				say("send 0x00/0x2b [04 00] -> 0xF0 (session open, seq %04x)", f.Seq)
				if err := link.Send(f); err != nil {
					return err
				}
			}
			fmt.Printf("listening for %s (Ctrl-C to stop)...\n", listen)
			gotPingReply := false
			deadline := time.After(listen)
		loop:
			for {
				select {
				case in := <-link.Frames:
					fr := in.Frame
					desc := fr.String()
					if debuglog.Secret(fr) {
						desc = fmt.Sprintf("%02x->%02x seq=%04x flags=%02x cmd=%s len=%d payload=<redacted>", fr.Sender, fr.Receiver, fr.Seq, fr.Flags, fr.Cmd(), len(fr.Payload))
					}
					note := ""
					switch {
					case fr.CmdSet == 0x0D && fr.CmdID == 0x02:
						if b, ok := ble.DecodeBattery(fr.Payload); ok {
							note = "  <- " + b.String()
						}
					case fr.Flags == 0x40:
						note = "  <- camera request, auto-replied"
					case fr.CmdSet == 0x00 && fr.CmdID == 0x2B && fr.Seq == ble.SeqSessionPing && fr.Flags&0x80 != 0:
						note = "  <- reply to our session open"
						gotPingReply = true
					}
					fmt.Printf("  %+7.3fs %s  %s%s\n", in.At.Sub(t0).Seconds(), in.Char, desc, note)
				case <-link.Gone():
					fmt.Printf("  camera disconnected (%v)\n", link.GoneErr())
					break loop
				case <-deadline:
					break loop
				case <-ctx.Done():
					break loop
				}
			}
			rx, replies, bad := link.Stats()
			fmt.Printf("summary: %d frame(s) received, %d auto-repl(ies) sent, %d notification(s) without a valid frame", rx, replies, bad)
			if !noPing {
				// The A5P never answers session-open (2026-12-08); nothing waits for it. Informational.
				fmt.Printf(", session-open reply: %v (none expected)", yesNo(gotPingReply))
			}
			fmt.Println()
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

// findCamera scans until it finds the requested camera: --camera (name substring
// or ID prefix) if given, else the first Osmo Action 5 Pro; failing that, the only
// camera seen.
func findCamera(ctx context.Context, want string, d time.Duration, log *debuglog.Logger) (ble.Found, error) {
	match := func(f ble.Found) bool {
		if want != "" {
			w := strings.ToLower(want)
			return strings.Contains(strings.ToLower(f.Name), w) || strings.HasPrefix(strings.ToLower(f.ID()), w)
		}
		return f.Advert.ModelID == ble.ModelAction5Pro
	}
	fmt.Printf("looking for the camera (up to %s)...\n", d)
	cams, others, err := ble.Scan(ctx, d, log, match)
	if err != nil {
		return ble.Found{}, err
	}
	if err := ctx.Err(); err != nil {
		return ble.Found{}, err
	}
	for _, c := range cams {
		if match(c) {
			fmt.Printf("found %s  rssi %d  model %s  id %s\n", c.Name, c.RSSI, c.Advert.ModelName(), c.ID())
			return c, nil
		}
	}
	if want == "" && len(cams) == 1 {
		c := cams[0]
		fmt.Printf("found %s  rssi %d  model %s  id %s (not identified as an Action 5 Pro)\n", c.Name, c.RSSI, c.Advert.ModelName(), c.ID())
		return c, nil
	}
	if len(cams) == 0 {
		return ble.Found{}, fmt.Errorf("no DJI camera found in %s (%d other BLE devices seen); is the camera on and its Bluetooth enabled?", d, others)
	}
	var names []string
	for _, c := range cams {
		names = append(names, fmt.Sprintf("%s (%s)", c.Name, c.ID()))
	}
	return ble.Found{}, errors.New("several cameras found, pick one with --camera: " + strings.Join(names, ", "))
}
