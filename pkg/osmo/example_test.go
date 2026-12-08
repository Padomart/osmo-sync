package osmo_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/Padomart/osmo-sync/pkg/osmo"
	"github.com/Padomart/osmo-sync/pkg/osmo/osmotest"
)

// A fake camera with one burst of three photos and a video.
func exampleCamera() *osmotest.Transport {
	taken := time.Date(2026, 12, 8, 21, 12, 42, 0, time.Local)
	var files []osmo.File
	for i := 1; i <= 3; i++ {
		name := fmt.Sprintf("DJI_20261208211242_0135_D_%03d.JPG", i)
		files = append(files, osmo.File{Name: name, Path: "DCIM/DJI_001/" + name, Ext: "JPG", Kind: osmo.KindPhoto,
			Storage: osmo.StorageInternal, Size: 3 << 20, Taken: taken, Series: "DJI_20261208211242_0135_D", SeriesIndex: i})
	}
	files = append(files, osmo.File{Name: "DJI_20261208211611_0137_D.MP4", Path: "DCIM/DJI_001/DJI_20261208211611_0137_D.MP4",
		Ext: "MP4", Kind: osmo.KindVideo, Storage: osmo.StorageInternal, Size: 28 << 20, Duration: 3 * time.Second,
		Taken: taken.Add(209 * time.Second)})
	return osmotest.New(osmotest.Camera{Files: files})
}

// Download everything new from the camera, following progress through events. With
// a real camera, leave Options.Transport nil.
func Example() {
	cam := exampleCamera() // a fake camera; see package osmotest
	defer cam.Close()
	dir, _ := os.MkdirTemp("", "osmo-example-")
	defer os.RemoveAll(dir)

	events := make(chan osmo.Event)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for e := range events {
			switch e := e.(type) {
			case osmo.ApprovalNeeded:
				fmt.Println("confirm pairing on the camera screen")
			case osmo.WiFiConnected:
				fmt.Println("on the camera's Wi-Fi; no internet until it is restored")
			case osmo.FileDone:
				fmt.Printf("[%d/%d] %s\n", e.Index, e.Count, e.Name)
			case osmo.WiFiRestored:
				fmt.Println("Wi-Fi restored")
			}
		}
	}()

	c, err := osmo.New(osmo.Options{Events: events, Transport: cam, ConfigDir: filepath.Join(dir, "config")})
	if err != nil {
		fmt.Println(err)
		return
	}
	sum, err := c.Pull(context.Background(), osmo.PullOptions{Dest: filepath.Join(dir, "media")})
	close(events)
	<-done
	if err != nil {
		fmt.Println("error:", err, "-", osmo.Hint(err))
		return
	}
	fmt.Printf("saved %d files, %s\n", sum.Saved, osmo.HumanBytes(sum.SavedBytes))
	// Output:
	// on the camera's Wi-Fi; no internet until it is restored
	// [1/4] DJI_20261208211242_0135_D_001.JPG
	// [2/4] DJI_20261208211242_0135_D_002.JPG
	// [3/4] DJI_20261208211242_0135_D_003.JPG
	// [4/4] DJI_20261208211611_0137_D.MP4
	// Wi-Fi restored
	// saved 4 files, 37.0 MiB
}

// Stay connected to browse the camera, then download a selection.
func ExampleClient_Connect() {
	cam := exampleCamera()
	defer cam.Close()
	dir, _ := os.MkdirTemp("", "osmo-example-")
	defer os.RemoveAll(dir)

	c, err := osmo.New(osmo.Options{Transport: cam, ConfigDir: dir})
	if err != nil {
		fmt.Println(err)
		return
	}
	ctx := context.Background()
	if err := c.Connect(ctx); err != nil {
		fmt.Println(err)
		return
	}
	defer c.Disconnect() // always: it puts Wi-Fi back

	files, err := c.List(ctx, osmo.ListOptions{})
	if err != nil {
		fmt.Println(err)
		return
	}
	var videos []osmo.File
	for _, f := range files {
		if f.Kind == osmo.KindVideo {
			videos = append(videos, f)
		}
	}
	sum, err := c.Pull(ctx, osmo.PullOptions{Dest: dir, Files: videos})
	fmt.Println(len(files), "files on the camera;", sum.Saved, "video saved;", err)
	// Output: 4 files on the camera; 1 video saved; <nil>
}

// Errors match the package's sentinels, and Hint explains them.
func ExampleHint() {
	cam := osmotest.New(osmotest.Camera{})
	defer cam.Close()
	dir, _ := os.MkdirTemp("", "osmo-example-")
	defer os.RemoveAll(dir)

	c, _ := osmo.New(osmo.Options{Transport: cam, ConfigDir: dir, Camera: "Pocket"})
	_, err := c.List(context.Background(), osmo.ListOptions{})
	fmt.Println(osmo.ErrorKind(err))
	fmt.Println(osmo.Hint(err))
	// Output:
	// camera_not_found
	// Switch the camera on and enable its wireless connection, and make sure no phone running DJI Mimo is connected to it.
}
