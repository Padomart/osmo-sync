package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"

	"github.com/Padomart/osmo-sync/pkg/osmo"
)

// pairModel shows pairing: a spinner, the confirmation on the camera with a timeout,
// and the outcome.
type pairModel struct {
	finished bool
	canceled bool
	res      osmo.PairResult
	asked    time.Duration // the camera asked for confirmation, with this timeout
}

func (p *pairModel) event(e osmo.Event) {
	if a, ok := e.(osmo.ApprovalNeeded); ok {
		p.asked = a.Timeout
	}
}

func (p *pairModel) done(msg opDoneMsg) {
	p.finished = true
	p.res, _ = msg.result.(osmo.PairResult)
	p.canceled = errors.Is(msg.err, context.Canceled)
}

func (p *pairModel) keys(m *Model) []key.Binding {
	if m.busy() {
		return []key.Binding{keyCancel}
	}
	return []key.Binding{key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter/esc", "back"))}
}

func (p *pairModel) update(m *Model, msg tea.Msg) tea.Cmd {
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

func (p *pairModel) view(m *Model) string {
	var b strings.Builder
	b.WriteString(titleStyle.Render("Pair camera") + "\n\n")
	if !p.finished {
		b.WriteString(m.spinner.View() + " " + orDefault(m.phase, "Starting…") + "\n\n")
		if p.asked > 0 {
			b.WriteString("The camera shows a pairing request: accept it on its screen.\n")
			b.WriteString(fmt.Sprintf("It waits up to %s; Esc cancels.\n", p.asked))
		} else {
			b.WriteString(dimStyle.Render("Switch the camera on, with its wireless connection enabled.") + "\n")
		}
		return b.String()
	}
	switch {
	case p.canceled:
		b.WriteString(warnStyle.Render("Cancelled.") + "\n")
	case m.err == nil && p.res.Camera.Name != "":
		how := "it already knew this computer"
		if p.res.State == osmo.Approved {
			how = "approved on the camera"
		}
		b.WriteString(okStyle.Render(doneMark+" Paired with "+p.res.Camera.Name) + " (" + how + ").\n")
		b.WriteString(fmt.Sprintf("Its Wi-Fi %q is saved; Sync and Browse can use it now.\n", p.res.SSID))
	}
	return b.String()
}
