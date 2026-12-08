package download

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Resume limits. $NET/MediaDownloader.kt:296-330.
const (
	MaxResumes    = 20                     // attempts per file, a runaway guard
	MaxBarren     = 5                      // consecutive attempts that moved no bytes
	ResumeBackoff = 750 * time.Millisecond // × the barren count
)

// Job is one file to fetch.
type Job struct {
	URLPath string    // /v2?storage=…&path=…
	Dest    string    // final local path; the transfer goes to Dest+".part"
	Size    int64     // expected size, 0 = unknown (taken from the response)
	ModTime time.Time // set on the finished file if non-zero
}

// Result of Fetch.
type Result int

const (
	Saved Result = iota
	Skipped
)

// ErrStalled: the camera stopped serving the file (MaxBarren attempts without progress,
// or MaxResumes in all). The .part file is kept for the next run.
var ErrStalled = errors.New("transfer stalled; the partial file is kept and resumes on the next run")

// Fetcher runs jobs with the reference's resume loop.
type Fetcher struct {
	C     *Client
	Sleep func(ctx context.Context, d time.Duration) error // replaceable in tests
	Say   func(format string, a ...any)
}

func (f *Fetcher) sleep(ctx context.Context, d time.Duration) error {
	if f.Sleep != nil {
		return f.Sleep(ctx, d)
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

func (f *Fetcher) say(format string, a ...any) {
	f.C.Log.Eventf("download: "+format, a...)
	if f.Say != nil {
		f.Say(format, a...)
	}
}

func fileSize(path string) int64 {
	st, err := os.Stat(path)
	if err != nil {
		return -1
	}
	return st.Size()
}

// Fetch downloads j into j.Dest+".part", resuming an existing .part with a Range request,
// and renames it to j.Dest when complete. progress gets (bytes on disk, expected total).
//
// As in the reference, HTTP 404/500 and mid-stream cuts are transient on this firmware:
// only MaxBarren attempts in a row without progress end the job
// ($NET/MediaDownloader.kt:108-150).
func (f *Fetcher) Fetch(ctx context.Context, j Job, progress func(done, total int64)) error {
	if err := os.MkdirAll(filepath.Dir(j.Dest), 0o755); err != nil {
		return err
	}
	part := j.Dest + ".part"
	total := j.Size
	if total <= 0 {
		total = -1
	}
	barren := 0
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		offset := max(fileSize(part), 0)
		if total > 0 && offset > total {
			f.say("%s: partial file is larger than the camera's (%d > %d); starting over", filepath.Base(j.Dest), offset, total)
			if err := os.Truncate(part, 0); err != nil {
				return err
			}
			offset = 0
		}
		if total > 0 && offset == total {
			break // complete already
		}
		if offset > 0 && attempt == 0 {
			f.say("resuming %s at %.1f MiB", filepath.Base(j.Dest), float64(offset)/(1<<20))
		}
		out, err := os.OpenFile(part, os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		if _, err := out.Seek(offset, 0); err != nil {
			out.Close()
			return err
		}
		outcome, respTotal, gerr := f.C.Get(ctx, j.URLPath, out, offset, func(n int64) {
			if progress != nil {
				progress(offset+n, total)
			}
		})
		cerr := out.Close()
		if outcome == Interrupted && gerr != nil {
			return gerr // our disk or Ctrl-C, not the camera
		}
		if cerr != nil {
			return cerr
		}
		if respTotal > 0 {
			if total > 0 && respTotal != total {
				f.say("%s: camera serves %d bytes, the list said %d; using the camera's", filepath.Base(j.Dest), respTotal, total)
			}
			total = respTotal
		}
		if outcome == RangeIgnored {
			f.say("camera ignored the resume range; restarting %s from 0", filepath.Base(j.Dest))
			if err := os.Truncate(part, 0); err != nil {
				return err
			}
		}
		after := max(fileSize(part), 0)
		if outcome == Done && (total <= 0 || after == total) {
			break
		}
		if total > 0 && after >= total {
			break
		}
		if after > offset {
			barren = 0
		} else {
			barren++
		}
		if barren >= MaxBarren || attempt+1 >= MaxResumes {
			return fmt.Errorf("%s at %.1f MiB: %w", filepath.Base(j.Dest), float64(after)/(1<<20), ErrStalled)
		}
		what := "link dropped"
		if outcome == Failed {
			what = "camera refused"
			if gerr != nil {
				what += " (" + gerr.Error() + ")"
			}
		}
		backoff := ResumeBackoff * time.Duration(max(barren, 1))
		f.say("%s at %.1f MiB; resuming %s in %s (attempt %d)", what, float64(after)/(1<<20), filepath.Base(j.Dest), backoff, attempt+2)
		if err := f.sleep(ctx, backoff); err != nil {
			return err
		}
	}
	if err := os.Rename(part, j.Dest); err != nil {
		return err
	}
	if !j.ModTime.IsZero() {
		os.Chtimes(j.Dest, j.ModTime, j.ModTime)
	}
	return nil
}
