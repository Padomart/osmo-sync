package wifi

import "github.com/Padomart/osmo-sync/internal/debuglog"

// New returns the macOS backend (networksetup).
func New(log *debuglog.Logger) (Backend, error) { return &Mac{Log: log}, nil }
