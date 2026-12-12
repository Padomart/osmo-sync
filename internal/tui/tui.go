// Package tui is the interactive terminal UI of osmo-sync, built with Bubble Tea. It
// talks to the camera only through package github.com/Padomart/osmo-sync/pkg/osmo: core events arrive as
// messages, and every long operation runs as a cancellable command.
//
// Leaving the UI, by q, Ctrl-C or a signal, first cancels what is running and puts
// Wi-Fi back; the computer is never left on the camera's network.
package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"

	"github.com/Padomart/osmo-sync/pkg/osmo"
)

// Options configure the UI.
type Options struct {
	// Client makes the core client, reporting to events. With debug it also opens a
	// debug log and returns its path; closeLog releases it (nil without one).
	Client func(events chan<- osmo.Event, debug bool) (c *osmo.Client, logPath string, closeLog func(), err error)
	// ForceDebug keeps the debug log on whatever the settings say (--debug).
	ForceDebug bool
	// Demo marks a simulated camera (--demo): the status bar says so and the
	// destination cannot be changed.
	Demo bool
}

type screen int

const (
	scrHome screen = iota
	scrPair
	scrBrowse
	scrDownloads
	scrSettings
	scrProbe
	scrControl
)

// Messages.
type (
	eventMsg  struct{ e osmo.Event }
	opDoneMsg struct {
		name   string
		result any
		err    error
	}
	quitRequestMsg struct{} // a signal, or a test
)

// operation is the one core operation running.
type operation struct {
	name   string
	cancel context.CancelFunc
	done   chan struct{}
}

// Model is the whole UI.
type Model struct {
	opts     Options
	client   *osmo.Client
	logPath  string
	closeLog func()
	events   chan osmo.Event

	width, height int
	screen        screen
	settings      osmo.Settings
	known         []osmo.KnownCamera

	op       *operation
	quitting bool
	phase    string // what the core is doing
	err      error  // shown under the current screen with its hint
	notice   string

	spinner spinner.Model
	help    help.Model

	home         homeModel
	pair         pairModel
	browse       browseModel
	dl           downloadsModel
	settingsForm settingsModel
	probe        probeModel
	control      controlModel
}

// New creates the UI and its core client.
func New(opts Options) (*Model, error) {
	m := &Model{opts: opts, events: make(chan osmo.Event, 256), width: 80, height: 24}
	if err := m.open(opts.ForceDebug); err != nil {
		return nil, err
	}
	if m.settings.Debug && !opts.ForceDebug {
		if err := m.reopen(true); err != nil {
			return nil, err
		}
	}
	m.spinner = spinner.New(spinner.WithSpinner(spinner.Dot))
	m.help = help.New()
	m.help.ShortSeparator = "  "
	return m, nil
}

// open creates the client.
func (m *Model) open(debug bool) error {
	c, path, closeLog, err := m.opts.Client(m.events, debug)
	if err != nil {
		return err
	}
	m.client, m.logPath, m.closeLog = c, path, closeLog
	m.settings = c.Settings()
	m.known = c.Known()
	return nil
}

// reopen replaces the client, to switch the debug log on or off. Only when idle.
func (m *Model) reopen(debug bool) error {
	if m.closeLog != nil {
		m.closeLog()
	}
	return m.open(debug || m.opts.ForceDebug)
}

// Run shows the UI until the user quits, then makes sure Wi-Fi is restored.
func Run(opts Options) error {
	m, err := New(opts)
	if err != nil {
		return err
	}
	profile := colorProfile(os.Getenv, colorprofile.Detect(os.Stdout, os.Environ()))
	p := tea.NewProgram(m, tea.WithColorProfile(profile), tea.WithoutSignalHandler())
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sig)
	go func() {
		for range sig {
			p.Send(quitRequestMsg{})
		}
	}()
	_, runErr := p.Run()
	m.Cleanup(os.Stderr)
	return runErr
}

// Cleanup is the last line of defence after the program ended, however it ended: it
// cancels a running operation, waits for it and disconnects, reporting to w.
func (m *Model) Cleanup(w io.Writer) {
	go func() { // nobody reads events any more; the core must not block on them
		for e := range m.events {
			if r, ok := e.(osmo.WiFiRestored); ok && r.Err != "" {
				fmt.Fprintf(w, "could not restore Wi-Fi (%s): pick your network by hand\n", r.Err)
			}
		}
	}()
	if op := m.op; op != nil {
		op.cancel()
		select {
		case <-op.done:
		case <-time.After(90 * time.Second):
		}
	}
	if m.client.Connected() {
		fmt.Fprintln(w, "restoring Wi-Fi...")
		m.client.Disconnect()
	}
	if m.closeLog != nil {
		m.closeLog()
		fmt.Fprintf(w, "debug log: %s\n", m.logPath)
	}
}

