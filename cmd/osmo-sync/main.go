// Command osmo-sync downloads photos and videos from a DJI Osmo Action 5 Pro over
// Wi-Fi, without DJI Mimo.
//
// Protocol per Osmosis (MIT, Konrad Iturbe), https://github.com/KonradIT/osmosis.
// See THIRD_PARTY_LICENSES.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"osmo-sync/internal/debuglog"
	"osmo-sync/internal/safety"
)

// globals holds flags accepted by every command, before or after its name.
type globals struct {
	debug             bool
	logPath           string
	keepalive         bool
	osmosisIdentifier bool
	syncTime          bool
	camera            string
	homeWiFi          string
	wifiTimeout       time.Duration
}

func (g *globals) register(fs *flag.FlagSet) {
	fs.BoolVar(&g.debug, "debug", g.debug, "write a hex dump of every BLE/UDP frame to a log file")
	fs.StringVar(&g.logPath, "log", g.logPath, "debug log path (implies --debug; default ./osmo-sync-debug-<time>.log)")
	fs.BoolVar(&g.keepalive, "keepalive", g.keepalive, "send the BLE keepalive 0x00/0x2b [01 01] once a second")
	fs.BoolVar(&g.osmosisIdentifier, "osmosis-identifier", g.osmosisIdentifier, "pair with Osmosis' fixed identifier instead of our own")
	fs.BoolVar(&g.syncTime, "sync-time", g.syncTime, "set the camera clock to this Mac's (0x00/0x6A), as Osmosis does")
	fs.StringVar(&g.camera, "camera", g.camera, "camera to use: part of its BLE name, or its ID as printed by scan")
	fs.StringVar(&g.homeWiFi, "home-wifi", g.homeWiFi, "Wi-Fi network to rejoin afterwards (default: let macOS rejoin its usual one)")
	fs.DurationVar(&g.wifiTimeout, "wifi-timeout", def(g.wifiTimeout, 45*time.Second), "how long to keep trying to join the camera's Wi-Fi")
}

func def(v, d time.Duration) time.Duration {
	if v == 0 {
		return d
	}
	return v
}

func (g *globals) policy() safety.Policy {
	return safety.Policy{Keepalive: g.keepalive, SyncTime: g.syncTime}
}

func (g *globals) openLog() (*debuglog.Logger, error) {
	if g.logPath == "" && !g.debug {
		return nil, nil
	}
	path := g.logPath
	if path == "" {
		path = "osmo-sync-debug-" + time.Now().Format("20060102-150405") + ".log"
	}
	l, err := debuglog.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open debug log: %w", err)
	}
	l.Eventf("args: %s", strings.Join(os.Args[1:], " "))
	return l, nil
}

type command struct {
	name, summary string
	run           func(ctx context.Context, g *globals, log *debuglog.Logger, args []string) error
	setup         func(fs *flag.FlagSet) // command-specific flags
}

var commands []*command

func usage() {
	fmt.Fprintf(os.Stderr, "osmo-sync — download media from a DJI Osmo Action 5 Pro over Wi-Fi\n\n")
	fmt.Fprintf(os.Stderr, "usage: osmo-sync [global flags] <command> [flags]\n\ncommands:\n")
	for _, c := range commands {
		fmt.Fprintf(os.Stderr, "  %-8s %s\n", c.name, c.summary)
	}
	fmt.Fprintf(os.Stderr, "\nglobal flags:\n")
	fs := flag.NewFlagSet("", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	(&globals{}).register(fs)
	fs.PrintDefaults()
}

func main() {
	os.Exit(run())
}

func run() int {
	g := &globals{}
	top := flag.NewFlagSet("osmo-sync", flag.ContinueOnError)
	top.Usage = usage
	g.register(top)
	if err := top.Parse(os.Args[1:]); err != nil {
		return 2
	}
	if top.NArg() == 0 {
		usage()
		return 2
	}
	name := top.Arg(0)
	var cmd *command
	for _, c := range commands {
		if c.name == name {
			cmd = c
		}
	}
	if cmd == nil {
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n", name)
		usage()
		return 2
	}
	fs := flag.NewFlagSet("osmo-sync "+name, flag.ContinueOnError)
	g.register(fs)
	if cmd.setup != nil {
		cmd.setup(fs)
	}
	if err := fs.Parse(top.Args()[1:]); err != nil {
		return 2
	}

	log, err := g.openLog()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if log != nil {
		fmt.Fprintf(os.Stderr, "debug log: %s\n", log.Path())
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	err = cmd.run(ctx, g, log, fs.Args())
	if err != nil {
		log.Eventf("error: %v", err)
	}
	if log != nil {
		log.Close()
		fmt.Fprintf(os.Stderr, "debug log: %s\n", log.Path())
	}
	if err != nil {
		if errors.Is(err, context.Canceled) {
			fmt.Fprintln(os.Stderr, "interrupted")
			return 130
		}
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	return 0
}
