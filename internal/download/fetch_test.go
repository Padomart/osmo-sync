package download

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
	"sync"
	"testing"
	"time"
)

// camera is a /v2 server that can cut transfers, refuse, or ignore Range, the way the
// reference describes the firmware (MediaDownloader.kt:108-150, HttpClient.kt:121-126).
type camera struct {
	mu      sync.Mutex
	files   map[string][]byte
	script  []string // per GET: "ok", "cut:N" (send N bytes then drop), "404", "500", "norange"
	gets    []string
	methods map[string]int
}

func (c *camera) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	c.methods[r.Method]++
	path := r.URL.Query().Get("path")
	data, ok := c.files[path]
	step := "ok"
	if r.Method == http.MethodGet && len(c.script) > 0 {
		step, c.script = c.script[0], c.script[1:]
	}
	if r.Method == http.MethodGet {
		c.gets = append(c.gets, r.Header.Get("Range")+"|"+step)
	}
	c.mu.Unlock()
	if !ok || step == "404" {
		http.Error(w, "nf", 404)
		return
	}
	if step == "500" {
		http.Error(w, "busy", 500)
		return
	}
	from := 0
	if rg := r.Header.Get("Range"); rg != "" && step != "norange" {
		from, _ = strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(rg, "bytes="), "-"))
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", from, len(data)-1, len(data)))
		w.Header().Set("Content-Length", strconv.Itoa(len(data)-from))
		w.WriteHeader(http.StatusPartialContent)
	} else {
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	}
	if r.Method == http.MethodHead {
		return
	}
	body := data[from:]
	if n, ok := strings.CutPrefix(step, "cut:"); ok {
		k, _ := strconv.Atoi(n)
		w.Write(body[:k])
		w.(http.Flusher).Flush()
		hj, _ := w.(http.Hijacker)
		conn, _, _ := hj.Hijack()
		conn.Close()
		return
	}
	w.Write(body)
}

func setup(t *testing.T, script ...string) (*camera, *Fetcher, []byte) {
	data := bytes.Repeat([]byte("0123456789abcdef"), 40000) // 640000 bytes
	cam := &camera{files: map[string][]byte{"DCIM/DJI_001/A.MP4": data}, script: script, methods: map[string]int{}}
	srv := httptest.NewServer(cam)
	t.Cleanup(srv.Close)
	c := NewClient("127.0.0.1", "", nil)
	c.Base = srv.URL
	f := &Fetcher{C: c, Sleep: func(context.Context, time.Duration) error { return nil }}
	return cam, f, data
}

func job(t *testing.T, size int64) Job {
	return Job{URLPath: URLPath(1, "DCIM/DJI_001/A.MP4"), Dest: filepath.Join(t.TempDir(), "2026-12-04", "A.MP4"), Size: size,
		ModTime: time.Date(2026, 12, 4, 14, 40, 0, 0, time.Local)}
}

func TestFetchResumesAcrossCutsAndRefusals(t *testing.T) {
	cam, f, data := setup(t, "500", "cut:100000", "404", "404", "cut:5000", "ok")
	j := job(t, int64(len(data)))
	if err := f.Fetch(context.Background(), j, nil); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(j.Dest)
	if !bytes.Equal(got, data) {
		t.Fatalf("file differs: %d bytes", len(got))
	}
	want := "|500 |cut:100000 bytes=100000-|404 bytes=100000-|404 bytes=100000-|cut:5000 bytes=105000-|ok"
	if strings.Join(cam.gets, " ") != want {
		t.Fatalf("gets %v", cam.gets)
	}
	if st, _ := os.Stat(j.Dest); !st.ModTime().Equal(j.ModTime) {
		t.Fatalf("mtime %v", st.ModTime())
	}
	if _, err := os.Stat(j.Dest + ".part"); !os.IsNotExist(err) {
		t.Fatal(".part left behind")
	}
}

func TestFetchRestartsWhenRangeIgnored(t *testing.T) {
	_, f, data := setup(t, "norange", "ok")
	j := job(t, 0) // unknown size: taken from the response
	os.MkdirAll(filepath.Dir(j.Dest), 0o755)
	os.WriteFile(j.Dest+".part", data[:1000], 0o644)
	if err := f.Fetch(context.Background(), j, nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(j.Dest); !bytes.Equal(got, data) {
		t.Fatalf("corrupt file after an ignored Range: %d bytes", len(got))
	}
}

func TestFetchGivesUpAfterBarrenAttempts(t *testing.T) {
	cam, f, data := setup(t, "cut:10", "404", "404", "404", "404", "404", "ok")
	j := job(t, int64(len(data)))
	err := f.Fetch(context.Background(), j, nil)
	if err == nil || !strings.Contains(err.Error(), "stalled") {
		t.Fatalf("err %v", err)
	}
	if fileSize(j.Dest+".part") != 10 {
		t.Fatal("partial file not kept")
	}
	if len(cam.gets) != 6 {
		t.Fatalf("%d attempts", len(cam.gets))
	}
	// The next run resumes it.
	if err := f.Fetch(context.Background(), j, nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(j.Dest); !bytes.Equal(got, data) {
		t.Fatal("resume after stall")
	}
}

func TestOnlyReads(t *testing.T) {
	c := NewClient("127.0.0.1", "", nil)
	if _, err := c.request(context.Background(), http.MethodDelete, URLPath(1, "x"), 0); err == nil {
		t.Fatal("DELETE allowed")
	}
	if _, err := c.request(context.Background(), http.MethodGet, "/cgi-bin/format", 0); err == nil {
		t.Fatal("non-/v2 path allowed")
	}
	if URLPath(1, "DCIM/DJI_001/X.MP4") != "/v2?storage=1&path=DCIM/DJI_001/X.MP4" {
		t.Fatal(URLPath(1, "DCIM/DJI_001/X.MP4"))
	}
}
