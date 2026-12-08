package osmo

import (
	"time"

	"osmo-sync/internal/manifest"
	"osmo-sync/internal/pull"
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
