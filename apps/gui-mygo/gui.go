package main

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Padomart/osmo-sync/pkg/osmo"
	"github.com/Padomart/osmo-sync/pkg/osmo/osmotest"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// fileRow is one line of the file list. Path is its key.
type fileRow struct {
	osmo.File
	Done bool // already in the destination folder
}

// gui holds the app. Signals are read and written on the main thread only; background
// goroutines change them through post (Window.Update).
type gui struct {
	client *osmo.Client
	cam    *osmotest.Transport
	events chan osmo.Event
	dest   string

	win      *mygo.Window
	tray     *mygo.Tray
	quitting bool

	// opMu serializes work on the client; ctlMu guards ctl.
	opMu  sync.Mutex
	ctlMu sync.Mutex
	ctl   *osmo.Control
	// cancel stops the running operation (main thread).
	cancel context.CancelFunc

	tab        *ui.Signal[int]
	busy       *ui.Signal[bool]
	opName     *ui.Signal[string] // "sync", "list", "download", ""
	camName    *ui.Signal[string]
	battery    *ui.Signal[float64]
	lastSync   *ui.Signal[string]
	storage    *ui.Signal[string]
	link       *ui.Signal[string] // the Bluetooth control link: "off", "connecting", "live"
	phase      *ui.Signal[string]
	wifi       *ui.Signal[string]
	wifiBad    *ui.Signal[bool]
	overall    *ui.Signal[float64]
	overallTxt *ui.Signal[string]
	current    *ui.Signal[float64]
	currentTxt *ui.Signal[string]
	result     *ui.Signal[string]
	failed     *ui.Signal[bool]

	files   *ui.Signal[[]fileRow]
	sel     *ui.Set[string]
	listTxt *ui.Signal[string]

	status    *ui.Signal[osmo.CameraStatus]
	modeSel   *ui.Signal[string]
	now       *ui.Signal[time.Time]
	recSince  time.Time // main thread
	ticking   bool      // main thread
	ctlBusy   *ui.Signal[bool]
	ctlNotice *ui.Signal[string]
}

func (g *gui) initState() {
	g.tab = ui.NewSignal(0)
	g.busy = ui.NewSignal(false)
	g.opName = ui.NewSignal("")
	g.camName = ui.NewSignal("Osmo Action 5 Pro")
	g.battery = ui.NewSignal(0.0)
	g.lastSync = ui.NewSignal("never")
	g.storage = ui.NewSignal("")
	g.link = ui.NewSignal("off")
	g.phase = ui.NewSignal("Idle")
	g.wifi = ui.NewSignal("Wi-Fi: normal, not switched")
	g.wifiBad = ui.NewSignal(false)
	g.overall = ui.NewSignal(0.0)
	g.overallTxt = ui.NewSignal("")
	g.current = ui.NewSignal(0.0)
	g.currentTxt = ui.NewSignal("")
	g.result = ui.NewSignal("")
	g.failed = ui.NewSignal(false)
	g.files = ui.NewSignalFunc([]fileRow(nil), nil)
	g.sel = ui.NewSet[string]()
	g.listTxt = ui.NewSignal("Press Load to read the camera's file list.")
	g.status = ui.NewSignal(osmo.CameraStatus{})
	g.modeSel = ui.NewSignal("video")
	g.now = ui.NewSignal(time.Now())
	g.ctlBusy = ui.NewSignal(false)
	g.ctlNotice = ui.NewSignal("")
	if k := g.client.Known(); len(k) > 0 {
		g.camName.Set(k[0].Name)
		g.lastSync.Set(fmtTime(k[0].History.LastSync))
	}
}

func fmtTime(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	return t.Local().Format("2006-01-02 15:04")
}

// post runs fn on the main thread.
func (g *gui) post(fn func()) { g.win.Update(fn) }

// pump forwards the core's events to the main thread. The core blocks on a send, so it
// must keep reading.
func (g *gui) pump() {
	for e := range g.events {
		g.post(func() { g.handle(e) })
	}
}

