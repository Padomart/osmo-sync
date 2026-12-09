package tui

import (
	"context"
	"fmt"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"

	"github.com/Padomart/osmo-sync/pkg/osmo"
)

type menuItem struct{ title, desc string }

var menu = []menuItem{
	{"Sync new files", "Download what is new since the last sync."},
	{"Browse camera files", "Connect, list the camera's files and pick what to download."},
	{"Camera control", "Live status over Bluetooth; record, photo, mode. Changes the camera's state."},
	{"Pair camera", "Pair this computer (confirm on the camera screen the first time)."},
	{"Settings", "Destination folder, storage shown first, debug log."},
	{"Diagnostics (probe)", "Listen to the camera over Bluetooth for 15 s; nothing is changed."},
	{"Quit", ""},
}

const (
	itemSync = iota
	itemBrowse
	itemControl
	itemPair
	itemSettings
	itemProbe
	itemQuit
)

type homeModel struct{ cursor int }

var (
	keyUp     = key.NewBinding(key.WithKeys("up", "k"), key.WithHelp("↑/k", "up"))
	keyDown   = key.NewBinding(key.WithKeys("down", "j"), key.WithHelp("↓/j", "down"))
	keyEnter  = key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "choose"))
	keyBack   = key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "back"))
	keyCancel = key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "cancel"))
)

func (h *homeModel) keys() []key.Binding {
	return []key.Binding{keyUp, keyDown, keyEnter, key.NewBinding(key.WithKeys("1"), key.WithHelp(fmt.Sprintf("1-%d", len(menu)), "pick"))}
}

func (h *homeModel) update(m *Model, msg tea.Msg) tea.Cmd {
	k, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return nil
	}
	switch {
	case key.Matches(k, keyUp):
		h.cursor = (h.cursor + len(menu) - 1) % len(menu)
	case key.Matches(k, keyDown):
		h.cursor = (h.cursor + 1) % len(menu)
	case len(k.String()) == 1 && k.String()[0] >= '1' && k.String()[0] <= byte('0'+len(menu)):
		h.cursor = int(k.String()[0] - '1')
		return h.choose(m)
	case key.Matches(k, keyEnter):
		return h.choose(m)
	case key.Matches(k, keyBack):
		m.err = nil
	}
	return nil
}

func (h *homeModel) choose(m *Model) tea.Cmd {
	m.err, m.notice = nil, ""
	switch h.cursor {
	case itemSync:
		return m.startSync(osmo.SyncOptions{})
	case itemBrowse:
		return m.browse.open(m)
	case itemControl:
		return m.control.open(m)
	case itemPair:
		m.pair = pairModel{}
		m.screen = scrPair
		return m.run("pair", func(ctx context.Context, c *osmo.Client) (any, error) { return c.Pair(ctx) })
	case itemSettings:
		m.settingsForm = newSettings(m.settings, m.opts.Demo)
		m.screen = scrSettings
	case itemProbe:
		m.probe = probeModel{}
		m.screen = scrProbe
		return m.run("probe", func(ctx context.Context, c *osmo.Client) (any, error) {
			return c.Probe(ctx, osmo.ProbeOptions{})
		})
	case itemQuit:
		return m.requestQuit()
	}
	return nil
}

func (h *homeModel) view(m *Model) string {
	var b strings.Builder
	for i, it := range menu {
		line := fmt.Sprintf(" %d  %s", i+1, it.title)
		if i == h.cursor {
			b.WriteString(cursorStyle.Render("›"+line+" ") + "  " + dimStyle.Render(it.desc))
		} else {
			b.WriteString(" " + line)
		}
		b.WriteString("\n")
	}
	b.WriteString("\n")
	b.WriteString(dimStyle.Render("Destination: " + m.settings.DestOrDefault()))
	if m.logPath != "" {
		b.WriteString("\n" + dimStyle.Render(truncMiddle("Debug log:   "+tildeHome(m.logPath), m.width-1)))
	}
	b.WriteString("\n\n")
	b.WriteString(m.wrap(warnStyle.Render("Note: ") + noInternet))
	return b.String()
}
