package tui

import (
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
)

// Colours are hints only: every state is also spelled out in text or marked with a
// symbol, so the UI reads the same under NO_COLOR.
var (
	titleStyle   = lipgloss.NewStyle().Bold(true)
	dimStyle     = lipgloss.NewStyle().Faint(true)
	accentStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("39"))
	okStyle      = lipgloss.NewStyle().Foreground(lipgloss.Color("42"))
	warnStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("214"))
	errStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("203")).Bold(true)
	cursorStyle  = lipgloss.NewStyle().Reverse(true)
	barStyle     = lipgloss.NewStyle().Reverse(true)
	cameraWiFi   = lipgloss.NewStyle().Foreground(lipgloss.Color("0")).Background(lipgloss.Color("214")).Bold(true)
	headerStyle  = lipgloss.NewStyle().Bold(true).Underline(true)
	selectedMark = "●"
	doneMark     = "✓"
)

// colorProfile is the colour profile for an environment: none under NO_COLOR
// (https://no-color.org), else what the terminal supports.
func colorProfile(getenv func(string) string, detected colorprofile.Profile) colorprofile.Profile {
	if getenv("NO_COLOR") != "" {
		return colorprofile.Ascii
	}
	return detected
}
