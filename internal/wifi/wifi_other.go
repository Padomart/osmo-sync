//go:build !darwin && !linux && !windows

package wifi

import (
	"fmt"
	"runtime"

	"github.com/Padomart/osmo-sync/internal/debuglog"
)

// New reports that this OS has no Wi-Fi backend.
func New(log *debuglog.Logger) (Backend, error) {
	return nil, fmt.Errorf("%w (%s): supported are macOS, Linux (NetworkManager) and Windows", ErrUnsupported, runtime.GOOS)
}