// Init starts listening to the core, and asks the terminal for its background so
// that the key help picks readable colours.
func (m *Model) Init() tea.Cmd {
	return tea.Batch(m.listen(), tea.RequestBackgroundColor, refresh())
}

// refreshEvery: how often the screen is redrawn without events, so what another
// osmo-sync saw and the age of the last status stay current.
var refreshEvery = 10 * time.Second

type refreshMsg struct{}

func refresh() tea.Cmd {
	return tea.Tick(refreshEvery, func(time.Time) tea.Msg { return refreshMsg{} })
}

func (m *Model) listen() tea.Cmd {
	ch := m.events
	return func() tea.Msg { return eventMsg{<-ch} }
}

// run starts a core operation; its result comes back as opDoneMsg.
func (m *Model) run(name string, fn func(ctx context.Context, c *osmo.Client) (any, error)) tea.Cmd {
	ctx, cancel := context.WithCancel(context.Background())
	op := &operation{name: name, cancel: cancel, done: make(chan struct{})}
	m.op, m.err, m.notice, m.phase = op, nil, "", ""
	c := m.client
	return tea.Batch(m.spinner.Tick, func() tea.Msg {
		defer close(op.done)
		defer cancel()
		r, err := fn(ctx, c)
		return opDoneMsg{name: name, result: r, err: err}
	})
}

func (m *Model) busy() bool { return m.op != nil }

// requestQuit cancels what runs; Wi-Fi is restored before the program ends.
func (m *Model) requestQuit() tea.Cmd {
	if m.quitting {
		return nil
	}
	m.quitting = true
	if m.op != nil {
		m.op.cancel()
		return nil // finishQuit follows opDoneMsg
	}
	return m.finishQuit()
}

func (m *Model) finishQuit() tea.Cmd {
	if m.client.Connected() {
		return m.disconnect()
	}
	return tea.Quit
}

// disconnect restores Wi-Fi as an operation of its own, so that quitting waits for it.
func (m *Model) disconnect() tea.Cmd {
	cmd := m.run("leave", func(_ context.Context, c *osmo.Client) (any, error) { return nil, c.Disconnect() })
	m.phase = "Restoring Wi-Fi…"
	return cmd
}

// textFocused reports whether a text field takes the keys (q then types a q).
func (m *Model) textFocused() bool {
	switch m.screen {
	case scrBrowse:
		return m.browse.filtering
	case scrSettings:
		return m.settingsForm.focus == fieldDest
	case scrDownloads:
		return m.dl.askDate
	}
	return false
}

// Update handles a message.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = max(msg.Width, 20), max(msg.Height, 8)
		m.help.SetWidth(m.width)
		return m, nil
	case tea.BackgroundColorMsg:
		m.help.Styles = help.DefaultStyles(msg.IsDark())
		return m, nil
	case quitRequestMsg:
		return m, m.requestQuit()
	case tea.KeyPressMsg:
		if msg.String() == "ctrl+c" || (msg.String() == "q" && !m.textFocused()) {
			return m, m.requestQuit()
		}
		if m.quitting {
			return m, nil
		}
	case spinner.TickMsg:
		if m.op == nil && !m.quitting {
			return m, nil
		}
		var cmd tea.Cmd
		m.spinner, cmd = m.spinner.Update(msg)
		return m, cmd
	case refreshMsg:
		m.known = m.client.Known()
		return m, refresh()
	case eventMsg:
		m.event(msg.e)
		return m, tea.Batch(m.listen(), m.routeEvent(msg.e))
	case opDoneMsg:
		m.op = nil
		m.known = m.client.Known()
		if m.quitting {
			return m, m.finishQuit()
		}
		return m, m.opDone(msg)
	}
	if m.quitting {
		return m, nil
	}
	return m, m.updateScreen(msg)
}

// event keeps the UI-wide state that follows the core.
func (m *Model) event(e osmo.Event) {
	if p := phaseOf(e); p != "" {
		m.phase = p
	}
}

// onCamera: this computer is (or may still be) on the camera's Wi-Fi.
func (m *Model) onCamera() bool {
	switch m.client.State().WiFi {
	case osmo.WiFiStateCamera, osmo.WiFiStateRestoring, osmo.WiFiStateUnknown:
		return true
	}
	return false
}

