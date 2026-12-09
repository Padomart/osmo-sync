package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/Padomart/osmo-sync/pkg/osmo"
	"github.com/Padomart/osmo-sync/pkg/osmo/osmotest"
	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// App is bound to the frontend: every exported method is callable from JS as
// window.go.main.App.<Method>(...). Core events go the other way, as the Wails
// event "osmo".
type App struct {
	ctx    context.Context
	cam    *osmotest.Transport
	client *osmo.Client
	dir    string
	dest   string
	camID  string
	name   string

	mu      sync.Mutex
	cancel  context.CancelFunc // of the running Sync/List/Download
	control *osmo.Control
	files   map[string]osmo.File // the last List, by path
}

// Info is what the main window shows before any event has come.
type Info struct {
	Name     string    `json:"name"`
	LastSync time.Time `json:"last_sync"`
	Dest     string    `json:"dest"`
	Modes    []string  `json:"modes"`
}

// FileRow is one line of the file list.
type FileRow struct {
	osmo.File
	Downloaded bool `json:"downloaded"`
}

// startup builds the demo camera: a fake Transport, a temporary config directory and
// destination, never Bluetooth or Wi-Fi.
func (a *App) startup(ctx context.Context) {
	a.ctx = ctx
	scale := 1.0
	if s, err := strconv.ParseFloat(os.Getenv("OSMO_DEMO_SCALE"), 64); err == nil && s > 0 {
		scale = s
	}
	var err error
	if a.dir, err = os.MkdirTemp("", "osmo-gui-wails-"); err != nil {
		panic(err)
	}
	a.cam = osmotest.Demo(scale)
	if a.dest, err = osmotest.SeedDemo(a.dir, a.cam); err != nil {
		panic(err)
	}
	events := make(chan osmo.Event, 64)
	if a.client, err = osmo.New(osmo.Options{Events: events, Transport: a.cam, ConfigDir: a.dir}); err != nil {
		panic(err)
	}
	k := a.client.Known()[0]
	a.camID, a.name = k.ID, k.Name
	go a.pump(events)
}

func (a *App) shutdown(context.Context) {
	a.CloseControl()
	a.cam.Close()
	os.RemoveAll(a.dir)
}

// pump forwards every core event to the frontend. The core blocks on sends, so this
// reads for the life of the app. file_progress is thinned to 10 per second.
func (a *App) pump(events <-chan osmo.Event) {
	var last time.Time
	for ev := range events {
		if ev.Type() == "file_progress" {
			if time.Since(last) < 100*time.Millisecond {
				continue
			}
			last = time.Now()
		}
		runtime.EventsEmit(a.ctx, "osmo", map[string]any{"type": ev.Type(), "data": ev})
	}
}

func (a *App) Init() Info {
	var modes []string
	for _, m := range osmo.SwitchableModes() {
		modes = append(modes, m.String())
	}
	return Info{Name: a.name, LastSync: a.LastSync(), Dest: a.dest, Modes: modes}
}

func (a *App) LastSync() time.Time { return a.client.History(a.camID).LastSync }

func friendly(err error) error {
	if errors.Is(err, context.Canceled) {
		return errors.New("cancelled")
	}
	if err != nil {
		if h := osmo.Hint(err); h != "" {
			return fmt.Errorf("%v (%s)", err, h)
		}
	}
	return err
}

// run starts a cancellable operation; the control link (which holds the client) is
// closed first.
func (a *App) run() (context.Context, func()) {
	a.CloseControl()
	ctx, cancel := context.WithCancel(a.ctx)
	a.mu.Lock()
	a.cancel = cancel
	a.mu.Unlock()
	return ctx, cancel
}

func (a *App) Cancel() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cancel != nil {
		a.cancel()
	}
}

func (a *App) Battery() (osmo.Battery, error) {
	b, err := a.client.Battery(a.ctx)
	return b, friendly(err)
}

func (a *App) Sync() (osmo.PullSummary, error) {
	ctx, cancel := a.run()
	defer cancel()
	runtime.EventsEmit(a.ctx, "op", map[string]any{"op": "sync", "state": "start"})
	sum, err := a.client.Sync(ctx, osmo.SyncOptions{Dest: a.dest})
	err = friendly(err)
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	runtime.EventsEmit(a.ctx, "op", map[string]any{"op": "sync", "state": "end", "error": msg, "summary": sum, "last_sync": a.LastSync()})
	return sum, err
}

func (a *App) List() ([]FileRow, error) {
	ctx, cancel := a.run()
	defer cancel()
	files, err := a.client.List(ctx, osmo.ListOptions{})
	if err != nil {
		return nil, friendly(err)
	}
	a.mu.Lock()
	a.files = map[string]osmo.File{}
	rows := make([]FileRow, len(files))
	for i, f := range files {
		a.files[f.Path] = f
		rows[i] = FileRow{f, osmo.Downloaded(a.dest, f)}
	}
	a.mu.Unlock()
	return rows, nil
}

// Download pulls the files with these camera paths (from the last List).
func (a *App) Download(paths []string) (osmo.PullSummary, error) {
	a.mu.Lock()
	var chosen []osmo.File
	for _, p := range paths {
		if f, ok := a.files[p]; ok {
			chosen = append(chosen, f)
		}
	}
	a.mu.Unlock()
	ctx, cancel := a.run()
	defer cancel()
	sum, err := a.client.Pull(ctx, osmo.PullOptions{Dest: a.dest, Files: chosen})
	return sum, friendly(err)
}

// Downloaded re-checks the downloaded mark of the listed files with these paths.
func (a *App) Downloaded(paths []string) map[string]bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := map[string]bool{}
	for _, p := range paths {
		if f, ok := a.files[p]; ok {
			out[p] = osmo.Downloaded(a.dest, f)
		}
	}
	return out
}

// OpenControl opens the Bluetooth control link; the status then arrives as
// camera_status events. It holds the client: Sync, List and Download close it first.
func (a *App) OpenControl() (osmo.CameraStatus, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.control != nil {
		return a.control.Status(), nil
	}
	k, err := a.client.OpenControl(a.ctx)
	if err != nil {
		return osmo.CameraStatus{}, friendly(err)
	}
	a.control = k
	go func() { // the link dropped by itself, or was closed: tell the UI
		<-k.Done()
		a.mu.Lock()
		if a.control == k {
			a.control = nil
		}
		a.mu.Unlock()
		runtime.EventsEmit(a.ctx, "control_closed")
	}()
	return k.Status(), nil
}

func (a *App) CloseControl() {
	a.mu.Lock()
	k := a.control
	a.control = nil
	a.mu.Unlock()
	if k != nil {
		k.Close()
	}
}

func (a *App) openControl() (*osmo.Control, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.control == nil {
		return nil, errors.New("the control link is not open")
	}
	return a.control, nil
}

func (a *App) Shutter() (string, error) {
	k, err := a.openControl()
	if err != nil {
		return "", err
	}
	act, _, err := k.Shutter(a.ctx)
	return act.String(), friendly(err)
}

func (a *App) SetMode(name string) error {
	k, err := a.openControl()
	if err != nil {
		return err
	}
	m, err := osmo.ParseMode(name)
	if err != nil {
		return err
	}
	_, err = k.SetMode(a.ctx, m)
	return friendly(err)
}
