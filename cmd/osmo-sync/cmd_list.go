package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"sort"
	"text/tabwriter"

	"osmo-sync/internal/datalink"
	"osmo-sync/internal/debuglog"
	"osmo-sync/internal/manifest"
	"osmo-sync/internal/pull"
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
		run: func(ctx context.Context, g *globals, log *debuglog.Logger, _ []string) error {
			if replay != "" {
				raw, err := os.ReadFile(replay)
				if err != nil {
					return err
				}
				printFiles(manifest.Replay(raw))
				return nil
			}
			var files []manifest.File
			err := withCamera(ctx, g, log, func(ctx context.Context, s *datalink.Session) error {
				var err error
				files, err = listFiles(ctx, s, log, dump)
				return err
			})
			if files != nil {
				printFiles(files)
			}
			return err
		},
	})
}

// listFiles walks both stores inside the playback hold loop.
func listFiles(ctx context.Context, s *datalink.Session, log *debuglog.Logger, dump string) ([]manifest.File, error) {
	say := func(format string, a ...any) {
		log.Eventf("list: "+format, a...)
		fmt.Printf("  "+format+"\n", a...)
	}
	l := manifest.NewLister()
	l.Log = say
	var dumpFile *os.File
	if dump != "" {
		f, err := os.OpenFile(dump, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		dumpFile = f
		l.Dump = f
		s.T.OnSend = l.Sent
		defer func() { s.T.OnSend = nil }()
		fmt.Printf("saving raw list frames to %s\n", dump)
	}
	fmt.Println("listing media...")
	if err := s.Hold(ctx, l.Tick); err != nil {
		return l.Files(), err
	}
	if l.NoAnswer() {
		return nil, errors.New("the camera did not answer the list request at all (not even \"empty\"); " +
			"nothing was listed or downloaded. Run the command again; if it repeats, switch the camera off and on")
	}
	if l.Truncated {
		fmt.Println("  WARNING: a page did not finish in time; the list may be incomplete")
	}
	files := l.Files()
	// Bursts, interval series and looping recordings are listed by their first member
	// only; expand each into all of its files (MP:272-298).
	if leads := manifest.Leads(files); len(leads) > 0 {
		e := manifest.NewExpander(leads)
		e.Log = say
		if dumpFile != nil {
			e.Dump = dumpFile
			s.T.OnSend = e.Sent
		}
		fmt.Printf("expanding %d series...\n", len(leads))
		if err := s.Hold(ctx, e.Tick); err != nil {
			return e.Apply(files), err
		}
		files = e.Apply(files)
	}
	st := s.Status
	if st.StorageTotal > 0 {
		fmt.Printf("  camera storage (active store): %s free of %s\n", pull.Human(int64(st.StorageFree)<<20), pull.Human(int64(st.StorageTotal)<<20))
	}
	return files, nil
}

func printFiles(files []manifest.File) {
	sorted := append([]manifest.File(nil), files...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].Store != sorted[j].Store {
			return sorted[i].Store < sorted[j].Store
		}
		return sorted[i].Name() < sorted[j].Name()
	})
	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "STORE\tTAKEN\tSIZE\tLEN\tNAME\tPROXY")
	var count [2]int
	var bytes [2]int64
	unknown := 0
	for _, f := range sorted {
		taken := "-"
		if t, ok := f.Taken(); ok {
			taken = t.Format("2006-01-02 15:04:05")
		}
		size := "?"
		if f.Size > 0 {
			size = pull.Human(f.Size)
		} else {
			unknown++
		}
		dur := ""
		if f.IsVideo() && f.Duration > 0 {
			dur = fmt.Sprintf("%d:%02d", f.Duration/60, f.Duration%60)
		}
		store := "?"
		if f.Store >= 0 {
			store = manifest.StoreName(f.Store)
			count[f.Store]++
			bytes[f.Store] += f.Size
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", store, taken, size, dur, f.Path, f.ProxyExt)
	}
	tw.Flush()
	fmt.Printf("\n%d files: SD %d (%s), internal %d (%s)", len(files), count[0], pull.Human(bytes[0]), count[1], pull.Human(bytes[1]))
	if unknown > 0 {
		fmt.Printf(", %d without a size in the manifest", unknown)
	}
	fmt.Println()
}
