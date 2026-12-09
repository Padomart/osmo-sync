//go:build !unix && !windows

package proclock

import "os"

func lockFile(*os.File) (bool, error) { return false, ErrUnsupported }
func unlockFile(*os.File) error       { return ErrUnsupported }
