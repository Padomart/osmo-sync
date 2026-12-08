package manifest

import (
	"os"
	"strings"
	"testing"
	"time"
)

// testdata/a5p_internal_37.bin: `list --dump-manifest` from the user's Action 5 Pro,
// 2026-12-08 (docs §5). Internal storage, 37 videos; SD answered d8 + an empty start.
func TestA5PDump(t *testing.T) {
	raw, err := os.ReadFile("testdata/a5p_internal_37.bin")
	if err != nil {
		t.Fatal(err)
	}
	frames := Frames(raw)
	if a := State(frames, CtrInternal); a != Done {
		t.Errorf("internal answer %v", a)
	}
	if a := State(frames, CtrSD); a != Empty {
		t.Errorf("SD answer %v", a)
	}
	b := Bytes(frames, CtrInternal)
	// This firmware writes the record count at offset 0 (other A5P firmware has been seen writing 0 there).
	if Declared(b) != 37 || CountPaths(b) != 37 || !HasEndMarker(b) {
		t.Errorf("declared %d, paths %d, end marker %v", Declared(b), CountPaths(b), HasEndMarker(b))
	}

	files := Replay(raw)
	if len(files) != 37 {
		t.Fatalf("%d files", len(files))
	}
	unsized := map[string]int{}
	for _, f := range files {
		if f.Store != StoreInternal || f.Ext != "MP4" || !strings.HasPrefix(f.Path, "DCIM/DJI_001/DJI_") ||
			f.Handle&0xFFFF0000 != 0x40040000 || f.Duration == 0 || f.ProxyExt != "" {
			t.Errorf("unexpected record %+v", f)
		}
		if _, ok := f.Taken(); !ok {
			t.Errorf("no date in %s", f.Name())
		}
		if f.Size == 0 {
			unsized[f.Name()] = f.Duration
		}
		if f.Name() == "DJI_20261204144000_0118_D.MP4" && (f.Size != 813913428 || f.Handle != 0x40040760 || f.Duration != 179) {
			t.Errorf("0118: %+v", f)
		}
		// The FAT time at T−18 agrees with the name's timestamp on every record,
		// within FAT's 2 s resolution.
		if tk, _ := f.Taken(); f.MTime.IsZero() || tk.Sub(f.MTime) < 0 || tk.Sub(f.MTime) >= 2*time.Second {
			t.Errorf("%s: FAT time %v, name %v", f.Name(), f.MTime, tk)
		}
		hints := map[string]int64{"DJI_20261204145815_0119_D.MP4": 5342111962, "DJI_20261204165751_0123_D.MP4": 5519774968}
		if f.SizeHint != hints[f.Name()] {
			t.Errorf("%s: size hint %d", f.Name(), f.SizeHint)
		}
	}
	// The two clips over 4 GiB carry 0 in the u32 size (docs §5.5): size unknown, from HTTP later.
	want := map[string]int{"DJI_20261204145815_0119_D.MP4": 1176, "DJI_20261204165751_0123_D.MP4": 1214}
	if len(unsized) != 2 || unsized["DJI_20261204145815_0119_D.MP4"] != want["DJI_20261204145815_0119_D.MP4"] ||
		unsized["DJI_20261204165751_0123_D.MP4"] != want["DJI_20261204165751_0123_D.MP4"] {
		t.Errorf("unsized %v, want %v", unsized, want)
	}
}

// testdata/a5p_series_41.bin: the A5P list (41 internal records) plus the group-expand
// answer for burst 0135, from `list --dump-manifest` on 2026-12-08 (docs §5.7).
func TestA5PBurstExpand(t *testing.T) {
	raw, err := os.ReadFile("testdata/a5p_series_41.bin")
	if err != nil {
		t.Fatal(err)
	}
	files := Replay(raw)
	if len(files) != 49 {
		t.Fatalf("%d files, want 41 - 1 lead + 9 frames = 49", len(files))
	}
	var burst []File
	for _, f := range files {
		if f.GroupKey() == "DJI_20261208211242_0135_D" {
			burst = append(burst, f)
		}
	}
	if len(burst) != 9 {
		t.Fatalf("%d burst frames, want 9", len(burst))
	}
	for i, f := range burst {
		if f.SubIndex() != i+1 || f.Size < 2<<20 || f.Size > 4<<20 || f.Ext != "JPG" || f.Store != StoreInternal {
			t.Errorf("frame %d: %s size %d store %d", i+1, f.Name(), f.Size, f.Store)
		}
	}
}
