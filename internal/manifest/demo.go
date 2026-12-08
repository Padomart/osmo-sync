package manifest

import _ "embed"

// a5pSeries is a real list dump from an Osmo Action 5 Pro: 41 records on internal
// storage, one of them a 9-frame burst, with the burst's expand answer
// (`list --dump-manifest`, 2026-12-08; checked in TestA5PBurstExpand).
//
//go:embed testdata/a5p_series_41.bin
var a5pSeries []byte

// A5PSeriesDump returns the dump the demo camera (osmotest.Demo) serves.
func A5PSeriesDump() []byte { return append([]byte(nil), a5pSeries...) }
