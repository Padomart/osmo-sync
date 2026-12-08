package pull

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Padomart/osmo-sync/internal/download"
	"github.com/Padomart/osmo-sync/internal/manifest"
)

func files() []manifest.File {
	return []manifest.File{
		{Path: "DCIM/DJI_001/DJI_20261204144000_0118_D.MP4", Ext: "MP4", Size: 3000, Store: 1},
		{Path: "DCIM/DJI_001/DJI_20261201023127_0074_D.MP4", Ext: "MP4", Size: 2000, Store: 1},
		{Path: "DCIM/DJI_001/DJI_20261208164403_0133_D.MP4", Ext: "MP4", Size: 0, SizeHint: 5000, Store: 1},
		{Path: "DCIM/DJI_001/X_0001.JPG", Ext: "JPG", Size: 100, Store: 0,
			MTime: time.Date(2026, 12, 7, 10, 0, 0, 0, time.Local)}, // no name stamp: FAT time
	}
}

func TestPlan(t *testing.T) {
	items := Plan(files(), "/out", true, time.Time{})
	var got []string
	for _, it := range items {
		got = append(got, it.Dest+" "+it.URLPath)
	}
	want := []string{
		"/out/2026-12-01/DJI_20261201023127_0074_D.MP4 /v2?storage=1&path=DCIM/DJI_001/DJI_20261201023127_0074_D.MP4",
		"/out/2026-12-01/DJI_20261201023127_0074_D.LRF /v2?storage=1&path=DCIM/DJI_001/DJI_20261201023127_0074_D.LRF",
		"/out/2026-12-04/DJI_20261204144000_0118_D.MP4 /v2?storage=1&path=DCIM/DJI_001/DJI_20261204144000_0118_D.MP4",
		"/out/2026-12-04/DJI_20261204144000_0118_D.LRF /v2?storage=1&path=DCIM/DJI_001/DJI_20261204144000_0118_D.LRF",
		"/out/2026-12-07/X_0001.JPG /v2?storage=0&path=DCIM/DJI_001/X_0001.JPG",
		"/out/2026-12-08/DJI_20261208164403_0133_D.MP4 /v2?storage=1&path=DCIM/DJI_001/DJI_20261208164403_0133_D.MP4",
		"/out/2026-12-08/DJI_20261208164403_0133_D.LRF /v2?storage=1&path=DCIM/DJI_001/DJI_20261208164403_0133_D.LRF",
	}
	for i, w := range want { // destinations are native paths (\out\... on Windows); URLs are not
		dest, url, _ := strings.Cut(w, " ")
		want[i] = filepath.FromSlash(dest) + " " + url
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("plan:\n%s", strings.Join(got, "\n"))
	}
	if n := len(Plan(files(), "/out", false, time.Date(2026, 12, 5, 0, 0, 0, 0, time.Local))); n != 2 {
		t.Fatalf("since: %d items", n)
	}
}

func server(t *testing.T, data map[string][]byte) (*download.Client, *[]string) {
	var reqs []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqs = append(reqs, r.Method+" "+r.URL.Query().Get("path"))
		b, ok := data[r.URL.Query().Get("path")]
		if !ok {
			http.Error(w, "nf", 404)
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(b)))
		if r.Method == http.MethodGet {
			w.Write(b)
		}
	}))
	t.Cleanup(srv.Close)
	c := download.NewClient("127.0.0.1", "", nil)
	c.Base = srv.URL
	return c, &reqs
}

