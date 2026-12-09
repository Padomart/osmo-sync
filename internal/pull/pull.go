// Package pull plans and runs a download of the camera's media into dated folders.
package pull

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Padomart/osmo-sync/internal/debuglog"
	"github.com/Padomart/osmo-sync/internal/download"
	"github.com/Padomart/osmo-sync/internal/manifest"
)

// UnknownDate is the folder for files with neither a name timestamp nor a FAT time.
const UnknownDate = "unknown-date"

// Item is one file to bring over.
type Item struct {
	Name    string // file name, also the local name
	URLPath string
	Dest    string
	Size    int64 // expected bytes, 0 = unknown until HEAD
	Hint    int64 // manifest.File.SizeHint, for the >4 GiB size check only
	ModTime time.Time
	Proxy   bool
	Taken   time.Time
}

// Date picks the capture date: the name's timestamp, else the record's FAT time.
func Date(f manifest.File) (time.Time, bool) {
	if t, ok := f.Taken(); ok {
		return t, true
	}
	if !f.MTime.IsZero() {
		return f.MTime, true
	}
	return time.Time{}, false
}

// Plan maps the camera's files to local paths under dest/YYYY-MM-DD, oldest first.
// since (if non-zero) drops files taken before it. With withLRF each video gets a proxy
// item next to it (<base>.LRF: the list never names proxies), to be confirmed by HEAD
// before fetching.
func Plan(files []manifest.File, dest string, withLRF bool, since time.Time) []Item {
	var items []Item
	for _, f := range files {
		t, ok := Date(f)
		dir := UnknownDate
		if ok {
			dir = t.Format("2006-01-02")
		}
		if !since.IsZero() && (!ok || t.Before(since)) {
			continue
		}
		store := max(f.Store, 0)
		it := Item{Name: f.Name(), URLPath: download.URLPath(store, f.Path), Dest: filepath.Join(dest, dir, f.Name()),
			Size: f.Size, Hint: f.SizeHint, ModTime: t, Taken: t}
		items = append(items, it)
		if withLRF && f.IsVideo() {
			p := f.Base() + ".LRF"
			if f.ProxyExt != "" {
				p = f.ProxyPath()
			}
			name := p[strings.LastIndexByte(p, '/')+1:]
			items = append(items, Item{Name: name, URLPath: download.URLPath(store, p), Dest: filepath.Join(dest, dir, name),
				ModTime: t, Taken: t, Proxy: true})
		}
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].Taken.Before(items[j].Taken) })
	return items
}

// Summary of a run.
type Summary struct {
	Saved, Skipped, NoProxy int
	SavedBytes              int64
	Failed                  []string
}

// Skip says why an item was not fetched.
type Skip int

const (
	SkipSameSize    Skip = iota // a local file with the same name and size exists
	SkipUnknownSize             // a local file exists and the camera does not know the size
	SkipNoProxy                 // the camera has no .LRF proxy for this video
)

// Progress describes one file of a run.
type Progress struct {
	Index, Count int   // 1-based position among the files to fetch
	Item         Item  //
	Done, Size   int64 // bytes of this file so far / expected (Size 0 = unknown)
	Rate         float64
	AllDone      int64 // bytes of the whole run so far
	AllTotal     int64
}

// Runner probes, skips and fetches the planned items. It prints nothing: everything
// it has to say goes through Note and the On* hooks, any of which may be nil.
type Runner struct {
	F      *download.Fetcher
	Log    *debuglog.Logger
	DryRun bool
	Sleep  func(ctx context.Context, d time.Duration) error

	Note   func(format string, a ...any) // a progress line for the user
	OnSkip func(it Item, why Skip)
	// OnPlanned: the files to fetch are known, after the skips and before the first
	// download (also on a dry run, and when there is nothing to fetch). total is
	// their size in bytes, of those whose size is known.
	OnPlanned  func(todo []Item, total int64)
	OnStart    func(p Progress)
	OnProgress func(p Progress) // at most every 200 ms, and once at the end of a file
	OnDone     func(p Progress, elapsed time.Duration)
	OnFail     func(p Progress, err error)
}

// Say passes a line to Note.
func (r *Runner) Say(format string, a ...any) {
	if r.Note != nil {
		r.Note(format, a...)
	}
}

func (r *Runner) skip(it Item, why Skip) {
	if r.OnSkip != nil {
		r.OnSkip(it, why)
	}
}

