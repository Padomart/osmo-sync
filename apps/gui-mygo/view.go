package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/Padomart/osmo-sync/pkg/osmo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

var (
	page   = s.Of(s.Width(s.Fill), s.Height(s.Fill), s.Padding(16), s.Gap(12))
	card   = s.Of(s.Width(s.Fill), s.Padding(14), s.Gap(8), s.Radius(10), s.Background(s.Palette.Surface), s.BorderWidth(1), s.BorderStyle(s.Solid), s.BorderColor(s.Palette.Border))
	row    = s.Of(s.Direction(s.Horizontal), s.Gap(10), s.Align(s.Center))
	title  = s.Of(s.FontSize(18), s.FontWeight(s.Bold))
	muted  = s.Of(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
	pane   = s.Of(s.Width(s.Fill), s.Grow(1), s.Gap(10), s.Padding(0, 0))
	bigRec = s.Of(s.FontSize(40), s.FontWeight(s.Bold))
)

// view makes the window's elements once; signals do the rest.
func (g *gui) view() {
	switch os.Getenv("OSMO_GUI_THEME") { // for screenshots; unset: follow the system
	case "light":
		ui.Current().SetTheme(ui.LightTheme())
	case "dark":
		ui.Current().SetTheme(ui.DarkTheme())
	}
	ui.Column().Style(page).Children(func() {
		g.header()
		ui.Tabs(g.tab, "Sync", "Files", "Camera control")
		ui.TabPanels(g.tab, g.syncPane, g.filesPane, g.controlPane)
	})
}

// header is the camera status card: name, battery, connection, last sync.
func (g *gui) header() {
	ui.Column().Style(card).Children(func() {
		ui.Row().Style(row).Children(func() {
			ui.Text(g.camName).Style(title)
			ui.Badge(func() string {
				switch {
				case g.busy.Get():
					return "Wi-Fi session"
				case g.link.Get() == "live":
					return "Bluetooth connected"
				case g.link.Get() == "connecting":
					return "Connecting…"
				}
				return "Disconnected"
			})
			ui.Spacer()
			ui.Text("Battery").Style(muted)
			ui.Meter(g.battery, 0, 100, &ui.MeterLevels{Warning: 20, Critical: 10}).Label("Battery").Style(s.Width(90))
			ui.Text(func() string { return fmt.Sprintf("%d%%", int(g.battery.Get())) })
		})
		ui.Row().Style(row).Children(func() {
			ui.Textf("Last sync: %s", g.lastSync).Style(muted)
			ui.Text(g.storage).Style(muted)
			ui.Spacer()
			ui.Text(g.wifi).Style(s.Of(s.FontSize(12), s.TextColor(func() s.Color {
				if g.wifiBad.Get() {
					return s.Palette.Warning
				}
				return s.Palette.TextMuted
			})))
		})
	})
}

// syncPane: the sync button, progress, and Wi-Fi state.
func (g *gui) syncPane() {
	ui.Column().Style(pane).Children(func() {
		ui.Row().Style(row).Children(func() {
			ui.PrimaryButton("Sync new files").Disabled(g.busy).OnClick(g.syncNow)
			ui.Button("Cancel").Disabled(func() bool { return !g.busy.Get() }).OnClick(g.cancelRun)
			ui.Show(g.busy, func() { ui.Spinner() })
			ui.Text(g.phase).Style(muted)
		})
		ui.Column().Style(card).Children(func() {
			ui.Text("Overall").Style(s.FontWeight(s.Bold))
			ui.ProgressBar(g.overall).Label("Overall progress")
			ui.Text(g.overallTxt).Style(muted)
			ui.Text("Current file").Style(s.Of(s.FontWeight(s.Bold), s.MarginTop(8)))
			ui.ProgressBar(g.current).Label("Current file progress")
			ui.Text(g.currentTxt).Style(s.Of(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.NoWrap(true)))
		})
		ui.Text(g.result).Style(s.Of(s.FontSize(13), s.TextColor(func() s.Color {
			if g.failed.Get() {
				return s.Palette.Danger
			}
			return s.Palette.Success
		})))
	})
}

var fileCols = []ui.TableColumn{
	{Title: "Name", MinWidth: 200, Sortable: false},
	{Title: "Type", Width: 80},
	{Title: "Size", Width: 90, Align: s.End},
	{Title: "Date", Width: 110},
	{Title: "Saved", Width: 60, Align: s.Center},
}

// filesPane: the camera's file list, with several rows selectable for download.
func (g *gui) filesPane() {
	ui.Column().Style(pane).Children(func() {
		ui.Row().Style(row).Children(func() {
			ui.Button("Load file list").Disabled(g.busy).OnClick(g.loadList)
			ui.PrimaryButton(func() string { return fmt.Sprintf("Download selected (%d)", g.sel.Len()) }).
				Disabled(func() bool { return g.busy.Get() || g.sel.Len() == 0 }).OnClick(g.downloadSelected)
			ui.Button("Cancel").Disabled(func() bool { return !g.busy.Get() }).OnClick(g.cancelRun)
			ui.Spacer()
			ui.Text(g.listTxt).Style(muted)
		})
		ui.Show(g.busy, func() {
			ui.Row().Style(row).Children(func() {
				ui.ProgressBar(g.overall).Label("Download progress").Style(s.Grow(1))
				ui.Text(g.phase).Style(muted)
			})
		})
		ui.Table(g.files, func(r fileRow) string { return r.Path }, fileCols, func(r fileRow, col int) {
			switch col {
			case 0:
				ui.Text(r.Name).Style(s.NoWrap(true))
			case 1:
				ui.Text(kindLabel(r.File))
			case 2:
				ui.Text(sizeText(r.File))
			case 3:
				ui.Text(r.Date())
			case 4:
				ui.Text(map[bool]string{true: "✓", false: ""}[r.Done]).Style(s.TextColor(s.Palette.Success))
			}
		}).SelectMany(g.sel).RowLabel(func(r fileRow) string { return r.Name }).Label("Files on the camera").Style(s.Grow(1))
	})
}

func sizeText(f osmo.File) string {
	switch {
	case f.Size > 0:
		return osmo.HumanBytes(f.Size)
	case f.SizeHint > 0:
		return "~" + osmo.HumanBytes(f.SizeHint)
	}
	return "?"
}

// controlPane: live status, the shutter and the mode picker.
func (g *gui) controlPane() {
	modes := osmo.SwitchableModes()
	names := make([]string, len(modes))
	for i, m := range modes {
		names[i] = m.String()
	}
	live := func() bool { return g.link.Get() == "live" && !g.busy.Get() }
	ui.Column().Style(pane).Children(func() {
		ui.Column().Style(card).Children(func() {
			ui.Row().Style(row).Children(func() {
				ui.Text(func() string {
					if !live() {
						return "No live link"
					}
					st := g.status.Get()
					return strings.ToUpper(st.Mode.String()) + "  " + st.ModeParams + "  ·  " + strings.ReplaceAll(st.State.String(), "_", " ")
				}).Style(s.FontWeight(s.Bold))
				ui.Spacer()
				ui.Text(func() string {
					st := g.status.Get()
					if !live() {
						return ""
					}
					return fmt.Sprintf("%d MB free · %s", st.StorageFreeMB, st.Left())
				}).Style(muted)
			})
			ui.Text(func() string {
				if live() && g.status.Get().Recording {
					return "● REC " + osmo.Clock(g.recElapsed())
				}
				return "Not recording"
			}).Style(s.Of(s.FontSize(40), s.FontWeight(s.Bold), s.TextColor(func() s.Color {
				if g.status.Get().Recording {
					return s.Palette.Danger
				}
				return s.Palette.TextMuted
			})))
		})
		ui.Row().Style(row).Children(func() {
			ui.PrimaryButton(func() string { return shutterLabel(g.status.Get()) }).
				Disabled(func() bool { return !live() || g.ctlBusy.Get() }).OnClick(g.shutter)
			ui.Text("Mode").Style(muted)
			ui.Select(g.modeSel, names).Label("Mode").
				Disabled(func() bool { return !live() || g.ctlBusy.Get() }).
				OnChange(func() { g.setMode(g.modeSel.Peek()) })
			ui.Show(g.ctlBusy, func() { ui.Spinner() })
			ui.Spacer()
			ui.Button("Reconnect").Disabled(func() bool { return g.link.Get() != "off" || g.busy.Get() }).
				OnClick(func() { go g.openControl() })
		})
		ui.Text(g.ctlNotice).Style(s.Of(s.FontSize(12), s.TextColor(s.Palette.Danger)))
		ui.Text("Control uses the Bluetooth link; it is closed while a sync or download uses the camera's Wi-Fi.").Style(muted)
	})
}
