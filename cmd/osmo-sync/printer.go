package main

import (
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/Padomart/osmo-sync/pkg/osmo"
)

// printer renders a client's events: as the human-readable lines osmo-sync has always
// printed, or with --json as one JSON object per line (docs/EVENTS.md).
type printer struct {
	out, errOut io.Writer
	json        bool
	tty         bool   // draw the in-place progress line
	dumpPath    string // announced before listing, if set
	failed      bool   // an "error" event went out
	inLine      bool   // a progress line is open
	announced   bool
	watch       bool // print every camera status (status --watch)
	control     bool // a control command: print the camera's status before it
	live        bool // live: print every status change
	shown       bool // that status is printed
}

func (p *printer) handle(e osmo.Event) {
	switch e := e.(type) {
	case cliLine:
		if !p.json {
			p.line(false, "%s", e.text)
		}
		return
	case cliJSON:
		if p.json {
			p.writeJSON(e.typ, e.v)
		}
		return
	}
	if p.json {
		if _, ok := e.(osmo.Failure); ok {
			p.failed = true
		}
		p.writeJSON(e.Type(), e)
		return
	}
	p.text(e)
}

// writeJSON writes {"type":…,"time":…, <fields of v>}.
func (p *printer) writeJSON(typ string, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		b = []byte(fmt.Sprintf(`{"marshal_error":%q}`, err.Error()))
	}
	head := fmt.Sprintf(`{"type":%q,"time":%q`, typ, time.Now().Format(time.RFC3339Nano))
	if len(b) > 2 {
		head += "," + string(b[1:])
	} else {
		head += "}"
	}
	fmt.Fprintln(p.out, head)
}

// line prints a full line, first closing an open progress line: replaced in place
// for detail lines (clear), ended with a newline otherwise.
func (p *printer) line(clear bool, format string, a ...any) {
	if p.inLine {
		if clear {
			fmt.Fprint(p.out, "\r\x1b[K")
		} else {
			fmt.Fprintln(p.out)
		}
		p.inLine = false
	}
	fmt.Fprintf(p.out, format+"\n", a...)
}

// end closes an open progress line.
func (p *printer) end() {
	if p.inLine {
		fmt.Fprintln(p.out)
		p.inLine = false
	}
}

