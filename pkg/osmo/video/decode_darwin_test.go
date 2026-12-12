//go:build darwin && cgo

package video

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/Padomart/osmo-sync/internal/h264"
	"github.com/Padomart/osmo-sync/pkg/osmo"
	"github.com/Padomart/osmo-sync/pkg/osmo/osmotest"
)

// frames splits a test stream at its access-unit delimiters into frames, as the
// live view delivers them (h264.Clean).
func frames(t *testing.T, path string) []osmo.Frame {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []osmo.Frame
	var au []byte
	flush := func() {
		if len(au) > 0 {
			out = append(out, osmo.Frame{AU: h264.Clean(au), Keyframe: h264.Keyframe(au), Seq: uint64(len(out) + 1)})
		}
		au = nil
	}
	for _, n := range h264.NALs(b) {
		if h264.Type(n) == h264.TypeAUD {
			flush()
		}
		au = append(append(au, 0, 0, 0, 1), n...)
	}
	flush()
	return out
}

func TestVideoToolboxDecodes(t *testing.T) {
	fr := frames(t, "testdata/testsrc-720p.h264")
	if len(fr) != 30 || !fr[0].Keyframe || !fr[15].Keyframe || fr[1].Keyframe {
		t.Fatalf("%d frames in the test stream", len(fr))
	}
	d, err := NewDecoder()
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	// A P-frame before any keyframe: nothing to decode yet, no error.
	if _, ok, err := d.Decode(fr[1]); ok || err != nil {
		t.Fatalf("P-frame first: picture %v, err %v", ok, err)
	}
	var first, last Picture
	for i, f := range fr {
		pic, ok, err := d.Decode(f)
		if err != nil || !ok {
			t.Fatalf("frame %d: picture %v, err %v", i, ok, err)
		}
		if pic.Width != 1280 || pic.Height != 720 || pic.Format != NV12 || pic.Strides[0] < 1280 ||
			len(pic.Planes[0]) < pic.Strides[0]*720 || len(pic.Planes[1]) < pic.Strides[1]*360 || pic.Seq != f.Seq {
			t.Fatalf("frame %d: %d×%d format %d strides %v", i, pic.Width, pic.Height, pic.Format, pic.Strides)
		}
		if i == 0 {
			first = pic
		}
		last = pic
	}
	if l, ok := d.Latest(); !ok || l.Seq != 30 {
		t.Errorf("Latest: seq %d %v", l.Seq, ok)
	}
	// testsrc2 is a moving, colourful pattern: the pictures have content and change.
	if mean(first.Planes[0]) < 20 || string(first.Planes[0]) == string(last.Planes[0]) {
		t.Errorf("luma mean %.1f; first and last equal: %v", mean(first.Planes[0]), string(first.Planes[0]) == string(last.Planes[0]))
	}
}

// A keyframe with another SPS (the photo-mode preview is 960×720) sets the
// decoder up again.
func TestVideoToolboxSizeChange(t *testing.T) {
	a, b := frames(t, "testdata/testsrc-720p.h264"), frames(t, "testdata/testsrc-960x720.h264")
	d, err := NewDecoder()
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	for _, f := range append(append(a[:5:5], b...), a[15:20]...) {
		if _, _, err := d.Decode(f); err != nil {
			t.Fatal(err)
		}
		if f.Keyframe {
			pic, _ := d.Latest()
			t.Logf("keyframe → %d×%d", pic.Width, pic.Height)
		}
	}
	pic, _ := d.Latest()
	if pic.Width != 1280 || pic.Height != 720 {
		t.Errorf("after the change back: %d×%d", pic.Width, pic.Height)
	}
	d2, _ := NewDecoder()
	defer d2.Close()
	for _, f := range b {
		d2.Decode(f)
	}
	if pic, ok := d2.Latest(); !ok || pic.Width != 960 || pic.Height != 720 {
		t.Errorf("960×720 stream: %d×%d %v", pic.Width, pic.Height, ok)
	}
	if err := d.Close(); err != nil {
		t.Error(err)
	}
	if _, _, err := d.Decode(a[0]); err == nil {
		t.Error("Decode after Close")
	}
}

func mean(b []byte) float64 {
	var s int
	for _, v := range b {
		s += int(v)
	}
	return float64(s) / float64(len(b))
}

// VideoToolbox decodes every frame of the demo camera's live view (osmotest.Demo),
// past the end of its looped clip.
func TestVideoToolboxDecodesDemo(t *testing.T) {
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
	d, err := NewDecoder()
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	for i := 0; i < 95; i++ {
		select {
		case f := <-v.Frames():
			pic, ok, err := d.Decode(f)
			if err != nil || !ok || pic.Width != 1280 || pic.Height != 720 {
				t.Fatalf("frame %d (seq %d, key %v): ok %v, %d×%d, %v", i, f.Seq, f.Keyframe, ok, pic.Width, pic.Height, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("frame %d did not come", i)
		}
	}
}
