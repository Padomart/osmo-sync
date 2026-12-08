package debuglog

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Log files in a log directory are named prefix + time + suffix; only files named
// that way are ever rotated away.
const (
	prefix = "osmo-sync-"
	suffix = ".log"
)

// Create starts a new log in dir (created with mode 0700 if needed), named after the
// current time, and then deletes all but the newest keep logs there, the new one
// included. Files in dir that are not osmo-sync logs are left alone.
func Create(dir string, keep int) (*Logger, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	stamp := time.Now().Format("20060102-150405")
	var f *os.File
	var path string
	for n := 0; ; n++ {
		path = filepath.Join(dir, prefix+stamp+suffix)
		if n > 0 {
			path = filepath.Join(dir, fmt.Sprintf("%s%s-%d%s", prefix, stamp, n, suffix))
		}
		var err error
		f, err = os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			break
		}
		if !errors.Is(err, fs.ErrExist) || n >= 99 {
			return nil, err
		}
	}
	l := &Logger{w: f, f: f, t0: time.Now(), path: path}
	l.Eventf("osmo-sync debug log, started %s", l.t0.Format(time.RFC3339Nano))
	if err := Rotate(dir, keep); err != nil {
		l.Eventf("rotating old logs: %v", err)
	}
	return l, nil
}

// Rotate deletes all but the newest keep osmo-sync logs in dir (by modification
// time, then name).
func Rotate(dir string, keep int) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	type log struct {
		name string
		mod  time.Time
	}
	var logs []log
	for _, e := range entries {
		name := e.Name()
		if !e.Type().IsRegular() || !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, suffix) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		logs = append(logs, log{name, info.ModTime()})
	}
	sort.Slice(logs, func(i, j int) bool {
		if !logs[i].mod.Equal(logs[j].mod) {
			return logs[i].mod.After(logs[j].mod)
		}
		return logs[i].name > logs[j].name
	})
	var errs []error
	for _, l := range logs[min(keep, len(logs)):] {
		if err := os.Remove(filepath.Join(dir, l.name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
