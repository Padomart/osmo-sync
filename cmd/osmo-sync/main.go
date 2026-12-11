// Command osmo-sync pulls photos and videos from DJI Osmo cameras over Wi-Fi, without
// DJI Mimo. It is a thin front end over package github.com/Padomart/osmo-sync/pkg/osmo.
//
// The wire protocol is described in docs/PROTOCOL.md.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Padomart/osmo-sync/pkg/osmo"
	"github.com/charmbracelet/x/term"
)

// globals holds flags accepted by every command, before or after its name.
type globals struct {
	debug            bool
	logPath          string
	jsonOut          bool
	keepalive        bool
	sharedIdentifier bool
	syncTime         bool
	camera           string
	homeWiFi         string
	wifiTimeout      time.Duration
	demo             bool     // hidden: a simulated camera (see demo.go)
	args             []string // the command line, for the debug log
}

// hiddenFlags are accepted but not listed in the help.
var hiddenFlags = map[string]bool{"demo": true}

func (g *globals) register(fs *flag.FlagSet) {
	fs.BoolVar(&g.debug, "debug", g.debug, "write a hex dump of every BLE/UDP frame to a new log file (see --log)")
	fs.StringVar(&g.logPath, "log", g.logPath, "debug log path (implies --debug; default: a new file in "+logDirHelp()+")")
	fs.BoolVar(&g.jsonOut, "json", g.jsonOut, "print events as newline-delimited JSON (docs/EVENTS.md) instead of text")
	fs.BoolVar(&g.keepalive, "keepalive", g.keepalive, "send the BLE keepalive 0x00/0x2b [01 01] once a second")
	fs.BoolVar(&g.sharedIdentifier, "shared-identifier", g.sharedIdentifier, "pair with the well-known shared identifier instead of this install's own")
	fs.BoolVar(&g.syncTime, "sync-time", g.syncTime, "set the camera clock and time zone to this computer's (0x00/0x6A); off by default")
	fs.StringVar(&g.camera, "camera", g.camera, "camera to use: part of its BLE name, or its ID as printed by scan")
	fs.StringVar(&g.homeWiFi, "home-wifi", g.homeWiFi, "Wi-Fi network to rejoin afterwards (default: the previous one, or the one the OS picks)")
	fs.DurationVar(&g.wifiTimeout, "wifi-timeout", def(g.wifiTimeout, 45*time.Second), "how long to keep trying to join the camera's Wi-Fi")
	fs.BoolVar(&g.demo, "demo", g.demo, "run against a simulated camera, for demos and recordings")
}

// printFlags is fs.PrintDefaults without the hidden flags.
func printFlags(fs *flag.FlagSet) {
	vis := flag.NewFlagSet("", flag.ContinueOnError)
	vis.SetOutput(fs.Output())
	fs.VisitAll(func(f *flag.Flag) {
		if !hiddenFlags[f.Name] {
			vis.Var(f.Value, f.Name, f.Usage)
			vis.Lookup(f.Name).DefValue = f.DefValue
		}
	})
	vis.PrintDefaults()
}

func def(v, d time.Duration) time.Duration {
	if v == 0 {
		return d
	}
	return v
}

// app is what a command runs with.
type app struct {
	g      *globals
	log    *osmo.DebugLog
	events chan osmo.Event
	out    *printer
	// transport replaces the real camera (tests, --demo), configDir the config
	// directory (--demo).
	transport osmo.Transport
	configDir string
	// stdout and stdin, for a command whose data goes to stdout (live); the
	// printer then writes to stderr.
	stdout   io.Writer
	stdin    io.Reader
	stdinTTY bool
}

// client creates a core client wired to the printer; scan sets its scan timeout.
func (a *app) client(scan time.Duration) (*osmo.Client, error) {
	return osmo.New(osmo.Options{
		Camera:           a.g.camera,
		ScanTimeout:      scan,
		WiFiTimeout:      a.g.wifiTimeout,
		HomeWiFi:         a.g.homeWiFi,
		SharedIdentifier: a.g.sharedIdentifier,
		Keepalive:        a.g.keepalive,
		SyncTime:         a.g.syncTime,
		Events:           a.events,
		DebugLog:         a.log,
		Transport:        a.transport,
		ConfigDir:        a.configDir,
	})
}

