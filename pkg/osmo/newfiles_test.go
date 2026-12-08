package osmo

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"
)

func TestFileNumber(t *testing.T) {
	for name, want := range map[string]int{
		"DJI_20261208211611_0137_D.MP4":     137,
		"DJI_20261208211242_0135_D_001.JPG": 135, // a burst member: the burst's number
		"CAM_20251008102556_0003_D.JPG":     3,   // other models' prefix
		"DJI_20261208211611_0137_D.LRF":     137,
		"DJI_0001.JPG":                      -1,
		"DJI_20261208211611_137_D.MP4":      -1,
		"PIC_A.JPG":                         -1,
	} {
		n, ok := fileNumber(File{Name: name})
		if !ok {
			n = -1
		}
		if n != want {
			t.Errorf("%s: %d, want %d", name, n, want)
		}
	}
}

func TestNewSince(t *testing.T) {
	at := func(h int) time.Time { return time.Date(2026, 12, 8, h, 0, 0, 0, time.Local) }
	f := func(store Storage, dir string, n int, taken time.Time) File {
		name := fmt.Sprintf("DJI_%s_%04d_D.JPG", taken.Format("20060102150405"), n)
		return File{Name: name, Path: dir + "/" + name, Storage: store, Taken: taken}
	}
	hist := SyncHistory{Through: at(12), Numbers: map[string]int{"internal:DCIM/DJI_001": 50, "sd:DCIM/DJI_001": 9}}
	files := []File{
		f(StorageInternal, "DCIM/DJI_001", 50, at(12)),                                        // the newest at the last sync: reconsidered
		f(StorageInternal, "DCIM/DJI_001", 49, at(11)),                                        // old
		f(StorageInternal, "DCIM/DJI_001", 11, at(13)),                                        // a reused low number, shot later (as in an OA4 list): by time
		f(StorageInternal, "DCIM/DJI_001", 51, time.Date(2024, 1, 1, 0, 3, 0, 0, time.Local)), // after a clock reset: by number
		f(StorageSD, "DCIM/DJI_001", 3, at(9)),                                                // SD has its own counter: 3 <= 9, old
		f(StorageSD, "DCIM/DJI_001", 10, at(8)),                                               // SD numbered after: by number
		f(StorageInternal, "DCIM/DJI_002", 1, at(7)),                                          // a folder not seen at the last sync: time only
	}
	picked, byNumber := newSince(files, hist)
	var names []int
	for _, p := range picked {
		n, _ := fileNumber(p)
		names = append(names, n)
	}
	if len(picked) != 4 || len(byNumber) != 2 {
		t.Fatalf("picked numbers %v, %d by number only", names, len(byNumber))
	}
	if n, _ := fileNumber(byNumber[0]); n != 51 {
		t.Errorf("first by number: %d", n)
	}
	got := counters(map[string]int{"internal:DCIM/DJI_000": 999}, files)
	want := map[string]int{"internal:DCIM/DJI_000": 999, "internal:DCIM/DJI_001": 51, "sd:DCIM/DJI_001": 10, "internal:DCIM/DJI_002": 1}
	if len(got) != len(want) {
		t.Fatalf("counters %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("counters %v, want %v", got, want)
			break
		}
	}
}

// On every recorded list, whatever the last sync saw (the first k files by capture
// time), the files shot after it are all picked. The number alone would not do: in an
// Osmo Action 4 list a later photo has a lower number.
func TestNewSinceOnRecordedLists(t *testing.T) {
	paths, _ := filepath.Glob("../../internal/manifest/testdata/*.bin")
	models, _ := filepath.Glob("../../internal/manifest/testdata/models/*.bin")
	numberAloneMisses, tested := 0, 0 // a Mini 3 list decodes to no files: not a camera
	for _, p := range append(paths, models...) {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		files := DecodeDump(raw)
		sort.SliceStable(files, func(i, j int) bool { return files[i].Taken.Before(files[j].Taken) })
		for k := 1; k < len(files); k++ {
			seen, later := files[:k], files[k:]
			through, _ := newestTaken(seen)
			hist := SyncHistory{Through: through, Numbers: counters(nil, seen)}
			picked, byNumber := newSince(files, hist)
			if len(byNumber) > 0 {
				t.Errorf("%s, split %d: %d picked by number only with a correct clock", filepath.Base(p), k, len(byNumber))
			}
			in := map[string]bool{}
			for _, f := range picked {
				in[f.Path] = true
			}
			for _, f := range later {
				if !in[f.Path] {
					t.Fatalf("%s, split %d: %s (taken %v) missed", filepath.Base(p), k, f.Name, f.Taken)
				}
				if n, ok := fileNumber(f); ok && n <= hist.Numbers[counterKey(f)] {
					numberAloneMisses++
				}
			}
		}
		if len(files) > 1 {
			tested++
		}
	}
	if tested < 15 {
		t.Errorf("only %d lists with files", tested)
	}
	if numberAloneMisses == 0 {
		t.Error("the number alone never misses a file: the OA4 list should show that it can")
	}
}
