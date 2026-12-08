package main

import (
	"fmt"
	"os"

	"github.com/Padomart/osmo-sync/pkg/osmo/osmotest"
)

// startDemo points e at a simulated Osmo Action 5 Pro (osmotest.Demo): the files of
// a real one, its timing, no Bluetooth, no Wi-Fi changes. The config and the
// destination live in a temporary directory, as after an earlier sync; stop deletes
// it. Hidden flag --demo, for trying the UI and for recordings (docs/tui.tape).
func startDemo(e *env) (stop func(), err error) {
	dir, err := os.MkdirTemp("", "osmo-sync-demo-")
	if err != nil {
		return nil, err
	}
	scale := e.demoScale
	if scale <= 0 {
		scale = 1
	}
	cam := osmotest.Demo(scale)
	dest, err := osmotest.SeedDemo(dir, cam)
	if err != nil {
		cam.Close()
		os.RemoveAll(dir)
		return nil, fmt.Errorf("demo: %w", err)
	}
	e.transport, e.configDir = cam, dir
	fmt.Fprintf(e.stderr, "demo: a simulated camera; no Bluetooth, Wi-Fi untouched; files go to %s and are deleted at exit\n", dest)
	return func() {
		cam.Close()
		os.RemoveAll(dir)
	}, nil
}
