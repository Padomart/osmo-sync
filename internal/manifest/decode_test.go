package manifest

import (
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// canon is a golden line restricted to the fields we decode:
// name|ext|handle|size|duration|mediaType.
func canon(files []File) []string {
	var out []string
	for _, f := range files {
		out = append(out, fmt.Sprintf("%s|%s|%08x|%d|%d|%d", f.Name(), f.Ext, f.Handle, f.Size, f.Duration, f.MediaType))
	}
	sort.Strings(out)
	return out
}

func goldenCanon(t *testing.T, path string) []string {
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, line := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		c := strings.Split(line, "|")
		// name|ext|handle|cmdHandle|size|resolution|fps|duration|starred|mediaType|group|deletable
		out = append(out, strings.Join([]string{c[0], c[1], c[2], c[4], c[7], c[9]}, "|"))
	}
	sort.Strings(out)
	return out
}

// Every other-model fixture decodes to its golden list (merged, no counter filter).
func TestGoldenModelFixtures(t *testing.T) {
	goldens, _ := filepath.Glob("testdata/models/*.golden.txt")
	if len(goldens) != 16 {
		t.Fatalf("%d golden files", len(goldens))
	}
	for _, g := range goldens {
		name := strings.TrimSuffix(filepath.Base(g), ".golden.txt")
		t.Run(name, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("testdata/models", name))
			if err != nil {
				t.Fatal(err)
			}
			got := canon(Decode(Merged(raw), -1))
			want := goldenCanon(t, g)
			if strings.Join(got, "\n") != strings.Join(want, "\n") {
				t.Errorf("got %d records, want %d", len(got), len(want))
				for i := 0; i < len(got) || i < len(want); i++ {
					var a, b string
					if i < len(got) {
						a = got[i]
					}
					if i < len(want) {
						b = want[i]
					}
					if a != b {
						t.Errorf("  got  %s\n  want %s", a, b)
					}
				}
			}
		})
	}
}

// A real two-record Action 5 Pro manifest (another camera than ours).
const oa5Manifest = "0000000008000000000000000000000002000000140400004738f85cb8381a03200004400800031003ff19060000004b011a" +
	"35000000014443494d2f444a495f3030315f4f41352f444a495f32303236303732343037303231345f303030325f445f444f" +
	"4135001b0a0000000201000312131a39000000024d4953432f54484d2f444a495f3030315f4f41352f444a495f3230323630" +
	"3732343037303231345f303030325f445f444f4135001b0a000000020201140215030001ea86b08a04000001013d07001000" +
	"080003040b01790000000000000000001700183300000030750000e903000030750000e903000015140207061d020700c900" +
	"0000001801110000000000370000000000010000210500000000220500000000260500000000280600000001002b05000000" +
	"002a05000000000b444a49000000000000000000008a01020000000240000012010013000d22444a495f3230323630373234" +
	"3037303231345f303030325f445f444f41352e4d503400ccb9ba5c6b180502100004400600031003ff19060000004d011a35" +
	"000000014443494d2f444a495f3030315f4f41352f444a495f32303236303532363233313432355f303030315f445f444f41" +
	"35001b0a0000000201000312131a39000000024d4953432f54484d2f444a495f3030315f4f41352f444a495f323032363035" +
	"32363233313432355f303030315f445f444f4135001b0a00000002020114021503000140cc80f604000001013d0700100006" +
	"000304cdfe5d0000000000000000001700183300000030750000e903000030750000e903000010190e1707200e1700c90000" +
	"00001801110000000000370000000000010000210500000000220500000000260500000000280600000001002b0500000000" +
	"2a05000000000b444a49000000000000000000008a01010000000140000012010013000c010d22444a495f32303236303532" +
	"363233313432355f303030315f445f444f41352e4d503400"

func TestAction5ProManifest(t *testing.T) {
	b, _ := hex.DecodeString(oa5Manifest)
	files := Decode(b, 1)
	if len(files) != 2 {
		t.Fatalf("%d files", len(files))
	}
	want := []struct {
		path   string
		handle uint32
		size   int64
		date   string
	}{
		{"DCIM/DJI_001_OA5/DJI_20260724070214_0002_D_DOA5.MP4", 0x40040020, 52050104, "2026-07-24 07:02:14"},
		{"DCIM/DJI_001_OA5/DJI_20260526231425_0001_D_DOA5.MP4", 0x40040010, 33888363, "2026-05-26 23:14:25"},
	}
	for i, w := range want {
		f := files[i]
		tk, ok := f.Taken()
		if f.Path != w.path || f.Handle != w.handle || f.Size != w.size || !ok || tk.Format("2006-01-02 15:04:05") != w.date || f.Store != 1 || !f.IsVideo() {
			t.Errorf("record %d: %+v taken=%v", i, f, tk)
		}
	}
	if !HasEndMarker(b) || Declared(b) != 0 || CountPaths(b) != 2 {
		t.Errorf("end marker %v declared %d paths %d", HasEndMarker(b), Declared(b), CountPaths(b))
	}
}

