package tui

import (
	"fmt"

	"github.com/Padomart/osmo-sync/pkg/osmo"
)

// phaseOf describes what the core is doing, from one of its events; "" if the event
// is not a step of its own.
func phaseOf(e osmo.Event) string {
	switch e := e.(type) {
	case osmo.ScanStarted:
		return "Looking for the camera over Bluetooth…"
	case osmo.CameraFound:
		if e.Selected {
			return "Found " + e.Camera.Name
		}
	case osmo.PairingStarted:
		return "Waking the camera over Bluetooth…"
	case osmo.ApprovalNeeded:
		return "Waiting for you to confirm on the camera screen…"
	case osmo.Paired:
		return "Paired with " + e.Camera.Name
	case osmo.WiFiConnecting:
		return fmt.Sprintf("Joining the camera's Wi-Fi %q (no internet until it is restored)…", e.SSID)
	case osmo.WiFiConnected:
		return "On the camera's Wi-Fi: no internet until it is restored"
	case osmo.DatalinkOpening:
		return "Opening the camera's data link…"
	case osmo.Connected:
		return "Connected to " + e.Camera.Name
	case osmo.ListStarted:
		return "Reading the list of files…"
	case osmo.ListPage:
		return fmt.Sprintf("Reading the list of files (page %d)…", e.Page)
	case osmo.SeriesExpanding:
		return fmt.Sprintf("Expanding %d series…", e.Count)
	case osmo.Listed:
		return fmt.Sprintf("%d files on the camera", len(e.Files))
	case osmo.PullPlanned:
		return fmt.Sprintf("%d files on the camera, %d to consider, %d to download", e.OnCamera, e.Considered, e.ToDownload)
	case osmo.FileStarted:
		return "Downloading…"
	case osmo.PullDone:
		return "Downloads finished"
	case osmo.WiFiRestoring:
		return "Restoring Wi-Fi…"
	case osmo.WiFiRestored:
		if e.Err != "" {
			return "Could not restore Wi-Fi: pick your network by hand"
		}
		return "Back on the usual Wi-Fi"
	case osmo.RemoteConnecting:
		return "Connecting to the camera as a Bluetooth remote…"
	case osmo.RemoteConnected:
		return "Connected over Bluetooth"
	case osmo.ProbeListening:
		return fmt.Sprintf("Listening to the camera for %s…", e.Duration)
	}
	return ""
}

// rate formats a transfer rate.
func rate(bps float64) string {
	if bps <= 0 {
		return "–"
	}
	return osmo.HumanBytes(int64(bps)) + "/s"
}

// eta is the time left for left bytes at bps, rounded to seconds.
func eta(left int64, bps float64) string {
	if bps <= 0 || left <= 0 {
		return "–"
	}
	s := int(float64(left)/bps + 0.5)
	if s >= 3600 {
		return fmt.Sprintf("%dh%02dm", s/3600, s/60%60)
	}
	return fmt.Sprintf("%dm%02ds", s/60, s%60)
}

// pct is done/total as 0..1.
func pct(done, total int64) float64 {
	if total <= 0 {
		return 0
	}
	return min(float64(done)/float64(total), 1)
}