func (m *Model) routeEvent(e osmo.Event) tea.Cmd {
	switch m.screen {
	case scrDownloads:
		m.dl.event(e)
	case scrPair:
		m.pair.event(e)
	case scrProbe:
		m.probe.event(e)
	case scrBrowse:
		m.browse.event(e)
	case scrControl:
		m.control.event(e)
	}
	return nil
}

func (m *Model) opDone(msg opDoneMsg) tea.Cmd {
	canceled := errors.Is(msg.err, context.Canceled)
	switch msg.name {
	case "sync", "pull":
		return m.dl.done(m, msg, canceled)
	case "pair":
		m.pair.done(msg)
	case "probe":
		m.probe.done(msg)
	case "browse":
		return m.browse.loaded(m, msg)
	case "control":
		m.control.closed(m, msg, canceled)
	case "leave":
		m.screen = scrHome
		m.err = msg.err
	}
	return nil
}

func (m *Model) updateScreen(msg tea.Msg) tea.Cmd {
	switch m.screen {
	case scrHome:
		return m.home.update(m, msg)
	case scrPair:
		return m.pair.update(m, msg)
	case scrBrowse:
		return m.browse.update(m, msg)
	case scrDownloads:
		return m.dl.update(m, msg)
	case scrSettings:
		return m.settingsForm.update(m, msg)
	case scrProbe:
		return m.probe.update(m, msg)
	case scrControl:
		return m.control.update(m, msg)
	}
	return nil
}

// leaveCamera disconnects (restoring Wi-Fi) and returns to Home.
func (m *Model) leaveCamera() tea.Cmd {
	if !m.client.Connected() {
		m.screen = scrHome
		return nil
	}
	return m.disconnect()
}

// View draws the UI in the alternate screen.
func (m *Model) View() tea.View {
	v := tea.NewView(m.render())
	v.AltScreen = true
	return v
}

// render draws the UI to fit the terminal.
func (m *Model) render() string {
	header := m.statusBar()
	var footer []string
	if m.notice != "" {
		footer = append(footer, okStyle.Render(m.notice))
	}
	if op := m.client.State().Op; op != nil && op.Approval != nil && m.op != nil {
		left := max(time.Until(op.Approval.Until).Round(time.Second), 0)
		code := ""
		if op.Approval.Code > 0 {
			code = fmt.Sprintf(": it shows the code %d", op.Approval.Code)
		}
		footer = append(footer, warnStyle.Render(fmt.Sprintf("▶ Confirm the pairing request on the camera screen%s (%s left)", code, left)))
	}
	if m.err != nil {
		footer = append(footer, m.errorView())
	}
	if m.quitting && (m.op != nil || m.onCamera()) {
		footer = append(footer, m.spinner.View()+" "+orDefault(m.phase, "Stopping…")+" Quitting when Wi-Fi is back.")
	} else if m.quitting {
		footer = append(footer, "Quitting…")
	} else if m.op != nil && m.op.name == "leave" {
		footer = append(footer, m.spinner.View()+" "+m.phase)
	}
	footer = append(footer, m.helpView())
	foot := strings.Join(footer, "\n")
	bodyHeight := m.height - 2 - lipgloss.Height(foot)
	body := fit(m.body(bodyHeight), m.width, max(bodyHeight, 0))
	return fit(header+"\n\n"+body+"\n"+foot, m.width, m.height)
}

func (m *Model) body(h int) string {
	switch m.screen {
	case scrPair:
		return m.pair.view(m)
	case scrBrowse:
		return m.browse.view(m, h)
	case scrDownloads:
		return m.dl.view(m, h)
	case scrSettings:
		return m.settingsForm.view(m)
	case scrProbe:
		return m.probe.view(m, h)
	case scrControl:
		return m.control.view(m)
	}
	return m.home.view(m)
}

func (m *Model) keys() []key.Binding {
	quit := key.NewBinding(key.WithKeys("q"), key.WithHelp("q", "quit"))
	if m.textFocused() {
		quit = key.NewBinding(key.WithKeys("ctrl+c"), key.WithHelp("ctrl+c", "quit"))
	}
	var ks []key.Binding
	switch m.screen {
	case scrHome:
		ks = m.home.keys()
	case scrPair:
		ks = m.pair.keys(m)
	case scrBrowse:
		ks = m.browse.keys(m)
	case scrDownloads:
		ks = m.dl.keys(m)
	case scrSettings:
		ks = m.settingsForm.keys()
	case scrProbe:
		ks = m.probe.keys(m)
	case scrControl:
		ks = m.control.keys(m)
	}
	return append(ks, quit)
}

