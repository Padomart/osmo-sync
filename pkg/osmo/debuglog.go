package osmo

import "osmo-sync/internal/debuglog"

// DebugLog is a debug log file: a timestamped record of every Bluetooth and UDP frame
// as a hex dump, plus the client's decisions. It never contains the camera's Wi-Fi
// password, the names of the user's Wi-Fi networks or the names of non-camera
// Bluetooth devices. A nil *DebugLog discards everything.
type DebugLog struct{ l *debuglog.Logger }

// OpenDebugLog creates (or truncates) the log file at path with mode 0600.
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
