package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"strings"
	"time"

	"github.com/Padomart/osmo-sync/pkg/osmo"
)

// keepsRecording is printed whenever a recording is running when osmo-sync exits.
const keepsRecording = "The camera keeps recording after osmo-sync exits: stop it with `osmo-sync record stop` or on the camera."

func init() {
	var ctlScan time.Duration
	scanFlag := func(fs *flag.FlagSet) {
		fs.DurationVar(&ctlScan, "timeout", 15*time.Second, "how long to look for the camera")
	}
	commands = append(commands, &command{
		name:    "record",
		summary: "start or stop a recording over Bluetooth: record start|stop (changes the camera's state)",
		setup:   scanFlag,
		run: func(ctx context.Context, a *app, args []string) error {
			if len(args) != 1 || args[0] != "start" && args[0] != "stop" {
				return errors.New("usage: osmo-sync record start|stop")
			}
			action := osmo.RecordStart
			if args[0] == "stop" {
				action = osmo.RecordStop
			}
			c, err := a.client(ctlScan)
			if err != nil {
				return err
			}
			a.out.control = true
			st, err := c.Record(ctx, action)
			if st.Recording {
				defer a.say("%s", keepsRecording)
			}
			if err != nil {
				return err
			}
			a.result("record", st)
			if action == osmo.RecordStart {
				a.say("recording (%s): %s", osmo.Clock(st.RecordTime), st.Summary())
			} else {
				a.say("stopped: %s", st.Summary())
			}
			return nil
		},
	})
	commands = append(commands, &command{
		name:    "photo",
		summary: "take a photo over Bluetooth, in photo mode only (changes the camera's state)",
		setup:   scanFlag,
		run: func(ctx context.Context, a *app, args []string) error {
			if len(args) != 0 {
				return errors.New("photo takes no arguments")
			}
			c, err := a.client(ctlScan)
			if err != nil {
				return err
			}
			a.out.control = true
			st, err := c.Photo(ctx)
			if err != nil {
				return err
			}
			a.result("photo", st)
			a.say("photo taken: %s", st.Summary())
			return nil
		},
	})
	commands = append(commands, &command{
		name:    "shutter",
		summary: "press the shutter over Bluetooth: a photo in photo mode, else start or stop a recording (changes the camera's state)",
		setup:   scanFlag,
		run: func(ctx context.Context, a *app, args []string) error {
			if len(args) != 0 {
				return errors.New("shutter takes no arguments")
			}
			c, err := a.client(ctlScan)
			if err != nil {
				return err
			}
			a.out.control = true
			act, st, err := c.Shutter(ctx)
			if st.Recording {
				defer a.say("%s", keepsRecording)
			}
			if err != nil {
				return err
			}
			a.result("shutter", map[string]any{"action": act, "status": st})
			switch act {
			case osmo.ShutterTakePhoto:
				a.say("photo taken: %s", st.Summary())
			case osmo.ShutterStartRecording:
				a.say("recording (%s): %s", osmo.Clock(st.RecordTime), st.Summary())
			default:
				a.say("stopped: %s", st.Summary())
			}
			return nil
		},
	})
	var list bool
	commands = append(commands, &command{
		name:    "mode",
		summary: "switch the shooting mode over Bluetooth: mode <name>, mode --list (changes the camera's state)",
		setup: func(fs *flag.FlagSet) {
			scanFlag(fs)
			fs.BoolVar(&list, "list", false, "list the modes osmo-sync can select; no camera needed")
		},
		run: func(ctx context.Context, a *app, args []string) error {
			modes := osmo.SwitchableModes()
			if list {
				names := make([]string, len(modes))
				for i, m := range modes {
					names[i] = m.String()
					a.say("%s", m)
				}
				a.result("mode", map[string]any{"modes": names})
				return nil
			}
			if len(args) != 1 {
				return errors.New("usage: osmo-sync mode <name> (osmo-sync mode --list for the names)")
			}
			mode, err := osmo.ParseMode(args[0])
			if err != nil || !switchable(mode, modes) {
				names := make([]string, len(modes))
				for i, m := range modes {
					names[i] = m.String()
				}
				return fmt.Errorf("osmo-sync cannot select mode %q; it can select: %s", args[0], strings.Join(names, ", "))
			}
			c, err := a.client(ctlScan)
			if err != nil {
				return err
			}
			a.out.control = true
			st, err := c.SetMode(ctx, mode)
			if err != nil {
				return err
			}
			a.result("mode", st)
			a.say("mode: %s", st.Summary())
			return nil
		},
	})
}

func switchable(m osmo.CameraMode, modes []osmo.CameraMode) bool {
	for _, x := range modes {
		if x == m {
			return true
		}
	}
	return false
}
