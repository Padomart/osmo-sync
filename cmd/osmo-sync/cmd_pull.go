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

// destHelp describes --dest: by default the folder set in the terminal UI.
const destHelp = "destination folder (default: the one set in the terminal UI, else " + osmo.DefaultDest + ")"

func init() {
	var dest, since, dump string
	var withLRF, dryRun bool
	commands = append(commands, &command{
		name:    "pull",
		summary: "download new photos and videos into <dest>/YYYY-MM-DD/",
		setup: func(fs *flag.FlagSet) {
			fs.StringVar(&dest, "dest", "", destHelp)
			fs.BoolVar(&withLRF, "with-lrf", false, "also fetch the .LRF low-res proxy of each video, where the camera has one")
			fs.BoolVar(&dryRun, "dry-run", false, "list what would be downloaded, download nothing")
			fs.StringVar(&since, "since", "", "only files taken on or after this date (YYYY-MM-DD)")
			fs.StringVar(&dump, "dump-manifest", "", "save the raw list frames to this file (see list)")
		},
		run: func(ctx context.Context, a *app, _ []string) error {
			var sinceT time.Time
			if since != "" {
				var err error
				if sinceT, err = time.ParseInLocation("2006-01-02", since, time.Local); err != nil {
					return fmt.Errorf("--since: want YYYY-MM-DD: %w", err)
				}
			}
			f, closeDump, err := dumpTo(a, dump)
			if err != nil {
				return err
			}
			defer closeDump()
			opts := osmo.PullOptions{Dest: dest, Since: sinceT, WithProxies: withLRF, DryRun: dryRun}
			if f != nil {
				opts.Dump = f
			}
			return pullAndReport(ctx, a, opts)
		},
	})

	var syncDest, syncSince string
	var syncLRF, syncAll, syncDry bool
	commands = append(commands, &command{
		name:    "sync",
		summary: "find the camera, pair if needed, download what is new since the last sync, restore Wi-Fi",
		setup: func(fs *flag.FlagSet) {
			fs.StringVar(&syncDest, "dest", "", destHelp)
			fs.StringVar(&syncSince, "since", "", "take files taken on or after this date (YYYY-MM-DD) instead of those new since the last sync")
			fs.BoolVar(&syncAll, "all", false, "take every file on the camera instead of those new since the last sync")
			fs.BoolVar(&syncLRF, "with-lrf", false, "also fetch the .LRF low-res proxy of each video, where the camera has one")
			fs.BoolVar(&syncDry, "dry-run", false, "list what would be downloaded, download nothing, record nothing")
		},
		run: func(ctx context.Context, a *app, _ []string) error {
			opts := osmo.SyncOptions{Dest: syncDest, All: syncAll, WithProxies: syncLRF, DryRun: syncDry}
			if syncSince != "" {
				if syncAll {
					return errors.New("--since and --all exclude each other")
				}
				var err error
				if opts.Since, err = time.ParseInLocation("2006-01-02", syncSince, time.Local); err != nil {
					return fmt.Errorf("--since: want YYYY-MM-DD: %w", err)
				}
			}
			c, err := a.client(0)
			if err != nil {
				return err
			}
			if opts.Dest == "" {
				opts.Dest = c.Settings().DestOrDefault()
			}
			sum, err := c.Sync(ctx, opts)
			return report(a, sum, err, syncLRF)
		},
	})
}

// pullAndReport runs a pull and prints its summary line.
func pullAndReport(ctx context.Context, a *app, opts osmo.PullOptions) error {
	c, err := a.client(0)
	if err != nil {
		return err
	}
	if opts.Dest == "" {
		opts.Dest = c.Settings().DestOrDefault()
	}
	sum, err := c.Pull(ctx, opts)
	return report(a, sum, err, opts.WithProxies)
}

// report prints the summary line of a pull or sync that got as far as downloading.
func report(a *app, sum osmo.PullSummary, err error, withProxies bool) error {
	if err != nil && sum.Saved == 0 && sum.Skipped == 0 && len(sum.Failed) == 0 && !errors.Is(err, osmo.ErrIncomplete) {
		return err // failed before downloading anything: no summary
	}
	line := fmt.Sprintf("\nsaved %d (%s), already there %d", sum.Saved, osmo.HumanBytes(sum.SavedBytes), sum.Skipped)
	if withProxies {
		line += fmt.Sprintf(", videos without a proxy on the camera %d", sum.NoProxy)
	}
	if len(sum.Failed) > 0 {
		line += fmt.Sprintf(", FAILED %d: %s", len(sum.Failed), strings.Join(sum.Failed, ", "))
	}
	a.say("%s", line)
	if errors.Is(err, osmo.ErrIncomplete) {
		return fmt.Errorf("%d file(s) did not finish; run the command again to resume them", len(sum.Failed))
	}
	return err
}