func (r *Runner) sleep(ctx context.Context, d time.Duration) error {
	if r.Sleep != nil {
		return r.Sleep(ctx, d)
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

func sizeOf(path string) int64 {
	st, err := os.Stat(path)
	if err != nil {
		return -1
	}
	return st.Size()
}

// Run brings the items over; it stops on ctx, and carries on past a stalled file.
func (r *Runner) Run(ctx context.Context, items []Item) (Summary, error) {
	var s Summary
	// 1. Sizes the list did not give, and proxies that may not exist.
	var keep []Item
	for _, it := range items {
		if it.Size > 0 {
			keep = append(keep, it)
			continue
		}
		size, status, err := r.F.C.Head(ctx, it.URLPath)
		if ctx.Err() != nil {
			return s, ctx.Err()
		}
		if it.Proxy && size < 0 {
			// 404/500 can be transient on this firmware: ask once more.
			if r.sleep(ctx, time.Second) != nil {
				return s, ctx.Err()
			}
			size, status, err = r.F.C.Head(ctx, it.URLPath)
		}
		switch {
		case size > 0:
			it.Size = size
		case it.Proxy:
			r.Log.Eventf("pull: no proxy %s (HTTP %d, %v)", it.Name, status, err)
			s.NoProxy++
			r.skip(it, SkipNoProxy)
			continue
		default:
			r.Say("%s: size unknown (HEAD: HTTP %d %v); will take it from the transfer", it.Name, status, err)
		}
		if it.Hint > 0 && it.Size > 0 { // docs/PROTOCOL.md §5.5
			verdict := "MATCH"
			if it.Hint != it.Size {
				verdict = "MISMATCH"
			}
			r.Say("size check (>4 GiB field) %s: manifest u64 candidate %d, HTTP %d: %s", it.Name, it.Hint, it.Size, verdict)
		}
		keep = append(keep, it)
	}

	// 2. Skip by name + size.
	var todo []Item
	var need int64
	for _, it := range keep {
		have := sizeOf(it.Dest)
		switch {
		case have >= 0 && it.Size > 0 && have == it.Size:
			s.Skipped++
			r.Log.Eventf("pull: skip %s (have %d bytes)", it.Dest, have)
			r.skip(it, SkipSameSize)
			continue
		case have >= 0 && it.Size <= 0:
			s.Skipped++
			r.Say("%s: already there, size unknown on the camera; skipped", it.Name)
			r.skip(it, SkipUnknownSize)
			continue
		case have >= 0:
			r.Say("%s: local copy is %d bytes, camera has %d; downloading again", it.Name, have, it.Size)
		}
		todo = append(todo, it)
		need += it.Size - max(sizeOf(it.Dest+".part"), 0)
	}
	var total int64
	for _, it := range todo {
		total += max(it.Size, 0)
	}
	if r.OnPlanned != nil {
		r.OnPlanned(todo, total)
	}
	if len(todo) == 0 {
		return s, nil
	}
	if free, ok := freeBytes(filepath.Dir(todo[0].Dest)); ok && need > free {
		return s, &SpaceError{Need: need, Free: free}
	}
	if r.DryRun {
		for _, it := range todo {
			r.Say("would fetch %-40s %10s -> %s", it.Name, Human(it.Size), it.Dest)
		}
		r.Say("dry run: %d files, %s to fetch, %d already there", len(todo), Human(need), s.Skipped)
		return s, nil
	}

	// 3. Fetch.
	var done int64
	r.F.Say = r.Say
	for i, it := range todo {
		start := time.Now()
		var startAt int64 = -1
		var last time.Time
		base := done
		p := Progress{Index: i + 1, Count: len(todo), Item: it, Size: it.Size, AllDone: base, AllTotal: total}
		if r.OnStart != nil {
			r.OnStart(p)
		}
		err := r.F.Fetch(ctx, download.Job{URLPath: it.URLPath, Dest: it.Dest, Size: it.Size, ModTime: it.ModTime},
			func(n, size int64) {
				if startAt < 0 {
					startAt = n
				}
				if size <= 0 {
					size = it.Size
				}
				if r.OnProgress == nil || time.Since(last) < 200*time.Millisecond && n != size {
					return
				}
				last = time.Now()
				p.Done, p.Size, p.AllDone = n, size, base+n
				p.Rate = float64(n-startAt) / max(time.Since(start).Seconds(), 0.001)
				r.OnProgress(p)
			})
		switch {
		case err == nil:
			got := sizeOf(it.Dest)
			s.Saved++
			s.SavedBytes += got
			done += got
			p.Done, p.AllDone = got, done
			if r.OnDone != nil {
				r.OnDone(p, time.Since(start))
			}
		case errors.Is(err, download.ErrStalled):
			s.Failed = append(s.Failed, it.Name)
			done += max(it.Size, 0)
			if r.OnFail != nil {
				r.OnFail(p, err)
			}
		default:
			return s, err
		}
	}
	return s, nil
}

// SpaceError reports that the destination cannot hold the files to fetch.
type SpaceError struct{ Need, Free int64 }

func (e *SpaceError) Error() string {
	return fmt.Sprintf("not enough disk space: need %s, %s free", Human(e.Need), Human(e.Free))
}

// freeBytes reports the space available at dir or its nearest existing parent
// (diskFree is per-OS).
func freeBytes(dir string) (int64, bool) {
	for d := dir; ; d = filepath.Dir(d) {
		if n, ok := diskFree(d); ok {
			return n, true
		}
		if d == filepath.Dir(d) {
			return 0, false
		}
	}
}

// Human formats a byte count.
func Human(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
