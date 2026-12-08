package tui

import (
	"bufio"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/exp/teatest"

	"osmo-sync/pkg/osmo"
	"osmo-sync/pkg/osmo/osmotest"
)

// demoFixture is the UI as osmo-sync --demo runs it, with the delays cut to 2%.
func demoFixture(t *testing.T) (*Model, *osmotest.Transport, string) {
	t.Helper()
	cam := osmotest.Demo(0.02)
	t.Cleanup(cam.Close)
	dir := t.TempDir()
	dest, err := osmotest.SeedDemo(dir, cam)
	if err != nil {
		t.Fatal(err)
	}
	m, err := New(Options{Demo: true, Client: func(ev chan<- osmo.Event, debug bool) (*osmo.Client, string, func(), error) {
		c, err := osmo.New(osmo.Options{Transport: cam, Events: ev, ConfigDir: dir})
		return c, "", nil, err
	}})
	if err != nil {
		t.Fatal(err)
	}
	return m, cam, dest
}

var tapeLine = regexp.MustCompile(`^(\w+)(?:\+Screen)?(?:@\S+)?(?:\s+(.*))?$`)

// TestDemoTape plays docs/tui.tape, the recording of docs/tui.gif, against the demo
// camera: its keys, and its Wait lines as checks.
func TestDemoTape(t *testing.T) {
	m, cam, dest := demoFixture(t)
	f, err := os.Open(filepath.Join("..", "..", "docs", "tui.tape"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	var tm *teatest.TestModel
	typed := false // the command line is typed; its Enter starts the UI
	keys := map[string]tea.KeyMsg{
		"Enter": {Type: tea.KeyEnter}, "Escape": {Type: tea.KeyEsc}, "Space": {Type: tea.KeySpace, Runes: []rune{' '}},
		"Up": {Type: tea.KeyUp}, "Down": {Type: tea.KeyDown}, "Left": {Type: tea.KeyLeft}, "Right": {Type: tea.KeyRight},
		"Tab": {Type: tea.KeyTab}, "Backspace": {Type: tea.KeyBackspace},
	}
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		p := tapeLine.FindStringSubmatch(line)
		if p == nil {
			t.Fatalf("tui.tape:%d: cannot read %q", n, line)
		}
		cmd, arg := p[1], p[2]
		if tm == nil { // the shell, until osmo-sync starts
			switch {
			case cmd == "Type" && strings.Contains(arg, "osmo-sync --demo"):
				typed = true
			case cmd == "Enter" && typed:
				tm = teatest.NewTestModel(t, m, teatest.WithInitialTermSize(80, 24))
			}
			continue
		}
		switch cmd {
		case "Output", "Set", "Sleep", "Hide", "Show", "Require", "Screenshot":
		case "Type":
			s, err := strconv.Unquote(arg)
			if err != nil {
				t.Fatalf("tui.tape:%d: %v", n, err)
			}
			for _, r := range s {
				tm.Send(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
			}
		case "Wait":
			re := regexp.MustCompile(strings.Trim(arg, "/"))
			t.Logf("tui.tape:%d: waiting for %s", n, re)
			teatest.WaitFor(t, tm.Output(), re.Match, teatest.WithDuration(10*time.Second),
				teatest.WithCheckInterval(20*time.Millisecond))
		default:
			k, ok := keys[cmd]
			if !ok {
				t.Fatalf("tui.tape:%d: unknown command %s", n, cmd)
			}
			count := 1
			if arg != "" {
				if count, err = strconv.Atoi(arg); err != nil {
					t.Fatalf("tui.tape:%d: %v", n, err)
				}
			}
			for range count {
				tm.Send(k)
			}
		}
	}
	if tm == nil {
		t.Fatal("tui.tape never starts osmo-sync --demo")
	}
	finish(t, tm)

	// The tape downloaded 0137 and 0133; leaving the camera restored Wi-Fi.
	for _, name := range []string{"2026-12-08/DJI_20261208211611_0137_D.MP4", "2026-12-08/DJI_20261208164403_0133_D.MP4"} {
		if fi, err := os.Stat(filepath.Join(dest, name)); err != nil || fi.Size() < 20<<20 {
			t.Errorf("%s not downloaded: %v", name, err)
		}
	}
	if cam.OnCameraNetwork() {
		t.Error("left on the camera's Wi-Fi")
	}
}

// In the demo the status bar says so, and the destination cannot be changed.
func TestDemoSettingsLocked(t *testing.T) {
	m, _, dest := demoFixture(t)
	tm := teatest.NewTestModel(t, m, teatest.WithInitialTermSize(80, 24))
	waitFor(t, tm, "OsmoAction (demo)")
	press(tm, "4")
	waitFor(t, tm, "demo: a temporary folder")
	press(tm, "/", "x", "y", "space", "ctrl+s") // nothing to type into; space changes the storage
	waitFor(t, tm, "Settings saved")
	press(tm, "q")
	final := finish(t, tm)
	if got := final.client.Settings(); got.Dest != dest || got.Storage != "sd" {
		t.Errorf("settings %+v, want dest %s and storage sd", got, dest)
	}
}
