package wifi

import "osmo-sync/internal/debuglog"

// New returns the Windows backend (netsh wlan).
func New(log *debuglog.Logger) (Backend, error) { return &Netsh{Log: log}, nil }
