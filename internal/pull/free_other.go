//go:build !darwin && !linux && !freebsd && !windows

package pull

// diskFree is unknown here: the space check is skipped.
func diskFree(string) (int64, bool) { return 0, false }
