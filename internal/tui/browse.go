package tui

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"osmo-sync/pkg/osmo"
)

// row is a line of the table: a file, a series (collapsed or not), or a file of an
// expanded series.
type row struct {
	files  []osmo.File // one file, or the series' files in order
	series string      // the series' base name, for a series row
	child  bool        // a file under an expanded series
}

func (r row) isSeries() bool { return r.series != "" }

func (r row) size() (n int64) {
	for _, f := range r.files {
		n += max(f.Size, f.SizeHint)
	}
	return n
}

type browseModel struct {
	loading bool
	listed  bool
	files   []osmo.File
	dest    string

	storage   string // "", "sd", "internal"
	filter    textinput.Model
	filtering bool

	expanded   map[string]bool
	selected   map[string]bool // by path
	downloaded map[string]bool // by path

	rows           []row
	cursor, offset int
}

var (
	keySelect = key.NewBinding(key.WithKeys(" "), key.WithHelp("space", "select"))
	keySelAll = key.NewBinding(key.WithKeys("a"), key.WithHelp("a", "all"))
	keyFilter = key.NewBinding(key.WithKeys("/"), key.WithHelp("/", "filter"))
	keyStore  = key.NewBinding(key.WithKeys("tab"), key.WithHelp("tab", "storage"))
	keyOpen   = key.NewBinding(key.WithKeys("right", "l"), key.WithHelp("→/←", "series"))
	keyClose  = key.NewBinding(key.WithKeys("left", "h"))
	keyGet    = key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "download"))
	keyPgUp   = key.NewBinding(key.WithKeys("pgup", "b"))
	keyPgDown = key.NewBinding(key.WithKeys("pgdown", "f"))
	keyTop    = key.NewBinding(key.WithKeys("home", "g"))
	keyBottom = key.NewBinding(key.WithKeys("end", "G"))
)

// open connects, lists the camera and shows the table. The connection stays open
// while browsing; leaving Browse restores Wi-Fi.
func (b *browseModel) open(m *Model) tea.Cmd {
	*b = browseModel{loading: true, dest: m.settings.DestOrDefault(), storage: m.settings.Storage,
		expanded: map[string]bool{}, selected: map[string]bool{}, downloaded: map[string]bool{}}
	m.screen = scrBrowse
	return m.run("browse", func(ctx context.Context, c *osmo.Client) (any, error) {
		if err := c.Connect(ctx); err != nil {
			return nil, err
		}
		return c.List(ctx, osmo.ListOptions{})
	})
}

func (b *browseModel) event(osmo.Event) {}

func (b *browseModel) loaded(m *Model, msg opDoneMsg) tea.Cmd {
	b.loading = false
	files, _ := msg.result.([]osmo.File)
	switch {
	case errors.Is(msg.err, context.Canceled):
		return m.leaveCamera()
	case msg.err != nil:
		m.err = msg.err
		if len(files) == 0 {
			return nil
		}
	}
	b.listed = true
	b.files = files
	b.refresh(m)
	return nil
}

// refresh recomputes which files are already downloaded, and the rows.
func (b *browseModel) refresh(m *Model) {
	b.dest = m.settings.DestOrDefault()
	b.downloaded = map[string]bool{}
	for _, f := range b.files {
		if osmo.Downloaded(b.dest, f) {
			b.downloaded[f.Path] = true
		}
	}
	b.rebuild()
}

// rebuild makes the rows from the files, the storage, the filter and the expanded series,
// newest first.
func (b *browseModel) rebuild() {
	want := strings.ToLower(strings.TrimSpace(b.filter.Value()))
	var singles []row
	series := map[string]*row{}
	for _, f := range b.files {
		if b.storage == "sd" && f.Storage != osmo.StorageSD || b.storage == "internal" && f.Storage != osmo.StorageInternal {
			continue
		}
		if want != "" && !strings.Contains(strings.ToLower(f.Name), want) && !strings.Contains(f.Date(), want) {
			continue
		}
		if f.Series == "" {
			singles = append(singles, row{files: []osmo.File{f}})
			continue
		}
		r := series[f.Series]
		if r == nil {
			r = &row{series: f.Series}
			series[f.Series] = r
		}
		r.files = append(r.files, f)
	}
	for _, r := range series {
		sort.Slice(r.files, func(i, j int) bool { return r.files[i].SeriesIndex < r.files[j].SeriesIndex })
		singles = append(singles, *r)
	}
	sort.SliceStable(singles, func(i, j int) bool {
		a, c := singles[i].files[0], singles[j].files[0]
		if !a.Taken.Equal(c.Taken) {
			return a.Taken.After(c.Taken)
		}
		return a.Name > c.Name
	})
	b.rows = b.rows[:0]
	for _, r := range singles {
		b.rows = append(b.rows, r)
		if r.isSeries() && b.expanded[r.series] {
			for _, f := range r.files {
				b.rows = append(b.rows, row{files: []osmo.File{f}, child: true})
			}
		}
	}
	b.cursor = min(b.cursor, max(len(b.rows)-1, 0))
}