// handle turns one core event into signal changes.
func (g *gui) handle(e osmo.Event) {
	switch e := e.(type) {
	case osmo.ScanStarted:
		g.setPhase("Looking for the camera over Bluetooth…")
	case osmo.CameraFound:
		if e.Selected {
			g.camName.Set(e.Camera.Name)
		}
	case osmo.PairingStarted:
		g.setPhase("Waking the camera…")
	case osmo.ApprovalNeeded:
		g.setPhase("Confirm the request on the camera screen")
		if !g.busy.Peek() {
			g.ctlNotice.Set("Confirm the request on the camera screen")
		}
	case osmo.BatteryRead:
		g.battery.Set(float64(e.Battery.Percent))
	case osmo.WiFiConnecting:
		g.setPhase("Joining the camera's Wi-Fi…")
		g.wifi.Set("Wi-Fi: joining the camera network…")
	case osmo.WiFiConnected:
		g.wifi.Set("Wi-Fi: on the camera network, no internet until restored")
		g.wifiBad.Set(true)
	case osmo.DatalinkOpening:
		g.setPhase("Opening the camera's datalink…")
	case osmo.Connected:
		g.setPhase("Connected")
	case osmo.ListStarted:
		g.setPhase("Reading the file list…")
	case osmo.Listed:
		g.setFiles(e.Files)
		g.storage.Set(fmt.Sprintf("%s free of %s", osmo.HumanBytes(e.StorageFree), osmo.HumanBytes(e.StorageTotal)))
	case osmo.SyncSince:
		g.lastSync.Set(fmtTime(e.LastSync))
	case osmo.PullPlanned:
		g.setPhase(fmt.Sprintf("Downloading %d of %d files", e.Considered, e.OnCamera))
	case osmo.FileStarted:
		g.currentTxt.Set(fmt.Sprintf("[%d/%d] %s", e.Index, e.Count, e.Name))
		g.current.Set(0)
	case osmo.FileProgress:
		g.current.Set(frac(e.Done, e.Size))
		g.overall.Set(frac(e.AllDone, e.AllTotal))
		g.currentTxt.Set(fmt.Sprintf("[%d/%d] %s  %s / %s", e.Index, e.Count, e.Name, osmo.HumanBytes(e.Done), osmo.HumanBytes(e.Size)))
		g.overallTxt.Set(fmt.Sprintf("%s / %s at %s/s", osmo.HumanBytes(e.AllDone), osmo.HumanBytes(e.AllTotal), osmo.HumanBytes(int64(e.BytesPerSec))))
	case osmo.FileDone:
		g.current.Set(1)
	case osmo.FileFailed:
		g.result.Set("Failed: " + e.Name + ": " + e.Err)
		g.failed.Set(true)
	case osmo.PullDone:
		g.overall.Set(1)
		g.result.Set(fmt.Sprintf("Saved %d files (%s), %d already there", e.Summary.Saved, osmo.HumanBytes(e.Summary.SavedBytes), e.Summary.Skipped))
	case osmo.WiFiRestoring:
		g.setPhase("Restoring Wi-Fi…")
		g.wifi.Set("Wi-Fi: restoring…")
	case osmo.WiFiRestored:
		if e.Err != "" {
			g.wifi.Set("Wi-Fi NOT restored: " + e.Err)
		} else {
			g.wifi.Set("Wi-Fi restored ✓")
			g.wifiBad.Set(false)
		}
	case osmo.StatusReport:
		g.setStatus(e.Status)
	case osmo.Warning:
		ui.Current().Toast("Warning: " + e.Message)
	case osmo.Failure:
		g.failed.Set(true)
		g.result.Set(e.Err)
	}
}

// setPhase shows what a Wi-Fi operation is doing; the control link's events (which share
// the event stream) must not overwrite it.
func (g *gui) setPhase(text string) {
	if g.busy.Peek() {
		g.phase.Set(text)
	}
}

func frac(done, total int64) float64 {
	if total <= 0 {
		return 0
	}
	return float64(done) / float64(total)
}

func (g *gui) setStatus(st osmo.CameraStatus) {
	g.status.Set(st)
	g.battery.Set(float64(st.Battery))
	g.modeSel.Set(st.Mode.String())
	switch {
	case st.Recording && g.recSince.IsZero():
		g.recSince = time.Now()
		g.startTicker()
	case !st.Recording:
		g.recSince = time.Time{}
	}
}

// startTicker redraws the REC timer once a second while recording. (The fake camera does
// not advance RecordTime; the real one does, and the larger of the two is shown.)
func (g *gui) startTicker() {
	if g.ticking {
		return
	}
	g.ticking = true
	go func() {
		for range time.Tick(time.Second) {
			stop := make(chan bool, 1)
			g.post(func() {
				g.now.Set(time.Now())
				if g.recSince.IsZero() {
					g.ticking = false
				}
				stop <- !g.ticking
			})
			if <-stop {
				return
			}
		}
	}()
}

