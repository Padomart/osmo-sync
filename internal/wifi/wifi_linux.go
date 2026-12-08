package wifi

import "github.com/Padomart/osmo-sync/internal/debuglog"

// New returns the Linux backend (NetworkManager's nmcli).
func New(log *debuglog.Logger) (Backend, error) { return &NetworkManager{Log: log}, nil }