// cliLine and cliJSON carry the command's own output through the event channel, so
// that one goroutine writes stdout, in order with the core's events.
type cliLine struct{ text string }
type cliJSON struct {
	typ string
	v   any
}

func (cliLine) Type() string   { return "cli_line" }
func (e cliJSON) Type() string { return e.typ }

// say prints a text line (not in --json mode).
func (a *app) say(format string, args ...any) {
	a.events <- cliLine{fmt.Sprintf(format, args...)}
}

// emitJSON writes an object of type typ (only in --json mode).
func (a *app) emitJSON(typ string, v any) {
	a.events <- cliJSON{typ, v}
}

// result reports a command's result: a "result" object with --json, else nothing.
func (a *app) result(command string, v any) {
	a.emitJSON("result", map[string]any{"command": command, "result": v})
}

type command struct {
	name, summary string
	run           func(ctx context.Context, a *app, args []string) error
	setup         func(fs *flag.FlagSet) // command-specific flags
	// plain, instead of run, prints to stdout and needs no camera, log or events.
	plain func(w io.Writer, args []string) error
	// data: the command writes data to stdout; events and messages go to stderr.
	data bool
}

var commands []*command

func usage() {
	fmt.Fprintf(os.Stderr, "osmo-sync — pull photos and videos from DJI Osmo cameras over Wi-Fi, without DJI Mimo\n\n")
	fmt.Fprintf(os.Stderr, "usage: osmo-sync [global flags] <command> [flags]\n")
	fmt.Fprintf(os.Stderr, "       osmo-sync [global flags]    (in a terminal: the interactive UI)\n\ncommands:\n")
	for _, c := range commands {
		fmt.Fprintf(os.Stderr, "  %-9s %s\n", c.name, c.summary)
	}
	fmt.Fprintf(os.Stderr, "\nglobal flags:\n")
	fs := flag.NewFlagSet("", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	(&globals{}).register(fs)
	printFlags(fs)
}

func main() {
	isTTY := func(f *os.File) bool { return term.IsTerminal(f.Fd()) } // not /dev/null, unlike ModeCharDevice
	os.Exit(run(os.Args[1:], env{stdout: os.Stdout, stderr: os.Stderr, stdin: os.Stdin, tty: isTTY(os.Stdout), ttyIn: isTTY(os.Stdin)}))
}

// env is where a command line runs: its output streams, and in tests a fake camera.
type env struct {
	stdout, stderr io.Writer
	stdin          io.Reader
	tty            bool // stdout is a terminal
	ttyIn          bool // stdin is a terminal
	transport      osmo.Transport
	configDir      string  // "" = the user's (set by --demo)
	demoScale      float64 // --demo timing; 0 = real time (tests make it faster)
}

// run executes one command line.
func run(argv []string, e env) int {
	g := &globals{args: argv}
	top := flag.NewFlagSet("osmo-sync", flag.ContinueOnError)
	top.Usage = usage
	g.register(top)
	if err := top.Parse(argv); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if top.NArg() == 0 {
		if e.tty && e.ttyIn && !g.jsonOut {
			if g.demo {
				stop, err := startDemo(&e)
				if err != nil {
					fmt.Fprintf(e.stderr, "error: %v\n", err)
					return 1
				}
				defer stop()
			}
			return runTUI(g, e)
		}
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
		fmt.Fprintf(e.stderr, "unknown command %q\n\n", name)
		usage()
		return 2
	}
	fs := flag.NewFlagSet("osmo-sync "+name, flag.ContinueOnError)
	g.register(fs)
	if cmd.setup != nil {
		cmd.setup(fs)
	}
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "Usage of %s:\n", fs.Name())
		printFlags(fs)
	}
	if err := fs.Parse(top.Args()[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if cmd.plain != nil {
		if err := cmd.plain(e.stdout, fs.Args()); err != nil {
			fmt.Fprintf(e.stderr, "error: %v\n", err)
			return 2
		}
		return 0
	}
	if g.demo {
		set := false
		fs.Visit(func(f *flag.Flag) { set = set || f.Name == "dest" })
		if set {
			fmt.Fprintln(e.stderr, "--dest cannot be used with --demo: the demo downloads into a temporary folder")
			return 2
		}
		stop, err := startDemo(&e)
		if err != nil {
			fmt.Fprintf(e.stderr, "error: %v\n", err)
			return 1
		}
		defer stop()
	}

	var log *osmo.DebugLog
	if g.logPath != "" || g.debug {
		l, err := openLog(g)
		if err != nil {
			fmt.Fprintf(e.stderr, "open debug log: %v\n", err)
			return 1
		}
		log = l
		log.Logf("args: %s", strings.Join(argv, " "))
		fmt.Fprintf(e.stderr, "debug log: %s\n", log.Path())
	}
	a := &app{
		g: g, log: log, events: make(chan osmo.Event, 64), transport: e.transport, configDir: e.configDir,
		out:    &printer{out: e.stdout, errOut: e.stderr, json: g.jsonOut, tty: e.tty},
		stdout: e.stdout, stdin: e.stdin, stdinTTY: e.ttyIn,
	}
	if cmd.data {
		if e.tty && !dataFlagSet(fs) {
			fmt.Fprintf(e.stderr, "osmo-sync %s writes video to stdout: pipe it into a player (osmo-sync %s | ffplay -f h264 -) or pass --out FILE\n", name, name)
			return 2
		}
		a.out.out, a.out.tty = e.stderr, false
	}
	printed := make(chan struct{})
	go func() {
		defer close(printed)
		for e := range a.events {
			a.out.handle(e)
		}
	}()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	err := cmd.run(ctx, a, fs.Args())
	close(a.events)
	<-printed
	a.out.end()
	if err != nil {
		log.Logf("error: %v", err)
	}
	if log != nil {
		log.Close()
		fmt.Fprintf(e.stderr, "debug log: %s\n", log.Path())
	}
	if err == nil {
		return 0
	}
	if g.jsonOut && !a.out.failed {
		a.out.writeJSON("error", osmo.Failure{Op: name, Err: err.Error(), Kind: osmo.ErrorKind(err), Hint: hint(g, err)})
	}
	if errors.Is(err, context.Canceled) {
		fmt.Fprintln(e.stderr, "interrupted")
		return 130
	}
	fmt.Fprintf(e.stderr, "error: %v\n", err)
	if h := hint(g, err); h != "" {
		fmt.Fprintf(e.stderr, "hint: %s\n", h)
	}
	return 1
}

// hint is osmo.Hint, with the flag to use where there is one.
func hint(g *globals, err error) string {
	switch {
	case errors.Is(err, osmo.ErrSeveralCameras):
		return "pick one with --camera NAME|ID (see osmo-sync scan)"
	case errors.Is(err, osmo.ErrNoPairReply) && !g.sharedIdentifier:
		return "try again, or with --shared-identifier"
	case errors.Is(err, osmo.ErrWiFiJoin):
		return "the camera may still be bringing up its access point: try again with a longer --wifi-timeout (e.g. 90s)"
	case errors.Is(err, osmo.ErrNoSyncHistory):
		return "this is the first sync with this camera: pass --since YYYY-MM-DD to start from a date, or --all to take everything on it"
	case errors.Is(err, osmo.ErrWiFiRestore):
		return "pick your network by hand; next time pass --home-wifi"
	}
	return osmo.Hint(err)
}

// openLog opens the debug log: --log as given, else a new one in osmo.LogDir.
func openLog(g *globals) (*osmo.DebugLog, error) {
	if g.logPath != "" {
		return osmo.OpenDebugLog(g.logPath)
	}
	return osmo.NewDebugLog("")
}

// logDirHelp names the log directory for --help.
func logDirHelp() string {
	d, err := osmo.LogDir()
	if err != nil {
		return "<user cache dir>/osmo-sync/logs"
	}
	if h, err := os.UserHomeDir(); err == nil && strings.HasPrefix(d, h+string(os.PathSeparator)) {
		d = "~" + d[len(h):]
	}
	return d + ", the last " + strconv.Itoa(osmo.KeepLogs) + " kept"
}
