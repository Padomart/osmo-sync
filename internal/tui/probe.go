package tui

import (
	"fmt"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"

	"github.com/Padomart/osmo-sync/pkg/osmo"
)

// probeModel shows a Bluetooth diagnostic run: the frames the camera sends.
type probeModel struct {
	frames   []osmo.ProbeFrame
	finished bool
	stats    osmo.ProbeStats
}

func (p *probeModel) event(e osmo.Event) {
	if f, ok := e.(osmo.ProbeFrame); ok {
		p.frames = append(p.frames, f)
	}
}

func (p *probeModel) done(msg opDoneMsg) {
	p.finished = true
	p.stats, _ = msg.result.(osmo.ProbeStats)
}

func (p *probeModel) keys(m *Model) []key.Binding {
	if m.busy() {
		return []key.Binding{keyCancel}
	}
	return []key.Binding{key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter/esc", "back"))}
}

func (p *probeModel) update(m *Model, msg tea.Msg) tea.Cmd {
	k, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return nil
	}
	if m.busy() {
		if key.Matches(k, keyCancel) {
			m.op.cancel()
		}
		return nil
	}
	if k.String() == "enter" || k.String() == "esc" {
		m.err = nil
		m.screen = scrHome
	}
	return nil
}

func (p *probeModel) view(m *Model, h int) string {
	var b strings.Builder
	b.WriteString(titleStyle.Render("Diagnostics (probe)") + dimStyle.Render(" · Bluetooth only, nothing is changed") + "\n\n")
	if !p.finished {
		b.WriteString(m.spinner.View() + " " + orDefault(m.phase, "Starting…") + "\n")
	} else if m.err == nil {
		b.WriteString(okStyle.Render(doneMark+" Done") + fmt.Sprintf(": %d frames, %d replies, %d invalid; session reply: %v\n",
			p.stats.Received, p.stats.Replies, p.stats.Invalid, p.stats.SessionOpenReply))
	}
	b.WriteString("\n")
	for _, f := range lastFrames(p.frames, max(h-5, 1)) {
		line := fmt.Sprintf("%6.2fs %s %s", f.At.Seconds(), f.Char, f.Desc)
		if f.Note != "" {
			line += "  " + f.Note
		}
		b.WriteString(line + "\n")
	}
	return b.String()
}

func lastFrames(f []osmo.ProbeFrame, n int) []osmo.ProbeFrame {
	if len(f) > n {
		return f[len(f)-n:]
	}
	return f
}
