package main

import (
	_ "embed"

	"fyne.io/systray"
	"github.com/wailsapp/wails/v2/pkg/runtime"
)

//go:embed tray.png
var trayIcon []byte

// Wails v2 has no tray API. fyne.io/systray runs next to it; on macOS it shares
// Wails's NSApplication (see tray_darwin.go).
func (a *App) startTray() (end func()) {
	runTray(func() {
		systray.SetTemplateIcon(trayIcon, trayIcon)
		systray.SetTooltip("osmo-sync")
		open := systray.AddMenuItem("Open window", "")
		sync := systray.AddMenuItem("Sync now", "")
		systray.AddSeparator()
		quit := systray.AddMenuItem("Quit", "")
		go func() {
			for {
				select {
				case <-open.ClickedCh:
					runtime.WindowShow(a.ctx)
				case <-sync.ClickedCh:
					runtime.WindowShow(a.ctx)
					go a.Sync()
				case <-quit.ClickedCh:
					runtime.Quit(a.ctx)
					return
				}
			}
		}()
	})
	return systray.Quit
}
