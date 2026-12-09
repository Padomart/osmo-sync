package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/progress"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"

	"github.com/Padomart/osmo-sync/pkg/osmo"
)

// downloadsModel shows a sync, or a download started from Browse.
type downloadsModel struct {
	title, dest string
	back        screen // where enter/esc go when it is over

	planned            *osmo.PullPlanned
	curIndex, curCount int
	curName            string
	curDone, curSize   int64
	bps                float64
	allDone, allTotal  int64
	saved              int
	savedBytes         int64
	skipped            map[string]int // by reason
	failed             []string
	warnings           []string

	finished bool
	canceled bool
	sum      osmo.PullSummary

	firstSync bool            // no sync history: ask where to start
	askDate   bool            // typing the start date
	date      textinput.Model //
	fileBar   progress.Model
	allBar    progress.Model
}

var (
	keyAll  = key.NewBinding(key.WithKeys("a"), key.WithHelp("a", "everything"))
	keyDate = key.NewBinding(key.WithKeys("d"), key.WithHelp("d", "from a date"))
)

func newDownloads(title, dest string, back screen) downloadsModel {
	bar := func() progress.Model {
		return progress.New(progress.WithDefaultBlend(), progress.WithoutPercentage(), progress.WithFillCharacters('█', '░'))
	}
	return downloadsModel{title: title, dest: dest, back: back, skipped: map[string]int{}, fileBar: bar(), allBar: bar()}
}

// startSync runs a sync into the destination of the settings.
func (m *Model) startSync(opts osmo.SyncOptions) tea.Cmd {
	opts.Dest = m.settings.DestOrDefault()
	title := "Sync: new files"
	switch {
	case opts.All:
		title = "Sync: everything on the camera"
	case !opts.Since.IsZero():
		title = "Sync: files from " + opts.Since.Format("2006-01-02") + " on"
	}
	m.dl = newDownloads(title, opts.Dest, scrHome)
	m.screen = scrDownloads
	return m.run("sync", func(ctx context.Context, c *osmo.Client) (any, error) { return c.Sync(ctx, opts) })
}

// startPull downloads files picked in Browse, over the open connection.
func (m *Model) startPull(files []osmo.File) tea.Cmd {
	dest := m.settings.DestOrDefault()
	m.dl = newDownloads(fmt.Sprintf("Download %d selected file(s)", len(files)), dest, scrBrowse)
	m.screen = scrDownloads
	return m.run("pull", func(ctx context.Context, c *osmo.Client) (any, error) {
		return c.Pull(ctx, osmo.PullOptions{Dest: dest, Files: files})
	})
}

func (d *downloadsModel) event(e osmo.Event) {
	switch e := e.(type) {
	case osmo.PullPlanned:
		d.planned = &e
	case osmo.FileStarted:
		d.curIndex, d.curCount, d.curName, d.curDone, d.curSize = e.Index, e.Count, e.Name, 0, e.Size
	case osmo.FileProgress:
		d.curIndex, d.curCount, d.curName, d.curDone, d.curSize = e.Index, e.Count, e.Name, e.Done, e.Size
		d.bps, d.allDone, d.allTotal = e.BytesPerSec, e.AllDone, e.AllTotal
	case osmo.FileDone:
		d.saved++
		d.savedBytes += e.Bytes
		d.curDone = e.Bytes
	case osmo.FileSkipped:
		d.skipped[e.Reason]++
	case osmo.FileFailed:
		d.failed = append(d.failed, e.Name)
	case osmo.Warning:
		d.warnings = append(d.warnings, e.Message)
	}
}

func (d *downloadsModel) done(m *Model, msg opDoneMsg, canceled bool) tea.Cmd {
	d.finished, d.canceled = true, canceled
	if s, ok := msg.result.(osmo.PullSummary); ok {
		d.sum = s
	}
	switch {
	case errors.Is(msg.err, osmo.ErrNoSyncHistory):
		d.firstSync = true
	case canceled:
	case msg.err != nil:
		m.err = msg.err
	}
	if d.back == scrBrowse {
		m.browse.refresh(m)
	}
	return nil
}

func (d *downloadsModel) keys(m *Model) []key.Binding {
	switch {
	case d.askDate:
		return []key.Binding{key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "start")), keyCancel}
	case d.firstSync:
		return []key.Binding{keyAll, keyDate, keyBack}
	case m.busy():
		return []key.Binding{keyCancel}
	}
	return []key.Binding{key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter/esc", "back"))}
}

