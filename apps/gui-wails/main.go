// Command gui-wails is a throwaway prototype of a desktop GUI for osmo-sync on Wails v2.
// It only talks to the simulated camera (osmotest.Demo): no Bluetooth, no Wi-Fi.
package main

import (
	"context"
	"embed"
	"os"
	"time"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/mac"
	"github.com/wailsapp/wails/v2/pkg/options/windows"
)

//go:embed all:frontend
var assets embed.FS

func main() {
	start := time.Now()
	app := &App{}
	var endTray func()
	err := wails.Run(&options.App{
		Title:             "osmo-sync",
		Width:             920,
		Height:            760,
		MinWidth:          720,
		MinHeight:         560,
		HideWindowOnClose: true, // closing keeps the tray icon; Quit is in its menu
		AssetServer:       &assetserver.Options{Assets: assets},
		OnStartup: func(ctx context.Context) {
			app.startup(ctx)
			endTray = app.startTray()
		},
		OnShutdown: func(ctx context.Context) {
			if endTray != nil {
				endTray()
			}
			app.shutdown(ctx)
		},
		OnDomReady: func(context.Context) { // OSMO_TIMING=1: startup time, for the prototype report
			if os.Getenv("OSMO_TIMING") != "" {
				println("dom ready after", time.Since(start).String())
			}
		},
		Bind:    []any{app},
		Mac:     &mac.Options{About: &mac.AboutInfo{Title: "osmo-sync (Wails prototype)"}},
		Windows: &windows.Options{Theme: windows.SystemDefault},
	})
	if err != nil {
		println("error:", err.Error())
	}
}
