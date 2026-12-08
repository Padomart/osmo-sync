package osmo

import (
	"os"
	"time"

	"github.com/Padomart/osmo-sync/internal/manifest"
	"github.com/Padomart/osmo-sync/internal/pull"
)

// DecodeDump decodes a raw list dump (ListOptions.Dump, `osmo-sync list
// --dump-manifest`) without a camera, as a live listing would.
func DecodeDump(raw []byte) []File { return fromManifest(manifest.Replay(raw)) }

func fromManifest(in []manifest.File) []File {
	out := make([]File, 0, len(in))
	for _, f := range in {
		k := KindUnknown
		switch {
		case f.IsVideo() || f.MediaType == 0x03:
			k = KindVideo
		case f.MediaType == 0x04:
			k = KindPanorama
		case f.MediaType == 0x00 || f.Ext == "JPG" || f.Ext == "DNG":
			k = KindPhoto
		}
		taken, _ := pull.Date(f)
		file := File{
			Name: f.Name(), Path: f.Path, Ext: f.Ext, Kind: k, Storage: Storage(f.Store),
			Size: f.Size, SizeHint: f.SizeHint, Duration: time.Duration(f.Duration) * time.Second,
			Taken: taken, Modified: f.MTime, ProxyExt: f.ProxyExt, Resolution: f.Resolution, FPS: f.FPS,
		}
		if file.Storage != StorageSD && file.Storage != StorageInternal {
			file.Storage = StorageUnknown
		}
		if f.SubIndex() > 0 {
			file.Series, file.SeriesIndex = f.GroupKey(), f.SubIndex()
		}
		out = append(out, file)
	}
	return out
}

func toManifest(in []File) []manifest.File {
	out := make([]manifest.File, 0, len(in))
	for _, f := range in {
		mt := -1
		switch f.Kind {
		case KindPhoto:
			mt = 0x00
		case KindVideo:
			mt = 0x03
		case KindPanorama:
			mt = 0x04
		}
		out = append(out, manifest.File{
			Path: f.Path, Ext: f.Ext, ProxyExt: f.ProxyExt, Size: f.Size, SizeHint: f.SizeHint,
			Duration: int(f.Duration / time.Second), MediaType: mt, Store: int(f.Storage), MTime: f.Modified,
		})
	}
	return out
}

// LocalPath is where Pull saves f in dest: dest/YYYY-MM-DD/<name>. A leading ~ in dest
// is the home directory.
func LocalPath(dest string, f File) string {
	if d, err := ExpandHome(dest); err == nil {
		dest = d
	}
	return pull.Plan(toManifest([]File{f}), dest, false, time.Time{})[0].Dest
}

// Downloaded reports whether Pull would skip f as already in dest: a local file of the
// same size, or any local file when the list gives no size (files over 4 GiB, unless
// their size candidate matches).
func Downloaded(dest string, f File) bool {
	st, err := os.Stat(LocalPath(dest, f))
	if err != nil || !st.Mode().IsRegular() {
		return false
	}
	switch {
	case f.Size > 0:
		return st.Size() == f.Size
	case f.SizeHint > 0:
		return st.Size() == f.SizeHint
	}
	return true
}
