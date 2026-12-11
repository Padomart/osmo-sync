package video

import (
	"errors"
	"runtime"
	"testing"
)

func TestNewDecoderPlatforms(t *testing.T) {
	d, err := NewDecoder()
	switch {
	case runtime.GOOS == "darwin" && err != nil:
		t.Errorf("macOS: %v", err)
	case runtime.GOOS != "darwin" && !errors.Is(err, ErrNoDecoder):
		t.Errorf("%s: err = %v, want ErrNoDecoder", runtime.GOOS, err)
	}
	if d != nil {
		d.Close()
	}
}