// statusBar: camera, last sync, Wi-Fi state.
func (m *Model) statusBar() string {
	left := titleStyle.Render("osmo-sync")
	if len(m.known) == 0 {
		left += " · no camera paired yet"
	} else {
		k := m.known[0]
		left += " · " + k.Name
		if m.opts.Demo {
			left += warnStyle.Render(" (demo)")
		}
		if k.History.LastSync.IsZero() {
			left += " · never synced"
		} else {
			left += " · last sync " + k.History.LastSync.Local().Format("2006-01-02 15:04")
		}
		if st := m.client.State(); st.Status != nil && st.Camera != nil && st.Camera.ID == k.ID {
			if st.Status.Battery > 0 { // 0: not known yet (a live view's first second)
				left += fmt.Sprintf(" · battery %d%%", st.Status.Battery)
				if !st.Status.Live {
					left += dimStyle.Render(" (" + ago(time.Since(st.Status.Seen)) + ")")
				}
			}
		}
	}
	right := "Wi-Fi: usual"
	if m.onCamera() {
		right = cameraWiFi.Render(" Wi-Fi: CAMERA, no internet ")
	}
	if m.logPath != "" {
		left += " · debug log on"
	}
	gap := m.width - lipgloss.Width(left) - lipgloss.Width(right)
	if gap < 1 {
		return ansi.Truncate(left, max(m.width-lipgloss.Width(right)-1, 0), "…") + " " + right
	}
	return left + strings.Repeat(" ", gap) + right
}

// ago is a rough age: "just now", "5 min ago", "3 h ago", "2 d ago".
func ago(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", int(d/time.Minute))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h ago", int(d/time.Hour))
	}
	return fmt.Sprintf("%d d ago", int(d/(24*time.Hour)))
}

// errorView explains the error and how to fix it.
func (m *Model) errorView() string {
	w := max(m.width-2, 10)
	s := errStyle.Render("✗ ") + keepWiFi(lipgloss.NewStyle().Width(w), m.err.Error())
	if h := osmo.Hint(m.err); h != "" {
		s += "\n" + keepWiFi(lipgloss.NewStyle().Width(w).PaddingLeft(2), "Hint: "+h)
	}
	return s
}

// fit cuts s to w columns and h lines.
func fit(s string, w, h int) string {
	lines := strings.Split(s, "\n")
	if len(lines) > h {
		lines = lines[:h]
	}
	for i, l := range lines {
		if lipgloss.Width(l) > w {
			lines[i] = ansi.Truncate(l, w, "…")
		}
	}
	return strings.Join(lines, "\n")
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

// noInternet is the reminder shown wherever the camera's Wi-Fi is involved.
const noInternet = "While osmo-sync talks to the camera, this computer is on the camera's Wi-Fi and has no internet. It switches back as soon as it is done, also on errors, Esc and q."

// wrap fits a paragraph to the terminal width.
func (m *Model) wrap(s string) string {
	return keepWiFi(lipgloss.NewStyle().Width(max(m.width-1, 20)), s)
}

// keepWiFi renders s with st without breaking a line inside "Wi-Fi": the hyphen is
// swapped for a non-breaking one of the same width while wrapping, then put back.
func keepWiFi(st lipgloss.Style, s string) string {
	const nbh = "\u2011"
	if strings.Contains(s, nbh) {
		return st.Render(s)
	}
	return strings.ReplaceAll(st.Render(strings.ReplaceAll(s, "Wi-Fi", "Wi"+nbh+"Fi")), nbh, "-")
}

// helpView lists the keys of the screen, wrapped onto more lines rather than cut.
func (m *Model) helpView() string {
	var lines []string
	line := ""
	for _, k := range m.keys() {
		h := k.Help()
		item := m.help.Styles.ShortKey.Render(h.Key) + " " + m.help.Styles.ShortDesc.Render(h.Desc)
		switch {
		case line == "":
			line = item
		case lipgloss.Width(line)+2+lipgloss.Width(item) <= m.width:
			line += "  " + item
		default:
			lines = append(lines, line)
			line = item
		}
	}
	return strings.Join(append(lines, line), "\n")
}

// tildeHome writes a path under the home directory as ~/...
func tildeHome(p string) string {
	if h, err := os.UserHomeDir(); err == nil && h != "" && strings.HasPrefix(p, h+string(os.PathSeparator)) {
		return "~" + p[len(h):]
	}
	return p
}