func (d *downloadsModel) update(m *Model, msg tea.Msg) tea.Cmd {
	k, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return nil
	}
	if d.askDate {
		switch k.String() {
		case "esc":
			d.askDate = false
			return nil
		case "enter":
			since, err := time.ParseInLocation("2006-01-02", strings.TrimSpace(d.date.Value()), time.Local)
			if err != nil {
				m.err = fmt.Errorf("%q is not a date: type it as YYYY-MM-DD", d.date.Value())
				return nil
			}
			return m.startSync(osmo.SyncOptions{Since: since})
		}
		var cmd tea.Cmd
		d.date, cmd = d.date.Update(msg)
		return cmd
	}
	if m.busy() {
		if key.Matches(k, keyCancel) && m.op.name != "leave" {
			m.op.cancel()
		}
		return nil
	}
	if d.firstSync {
		switch {
		case key.Matches(k, keyAll):
			return m.startSync(osmo.SyncOptions{All: true})
		case key.Matches(k, keyDate):
			d.askDate = true
			d.date = textinput.New()
			d.date.Placeholder = "YYYY-MM-DD"
			d.date.CharLimit = 10
			d.date.SetWidth(12)
			m.err = nil
			return d.date.Focus()
		case key.Matches(k, keyBack):
			m.err = nil
			m.screen = d.back
		}
		return nil
	}
	if k.String() == "enter" || k.String() == "esc" {
		m.err = nil
		m.screen = d.back
	}
	return nil
}

func (d *downloadsModel) view(m *Model, h int) string {
	var b strings.Builder
	b.WriteString(titleStyle.Render(d.title) + dimStyle.Render(" → "+d.dest) + "\n\n")
	if d.firstSync {
		name := "this camera"
		if len(m.known) > 0 {
			name = m.known[0].Name
		}
		b.WriteString(m.wrap(fmt.Sprintf("This is the first sync with %s, so there is no earlier sync to start from. "+
			"Where should it start? After this one, Sync takes only what is new.", name)) + "\n\n")
		b.WriteString("  a  everything on the camera (files already in the folder are skipped)\n")
		b.WriteString("  d  files taken from a date on\n")
		if d.askDate {
			b.WriteString("\n  Start date: " + d.date.View() + "\n")
		}
		return b.String()
	}
	busy := m.busy() && !d.finished
	if busy && d.curName == "" {
		b.WriteString(m.spinner.View() + " " + orDefault(m.phase, "Starting…") + "\n")
	} else if busy {
		b.WriteString(m.spinner.View() + " " + m.phase + "\n")
	}
	if d.planned != nil {
		b.WriteString(fmt.Sprintf("%d files on the camera, %d to consider, %d to download\n", d.planned.OnCamera, d.planned.Considered, d.planned.ToDownload))
	}
	if d.curName != "" {
		w := max(min(m.width-52, 50), 8)
		d.fileBar.SetWidth(w)
		d.allBar.SetWidth(w)
		b.WriteString("\n" + fmt.Sprintf("File %d/%d  %s\n", d.curIndex, d.curCount, d.curName))
		b.WriteString(fmt.Sprintf("File %s %3.0f%%  %s / %s  %s\n", d.fileBar.ViewAs(pct(d.curDone, d.curSize)),
			100*pct(d.curDone, d.curSize), osmo.HumanBytes(d.curDone), osmo.HumanBytes(d.curSize), rate(d.bps)))
		if d.allTotal > 0 {
			b.WriteString(fmt.Sprintf("All  %s %3.0f%%  %s / %s  ETA %s\n", d.allBar.ViewAs(pct(d.allDone, d.allTotal)),
				100*pct(d.allDone, d.allTotal), osmo.HumanBytes(d.allDone), osmo.HumanBytes(d.allTotal), eta(d.allTotal-d.allDone, d.bps)))
		}
	}
	b.WriteString("\n" + d.counts() + "\n")
	if len(d.failed) > 0 {
		b.WriteString(errStyle.Render("Did not finish: ") + strings.Join(d.failed, ", ") + "\n")
		b.WriteString(dimStyle.Render("  They stay as .part files and resume on the next run.") + "\n")
	}
	for _, w := range lastN(d.warnings, 3) {
		b.WriteString(warnStyle.Render("! ") + w + "\n")
	}
	if d.finished {
		b.WriteString("\n")
		switch {
		case d.canceled:
			b.WriteString(m.wrap(warnStyle.Render("Cancelled.")+" Partly downloaded files stay as .part and resume next time.") + "\n")
		case m.err == nil:
			b.WriteString(okStyle.Render(doneMark+" Done.") + "\n")
		}
	}
	if busy && m.onCamera() {
		b.WriteString("\n" + dimStyle.Render(m.wrap("No internet until Wi-Fi is restored; Esc cancels and restores it.")) + "\n")
	}
	return b.String()
}

// counts summarises the files handled so far.
func (d *downloadsModel) counts() string {
	saved, bytes := d.saved, d.savedBytes
	if d.finished && d.sum.Saved > 0 {
		saved, bytes = d.sum.Saved, d.sum.SavedBytes
	}
	s := fmt.Sprintf("Saved %d (%s)", saved, osmo.HumanBytes(bytes))
	if n := d.skipped[osmo.SkipSameSize] + d.skipped[osmo.SkipUnknownSize]; n > 0 {
		s += fmt.Sprintf(" · already there %d", n)
	}
	if n := d.skipped[osmo.SkipNoProxy]; n > 0 {
		s += fmt.Sprintf(" · without a proxy %d", n)
	}
	if len(d.failed) > 0 {
		s += fmt.Sprintf(" · not finished %d", len(d.failed))
	}
	return s
}

func lastN(s []string, n int) []string {
	if len(s) > n {
		return s[len(s)-n:]
	}
	return s
}
