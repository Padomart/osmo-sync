package osmotest_test

import (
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
