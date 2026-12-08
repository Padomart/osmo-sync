package osmo

import (
	"path"
	"regexp"
	"strconv"
	"time"
)

// numbered matches the file number in PREFIX_YYYYMMDDhhmmss_NNNN_... names
// (DJI_ on the Action 5 Pro, CAM_ on other models).
var numbered = regexp.MustCompile(`^[A-Za-z]+_\d{14}_(\d{4})(?:[_.]|$)`)

// fileNumber is the camera's running file number from the name, if it has one.
func fileNumber(f File) (int, bool) {
	m := numbered.FindStringSubmatch(f.Name)
	if m == nil {
		return 0, false
	}
	n, err := strconv.Atoi(m[1])
	return n, err == nil
}

// counterKey names the counter a file's number comes from: each storage keeps its own
// (an Osmo Action 6 numbers SD and internal files from 0001 each), and it is kept per
// folder too, as nothing is known about how folders share it.
func counterKey(f File) string {
	s, _ := f.Storage.MarshalText()
	return string(s) + ":" + path.Dir(f.Path)
}

// counters is the highest file number per counter among files, merged over prev:
// counters with no files now keep their earlier value.
func counters(prev map[string]int, files []File) map[string]int {
	out := map[string]int{}
	for k, v := range prev {
		out[k] = v
	}
	now := map[string]int{}
	for _, f := range files {
		if n, ok := fileNumber(f); ok {
			k := counterKey(f)
			now[k] = max(now[k], n)
		}
	}
	for k, v := range now {
		out[k] = v
	}
	return out
}

// newSince picks the files new since the sync described by h: taken at or after
// h.Through by the camera's clock, or numbered above the highest number its counter had
// then. The number catches files shot after the camera clock went backwards (a reset
// clock stamps them with an old date); the time catches what the number cannot: a
// counter that restarted (formatting) or a number reused for a newer file (seen in an
// Osmo Action 4 list). Only a counter seen at the last sync is trusted.
//
// byNumber are the picked files the time alone would have missed: their camera dates
// are before the last sync.
func newSince(files []File, h SyncHistory) (picked, byNumber []File) {
	for _, f := range files {
		if !f.Taken.IsZero() && !f.Taken.Before(h.Through) {
			picked = append(picked, f)
			continue
		}
		if n, ok := fileNumber(f); ok {
			if last, seen := h.Numbers[counterKey(f)]; seen && n > last {
				picked = append(picked, f)
				byNumber = append(byNumber, f)
			}
		}
	}
	return picked, byNumber
}

// newestTaken is the latest capture time among files, and whether any has a number.
func newestTaken(files []File) (newest time.Time, anyNumber bool) {
	for _, f := range files {
		if f.Taken.After(newest) {
			newest = f.Taken
		}
		if _, ok := fileNumber(f); ok {
			anyNumber = true
		}
	}
	return newest, anyNumber
}
