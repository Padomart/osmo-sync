// Package proclock is an exclusive lock between processes: one osmo-sync at a time
// talks to the camera. It is an OS file lock (flock, LockFileEx) on a file that also
// holds the owner's PID, for the message. The OS drops the lock when its process
// ends, however it ends, so a crash never leaves the camera locked.
package proclock

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// HeldError: another process holds the lock.
type HeldError struct {
	PID int // 0 if it could not be read
}

func (e *HeldError) Error() string {
	if e.PID > 0 {
		return fmt.Sprintf("another osmo-sync (PID %d) is using the camera", e.PID)
	}
	return "another osmo-sync is using the camera"
}

// ErrUnsupported: no file locks on this OS; Acquire then always succeeds.
var ErrUnsupported = errors.New("proclock: not supported on this OS")

// Lock is a held lock.
type Lock struct{ f *os.File }

// Acquire takes the lock at path (created with mode 0600 in a 0700 directory) without
// waiting: a *HeldError if another process, or another Lock of this one, holds it.
func Acquire(path string) (*Lock, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	ok, err := lockFile(f)
	if errors.Is(err, ErrUnsupported) {
		return &Lock{f}, nil
	}
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	if !ok {
		pid := readPID(f)
		f.Close()
		return nil, &HeldError{PID: pid}
	}
	if err := f.Truncate(0); err == nil {
		_, _ = f.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0)
	}
	return &Lock{f}, nil
}

func readPID(f *os.File) int {
	b := make([]byte, 32)
	n, _ := f.ReadAt(b, 0)
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b[:n])))
	return pid
}

// Release drops the lock. The file stays (removing a locked file races with the
// next owner); it is emptied.
func (l *Lock) Release() error {
	if l == nil || l.f == nil {
		return nil
	}
	_ = l.f.Truncate(0)
	err := unlockFile(l.f)
	if errors.Is(err, ErrUnsupported) {
		err = nil
	}
	if cerr := l.f.Close(); err == nil {
		err = cerr
	}
	l.f = nil
	return err
}