// The parser must not depend on the name prefix: rename DJI_ to XYZ_ (same length) and
// the records still decode, with the same sizes.
func TestPrefixIndependent(t *testing.T) {
	b, _ := hex.DecodeString(oa5Manifest)
	renamed := []byte(strings.ReplaceAll(string(b), "DJI_", "XYZ_"))
	files := Decode(renamed, 0)
	if len(files) != 2 || files[0].Size != 52050104 || !strings.HasPrefix(files[0].Name(), "XYZ_2026") || files[0].Ext != "MP4" {
		t.Fatalf("%+v", files)
	}
	if tk, ok := files[0].Taken(); !ok || tk.Day() != 24 {
		t.Fatalf("date from a renamed file: %v %v", tk, ok)
	}
}

func TestNoRecords(t *testing.T) {
	if f := Decode([]byte("\x00\x01garbage DCIM/ not a field"), 0); len(f) != 0 {
		t.Fatal(f)
	}
}

// Videos in the other-model fixtures decode to their golden resolution and frame rate.
func TestGoldenVideoFormat(t *testing.T) {
	goldens, _ := filepath.Glob("testdata/models/*.golden.txt")
	checked := 0
	for _, g := range goldens {
		name := strings.TrimSuffix(filepath.Base(g), ".golden.txt")
		raw, err := os.ReadFile(filepath.Join("testdata/models", name))
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]File{}
		for _, f := range Decode(Merged(raw), -1) {
			got[f.Name()] = f
		}
		b, _ := os.ReadFile(g)
		for _, line := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
			c := strings.Split(line, "|")
			if c[9] != "3" { // videos only: photo dimensions are not decoded
				continue
			}
			f := got[c[0]]
			fps := ""
			if f.FPS > 0 {
				fps = fmt.Sprintf("%dfps", f.FPS)
			}
			if c[6] == "" { // the golden has no rate for these (Osmo Nano): compare the resolution only
				fps = ""
			}
			if f.Resolution != c[5] || fps != c[6] {
				t.Errorf("%s %s: %q %q, want %q %q", name, c[0], f.Resolution, fps, c[5], c[6])
			}
			checked++
		}
	}
	if checked < 80 {
		t.Errorf("only %d videos checked", checked)
	}
}

// Action 5 Pro clips decode to the format ffprobe reports for the downloaded files.
func TestA5PVideoFormat(t *testing.T) {
	raw, err := os.ReadFile("testdata/a5p_series_41.bin")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{ // checked with ffprobe on the downloaded files
		"DJI_20261208211611_0137_D.MP4": "2688x1512 120", // 120000/1001
		"DJI_20261208164403_0133_D.MP4": "2688x1512 120",
		"DJI_20261202145053_0112_D.MP4": "1920x1080 100",
		"DJI_20261205031513_0132_D.MP4": "1920x1080 50",
		"DJI_20261204173513_0127_D.MP4": "1920x1080 50",
		"DJI_20261201145901_0075_D.MP4": "2688x1512 50",
		"DJI_20261202092012_0102_D.MP4": "2688x1512 50",
		"DJI_20260816052636_0051_D.MP4": "2688x1512 30", // 30000/1001
	}
	seen := 0
	for _, f := range Replay(raw) {
		if w, ok := want[f.Name()]; ok {
			seen++
			if got := fmt.Sprintf("%s %d", f.Resolution, f.FPS); got != w {
				t.Errorf("%s: %s, want %s", f.Name(), got, w)
			}
		} else if f.Ext == "MP4" && (f.Resolution == "" || f.FPS == 0) {
			t.Errorf("%s: no format (%q %d)", f.Name(), f.Resolution, f.FPS)
		}
	}
	if seen != len(want) {
		t.Errorf("%d of %d clips found", seen, len(want))
	}
}