func TestRunSkipsProbesAndFetches(t *testing.T) {
	data := map[string][]byte{
		"DCIM/DJI_001/DJI_20261204144000_0118_D.MP4": bytes.Repeat([]byte{1}, 3000),
		"DCIM/DJI_001/DJI_20261201023127_0074_D.MP4": bytes.Repeat([]byte{2}, 2000),
		"DCIM/DJI_001/DJI_20261208164403_0133_D.MP4": bytes.Repeat([]byte{3}, 5000),
		"DCIM/DJI_001/DJI_20261208164403_0133_D.LRF": bytes.Repeat([]byte{4}, 700),
		"DCIM/DJI_001/X_0001.JPG":                    bytes.Repeat([]byte{5}, 100),
	}
	c, reqs := server(t, data)
	dest := t.TempDir()
	// 0074 is already there with the right size: skipped.
	os.MkdirAll(filepath.Join(dest, "2026-12-01"), 0o755)
	os.WriteFile(filepath.Join(dest, "2026-12-01", "DJI_20261201023127_0074_D.MP4"), data["DCIM/DJI_001/DJI_20261201023127_0074_D.MP4"], 0o644)

	var out bytes.Buffer
	var done, skipped []string
	nosleep := func(context.Context, time.Duration) error { return nil }
	r := &Runner{F: &download.Fetcher{C: c, Sleep: nosleep}, Note: noteTo(&out), Sleep: nosleep,
		OnDone: func(p Progress, _ time.Duration) {
			done = append(done, fmt.Sprintf("%d/%d %s %d", p.Index, p.Count, p.Item.Name, p.Done))
		},
		OnSkip: func(it Item, why Skip) { skipped = append(skipped, fmt.Sprintf("%s %d", it.Name, why)) },
	}
	s, err := r.Run(context.Background(), Plan(files(), dest, true, time.Time{}))
	if err != nil {
		t.Fatal(err)
	}
	if s.Saved != 4 || s.Skipped != 1 || s.NoProxy != 2 || len(s.Failed) != 0 {
		t.Fatalf("summary %+v\n%s", s, out.String())
	}
	for p, b := range map[string][]byte{
		"2026-12-04/DJI_20261204144000_0118_D.MP4": data["DCIM/DJI_001/DJI_20261204144000_0118_D.MP4"],
		"2026-12-08/DJI_20261208164403_0133_D.LRF": data["DCIM/DJI_001/DJI_20261208164403_0133_D.LRF"],
		"2026-12-07/X_0001.JPG":                    data["DCIM/DJI_001/X_0001.JPG"],
	} {
		if got, _ := os.ReadFile(filepath.Join(dest, p)); !bytes.Equal(got, b) {
			t.Errorf("%s: %d bytes", p, len(got))
		}
	}
	if want := "1/4 DJI_20261204144000_0118_D.MP4 3000"; len(done) != 4 || done[0] != want {
		t.Errorf("OnDone %q", done)
	}
	if want := []string{"DJI_20261201023127_0074_D.LRF 2", "DJI_20261204144000_0118_D.LRF 2", "DJI_20261201023127_0074_D.MP4 0"}; strings.Join(skipped, ",") != strings.Join(want, ",") {
		t.Errorf("OnSkip %q", skipped)
	}
	if !strings.Contains(out.String(), "size check (>4 GiB field) DJI_20261208164403_0133_D.MP4: manifest u64 candidate 5000, HTTP 5000: MATCH") {
		t.Errorf("no size check line:\n%s", out.String())
	}
	for _, q := range *reqs {
		if !strings.HasPrefix(q, "GET ") && !strings.HasPrefix(q, "HEAD ") {
			t.Fatalf("non-read request %q", q)
		}
	}
	// A second run fetches nothing.
	*reqs = nil
	s, err = r.Run(context.Background(), Plan(files(), dest, false, time.Time{}))
	if err != nil || s.Saved != 0 || s.Skipped != 4 {
		t.Fatalf("second run %+v %v", s, err)
	}
	for _, q := range *reqs {
		if strings.HasPrefix(q, "GET ") {
			t.Fatalf("second run downloaded %q", q)
		}
	}
}

func TestDryRunWritesNothing(t *testing.T) {
	c, reqs := server(t, map[string][]byte{"DCIM/DJI_001/DJI_20261208164403_0133_D.MP4": make([]byte, 5000)})
	dest := t.TempDir()
	var out bytes.Buffer
	r := &Runner{F: &download.Fetcher{C: c}, Note: noteTo(&out), DryRun: true}
	if _, err := r.Run(context.Background(), Plan(files()[2:3], dest, false, time.Time{})); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(dest); len(entries) != 0 {
		t.Fatal("dry run created files")
	}
	if len(*reqs) != 1 || !strings.HasPrefix((*reqs)[0], "HEAD ") {
		t.Fatalf("requests %v", *reqs)
	}
}

func noteTo(w *bytes.Buffer) func(string, ...any) {
	return func(format string, a ...any) { fmt.Fprintf(w, "  "+format+"\n", a...) }
}
