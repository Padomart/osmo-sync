package tui

import (
	"context"
	"fmt"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"

	"github.com/Padomart/osmo-sync/pkg/osmo"
)

// keepsRecording is said whenever the UI leaves a recording running.
const keepsRecording = "The camera keeps recording: stop it here with space, with osmo-sync record stop, or on the camera."

// controlWarning heads the Control screen.
const controlWarning = "space (the shutter) and m change what the camera is doing. Leaving this screen never stops a recording."

// controlModel is the Control screen: the camera's live status over Bluetooth, and
// the shutter (space: a photo in photo mode, else start or stop a recording, like
// the camera's button) and the mode on keys. It holds one control link (osmo.Control) for as
// long as the screen is open, as the operation "control".
type controlModel struct {
	k       *osmo.Control
	ready   chan *osmo.Control
	st      osmo.CameraStatus
	have    bool
	pending string // the command being sent, "" when none
	result  string // the last command's outcome
	warning string
	picking bool
	cursor  int
	modes   []osmo.CameraMode
}

type (
	controlReadyMsg struct{ k *osmo.Control }
	controlDoneMsg  struct {
		name string             // "shutter" or "mode"
		act  osmo.ShutterAction // for "shutter": what it did
		st   osmo.CameraStatus
		err  error
	}
)

var (
	keyShutter = key.NewBinding(key.WithKeys("space"))
	keyMode    = key.NewBinding(key.WithKeys("m"), key.WithHelp("m", "mode"))
	keySwitch  = key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "switch"))
)

// open shows the screen and opens the control link.
func (c *controlModel) open(m *Model) tea.Cmd {
	*c = controlModel{ready: make(chan *osmo.Control, 1), modes: osmo.SwitchableModes()}
	m.screen = scrControl
	ready := c.ready
	run := m.run("control", func(ctx context.Context, cl *osmo.Client) (any, error) {
		k, err := cl.OpenControl(ctx)
		if err != nil {
			close(ready)
			return nil, err
		}
		ready <- k
		close(ready)
		select {
		case <-ctx.Done():
		case <-k.Done():
		}
		err = k.Err()
		k.Close()
		return nil, err
	})
	return tea.Batch(run, func() tea.Msg {
		if k, ok := <-ready; ok {
			return controlReadyMsg{k}
		}
		return nil
	})
}

func (c *controlModel) event(e osmo.Event) {
	switch e := e.(type) {
	case osmo.StatusReport:
		c.st, c.have = e.Status, true
	case osmo.Warning:
		c.warning = e.Message
	case osmo.ControlAcked:
		// Events and the command's result reach Update separately: an Acked may come
		// after the result, and must not replace it.
		if c.pending != "" {
			c.result = "The camera accepted the command; waiting for its status to confirm it…"
		}
	}
}

// closed: the operation ended (Esc, q, or the link dropped).
func (c *controlModel) closed(m *Model, msg opDoneMsg, canceled bool) {
	if !canceled {
		m.err = msg.err
	}
	if c.st.Recording {
		m.notice = keepsRecording
	}
	*c = controlModel{}
	m.screen = scrHome
}

func (c *controlModel) keys(m *Model) []key.Binding {
	switch {
	case c.k == nil:
		return []key.Binding{keyCancel}
	case c.picking:
		return []key.Binding{keyUp, keyDown, keySwitch, keyCancel}
	case c.pending != "":
		return []key.Binding{keyBack}
	}
	// The shutter's help says what a press does now, like the camera's button.
	shutter := keyShutter
	shutter.SetHelp("space", c.st.ShutterAction().String())
	return []key.Binding{shutter, keyMode, keyBack}
}

func (c *controlModel) update(m *Model, msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case controlReadyMsg:
		c.k = msg.k
		if !c.have {
			c.st, c.have = msg.k.Status(), true
		}
		return nil
	case controlDoneMsg:
		c.pending = ""
		c.st = msg.st
		if msg.err != nil {
			c.result = ""
			m.err = msg.err
			return nil
		}
		c.result = doneMark + " " + c.outcome(msg)
		return nil
	case tea.KeyPressMsg:
		return c.key(m, msg)
	}
	return nil
}

func (c *controlModel) outcome(msg controlDoneMsg) string {
	if msg.name == "mode" {
		return "Mode: " + msg.st.ModeLabel() + "."
	}
	switch msg.act {
	case osmo.ShutterStartRecording:
		return "Recording. " + keepsRecording
	case osmo.ShutterStopRecording:
		return "Recording stopped."
	}
	if c.warning != "" {
		return "Photo command sent; the status did not show it: check the camera."
	}
	return "Photo taken."
}