func (p *printer) text(e osmo.Event) {
	switch e := e.(type) {
	case osmo.ScanStarted:
		if e.Find {
			p.line(false, "looking for the camera (up to %s)...", e.Timeout)
		} else {
			p.line(false, "scanning for %s...", e.Timeout)
		}
	case osmo.CameraFound:
		if !e.Selected {
			return
		}
		c := e.Camera
		suffix := ""
		if !e.Identified {
			suffix = " (not identified as an Action 5 Pro)"
		}
		p.line(false, "found %s  rssi %d  model %s  id %s%s", c.Name, c.RSSI, c.Model, c.ID, suffix)
	case osmo.PairingStarted:
		if e.Explicit {
			p.line(false, "pairing with the %s...", e.Identity)
		} else {
			p.line(false, "waking the camera over BLE (%s)...", e.Identity)
		}
	case osmo.RemoteConnecting:
		if e.Pair {
			p.line(false, "connecting to the camera as a remote (first time: it asks for confirmation)...")
		} else {
			p.line(false, "connecting to the camera as a remote...")
		}
	case osmo.RemoteConnected:
		p.line(false, "  connected; reading the camera status")
	case osmo.StatusReport:
		switch {
		case p.watch:
			p.line(false, "%s  %s", time.Now().Format("15:04:05"), e.Status.Summary())
		case p.live:
			p.line(false, "  camera: %s", e.Status.Summary())
		case p.control && !p.shown:
			p.shown = true
			p.line(false, "  camera: %s", e.Status.Summary())
		}
	case osmo.ControlAcked:
		p.line(false, "  the camera accepted the command; waiting for its status to confirm it...")
	case osmo.ApprovalNeeded:
		if e.Code > 0 {
			p.line(false, "\n  >>> Confirm on the camera screen: it shows the code %d (waiting up to %d s) <<<\n", e.Code, int(e.Timeout.Seconds()))
		} else {
			p.line(false, "\n  >>> Confirm the pairing request on the camera screen (waiting up to %d s) <<<\n", int(e.Timeout.Seconds()))
		}
	case osmo.WiFiConnecting:
		p.line(false, "joining the camera's Wi-Fi %q on %s...", e.SSID, e.Interface)
	case osmo.WiFiConnected:
		p.line(false, "  on the camera network as %s", e.Address)
	case osmo.DatalinkOpening:
		p.line(false, "opening the datalink...")
	case osmo.ListStarted:
		if p.dumpPath != "" && !p.announced {
			p.announced = true
			p.line(false, "saving raw list frames to %s", p.dumpPath)
		}
		p.line(false, "listing media...")
	case osmo.SeriesExpanding:
		p.line(false, "expanding %d series...", e.Count)
	case osmo.Listed:
		if e.StorageTotal > 0 {
			p.line(false, "  camera storage (active store): %s free of %s", osmo.HumanBytes(e.StorageFree), osmo.HumanBytes(e.StorageTotal))
		}
	case osmo.SyncSince:
		switch {
		case e.Since.IsZero():
			p.line(false, "sync: every file on the camera")
		case e.Since.Equal(e.Through):
			by := ""
			if e.ByNumber {
				by = " or numbered after it"
			}
			p.line(false, "sync: files taken from %s on (camera clock)%s, new since the last sync at %s",
				e.Since.Format("2006-01-02 15:04:05"), by, e.LastSync.Local().Format("2006-01-02 15:04"))
		default:
			p.line(false, "sync: files taken from %s on (camera clock)", e.Since.Format("2006-01-02 15:04:05"))
		}
	case osmo.PullPlanned:
		p.line(false, "%d files on the camera, %d to consider, %d to download (%s) -> %s", e.OnCamera, e.Considered, e.ToDownload, osmo.HumanBytes(e.TotalBytes), e.Dest)
	case osmo.FileProgress:
		if !p.tty {
			return
		}
		pct := 0.0
		if e.Size > 0 {
			pct = 100 * float64(e.Done) / float64(e.Size)
		}
		fmt.Fprintf(p.out, "\r\x1b[K[%d/%d] %s %5.1f%% %s/%s %s/s  all %s/%s", e.Index, e.Count, e.Name, pct,
			osmo.HumanBytes(e.Done), osmo.HumanBytes(e.Size), osmo.HumanBytes(int64(e.BytesPerSec)), osmo.HumanBytes(e.AllDone), osmo.HumanBytes(e.AllTotal))
		p.inLine = true
	case osmo.FileDone:
		p.line(true, "  [%d/%d] %s  %s in %s", e.Index, e.Count, e.Dest, osmo.HumanBytes(e.Bytes), e.Elapsed.Round(time.Second))
	case osmo.FileFailed:
		p.line(true, "  [%d/%d] FAILED %s", e.Index, e.Count, e.Err)
	case osmo.WiFiRestoring:
		p.line(false, "restoring Wi-Fi...")
	case osmo.WiFiRestored:
		if e.Err != "" {
			p.end()
			fmt.Fprintf(p.errOut, "warning: %s\n", e.Err)
		}
	case osmo.ProbeListening:
		p.line(false, "listening for %s (Ctrl-C to stop)...", e.Duration)
	case osmo.ProbeFrame:
		note := ""
		if e.Note != "" {
			note = "  " + e.Note
		}
		p.line(false, "  %+7.3fs %s  %s%s", e.At.Seconds(), e.Char, e.Desc, note)
	case osmo.LiveViewStarted:
		p.line(false, "  live view up on %s; waiting for the first picture...", e.Interface)
	case osmo.LiveViewState:
		p.line(false, "  picture: %s", e.State)
	case osmo.LiveViewEnded:
		msg := fmt.Sprintf("live view ended (%s) after %s: %d frames, %d dropped, %d lost", e.Reason,
			e.Duration.Round(time.Second), e.Frames, e.Dropped, e.Lost)
		if e.Err != "" {
			msg += ": " + e.Err
		}
		p.line(false, "%s", msg)
	case osmo.Note:
		p.line(true, "  %s", e.Message)
	case osmo.Warning:
		p.line(true, "  WARNING: %s", e.Message)
	}
	// Paired, Connected, Disconnected, ListPage, FileStarted, FileSkipped, PullDone,
	// BatteryRead, RemoteDisconnected, ControlDone and Failure print nothing: the commands print results and errors.
}