func (g *gui) recElapsed() time.Duration {
	g.now.Get()
	st := g.status.Get()
	if !st.Recording {
		return 0
	}
	d := st.RecordTime
	if !g.recSince.IsZero() {
		d = max(d, time.Since(g.recSince))
	}
	return d
}

func (g *gui) setFiles(files []osmo.File) {
	rows := make([]fileRow, len(files))
	for i, f := range files {
		rows[i] = fileRow{File: f, Done: osmo.Downloaded(g.dest, f)}
	}
	slices.SortStableFunc(rows, func(a, b fileRow) int { return b.Taken.Compare(a.Taken) })
	g.files.Set(rows)
	g.sel.Clear()
	g.listTxt.Set(fmt.Sprintf("%d files on the camera", len(rows)))
}

// refreshDone re-checks which files are in the destination folder.
func (g *gui) refreshDone() {
	rows := slices.Clone(g.files.Peek())
	for i := range rows {
		rows[i].Done = osmo.Downloaded(g.dest, rows[i].File)
	}
	g.files.Set(rows)
}

// ---- control link (Bluetooth remote) ----

// openControl opens the control link in the background; it is the source of the live status.
func (g *gui) openControl() {
	g.opMu.Lock()
	defer g.opMu.Unlock()
	g.openControlLocked()
}

func (g *gui) openControlLocked() {
	g.post(func() { g.link.Set("connecting"); g.ctlNotice.Set("") })
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	k, err := g.client.OpenControl(ctx)
	if err != nil {
		g.post(func() { g.link.Set("off"); g.ctlNotice.Set(errText(err)) })
		return
	}
	g.ctlMu.Lock()
	g.ctl = k
	g.ctlMu.Unlock()
	g.post(func() { g.link.Set("live"); g.ctlNotice.Set("") })
	go func() {
		<-k.Done()
		g.ctlMu.Lock()
		same := g.ctl == k
		g.ctlMu.Unlock()
		if same {
			g.post(func() {
				g.link.Set("off")
				if err := k.Err(); err != nil {
					g.ctlNotice.Set(errText(err))
				}
			})
		}
	}()
}

func (g *gui) closeControl() {
	g.ctlMu.Lock()
	k := g.ctl
	g.ctl = nil
	g.ctlMu.Unlock()
	if k != nil {
		k.Close()
	}
	if g.win != nil {
		g.post(func() { g.link.Set("off") })
	}
}

func (g *gui) control() *osmo.Control {
	g.ctlMu.Lock()
	defer g.ctlMu.Unlock()
	return g.ctl
}

// shutter presses the shutter: start or stop recording, or take a photo.
func (g *gui) shutter() {
	g.command(func(ctx context.Context, k *osmo.Control) error { _, _, err := k.Shutter(ctx); return err })
}

func (g *gui) setMode(name string) {
	m, err := osmo.ParseMode(name)
	if err != nil {
		return
	}
	g.command(func(ctx context.Context, k *osmo.Control) error { _, err := k.SetMode(ctx, m); return err })
}

func (g *gui) command(fn func(context.Context, *osmo.Control) error) {
	k := g.control()
	if k == nil || g.ctlBusy.Peek() {
		return
	}
	g.ctlBusy.Set(true)
	g.ctlNotice.Set("")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		err := fn(ctx, k)
		g.post(func() {
			g.ctlBusy.Set(false)
			if err != nil {
				g.ctlNotice.Set(errText(err))
				g.setStatus(g.status.Peek()) // put the mode picker back
			}
		})
	}()
}

func errText(err error) string {
	if h := osmo.Hint(err); h != "" {
		return err.Error() + " (" + h + ")"
	}
	return err.Error()
}

// ---- operations that need the camera's Wi-Fi ----

