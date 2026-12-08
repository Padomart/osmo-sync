package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"osmo-sync/internal/datalink"
	"osmo-sync/internal/debuglog"
	"osmo-sync/internal/download"
	"osmo-sync/internal/duml"
	"osmo-sync/internal/pull"
)

func init() {
	var dest, since, dump string
	var withLRF, dryRun bool
	commands = append(commands, &command{
		name:    "pull",
		summary: "download new photos and videos into <dest>/YYYY-MM-DD/",
		setup: func(fs *flag.FlagSet) {
			fs.StringVar(&dest, "dest", "~/Movies/Osmo", "destination folder")
			fs.BoolVar(&withLRF, "with-lrf", false, "also fetch the .LRF low-res proxy of each video, where the camera has one")
			fs.BoolVar(&dryRun, "dry-run", false, "list what would be downloaded, download nothing")
			fs.StringVar(&since, "since", "", "only files taken on or after this date (YYYY-MM-DD)")
			fs.StringVar(&dump, "dump-manifest", "", "save the raw list frames to this file (see list)")
		},
		run: func(ctx context.Context, g *globals, log *debuglog.Logger, _ []string) error {
			dir, err := expandHome(dest)
			if err != nil {
				return err
			}
			var sinceT time.Time
			if since != "" {
				if sinceT, err = time.ParseInLocation("2006-01-02", since, time.Local); err != nil {
					return fmt.Errorf("--since: want YYYY-MM-DD: %w", err)
				}
			}
			var sum pull.Summary
			err = withCamera(ctx, g, log, func(ctx context.Context, s *datalink.Session) error {
				files, err := listFiles(ctx, s, log, dump)
				if err != nil {
					return err
				}
				items := pull.Plan(files, dir, withLRF, sinceT)
				fmt.Printf("%d files on the camera, %d to consider -> %s\n", len(files), len(items), dir)
				sum, err = fetchHolding(ctx, s, log, items, dryRun)
				return err
			})
			fmt.Printf("\nsaved %d (%s), already there %d", sum.Saved, pull.Human(sum.SavedBytes), sum.Skipped)
			if withLRF {
				fmt.Printf(", videos without a proxy on the camera %d", sum.NoProxy)
			}
			if len(sum.Failed) > 0 {
				fmt.Printf(", FAILED %d: %s", len(sum.Failed), strings.Join(sum.Failed, ", "))
			}
			fmt.Println()
			if err == nil && len(sum.Failed) > 0 {
				err = fmt.Errorf("%d file(s) did not finish; run pull again to resume them", len(sum.Failed))
			}
			return err
		},
	})
}

// fetchHolding downloads over HTTP on its own goroutine while this one keeps the
// datalink in its hold loop, as the reference keeps its keep-alive running during
// downloads ($SRC/ui/MainActivity.kt:1466-1471). All UDP sends stay on one goroutine.
func fetchHolding(ctx context.Context, s *datalink.Session, log *debuglog.Logger, items []pull.Item, dryRun bool) (pull.Summary, error) {
	st, _ := os.Stdout.Stat()
	r := &pull.Runner{
		F:      &download.Fetcher{C: download.NewClient(datalink.CameraIP, s.T.LocalIP(), log)},
		Log:    log,
		Out:    os.Stdout,
		TTY:    st != nil && st.Mode()&os.ModeCharDevice != 0,
		DryRun: dryRun,
	}
	type result struct {
		sum pull.Summary
		err error
	}
	dctx, cancel := context.WithCancel(ctx)
	defer cancel()
	ch := make(chan result, 1)
	go func() {
		sum, err := r.Run(dctx, items)
		ch <- result{sum, err}
	}()
	var res result
	finished := false
	herr := s.Hold(ctx, func(int, []datalink.Datagram) ([]duml.Frame, bool) {
		select {
		case res = <-ch:
			finished = true
			return nil, true
		default:
			return nil, false
		}
	})
	if !finished {
		if herr != nil && ctx.Err() == nil {
			// HTTP does not need the datalink to move bytes; let the downloads finish.
			r.Say("datalink hold stopped (%v); downloads continue", herr)
		}
		res = <-ch
	}
	r.EndLine()
	return res.sum, res.err
}

func expandHome(p string) (string, error) {
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		p = filepath.Join(home, p[1:])
	}
	return filepath.Abs(p)
}
