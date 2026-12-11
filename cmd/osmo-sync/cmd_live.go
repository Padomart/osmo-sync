package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/Padomart/osmo-sync/pkg/osmo"
)

// liveHelp lists the commands live reads from stdin.
const liveHelp = "record start|stop, photo, shutter, mode <name>, stop"

// dataFlagSet: --out is given, so video does not go to stdout.
func dataFlagSet(fs *flag.FlagSet) bool {
	set := false
	fs.Visit(func(f *flag.Flag) { set = set || f.Name == "out" && f.Value.String() != "-" })
	return set
}

func init() {
	var (
		liveScan time.Duration
		liveMax  time.Duration
		liveOut  string
	)
	commands = append(commands, &command{
		name:    "live",
		summary: "live view: the camera's preview as H.264 on stdout (pipe it into a player); commands on stdin: " + liveHelp,
		data:    true,
		setup: func(fs *flag.FlagSet) {
			fs.DurationVar(&liveScan, "timeout", 15*time.Second, "how long to look for the camera")
			fs.DurationVar(&liveMax, "max", osmo.DefaultLiveMax, "end the live view after this long")
			fs.StringVar(&liveOut, "out", "-", "write the H.264 stream to this file instead of stdout")
		},
		run: func(ctx context.Context, a *app, args []string) error {
			if len(args) != 0 {
				return errors.New("live takes no arguments; commands come on stdin: " + liveHelp)
			}
			return runLive(ctx, a, liveScan, liveMax, liveOut)
		},
	})
}

func runLive(ctx context.Context, a *app, scan, max time.Duration, out string) error {
	w := a.stdout
	if out != "-" {
		f, err := os.OpenFile(out, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
		if err != nil {
			return err
		}
		defer f.Close()
		w = f
	}
	// A player that quits closes the pipe: a write error, not SIGPIPE, so that
	// the live view still ends properly and Wi-Fi is restored.
	signal.Ignore(syscall.SIGPIPE)
	defer signal.Reset(syscall.SIGPIPE)

	c, err := a.client(scan)
	if err != nil {
		return err
	}
	a.out.live = true
	// Someone reads the stream: the player decides when it is over, not the
	// idle timer. The live view still ends after --max.
	v, err := c.StartLiveView(ctx, osmo.LiveViewOptions{IdleTimeout: max, MaxDuration: max})
	if err != nil {
		return err
	}
	if out == "-" {
		a.say("live view: H.264 on stdout; this computer has no internet until it ends")
	} else {
		a.say("live view: H.264 to %s; this computer has no internet until it ends", out)
	}
	if a.stdinTTY {
		a.say("type a command and Enter: %s; or press Ctrl-C", liveHelp)
	}

	lines := make(chan string)
	go func() { // never touches a.events: it may outlive the command, blocked on stdin
		if a.stdin == nil {
			return
		}
		sc := bufio.NewScanner(a.stdin)
		for sc.Scan() {
			select {
			case lines <- sc.Text():
			case <-v.Done():
				return
			}
		}
	}()
	worked := make(chan struct{})
	go func() {
		defer close(worked)
		// The commands check the camera's status: wait for the first one.
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			if _, ok := v.Status(); ok || v.Reason() != "" {
				break
			}
		}
		for {
			select {
			case l := <-lines:
				liveCommand(ctx, a, v, l)
			case <-v.Done():
				return
			}
		}
	}()

	// The writer may block on a player that stopped reading without closing the
	// pipe; then the live view still ends (--max, Ctrl-C) and the command returns
	// without it.
	written := make(chan struct{})
	go func() {
		defer close(written)
		var writeErr error
		for f := range v.Frames() {
			if writeErr != nil {
				continue // until Stop closes Frames
			}
			if _, err := w.Write(f.AU); err != nil {
				writeErr = err
				a.say("the video output closed (%v); ending the live view", err)
				go v.Stop()
				continue
			}
			v.Touch()
		}
	}()
	<-v.Done()
	<-worked
	select {
	case <-written:
	case <-time.After(2 * time.Second):
		a.say("the video output is not reading; leaving it")
	}
	st := v.Stats()
	a.result("live", map[string]any{"reason": v.Reason(), "frames": st.Frames, "dropped": st.Dropped, "lost": st.Lost})
	if s, ok := v.Status(); ok && s.Recording {
		a.say("%s", keepsRecording)
	}
	switch v.Reason() {
	case osmo.EndUser, osmo.EndCanceled, osmo.EndIdle, osmo.EndMaxDuration:
		return nil
	}
	return v.Err()
}

// liveCommand runs one line from stdin on the live view (not through the Client,
// which would fall back to Bluetooth once the live view has ended).
func liveCommand(ctx context.Context, a *app, v *osmo.LiveView, line string) {
	f := strings.Fields(strings.ToLower(line))
	if len(f) == 0 {
		return
	}
	var (
		st  osmo.CameraStatus
		err error
		did string
	)
	switch {
	case f[0] == "stop" && len(f) == 1, f[0] == "quit" && len(f) == 1:
		v.Stop()
		return
	case f[0] == "record" && len(f) == 2 && (f[1] == "start" || f[1] == "stop"):
		action := osmo.RecordStart
		if f[1] == "stop" {
			action = osmo.RecordStop
		}
		st, err = v.Record(ctx, action)
		did = map[osmo.RecordAction]string{osmo.RecordStart: "recording", osmo.RecordStop: "stopped"}[action]
	case f[0] == "photo" && len(f) == 1:
		st, err = v.Photo(ctx)
		did = "photo taken"
	case f[0] == "shutter" && len(f) == 1:
		var act osmo.ShutterAction
		act, st, err = v.Shutter(ctx)
		did = act.String()
	case f[0] == "mode" && len(f) == 2:
		mode, perr := osmo.ParseMode(f[1])
		if perr != nil || !switchable(mode, osmo.LiveViewModes()) {
			names := []string{}
			for _, m := range osmo.LiveViewModes() {
				names = append(names, m.String())
			}
			a.say("  cannot select mode %q during live view; it can select: %s", f[1], strings.Join(names, ", "))
			return
		}
		st, err = v.SetMode(ctx, mode)
		did = "mode"
	default:
		a.say("  unknown command %q; commands: %s", line, liveHelp)
		return
	}
	if err != nil {
		a.say("  %s: %v", f[0], err) // the error event went out already with --json
		return
	}
	a.result("live_"+f[0], st)
	a.say("  %s: %s", did, st.Summary())
}