func (c *controlModel) key(m *Model, k tea.KeyPressMsg) tea.Cmd {
	if c.k == nil { // still connecting
		if key.Matches(k, keyCancel) && m.op != nil {
			m.op.cancel()
		}
		return nil
	}
	if c.picking {
		switch {
		case key.Matches(k, keyUp):
			c.cursor = (c.cursor + len(c.modes) - 1) % len(c.modes)
		case key.Matches(k, keyDown):
			c.cursor = (c.cursor + 1) % len(c.modes)
		case key.Matches(k, keyCancel):
			c.picking = false
		case key.Matches(k, keySwitch):
			c.picking = false
			mode := c.modes[c.cursor]
			return c.send(m, "mode", "switching to "+mode.String(), func(ctx context.Context) (osmo.ShutterAction, osmo.CameraStatus, error) {
				st, err := c.k.SetMode(ctx, mode)
				return 0, st, err
			})
		}
		return nil
	}
	if key.Matches(k, keyBack) {
		if m.op != nil {
			m.op.cancel()
		}
		return nil
	}
	if c.pending != "" {
		return nil
	}
	switch {
	case key.Matches(k, keyShutter):
		return c.send(m, "shutter", c.st.ShutterAction().String(), c.k.Shutter)
	case key.Matches(k, keyMode):
		c.picking = true
		c.cursor = 0
		for i, md := range c.modes {
			if md == c.st.Mode {
				c.cursor = i
			}
		}
	}
	return nil
}

// send runs one command beside the open link; its result comes back as
// controlDoneMsg. doing describes it while it runs. Closing the link (Esc, q) ends a
// command that is still waiting.
func (c *controlModel) send(m *Model, name, doing string, fn func(context.Context) (osmo.ShutterAction, osmo.CameraStatus, error)) tea.Cmd {
	c.pending, c.result, c.warning, m.err, m.notice = doing, "", "", nil, ""
	return tea.Batch(m.spinner.Tick, func() tea.Msg {
		act, st, err := fn(context.Background())
		return controlDoneMsg{name: name, act: act, st: st, err: err}
	})
}

func (c *controlModel) view(m *Model) string {
	var b strings.Builder
	b.WriteString(titleStyle.Render("Camera control") + dimStyle.Render(" · Bluetooth, no Wi-Fi") + "\n")
	b.WriteString(m.wrap(warnStyle.Render("⚠ Changes the camera's state: ") + controlWarning))
	b.WriteString("\n\n")
	if c.k == nil {
		b.WriteString(m.spinner.View() + " " + orDefault(m.phase, "Connecting…") + "\n")
		return b.String()
	}
	st := c.st
	row := func(label, value string) { fmt.Fprintf(&b, "  %-9s %s\n", label, value) }
	row("Mode", st.ModeLabel())
	state := strings.ReplaceAll(st.State.String(), "_", " ")
	switch {
	case st.Asleep:
		state = "asleep"
	case st.Recording:
		state = errStyle.Render("● REC") + " " + osmo.Clock(st.RecordTime)
	case st.Busy():
		state = "taking a photo"
	}
	row("State", state)
	battery := "—" // not known yet
	if st.Battery > 0 {
		battery = fmt.Sprintf("%d%%", st.Battery)
	}
	row("Battery", battery)
	row("Storage", fmt.Sprintf("%d MB free · %s left", st.StorageFreeMB, st.Left()))
	if st.Overheat > 0 {
		row("Heat", warnStyle.Render([]string{"", "warm", "too hot to record", "overheating"}[min(st.Overheat, 3)]))
	}
	b.WriteString("\n")
	switch {
	case c.picking:
		b.WriteString("Switch to:\n")
		for i, md := range c.modes {
			line := "  " + md.String()
			if md == st.Mode {
				line += dimStyle.Render("  (current)")
			}
			if i == c.cursor {
				line = cursorStyle.Render("›" + line[1:])
			}
			b.WriteString(line + "\n")
		}
	case c.pending != "":
		b.WriteString(m.spinner.View() + " " + strings.ToUpper(c.pending[:1]) + c.pending[1:] + "…")
		if c.result != "" {
			b.WriteString("\n" + dimStyle.Render(c.result))
		}
	case c.result != "":
		b.WriteString(m.wrap(okStyle.Render(c.result)))
	}
	if c.warning != "" && c.pending == "" {
		b.WriteString("\n" + m.wrap(warnStyle.Render("Warning: ")+c.warning))
	}
	return b.String()
}
