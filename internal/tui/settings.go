package tui

import (
	"fmt"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"

	"github.com/Padomart/osmo-sync/pkg/osmo"
)

const (
	fieldDest = iota
	fieldStorage
	fieldDebug
	fieldSave
	fields
)

var storages = []string{"", "sd", "internal"}

func storageLabel(s string) string {
	return map[string]string{"": "all", "sd": "SD card", "internal": "internal storage"}[s]
}

// settingsModel edits the settings; they are saved to the config file.
type settingsModel struct {
	dest    textinput.Model
	storage int
	debug   bool
	focus   int
	locked  bool // --demo: the destination stays the demo's temporary folder
}

func newSettings(s osmo.Settings, demo bool) settingsModel {
	in := textinput.New()
	in.SetValue(s.Dest)
	in.Placeholder = osmo.DefaultDest
	in.CharLimit = 512
	in.SetWidth(48)
	in.Focus()
	st := 0
	for i, v := range storages {
		if v == s.Storage {
			st = i
		}
	}
	if demo {
		in.Blur()
		return settingsModel{dest: in, storage: st, debug: s.Debug, locked: true, focus: fieldStorage}
	}
	return settingsModel{dest: in, storage: st, debug: s.Debug}
}

var keySave = key.NewBinding(key.WithKeys("ctrl+s"), key.WithHelp("ctrl+s", "save"))

func (s *settingsModel) keys() []key.Binding {
	return []key.Binding{key.NewBinding(key.WithKeys("tab"), key.WithHelp("tab/↑↓", "field")),
		key.NewBinding(key.WithKeys("space"), key.WithHelp("space/←→", "change")), keySave, keyCancel}
}

func (s *settingsModel) move(d int) tea.Cmd {
	s.focus = (s.focus + d + fields) % fields
	if s.focus == fieldDest && s.locked {
		s.focus = (s.focus + d + fields) % fields
	}
	if s.focus == fieldDest {
		return s.dest.Focus()
	}
	s.dest.Blur()
	return nil
}

func (s *settingsModel) update(m *Model, msg tea.Msg) tea.Cmd {
	k, ok := msg.(tea.KeyPressMsg)
	if !ok {
		if s.locked {
			return nil
		}
		var cmd tea.Cmd
		s.dest, cmd = s.dest.Update(msg)
		return cmd
	}
	switch k.String() {
	case "esc":
		m.err = nil
		m.screen = scrHome
		return nil
	case "ctrl+s":
		return s.save(m)
	case "tab", "down":
		return s.move(1)
	case "shift+tab", "up":
		return s.move(-1)
	case "enter":
		if s.focus == fieldSave || s.focus == fieldDest {
			return s.save(m)
		}
	}
	switch s.focus {
	case fieldDest:
		var cmd tea.Cmd
		s.dest, cmd = s.dest.Update(msg)
		return cmd
	case fieldStorage:
		switch k.String() {
		case "space", "right", "l", "enter":
			s.storage = (s.storage + 1) % len(storages)
		case "left", "h":
			s.storage = (s.storage + len(storages) - 1) % len(storages)
		}
	case fieldDebug:
		switch k.String() {
		case "space", "right", "left", "l", "h", "enter":
			s.debug = !s.debug
		}
	}
	return nil
}

func (s *settingsModel) save(m *Model) tea.Cmd {
	next := osmo.Settings{Dest: s.dest.Value(), Storage: storages[s.storage], Debug: s.debug}
	if err := m.client.SaveSettings(next); err != nil {
		m.err = err
		return nil
	}
	if next.Debug != m.settings.Debug {
		if err := m.reopen(next.Debug); err != nil {
			m.err = err
			return nil
		}
	}
	m.settings = m.client.Settings()
	m.err = nil
	m.notice = doneMark + " Settings saved to " + m.client.ConfigPath()
	m.screen = scrHome
	return nil
}

func (s *settingsModel) view(m *Model) string {
	field := func(i int, label, value string) string {
		mark := "  "
		if s.focus == i {
			mark = accentStyle.Render("› ")
		}
		return mark + label + value + "\n"
	}
	debug := "off"
	if s.debug {
		debug = "on: a hex dump of every frame, in a new log each run"
	}
	out := titleStyle.Render("Settings") + "\n\n"
	if s.locked {
		out += field(fieldDest, "Destination   ", truncMiddle(tildeHome(s.dest.Value()), max(m.width-17, 10)))
		out += dimStyle.Render("                demo: a temporary folder, deleted at exit") + "\n"
	} else {
		out += field(fieldDest, "Destination   ", s.dest.View())
		out += dimStyle.Render("                files go to <destination>/YYYY-MM-DD/; empty = "+osmo.DefaultDest) + "\n"
	}
	out += field(fieldStorage, "Show first    ", "‹ "+storageLabel(storages[s.storage])+" ›")
	out += field(fieldDebug, "Debug log     ", "["+map[bool]string{true: "x", false: " "}[s.debug]+"] "+debug)
	if s.debug {
		out += dimStyle.Render(truncMiddle("                in "+logDirLabel(m)+fmt.Sprintf(" (mode 0600, the last %d kept)", osmo.KeepLogs), m.width-1)) + "\n"
	}
	save := "[ Save ]"
	if s.focus == fieldSave {
		save = cursorStyle.Render(save)
	}
	out += "\n  " + save + "\n\n"
	out += dimStyle.Render(m.wrap("Saved in "+m.client.ConfigPath()+" (mode 0600), next to the pairing data.")) + "\n"
	return out
}

// logDirLabel is where the debug log goes: the --log file, or the log directory.
func logDirLabel(m *Model) string {
	if m.opts.ForceDebug && m.logPath != "" {
		return m.logPath
	}
	d, err := osmo.LogDir()
	if err != nil {
		return "the user cache directory"
	}
	return tildeHome(d)
}