func (b *browseModel) keys(m *Model) []key.Binding {
	switch {
	case b.filtering:
		return []key.Binding{key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "done")),
			key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "clear"))}
	case m.busy():
		return []key.Binding{keyCancel}
	}
	return []key.Binding{keyGet, keySelect, keySelAll, keyFilter, keyStore, keyOpen,
		key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "leave (restores Wi-Fi)")), keyUp, keyDown}
}

func (b *browseModel) update(m *Model, msg tea.Msg) tea.Cmd {
	k, ok := msg.(tea.KeyMsg)
	if !ok {
		if b.filtering {
			var cmd tea.Cmd
			b.filter, cmd = b.filter.Update(msg)
			return cmd
		}
		return nil
	}
	if b.filtering {
		switch k.String() {
		case "enter":
			b.filtering = false
			b.filter.Blur()
		case "esc":
			b.filtering = false
			b.filter.Blur()
			b.filter.SetValue("")
			b.rebuild()
		default:
			var cmd tea.Cmd
			b.filter, cmd = b.filter.Update(msg)
			b.cursor, b.offset = 0, 0
			b.rebuild()
			return cmd
		}
		return nil
	}
	if m.busy() {
		if key.Matches(k, keyCancel) && m.op.name != "leave" {
			m.op.cancel()
		}
		return nil
	}
	switch {
	case key.Matches(k, keyBack):
		if b.filter.Value() != "" {
			b.filter.SetValue("")
			b.rebuild()
			return nil
		}
		m.err = nil
		return m.leaveCamera()
	case !b.listed:
		return nil
	case key.Matches(k, keyUp):
		b.cursor = max(b.cursor-1, 0)
	case key.Matches(k, keyDown):
		b.cursor = min(b.cursor+1, max(len(b.rows)-1, 0))
	case key.Matches(k, keyPgUp):
		b.cursor = max(b.cursor-10, 0)
	case key.Matches(k, keyPgDown):
		b.cursor = min(b.cursor+10, max(len(b.rows)-1, 0))
	case key.Matches(k, keyTop):
		b.cursor = 0
	case key.Matches(k, keyBottom):
		b.cursor = max(len(b.rows)-1, 0)
	case key.Matches(k, keySelect):
		if r, ok := b.current(); ok {
			b.toggle(r.files)
			b.cursor = min(b.cursor+1, max(len(b.rows)-1, 0))
		}
	case key.Matches(k, keySelAll):
		var all []osmo.File
		for _, r := range b.rows {
			if !r.child {
				all = append(all, r.files...)
			}
		}
		b.toggle(all)
	case key.Matches(k, keyFilter):
		b.filtering = true
		b.filter = textinput.New()
		b.filter.Prompt = "/"
		b.filter.Placeholder = "name or date"
		return b.filter.Focus()
	case key.Matches(k, keyStore):
		b.storage = map[string]string{"": "sd", "sd": "internal", "internal": ""}[b.storage]
		b.cursor, b.offset = 0, 0
		b.rebuild()
	case key.Matches(k, keyOpen):
		if r, ok := b.current(); ok && r.isSeries() {
			b.expanded[r.series] = true
			b.rebuild()
		}
	case key.Matches(k, keyClose):
		if r, ok := b.current(); ok {
			name := r.series
			if r.child {
				name = r.files[0].Series
			}
			if b.expanded[name] {
				delete(b.expanded, name)
				b.rebuild()
				for i, rr := range b.rows {
					if rr.series == name {
						b.cursor = i
					}
				}
			}
		}
	case key.Matches(k, keyGet):
		files := b.picked()
		if len(files) == 0 {
			return nil
		}
		return m.startPull(files)
	}
	return nil
}

func (b *browseModel) current() (row, bool) {
	if b.cursor < 0 || b.cursor >= len(b.rows) {
		return row{}, false
	}
	return b.rows[b.cursor], true
}

// toggle selects files, or deselects them if all are selected.
func (b *browseModel) toggle(files []osmo.File) {
	all := true
	for _, f := range files {
		all = all && b.selected[f.Path]
	}
	for _, f := range files {
		if all {
			delete(b.selected, f.Path)
		} else {
			b.selected[f.Path] = true
		}
	}
}

// picked is what enter downloads: the selection, else the row under the cursor.
func (b *browseModel) picked() []osmo.File {
	var out []osmo.File
	for _, f := range b.files {
		if b.selected[f.Path] {
			out = append(out, f)
		}
	}
	if len(out) == 0 {
		if r, ok := b.current(); ok {
			out = r.files
		}
	}
	return out
}

// Column widths; the name takes what is left.
const (
	colMark  = 2
	colType  = 6
	colStore = 4
	colSize  = 9
	colDur   = 7
	colFmt   = 13
	colDone  = 1
)

