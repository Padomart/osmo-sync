package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// script runs the steps of OSMO_GUI_SCRIPT, e.g. "wait=2,sync,wait=8,tab=1": a test hook that
// drives the window without synthetic mouse events (for screenshots).
func (g *gui) script(spec string) {
	for _, step := range strings.Split(spec, ",") {
		name, arg, _ := strings.Cut(step, "=")
		n, _ := strconv.Atoi(arg)
		if name == "wait" {
			time.Sleep(time.Duration(n) * time.Second)
			continue
		}
		if name == "shot" { // the framework's own off-screen capture of the window content
			if png, err := g.win.CapturePage(); err == nil {
				os.WriteFile(filepath.Join(os.Getenv("OSMO_GUI_SHOTS"), arg+".png"), png, 0o644)
			}
			continue
		}
		done := make(chan struct{})
		g.post(func() {
			defer close(done)
			switch name {
			case "tab":
				g.tab.Set(n)
			case "sync":
				g.syncNow()
			case "load":
				g.loadList()
			case "select":
				rows := g.files.Peek()
				for i := 0; i < n && i < len(rows); i++ {
					g.sel.Add(rows[i].Path)
				}
			case "download":
				g.downloadSelected()
			case "cancel":
				g.cancelRun()
			case "shutter":
				g.shutter()
			case "mode":
				g.setMode(arg)
			case "hide":
				g.win.Hide()
			case "show":
				g.showWindow()
			case "tray":
				g.tray.PopUpMenu()
			}
		})
		<-done
	}
}
