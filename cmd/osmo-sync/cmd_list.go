package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"
	"text/tabwriter"

	"github.com/Padomart/osmo-sync/pkg/osmo"
)

func init() {
	var dump, replay string
	commands = append(commands, &command{
		name:    "list",
		summary: "list photos and videos on the SD card and internal storage",
		setup: func(fs *flag.FlagSet) {
			fs.StringVar(&dump, "dump-manifest", "", "save the raw 0x00/0x26 + 0x00/0x27 list frames to this file")
			fs.StringVar(&replay, "replay", "", "decode a --dump-manifest file offline instead of asking the camera")
		},
		run: func(ctx context.Context, a *app, _ []string) error {
			if replay != "" {
				raw, err := os.ReadFile(replay)
				if err != nil {
					return err
				}
				files := osmo.DecodeDump(raw)
				a.emitJSON("listed", osmo.Listed{Files: files})
				printFiles(a, files)
				return nil
			}
			c, err := a.client(0)
			if err != nil {
				return err
			}
			opts, closeDump, err := dumpTo(a, dump)
			if err != nil {
				return err
			}
			defer closeDump()
			files, err := c.List(ctx, osmo.ListOptions{Dump: opts})
			if files != nil {
				printFiles(a, files)
			}
			return err
		},
	})
}

// dumpTo opens the --dump-manifest file (mode 0600), if any.
func dumpTo(a *app, path string) (*os.File, func(), error) {
	if path == "" {
		return nil, func() {}, nil
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, nil, err
	}
	a.out.dumpPath = path // read by the printer only on later events
	return f, func() { f.Close() }, nil
}

func printFiles(a *app, files []osmo.File) {
	sorted := append([]osmo.File(nil), files...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].Storage != sorted[j].Storage {
			return sorted[i].Storage < sorted[j].Storage
		}
		return sorted[i].Name < sorted[j].Name
	})
	var b strings.Builder
	tw := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "STORE\tTAKEN\tSIZE\tLEN\tNAME\tPROXY")
	var count [2]int
	var bytes [2]int64
	unknown := 0
	for _, f := range sorted {
		taken := "-"
		if !f.Taken.IsZero() {
			taken = f.Taken.Format("2006-01-02 15:04:05")
		}
		size := "?"
		if f.Size > 0 {
			size = osmo.HumanBytes(f.Size)
		} else {
			unknown++
		}
		dur := ""
		if f.Kind == osmo.KindVideo && f.Duration > 0 {
			s := int(f.Duration.Seconds())
			dur = fmt.Sprintf("%d:%02d", s/60, s%60)
		}
		if f.Storage == osmo.StorageSD || f.Storage == osmo.StorageInternal {
			count[f.Storage]++
			bytes[f.Storage] += f.Size
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", f.Storage, taken, size, dur, f.Path, f.ProxyExt)
	}
	tw.Flush()
	a.say("%s", strings.TrimSuffix(b.String(), "\n"))
	summary := fmt.Sprintf("\n%d files: SD %d (%s), internal %d (%s)", len(files), count[0], osmo.HumanBytes(bytes[0]), count[1], osmo.HumanBytes(bytes[1]))
	if unknown > 0 {
		summary += fmt.Sprintf(", %d without a size in the manifest", unknown)
	}
	a.say("%s", summary)
}