// run does fn on the client in the background. The control link shares the camera with
// it, so it is closed first and reopened afterwards.
func (g *gui) run(name string, fn func(ctx context.Context) error) {
	if g.busy.Peek() {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	g.cancel = cancel
	g.busy.Set(true)
	g.opName.Set(name)
	g.failed.Set(false)
	g.result.Set("")
	g.overall.Set(0)
	g.current.Set(0)
	g.overallTxt.Set("")
	g.currentTxt.Set("")
	g.setPhase("Starting…")
	go func() {
		g.opMu.Lock()
		defer g.opMu.Unlock()
		g.closeControl()
		err := fn(ctx)
		g.post(func() {
			g.busy.Set(false)
			g.opName.Set("")
			g.cancel = nil
			g.refreshDone()
			if k := g.client.Known(); len(k) > 0 {
				g.lastSync.Set(fmtTime(k[0].History.LastSync))
			}
			switch {
			case err == nil:
				g.phase.Set("Done")
				ui.Current().Toast("Done")
			case ctx.Err() != nil:
				g.phase.Set("Canceled")
				g.result.Set("Canceled; partial files resume next time")
			default:
				g.phase.Set("Failed")
				g.failed.Set(true)
				g.result.Set(errText(err))
			}
		})
		cancel()
		g.openControlLocked()
	}()
}

func (g *gui) syncNow() {
	g.run("sync", func(ctx context.Context) error {
		_, err := g.client.Sync(ctx, osmo.SyncOptions{Dest: g.dest})
		return err
	})
}

func (g *gui) loadList() {
	g.run("list", func(ctx context.Context) error {
		files, err := g.client.List(ctx, osmo.ListOptions{})
		_ = files // the Listed event delivers them
		return err
	})
}

func (g *gui) downloadSelected() {
	keys := g.sel.PeekKeys()
	var pick []osmo.File
	for _, r := range g.files.Peek() {
		if slices.Contains(keys, r.Path) {
			pick = append(pick, r.File)
		}
	}
	if len(pick) == 0 {
		return
	}
	g.run("download", func(ctx context.Context) error {
		_, err := g.client.Pull(ctx, osmo.PullOptions{Dest: g.dest, Files: pick})
		return err
	})
}

func (g *gui) cancelRun() {
	if g.cancel != nil {
		g.cancel()
	}
}

// ---- tray ----

func (g *gui) setupTray() {
	menu := mygo.NewMenu([]*mygo.MenuItem{
		{Label: "Sync now", Click: func(*mygo.MenuItem, *mygo.Window) { g.syncNow() }},
		{Label: "Open window", Click: func(*mygo.MenuItem, *mygo.Window) { g.showWindow() }},
		mygo.Separator(),
		{Role: mygo.RoleQuit},
	})
	t, err := mygo.NewTray(mygo.TrayOptions{ID: "osmo-sync", Icon: trayIcon(), IconIsTemplate: true, ToolTip: "Osmo Sync", Menu: menu})
	if err != nil {
		fmt.Println("tray:", err)
		return
	}
	g.tray = t
}

func (g *gui) showWindow() {
	g.win.Show()
	g.win.Focus()
}

// trayIcon draws a camera, black on transparent so that macOS tints it.
func trayIcon() []byte {
	img := image.NewNRGBA(image.Rect(0, 0, 32, 32))
	ink := color.NRGBA{A: 255}
	fill := func(x0, y0, x1, y1 int) {
		draw.Draw(img, image.Rect(x0, y0, x1, y1), image.NewUniform(ink), image.Point{}, draw.Src)
	}
	fill(3, 9, 29, 11)         // top
	fill(3, 25, 29, 27)        // bottom
	fill(3, 11, 5, 25)         // left
	fill(27, 11, 29, 25)       // right
	fill(11, 6, 21, 9)         // viewfinder
	for y := 12; y < 24; y++ { // lens ring
		for x := 9; x < 23; x++ {
			dx, dy := float64(x-16)+0.5, float64(y-18)+0.5
			if d := dx*dx + dy*dy; d < 36 && d > 16 {
				img.Set(x, y, ink)
			}
		}
	}
	var b bytes.Buffer
	_ = png.Encode(&b, img)
	return b.Bytes()
}

// shutterLabel names what the shutter does now.
func shutterLabel(st osmo.CameraStatus) string {
	switch st.ShutterAction() {
	case osmo.ShutterStopRecording:
		return "Stop recording"
	case osmo.ShutterStartRecording:
		return "Start recording"
	case osmo.ShutterTakePhoto:
		return "Take photo"
	}
	return "Shutter"
}

func kindLabel(f osmo.File) string {
	return strings.ToUpper(f.Kind.String()[:1]) + f.Kind.String()[1:]
}
