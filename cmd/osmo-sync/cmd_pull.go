package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"strings"
	"time"

	"osmo-sync/pkg/osmo"
)

const defaultDest = "~/Movies/Osmo"

func init() {
	var dest, since, dump string
	var withLRF, dryRun bool
	commands = append(commands, &command{
		name:    "pull",
		summary: "download new photos and videos into <dest>/YYYY-MM-DD/",
		setup: func(fs *flag.FlagSet) {
			fs.StringVar(&dest, "dest", defaultDest, "destination folder")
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

	var syncDest string
	var syncLRF bool
	commands = append(commands, &command{
		name:    "sync",
		summary: "find the camera, pair if needed, download everything new, restore Wi-Fi",
		setup: func(fs *flag.FlagSet) {
			fs.StringVar(&syncDest, "dest", defaultDest, "destination folder")
			fs.BoolVar(&syncLRF, "with-lrf", false, "also fetch the .LRF low-res proxy of each video, where the camera has one")
		},
		run: func(ctx context.Context, a *app, _ []string) error {
			return pullAndReport(ctx, a, osmo.PullOptions{Dest: syncDest, WithProxies: syncLRF})
		},
	})
}

// pullAndReport runs a pull and prints its summary line.
func pullAndReport(ctx context.Context, a *app, opts osmo.PullOptions) error {
	c, err := a.client(0)
	if err != nil {
		return err
	}
	sum, err := c.Pull(ctx, opts)
	line := fmt.Sprintf("\nsaved %d (%s), already there %d", sum.Saved, osmo.HumanBytes(sum.SavedBytes), sum.Skipped)
	if opts.WithProxies {
		line += fmt.Sprintf(", videos without a proxy on the camera %d", sum.NoProxy)
	}
	if len(sum.Failed) > 0 {
		line += fmt.Sprintf(", FAILED %d: %s", len(sum.Failed), strings.Join(sum.Failed, ", "))
	}
	a.say("%s", line)
	if errors.Is(err, osmo.ErrIncomplete) {
		return fmt.Errorf("%d file(s) did not finish; run pull again to resume them", len(sum.Failed))
	}
	return err
}
