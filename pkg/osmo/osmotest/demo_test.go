package osmotest_test

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/Padomart/osmo-sync/pkg/osmo"
	"github.com/Padomart/osmo-sync/pkg/osmo/osmotest"
)

// The demo camera is the real A5P list; after SeedDemo, a sync takes the newest
// DemoFresh items and finds every other file already downloaded.
func TestDemo(t *testing.T) {
	cam := osmotest.Demo(0.01)
	defer cam.Close()
	dir := t.TempDir()
	dest, err := osmotest.SeedDemo(dir, cam)
	if err != nil {
		t.Fatal(err)
	}
	c, err := osmo.New(osmo.Options{Transport: cam, ConfigDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Settings().Dest; got != dest {
		t.Fatalf("settings dest %q, want %q", got, dest)
	}
	known := c.Known()
	if len(known) != 1 || known[0].Name != "OsmoAction" || known[0].History.LastSync.IsZero() {
		t.Fatalf("known %+v", known)
	}

	start := time.Now()
	sum, err := c.Sync(context.Background(), osmo.SyncOptions{Dest: dest})
	if err != nil {
		t.Fatal(err)
	}
	// 0137 MP4, 0136 JPG, 0135 burst (9 frames), 0134 JPG, 0133 MP4.
	if sum.Saved != 13 || sum.Failed != nil {
		t.Errorf("%+v, want 13 saved", sum)
	}
	// Scaled delays (1%) still apply: scan, wake, join, open, list, restore.
	if el := time.Since(start); el < 90*time.Millisecond {
		t.Errorf("sync took %v: the delays do not apply", el)
	}
	files, err := c.List(context.Background(), osmo.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if !osmo.Downloaded(dest, f) {
			t.Errorf("%s not downloaded after the sync", f.Name)
		}
	}
	if cam.OnCameraNetwork() {
		t.Error("left on the camera network")
	}
}

// BytesPerSec caps the download speed.
func TestBytesPerSec(t *testing.T) {
	cam := osmotest.New(osmotest.Camera{
		Files:       []osmo.File{{Name: "A.JPG", Path: "DCIM/DJI_001/A.JPG", Ext: "JPG", Kind: osmo.KindPhoto, Size: 4 << 20, Storage: osmo.StorageInternal}},
		BytesPerSec: 20 << 20,
	})
	defer cam.Close()
	c, _ := osmo.New(osmo.Options{Transport: cam, ConfigDir: t.TempDir()})
	start := time.Now()
	if _, err := c.Pull(context.Background(), osmo.PullOptions{Dest: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	if el := time.Since(start); el < 180*time.Millisecond || el > 2*time.Second {
		t.Errorf("4 MiB at 20 MiB/s took %v, want about 200ms", el)
	}
}

// The demo camera's live view plays DemoClip in the camera's form: a keyframe a
// second (every 30 frames) with its parameter sets, 1280×720, real slices.
func TestDemoLiveView(t *testing.T) {
	cam := osmotest.Demo(0.05)
	defer cam.Close()
	dir := t.TempDir()
	if _, err := osmotest.SeedDemo(dir, cam); err != nil {
		t.Fatal(err)
	}
	c, err := osmo.New(osmo.Options{Transport: cam, ConfigDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	v, err := c.StartLiveView(context.Background(), osmo.LiveViewOptions{Buffer: 200})
	if err != nil {
		t.Fatal(err)
	}
	defer v.Stop()
	var keys []uint64
	for i := 0; i < 95; i++ { // past the end of the 90-frame clip
		select {
		case f := <-v.Frames():
			if i == 0 && (!f.Keyframe || f.Width != 1280 || f.Height != 720) {
				t.Fatalf("first frame: key %v, %d×%d", f.Keyframe, f.Width, f.Height)
			}
			if f.Keyframe {
				if !bytes.HasPrefix(f.AU, []byte{0, 0, 0, 1, 0x67}) || !bytes.Contains(f.AU, []byte{0, 0, 0, 1, 0x65}) {
					t.Errorf("keyframe %d: no SPS first or no IDR slice", f.Seq)
				}
				keys = append(keys, f.Seq)
			}
			if len(f.AU) < 100 {
				t.Errorf("frame %d: %d bytes, a stub", f.Seq, len(f.AU))
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("frame %d did not come", i)
		}
	}
	if len(keys) != 4 || keys[1]-keys[0] != 30 || keys[3]-keys[2] != 30 {
		t.Errorf("keyframes at %v, want every 30", keys)
	}
}
