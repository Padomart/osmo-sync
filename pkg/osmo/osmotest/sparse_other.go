//go:build !windows

package osmotest

import "os"

// makeSparse does nothing: on Unix file systems Truncate leaves a hole.
func makeSparse(*os.File) error { return nil }
