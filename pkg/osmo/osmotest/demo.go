package osmotest

import (
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"time"

	"github.com/Padomart/osmo-sync/internal/config"
	"github.com/Padomart/osmo-sync/internal/manifest"
	"github.com/Padomart/osmo-sync/pkg/osmo"
)

// DemoClip is a synthetic 3 s clip (FFmpeg's gradients pattern, no camera footage)
// in the form of the A5P's preview: 1280×720, 30 frames a second, High profile, no
// B-frames, a keyframe a second. Demo's live view plays it in a loop. Made with
//
//	ffmpeg -f lavfi -i gradients=size=1280x720:rate=30:duration=3:speed=0.02:seed=1 \
//	  -c:v libx264 -profile:v high -level 3.2 -pix_fmt yuv420p -bf 0 -g 30 -keyint_min 30 \
//	  -sc_threshold 0 -crf 30 -x264-params aud=1:sliced-threads=0:threads=1 -f h264 demo-720p.h264
//
//go:embed demo-720p.h264
var DemoClip []byte

// DemoFresh is how many of the newest items (a burst counts as one) the demo camera
// has that were not there at the last sync.
const DemoFresh = 5

// Demo returns a fake Osmo Action 5 Pro holding the files of a real one (49 files,
// with a 9-frame burst), timed like the real camera: a second to find it, a few to
// wake it and join its Wi-Fi, a second or two to list, and downloads at 55 MiB/s.
// Its live view plays DemoClip at the A5P's pace: 30 frames a second, a keyframe a
// second, about 2 s of pause while a photo is saved.
// scale multiplies every delay (1: real time) and divides the speed; tests use a
// small one. Nothing touches Bluetooth or Wi-Fi. osmo-sync --demo runs against it.
func Demo(scale float64) *Transport {
	raw := manifest.A5PSeriesDump()
	d := func(sec float64) time.Duration { return time.Duration(sec * scale * float64(time.Second)) }
	rate := int64(55 << 20)
	if scale > 0 {
		rate = int64(float64(rate) / scale)
	}
	return New(Camera{
		Files: osmo.DecodeDump(raw), Dump: raw, Proxies: true,
		ScanDelay: d(1.2), WakeDelay: d(1.6), JoinDelay: d(3.5), OpenDelay: d(0.8),
		ListDelay: d(1.5), RestoreDelay: d(1.5), BytesPerSec: rate,
		RemoteDelay: d(1.2), StatusEvery: d(0.5), ModeSwitchTime: d(1.2), PhotoTime: d(1),
		LiveFrameEvery: max(d(1.0/30), time.Millisecond), LiveKeyEvery: 30, LivePhotoPause: d(1), LiveClip: DemoClip,
	})
}

var fileNumber = regexp.MustCompile(`^[A-Za-z]+_\d{14}_(\d{4})(?:[_.]|$)`)

// SeedDemo prepares dir as osmo-sync's config directory as if this computer had
// paired with the demo camera t and synced it before its DemoFresh newest items were
// shot. Settings.Dest is dir/Osmo, where the files of that sync are put as
// placeholders of the right size (sparse where the file system allows), so that they
// count as downloaded. It returns the destination.
func SeedDemo(dir string, t *Transport) (string, error) {
	files := t.files()
	sort.SliceStable(files, func(i, j int) bool { return files[i].Taken.After(files[j].Taken) })
	// The newest DemoFresh items, a series counting once.
	fresh := map[string]bool{}
	var through osmo.File
	for _, f := range files {
		key := f.Series
		if key == "" {
			key = f.Path
		}
		if len(fresh) == DemoFresh && !fresh[key] {
			through = f
			break
		}
		fresh[key] = true
	}
	dest := filepath.Join(dir, "Osmo")

	c, err := config.LoadDir(dir)
	if err != nil {
		return "", err
	}
	storage, _ := through.Storage.MarshalText()
	numbers := map[string]int{}
	if m := fileNumber.FindStringSubmatch(through.Name); m != nil {
		n, _ := strconv.Atoi(m[1])
		numbers[string(storage)+":"+path.Dir(through.Path)] = n
	}
	paired := through.Taken.AddDate(0, 0, -30)
	c.Cameras = map[string]*config.Camera{t.cam.ID: {
		Name: t.cam.Name, SSID: t.cam.SSID, Password: t.cam.Password, PairedAt: paired, Identifier: c.Identifier,
		LastSync: through.Taken.Add(2 * time.Hour), SyncedThrough: through.Taken, SyncedNumbers: numbers,
	}}
	c.Settings.Dest = dest
	if err := c.Save(); err != nil {
		return "", err
	}

	for _, f := range files {
		if !f.Taken.After(through.Taken) {
			err := Placeholder(osmo.LocalPath(dest, f), max(f.Size, f.SizeHint))
			if err != nil && !errors.Is(err, ErrNoSparse) { // without sparse files, big ones are left out
				return "", fmt.Errorf("demo folder: %w", err)
			}
		}
	}
	return dest, nil
}

// ErrNoSparse: the file system cannot make the file sparse, and it is too big to
// allocate for a test or a demo.
var ErrNoSparse = errors.New("no sparse files on this file system")

// Placeholder creates path (and its directory) as a file of size bytes without
// writing them, so that it counts as downloaded. The file is sparse: on Unix a
// truncated file is; on NTFS it is marked sparse first, otherwise Windows would
// reserve the whole size on disk. Where that fails, a file over 64 MiB is removed
// again and ErrNoSparse returned.
func Placeholder(path string, size int64) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if err := makeSparse(f); err != nil && size > 64<<20 {
		f.Close()
		if rmErr := os.Remove(path); rmErr != nil {
			return rmErr
		}
		return fmt.Errorf("%s: %w (%v)", path, ErrNoSparse, err)
	}
	if err := f.Truncate(size); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