func (b *browseModel) view(m *Model, h int) string {
	var s strings.Builder
	storage := map[string]string{"": "all storage", "sd": "SD card", "internal": "internal storage"}[b.storage]
	s.WriteString(titleStyle.Render("Camera files") + dimStyle.Render(" · "+storage+" · "+doneMark+" = already in "+b.dest) + "\n")
	if b.loading || (m.busy() && !b.listed) {
		s.WriteString("\n" + m.spinner.View() + " " + orDefault(m.phase, "Connecting…") + "\n\n")
		s.WriteString(dimStyle.Render(m.wrap(noInternet)) + "\n")
		return s.String()
	}
	if !b.listed {
		return s.String()
	}
	if b.filtering || b.filter.Value() != "" {
		s.WriteString(b.filter.View() + "\n")
	} else {
		s.WriteString("\n")
	}
	nameW := max(m.width-colMark-colType-colStore-colSize-colDur-colFmt-colDone-7, 12)
	head := fmt.Sprintf("%-*s %-*s %-*s %-*s %*s %*s %-*s %s", colMark, "", nameW, "NAME", colType, "TYPE",
		colStore, "STOR", colSize, "SIZE", colDur, "LENGTH", colFmt, "FORMAT", " ")
	s.WriteString(headerStyle.Render(head) + "\n")
	visible := max(h-6, 3)
	if b.cursor < b.offset {
		b.offset = b.cursor
	}
	if b.cursor >= b.offset+visible {
		b.offset = b.cursor - visible + 1
	}
	if len(b.rows) == 0 {
		s.WriteString(dimStyle.Render("  no files here") + "\n")
	}
	for i := b.offset; i < len(b.rows) && i < b.offset+visible; i++ {
		line := b.line(b.rows[i], nameW)
		if i == b.cursor {
			line = cursorStyle.Render(line)
		}
		s.WriteString(line + "\n")
	}
	s.WriteString(b.footer(len(b.rows) > visible))
	return s.String()
}

func (b *browseModel) line(r row, nameW int) string {
	f := r.files[0]
	mark := " "
	sel := 0
	done := true
	for _, x := range r.files {
		if b.selected[x.Path] {
			sel++
		}
		done = done && b.downloaded[x.Path]
	}
	switch {
	case sel == len(r.files):
		mark = selectedMark
	case sel > 0:
		mark = "◐"
	}
	name, typ := f.Name, f.Kind.String()
	switch {
	case r.isSeries():
		arrow := "▸"
		if b.expanded[r.series] {
			arrow = "▾"
		}
		name = fmt.Sprintf("%s %s ×%d", arrow, r.series, len(r.files))
		typ = "series"
	case r.child:
		name = "  " + f.Name
	}
	if typ == "panorama" {
		typ = "pano"
	}
	store := map[osmo.Storage]string{osmo.StorageSD: "SD", osmo.StorageInternal: "int"}[f.Storage]
	length, format := "", ""
	if f.Kind == osmo.KindVideo {
		if f.Duration > 0 {
			length = clock(f.Duration)
		}
		format = f.Resolution
		if f.FPS > 0 {
			format = strings.TrimSpace(fmt.Sprintf("%s %d", f.Resolution, f.FPS))
		}
	}
	size := "?"
	if n := r.size(); n > 0 {
		size = osmo.HumanBytes(n)
	}
	check := " "
	if done {
		check = doneMark
	}
	return fmt.Sprintf("%-*s %-*s %-*s %-*s %*s %*s %-*s %s", colMark, " "+mark, nameW, truncMiddle(name, nameW),
		colType, typ, colStore, store, colSize, size, colDur, length, colFmt, format, check)
}

func (b *browseModel) footer(more bool) string {
	var n int
	var bytes int64
	for _, f := range b.files {
		if b.selected[f.Path] {
			n++
			bytes += max(f.Size, f.SizeHint)
		}
	}
	s := fmt.Sprintf("%d shown", len(b.rows))
	if more {
		s = fmt.Sprintf("%d/%d", b.cursor+1, len(b.rows))
	}
	if n > 0 {
		s += fmt.Sprintf(" · %d selected, %s", n, osmo.HumanBytes(bytes))
	}
	return dimStyle.Render(s)
}

// clock formats a duration as m:ss or h:mm:ss.
func clock(d time.Duration) string {
	s := int(d / time.Second)
	if s >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", s/3600, s/60%60, s%60)
	}
	return fmt.Sprintf("%d:%02d", s/60, s%60)
}

// truncMiddle cuts s to w columns in the middle, keeping the end, where file names
// differ (…_002.JPG).
func truncMiddle(s string, w int) string {
	if ansi.StringWidth(s) <= w || w < 5 {
		return ansi.Truncate(s, w, "…")
	}
	r := []rune(s)
	tail := (w - 1) / 2
	head := w - 1 - tail
	return string(r[:head]) + "…" + string(r[len(r)-tail:])
}
