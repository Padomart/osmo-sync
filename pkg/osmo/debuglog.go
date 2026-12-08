package osmo

import (
	"os"
	"path/filepath"

	"github.com/Padomart/osmo-sync/internal/debuglog"
)

// KeepLogs is how many debug logs NewDebugLog keeps in its directory.
const KeepLogs = 20

// LogDir is where debug logs go unless a path is given: <user cache dir>/osmo-sync/logs
// (~/Library/Caches on macOS, $XDG_CACHE_HOME or ~/.cache on Linux, %LocalAppData% on
// Windows).
func LogDir() (string, error) {
	d, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "osmo-sync", "logs"), nil
}

// NewDebugLog starts a new log named after the current time in dir (LogDir when
// empty; created with mode 0700) and deletes all but the newest KeepLogs logs there.
// Other files in dir are left alone.
func NewDebugLog(dir string) (*DebugLog, error) {
	if dir == "" {
		d, err := LogDir()
		if err != nil {
			return nil, err
		}
		dir = d
	}
	l, err := debuglog.Create(dir, KeepLogs)
	if err != nil {
		return nil, err
	}
	return &DebugLog{l}, nil
}

// DebugLog is a debug log file: a timestamped record of every Bluetooth and UDP frame
// as a hex dump, plus the client's decisions. It never contains the camera's Wi-Fi
// password, the names of the user's Wi-Fi networks or the names of non-camera
// Bluetooth devices. A nil *DebugLog discards everything.
type DebugLog struct{ l *debuglog.Logger }

// OpenDebugLog creates (or truncates) the log file at path with mode 0600. It is not
// rotated.
func OpenDebugLog(path string) (*DebugLog, error) {
	l, err := debuglog.Open(path)
	if err != nil {
		return nil, err
	}
	return &DebugLog{l}, nil
}

// Path is the log file's path.
func (d *DebugLog) Path() string {
	if d == nil {
		return ""
	}
	return d.l.Path()
}

// Logf adds a line to the log.
func (d *DebugLog) Logf(format string, a ...any) {
	if d != nil {
		d.l.Eventf(format, a...)
	}
}

// Close closes the log file.
func (d *DebugLog) Close() error {
	if d == nil {
		return nil
	}
	return d.l.Close()
}

func (d *DebugLog) logger() *debuglog.Logger {
	if d == nil {
		return nil
	}
	return d.l
}
