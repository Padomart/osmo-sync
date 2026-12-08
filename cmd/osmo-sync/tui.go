package main

import (
	"fmt"
	"strings"
	"time"

	"osmo-sync/internal/tui"
	"osmo-sync/pkg/osmo"
)

// runTUI opens the interactive UI (osmo-sync with no command, in a terminal).
func runTUI(g *globals, e env) int {
	err := tui.Run(tui.Options{
		ForceDebug: g.debug || g.logPath != "",
		Client: func(events chan<- osmo.Event, debug bool) (*osmo.Client, string, func(), error) {
			var log *osmo.DebugLog
			if debug {
				path := g.logPath
				if path == "" {
					path = "osmo-sync-debug-" + time.Now().Format("20060102-150405") + ".log"
				}
				l, err := osmo.OpenDebugLog(path)
				if err != nil {
					return nil, "", nil, fmt.Errorf("open debug log: %w", err)
				}
				log = l
				log.Logf("interactive UI, args: %s", strings.Join(g.args, " "))
			}
			c, err := osmo.New(osmo.Options{
				Camera: g.camera, WiFiTimeout: g.wifiTimeout, HomeWiFi: g.homeWiFi,
				SharedIdentifier: g.sharedIdentifier, Keepalive: g.keepalive, SyncTime: g.syncTime,
				Events: events, DebugLog: log, Transport: e.transport,
			})
			if err != nil {
				log.Close()
				return nil, "", nil, err
			}
			if log == nil {
				return c, "", nil, nil
			}
			return c, log.Path(), func() { log.Close() }, nil
		},
	})
	if err != nil {
		fmt.Fprintf(e.stderr, "error: %v\n", err)
		if h := hint(g, err); h != "" {
			fmt.Fprintf(e.stderr, "hint: %s\n", h)
		}
		return 1
	}
	return 0
}
