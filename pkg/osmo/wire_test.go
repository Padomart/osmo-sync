package osmo_test

import (
	"context"
	"net/http"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/Padomart/osmo-sync/internal/datalink"
	"github.com/Padomart/osmo-sync/internal/datalink/dltest"
	"github.com/Padomart/osmo-sync/pkg/osmo"
	"github.com/Padomart/osmo-sync/pkg/osmo/osmotest"
)

// wiredTransport is the fake camera of osmotest for Bluetooth, Wi-Fi and HTTP, with
// a real datalink session and hold loop talking UDP to a dltest camera.
type wiredTransport struct {
	*osmotest.Transport
	cam *dltest.Camera
	dl  *datalink.Session
}

type wiredSession struct {
	osmo.Session
	http func() (string, *http.Client)
}

func (s wiredSession) HTTP() (string, *http.Client) { return s.http() }

func (w *wiredTransport) Open(ctx context.Context, req osmo.OpenRequest) (osmo.Session, error) {
	s, dl, err := osmo.OpenWired(ctx, w.cam.Port(), req.Warn)
	if err != nil {
		return nil, err
	}
	w.dl = dl
	return wiredSession{s, w.Transport.Server}, nil
}

// The hold loop, a list (with series expansion) and a pull's downloads all at once:
// the commands on the wire keep consecutive counters, the presence beat never pauses,
// and the list still comes out whole.
func TestHoldListAndPullTogether(t *testing.T) {
	raw, err := os.ReadFile("../../internal/manifest/testdata/a5p_series_41.bin")
	if err != nil {
		t.Fatal(err)
	}
	files := osmo.DecodeDump(raw)
	var photos []osmo.File // the 9 photos of the burst: small enough to fetch
	for _, f := range files {
		if f.Series == "DJI_20261208211242_0135_D" {
			photos = append(photos, f)
		}
	}
	ft := osmotest.New(osmotest.Camera{Files: files, ChunkDelay: 8 * time.Millisecond})
	defer ft.Close()
	wt := &wiredTransport{Transport: ft, cam: dltest.Start(t, raw)}
	var warnings []string
	var wmu sync.Mutex
	events := make(chan osmo.Event)
	go func() {
		for e := range events {
			if w, ok := e.(osmo.Warning); ok {
				wmu.Lock()
				warnings = append(warnings, w.Message)
				wmu.Unlock()
			}
		}
	}()
	defer close(events)
	c, err := osmo.New(osmo.Options{Transport: wt, Events: events, ConfigDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := c.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	sess := c.OpenSession()

	start := time.Now()
	var listed []osmo.File
	var listErr error
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { // a list running inside the hold loop while the pull downloads
		defer wg.Done()
		time.Sleep(300 * time.Millisecond)
		listed, listErr = sess.List(ctx, osmo.ListRequest{})
	}()
	sum, err := c.Pull(ctx, osmo.PullOptions{Dest: t.TempDir(), Files: photos})
	wg.Wait()
	pulled := time.Since(start)
	session := wt.dl.T.Session
	if err := c.Disconnect(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)

	if err != nil || sum.Saved != len(photos) {
		t.Fatalf("pull: %+v %v", sum, err)
	}
	if listErr != nil || len(listed) != len(files) {
		t.Fatalf("list during the pull: %d files, %v", len(listed), listErr)
	}
	if pulled < 2*time.Second {
		t.Fatalf("the pull took %v: too short to overlap the hold loop", pulled)
	}

	cmds := wt.cam.CheckWire(t, session)
	var beats []time.Time
	queries := 0
	for _, p := range cmds {
		switch p.Frame.Cmd() {
		case "00/88":
			beats = append(beats, p.At)
		case "00/26":
			queries++
		}
	}
	for i := 1; i < len(beats); i++ {
		if gap := beats[i].Sub(beats[i-1]); gap > 2500*time.Millisecond {
			t.Errorf("presence beat paused for %v", gap)
		}
	}
	if queries == 0 || len(beats) < 3 {
		t.Errorf("%d list queries, %d presence beats", queries, len(beats))
	}
	if last := cmds[len(cmds)-1].Frame; last.Cmd() != "02/0c" || last.Payload[3] != 0 {
		t.Errorf("last command %s %x, want leave playback", last.Cmd(), last.Payload)
	}
	wmu.Lock()
	defer wmu.Unlock()
	if len(warnings) > 0 {
		t.Errorf("warnings: %q", warnings)
	}
}
