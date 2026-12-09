package main

/*
#cgo darwin LDFLAGS: -framework Cocoa
#include <dispatch/dispatch.h>

// systray's own nativeStart (a C function of its cgo package): it creates the
// NSStatusItem and must run on the main thread. Wails calls OnStartup on a
// goroutine, so hop to the main queue by hand.
extern void nativeStart(void);
static void startTrayOnMain(void) {
	dispatch_async(dispatch_get_main_queue(), ^{ nativeStart(); });
}
*/
import "C"

import "fyne.io/systray"

func runTray(ready func()) {
	systray.Register(ready, nil)
	C.startTrayOnMain()
}
