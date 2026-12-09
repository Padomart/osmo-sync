//go:build !darwin

package main

import "fyne.io/systray"

// Not tried: on Linux and Windows systray has its own loop, which needs no main thread.
func runTray(ready func()) { go systray.Run(ready, nil) }
