// Command gui-mygo is a throwaway prototype of a desktop GUI for osmo-sync, built with MyGo's
// native UI. It talks only to pkg/osmo and runs against the simulated camera (osmotest.Demo):
// no Bluetooth, no Wi-Fi changes, a temporary config and destination folder.
package main

import (
	"fmt"
	"log"
	"os"
	"strconv"

	"github.com/Padomart/osmo-sync/pkg/osmo"
	"github.com/Padomart/osmo-sync/pkg/osmo/osmotest"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

func main() {
	// The demo camera and its config directory, exactly as `osmo-sync --demo` wires them.
	dir, err := os.MkdirTemp("", "osmo-gui-mygo-")
	if err != nil {
		log.Fatal(err)
	}
	scale := 1.0
	if v, err := strconv.ParseFloat(os.Getenv("OSMO_GUI_SCALE"), 64); err == nil && v > 0 {
		scale = v // slows the demo camera down, for screenshots
	}
	cam := osmotest.Demo(scale)
	dest, err := osmotest.SeedDemo(dir, cam)
	if err != nil {
		log.Fatal(err)
	}
	g := &gui{dest: dest, cam: cam}
	events := make(chan osmo.Event)
	g.client, err = osmo.New(osmo.Options{Events: events, Transport: cam, ConfigDir: dir})
	if err != nil {
		log.Fatal(err)
	}
	g.events = events
	fmt.Fprintf(os.Stderr, "demo: simulated camera; files go to %s (deleted at exit)\n", dest)
	g.initState()

	mygo.App.SetName("Osmo Sync")
	mygo.App.OnBeforeQuit(func(*mygo.QuitEvent) { g.quitting = true })
	mygo.App.OnWillQuit(func(*mygo.QuitEvent) {
		if g.tray != nil {
			g.tray.Destroy()
		}
		g.closeControl()
		cam.Close()
		os.RemoveAll(dir)
	})
	mygo.App.WhenReady(func() {
		g.win = mygo.NewWindow(mygo.WindowOptions{
			Title:     "Osmo Sync",
			Width:     760,
			Height:    680,
			MinWidth:  640,
			MinHeight: 520,
			Content:   ui.View(g.view),
		})
		// Closing the window keeps the app (and the tray icon) running.
		g.win.OnClose(func(e *mygo.CloseEvent) {
			if !g.quitting {
				e.PreventDefault()
				g.win.Hide()
			}
		})
		g.setupTray()
		go g.pump()
		go g.openControl()
		if spec := os.Getenv("OSMO_GUI_SCRIPT"); spec != "" {
			go g.script(spec)
		}
	})
	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}
