// Package billtui is the live bill screen (`aws_explorer bill --tui`). It
// shows the period's cost per service and usage type with usage quantities
// and a running total, and re-fetches from Cost Explorer on a fixed interval
// so activity that incurs cost surfaces without restarting — each refresh is
// one paid API request, which is why the interval is user-controlled and the
// status line names it. A CHANGE column shows what moved since the last refresh,
// and a per-service resource breakdown answers "which resource exactly?"
// when the account has resource-level data enabled.
package billtui

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"time"

	"charm.land/bubbles/v2/spinner"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/atotto/clipboard"

	"github.com/ryandam9/aws_explorer/internal/awserr"
	"github.com/ryandam9/aws_explorer/internal/billing"
	"github.com/ryandam9/aws_explorer/internal/csvexport"
	"github.com/ryandam9/aws_explorer/internal/debugpane"
	"github.com/ryandam9/aws_explorer/internal/table"
	"github.com/ryandam9/aws_explorer/internal/ui"
)

// billMsg delivers one refresh's bill (or its failure).
type billMsg struct {
	bill *billing.Bill
	err  error
}

// tickMsg fires the next auto-refresh; stale timer IDs are ignored so manual
// refreshes don't stack timers.
type tickMsg struct{ id int }

// resourcesMsg delivers the per-resource breakdown for one service.
type resourcesMsg struct {
	service string
	rows    []billing.ResourceCost
	start   time.Time
	err     error
}

type overlayKind int

const (
	overlayNone overlayKind = iota
	overlayDetail
	overlayResources
	overlayHelp
	overlayAbout
)

// columns of the bill table. The sequence number and service stay pinned
// while the rest scroll horizontally on narrow terminals. Column 0 ("#") is a
// positional row counter, not a sortable field.
var columns = []table.Column{
	{Title: "#", Width: 5},
	{Title: "SERVICE", Width: 30},
	{Title: "USAGE TYPE", Width: 32},
	{Title: "USAGE", Width: 14},
	{Title: "UNIT", Width: 10},
	{Title: "COST", Width: 12},
	{Title: "CHANGE", Width: 11},
}

// summaryColumns of the per-service rollup ("T"): what you are paying for and
// how much of the bill it is, and nothing else. The usage-type counts behind
// each service are a property of the detailed view, which is one keypress away.
var summaryColumns = []table.Column{
	{Title: "#", Width: 5},
	{Title: "SERVICE", Width: 44},
	{Title: "COST", Width: 14},
	{Title: "SHARE", Width: 9},
}

// Model is the live bill TUI.
type Model struct {
	ctx      context.Context
	api      billing.API
	interval time.Duration
	start    time.Time
	end      time.Time
	label    string // header period name ("June 2026 (month-to-date)")
	profile  string // for SSO login hints on credential errors

	bill     *billing.Bill
	visible  []billing.Line
	filtered []billing.Line     // matched the filter, before the zero-cost drop
	deltas   map[string]float64 // line key → amount change vs previous fetch
	fetching bool
	// summary swaps the usage-type detail for a per-service rollup ("T");
	// hideZero drops what carries no cost ("z"): the free usage-type lines in
	// the detailed view, and additionally any service that nets to zero in the
	// summary — a service can hold a charge and a credit that cancel out.
	// zeroCount counts those lines before they're dropped, so the footer can
	// say what hiding them removed instead of silently shortening the table.
	summary   bool
	hideZero  bool
	totals    []ServiceTotal
	zeroCount int
	zeroSvc   int // services hidden from the summary for netting to zero
	fetchErr  string
	updated   time.Time
	timerID   int

	tbl       table.Model
	filtering bool
	filter    textinput.Model

	// sortCol -1 is the natural cost-descending order from billing.Fetch.
	sortCol int
	sortAsc bool

	overlay     overlayKind
	resService  string
	resRows     []billing.ResourceCost
	resStart    time.Time
	resErr      string
	resFetching bool
	resScroll   int

	spin   spinner.Model
	status string // transient message in the status bar (copy/export results)

	reducedMotion bool
	shimmer       shimmerAnim
	reveal        revealAnim
	resReveal     revealAnim

	debug debugpane.Model // "~" live activity overlay

	width, height int
}

// Option configures optional behaviour on the live bill TUI.
type Option func(*Model)

// WithReducedMotion disables animated loading shimmers and staggered reveals
// so data renders immediately in a single frame.
func WithReducedMotion(on bool) Option {
	return func(m *Model) { m.reducedMotion = on }
}

// New builds the live bill TUI for the period [start, end). interval is the
// auto-refresh cadence; profile feeds the SSO login hint on auth errors.
func New(ctx context.Context, api billing.API, start, end time.Time, label string, interval time.Duration, profile string, opts ...Option) Model {
	sp := spinner.New()
	sp.Spinner = spinner.MiniDot
	sp.Style = lipgloss.NewStyle().Foreground(lipgloss.Color(ui.ColorAccent()))

	fi := textinput.New()
	fi.Placeholder = "Filter bill lines…"
	fi.CharLimit = 128
	fi.SetWidth(32)
	ui.StyleTextInput(&fi)

	tbl := table.New(
		table.WithColumns(columns),
		table.WithFocused(true),
		table.WithStyles(ui.TableStyles()),
		table.WithFrozenColumns(2),
	)

	m := Model{
		ctx:      ctx,
		api:      api,
		interval: interval,
		start:    start,
		end:      end,
		label:    label,
		profile:  profile,
		fetching: true,
		// A real bill is mostly metered-but-free usage, so the zero-cost rows
		// start hidden: the question on opening this screen is what is being
		// charged. "z" brings them back, and the footer always says how many
		// are out of sight, so nothing is hidden silently.
		hideZero: true,
		tbl:      tbl,
		filter:   fi,
		sortCol:  -1,
		spin:     sp,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&m)
		}
	}
	if !m.reducedMotion && ui.ActiveAnimationStyle() != ui.AnimOff && ui.ActiveAnimationStyle() != ui.AnimSubtle {
		m.shimmer = shimmerAnim{id: 1, active: true}
	}
	return m
}

// PageTitle implements ui.Titled.
func (m Model) PageTitle() string { return "Bill › " + m.start.Format("January 2006") }

func (m Model) Init() tea.Cmd {
	return tea.Batch(m.fetchCmd(), m.spin.Tick, m.shimmer.tickCmd())
}

// fetchCmd fetches the bill off the Update loop.
func (m Model) fetchCmd() tea.Cmd {
	ctx, api, start, end := m.ctx, m.api, m.start, m.end
	return func() tea.Msg {
		slog.Info("Fetching cost & usage from Cost Explorer",
			"start", start.Format("2006-01-02"), "end", end.Format("2006-01-02"))
		b, err := billing.Fetch(ctx, api, start, end)
		if err != nil {
			slog.Warn("Cost Explorer fetch failed", "error", err.Error())
		} else if b != nil {
			slog.Info("Fetched bill", "lines", len(b.Lines))
		}
		return billMsg{bill: b, err: err}
	}
}

// scheduleTick arms the next auto-refresh, invalidating any pending timer.
func (m *Model) scheduleTick() tea.Cmd {
	m.timerID++
	id := m.timerID
	return tea.Tick(m.interval, func(time.Time) tea.Msg { return tickMsg{id: id} })
}

// resourcesCmd fetches the per-resource breakdown for one service.
func (m Model) resourcesCmd(service string) tea.Cmd {
	ctx, api := m.ctx, m.api
	return func() tea.Msg {
		slog.Info("Fetching per-resource costs", "service", service)
		rows, start, err := billing.FetchResources(ctx, api, service, time.Now())
		if err != nil {
			slog.Warn("Per-resource cost fetch failed", "service", service, "error", err.Error())
		}
		return resourcesMsg{service: service, rows: rows, start: start, err: err}
	}
}

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	// While the debug overlay is open, it consumes key/mouse input; every other
	// message falls through so refreshes keep flowing underneath.
	if m.debug.Visible() {
		if m.debug.HandleInput(msg) {
			return m, nil
		}
	}

	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.layoutTable()
		return m, nil

	case spinner.TickMsg:
		m.debug.Refresh()
		if !m.fetching && !m.resFetching {
			return m, nil
		}
		var cmd tea.Cmd
		m.spin, cmd = m.spin.Update(msg)
		return m, cmd

	case shimmerTickMsg:
		if !m.fetching && !m.resFetching {
			m.shimmer.stop()
			return m, nil
		}
		return m, m.shimmer.advance(msg.id)

	case animTickMsg:
		switch msg.target {
		case animTargetResources:
			return m, m.resReveal.advance(msg.id, animTargetResources)
		default:
			return m, m.reveal.advance(msg.id, animTargetMain)
		}

	case ui.AnimationChangedMsg:
		if m.bill != nil && len(m.bill.Lines) > 0 {
			return m, m.startSwitchReveal()
		}
		if m.fetching {
			return m, m.shimmer.start(m.reducedMotion)
		}
		return m, nil

	case billMsg:
		m.fetching = false
		if !m.resFetching {
			m.shimmer.stop()
		}
		if msg.err != nil {
			m.fetchErr = friendlyError(msg.err, m.profile)
			// Keep the previous bill on screen and retry on the next tick.
			return m, m.scheduleTick()
		}
		prev := m.bill
		var prevAmounts map[string]float64
		var fromTotal float64
		if prev != nil {
			fromTotal = prev.Total
			prevAmounts = make(map[string]float64, len(prev.Lines)+len(m.totals))
			for _, l := range prev.Lines {
				prevAmounts[l.Key()] = l.Amount
			}
			for _, t := range summarizeByService(prev.Lines) {
				prevAmounts[t.Service] = t.Amount
			}
		}
		m.fetchErr = ""
		m.deltas = diffBills(prev, msg.bill)
		m.bill = msg.bill
		m.updated = time.Now()
		m.rebuild()

		var animCmd tea.Cmd
		if msg.bill != nil && len(msg.bill.Lines) > 0 {
			visRows := max(1, m.tbl.Height())
			if m.summary {
				visRows = min(visRows, max(1, len(m.totals)))
			} else {
				visRows = min(visRows, max(1, len(m.visible)))
			}
			if prev == nil {
				animCmd = m.reveal.start(revealInitial, initialRevealFrames, 0, msg.bill.Total, visRows, nil, m.reducedMotion, animTargetMain)
			} else if len(m.deltas) > 0 || fromTotal != msg.bill.Total {
				animCmd = m.reveal.start(revealRefresh, refreshRevealFrames, fromTotal, msg.bill.Total, visRows, prevAmounts, m.reducedMotion, animTargetMain)
			}
		}
		return m, tea.Batch(m.scheduleTick(), animCmd)

	case tickMsg:
		if msg.id != m.timerID || m.fetching {
			return m, nil
		}
		m.fetching = true
		return m, tea.Batch(m.fetchCmd(), m.spin.Tick)

	case resourcesMsg:
		if msg.service != m.resService {
			return m, nil // a stale fetch for a closed overlay
		}
		m.resFetching = false
		if !m.fetching {
			m.shimmer.stop()
		}
		m.resRows, m.resStart = msg.rows, msg.start
		if msg.err != nil {
			if errors.Is(msg.err, billing.ErrResourceDataDisabled) {
				m.resErr = billing.ErrResourceDataDisabled.Error()
			} else {
				m.resErr = friendlyError(msg.err, m.profile)
			}
			return m, nil
		}
		if len(m.resRows) > 0 {
			var resTotal float64
			for _, r := range m.resRows {
				resTotal += r.Amount
			}
			vis := min(len(m.resRows), max(1, m.resVisibleRows()))
			return m, m.resReveal.start(revealInitial, resRevealFrames, 0, resTotal, vis, nil, m.reducedMotion, animTargetResources)
		}
		return m, nil

	case tea.PasteMsg:
		// A paste is its own message, not key presses (paste.go).
		return m, m.handlePaste(msg)

	case tea.KeyPressMsg:
		return m.handleKey(msg)
	}
	return m, nil
}

func (m Model) handleKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	m.status = ""

	if m.filtering {
		switch msg.String() {
		case "esc":
			m.filtering = false
			m.filter.Blur()
			m.filter.SetValue("")
			m.rebuild()
		case "enter":
			m.filtering = false
			m.filter.Blur()
		default:
			var cmd tea.Cmd
			m.filter, cmd = m.filter.Update(msg)
			m.rebuild()
			return m, cmd
		}
		return m, nil
	}

	if m.overlay != overlayNone {
		switch msg.String() {
		case "up", "k":
			m.scrollResources(-1)
		case "down", "j":
			m.scrollResources(1)
		case "pgup", "b":
			m.scrollResources(-m.resVisibleRows())
		case "pgdown", "f", " ":
			m.scrollResources(m.resVisibleRows())
		case "home", "g":
			m.scrollResources(-len(m.resRows))
		case "end", "G":
			m.scrollResources(len(m.resRows))
		case "esc", "q", "enter", "?", "x", ui.KeyAbout:
			m.overlay = overlayNone
			m.resService = ""
			m.resReveal.stop()
		case "y":
			// Copy the whole detail panel so it can be shared as-is, without the
			// table behind the overlay coming along.
			if m.overlay == overlayDetail {
				if l := m.selected(); l != nil {
					m.copyToClipboard(m.detailText(l), l.Service+" line")
				}
			}
		}
		return m, nil
	}

	switch msg.String() {
	case "q", "ctrl+c":
		return m, tea.Quit
	case "/":
		m.reveal.stop()
		m.filtering = true
		m.filter.Focus()
		return m, textinput.Blink
	case "enter":
		m.reveal.stop()
		if m.summary {
			// Drill from a service's total into the usage types behind it: the
			// filter is the mechanism the detailed view already has for that,
			// so set it rather than inventing a second kind of scoping.
			if svc := m.selectedService(); svc != "" {
				m.filter.SetValue(svc)
				m.setSummary(false)
				return m, m.startSwitchReveal()
			}
			return m, nil
		}
		if m.selected() != nil {
			m.overlay = overlayDetail
		}
	case "T":
		m.setSummary(!m.summary)
		return m, m.startSwitchReveal()
	case "z":
		m.hideZero = !m.hideZero
		m.rebuild()
		return m, m.startSwitchReveal()
	case "u":
		if !m.fetching {
			m.fetching = true
			return m, tea.Batch(m.fetchCmd(), m.spin.Tick, m.shimmer.start(m.reducedMotion))
		}
	case "x":
		if svc := m.selectedService(); svc != "" && !m.resFetching {
			m.reveal.stop()
			m.resReveal.stop()
			m.overlay = overlayResources
			m.resService = svc
			m.resRows, m.resErr, m.resScroll = nil, "", 0
			m.resFetching = true
			return m, tea.Batch(m.resourcesCmd(svc), m.spin.Tick, m.shimmer.start(m.reducedMotion))
		}
	case "s":
		m.reveal.stop()
		// Cycle: natural cost ranking (-1) → each data column → back. The "#"
		// column (index 0) is a positional counter, so it is skipped. Numeric
		// columns start descending (biggest first).
		m.sortCol++
		if m.sortCol >= len(m.activeColumns()) {
			m.sortCol = -1
		} else if m.sortCol == 0 {
			m.sortCol = 1
		}
		m.sortAsc = !m.numericColumn(m.sortCol)
		m.rebuild()
	case "R":
		m.reveal.stop()
		if m.sortCol > 0 {
			m.sortAsc = !m.sortAsc
			m.rebuild()
		}
	case "r":
		m.reveal.stop()
		m.filter.SetValue("")
		m.sortCol = -1
		m.rebuild()
	case "<", ",":
		m.reveal.stop()
		m.tbl.ScrollLeft()
	case ">", ".":
		m.reveal.stop()
		m.tbl.ScrollRight()
	case "y":
		if m.summary {
			if svc := m.selectedService(); svc != "" {
				m.copyToClipboard(svc, svc)
			}
			return m, nil
		}
		if l := m.selected(); l != nil {
			s := l.Service + " " + l.UsageType
			m.copyToClipboard(s, s)
		}
	case "C":
		m.exportCSV()
	case "?":
		m.overlay = overlayHelp
	case ui.KeyAbout:
		m.overlay = overlayAbout
	case ui.KeyDebug:
		m.debug.Open(m.width, m.height)
	default:
		// If the user starts navigating during a reveal, snap immediately so
		// the cursor never lands on an unrevealed row.
		if m.reveal.active() {
			m.reveal.stop()
		}
		var cmd tea.Cmd
		m.tbl, cmd = m.tbl.Update(msg)
		return m, cmd
	}
	return m, nil
}

// startSwitchReveal kicks off a snappy cascade when switching between detail
// and summary or toggling zero-cost rows, keeping the bill total steady.
func (m *Model) startSwitchReveal() tea.Cmd {
	if m.bill == nil {
		return nil
	}
	n := len(m.visible)
	if m.summary {
		n = len(m.totals)
	}
	if n == 0 {
		m.reveal.stop()
		return nil
	}
	visRows := min(n, max(1, m.tbl.Height()))
	return m.reveal.start(revealSwitch, switchRevealFrames, m.bill.Total, m.bill.Total, visRows, nil, m.reducedMotion, animTargetMain)
}

// scrollResources moves the resource list by n lines, stopping at the last
// offset that still fills the panel. Scrolling into empty space below the last
// row is what made the overlay shrink line by line as you held ↓.
func (m *Model) scrollResources(n int) {
	if m.overlay != overlayResources || len(m.resRows) == 0 {
		return
	}
	m.resReveal.stop()
	m.resScroll += n
	if max := m.resMaxScroll(); m.resScroll > max {
		m.resScroll = max
	}
	if m.resScroll < 0 {
		m.resScroll = 0
	}
}

// selected returns the bill line under the cursor, or nil. In summary mode the
// cursor indexes the rolled-up rows, not m.visible, so there is no single line
// under it — the detail overlay and its clipboard copy stay closed rather than
// describing whichever line happens to share the index.
func (m *Model) selected() *billing.Line {
	if m.summary {
		return nil
	}
	i := m.tbl.Cursor()
	if i < 0 || i >= len(m.visible) {
		return nil
	}
	return &m.visible[i]
}

// selectedService names the service under the cursor in either mode — what the
// per-resource drill-down ("x") needs, and all the summary rows carry.
func (m *Model) selectedService() string {
	i := m.tbl.Cursor()
	if m.summary {
		if i < 0 || i >= len(m.totals) {
			return ""
		}
		return m.totals[i].Service
	}
	if l := m.selected(); l != nil {
		return l.Service
	}
	return ""
}

// setSummary switches between the rollup and the usage-type detail. The sort
// resets because the column it named belongs to the other table, and the
// cursor resets because row N means a different thing on each side.
func (m *Model) setSummary(on bool) {
	if m.summary == on {
		return
	}
	m.summary = on
	m.sortCol, m.sortAsc = -1, false
	m.tbl.SetCursor(0)
	m.rebuild() // SetColumns inside resets the horizontal scroll for the new set

}

// activeColumns is the column set of whichever table is on screen.
func (m *Model) activeColumns() []table.Column {
	if m.summary {
		return summaryColumns
	}
	return columns
}

// numericColumn reports whether a column sorts biggest-first on its first
// press (amounts and counts) rather than A→Z.
func (m *Model) numericColumn(col int) bool {
	if m.summary {
		return col >= 2 // COST, SHARE, LINES, NO COST
	}
	return col == 3 || col == 5 || col == 6 // USAGE, COST, CHANGE
}

// clipboardWrite is the clipboard sink, indirected through a variable so tests
// can capture copies without a real clipboard (which is unavailable in headless
// CI, where clipboard.WriteAll always errors).
var clipboardWrite = clipboard.WriteAll

// copyToClipboard writes content to the system clipboard and reports the
// outcome on the status bar using label (kept short, since content may be a
// multi-line detail panel).
func (m *Model) copyToClipboard(content, label string) {
	if content == "" {
		return
	}
	if err := clipboardWrite(content); err != nil {
		m.status = "copy failed: clipboard unavailable"
		return
	}
	m.status = "copied " + label
}

func (m *Model) exportCSV() {
	if len(m.visible) == 0 {
		m.status = "nothing to export"
		return
	}
	currency := ""
	if m.bill != nil {
		currency = m.bill.Currency
	}
	dir, err := csvexport.DefaultDir()
	if err == nil {
		// The export follows the screen: a summary on screen exports the
		// rollup, so what you see is what lands in the file.
		name, header, rows := "bill", []string{"Service", "UsageType", "Usage", "Unit", "Cost", "Currency"}, [][]string{}
		if m.summary {
			name = "bill-summary"
			header = []string{"Service", "Cost", "Currency"}
			for _, t := range m.totals {
				rows = append(rows, []string{
					t.Service,
					strconv.FormatFloat(t.Amount, 'f', -1, 64), currency,
				})
			}
		} else {
			for _, l := range m.visible {
				rows = append(rows, []string{
					l.Service, l.UsageType,
					strconv.FormatFloat(l.Quantity, 'f', -1, 64), l.Unit,
					strconv.FormatFloat(l.Amount, 'f', -1, 64), currency,
				})
			}
		}
		var path string
		path, err = csvexport.Write(dir, name, header, rows)
		if err == nil {
			m.status = "exported " + path
			return
		}
	}
	m.status = "export failed: " + err.Error()
}

// rebuild recomputes the visible lines (filter + sort) and table rows.
func (m *Model) rebuild() {
	var lines []billing.Line
	if m.bill != nil {
		lines = m.bill.Lines
	}
	lines = filterLines(lines, m.filter.Value())
	// Counted before the drop so the footer can report what "z" is hiding
	// rather than leaving a shorter table unexplained.
	currency := ""
	if m.bill != nil {
		currency = m.bill.Currency
	}
	m.zeroCount = countZeroCost(lines, currency)
	m.filtered = lines
	if m.hideZero {
		lines = dropZeroCost(lines, currency)
	}
	m.visible = lines
	if m.summary {
		m.rebuildSummary()
		// Toggling a view can add or remove the footer line, so the table is
		// re-measured for the space that's actually left — an unmeasured
		// footer is what pushes the status bar off the bottom.
		m.layoutTable()
		return
	}
	m.totals = nil
	m.sortVisible()

	// Re-title columns so the active sort column carries the direction arrow.
	// Column 0 ("#") is a positional counter and never sorts; widths reserve
	// the arrow so the table does not reflow when the sort moves.
	cols := append([]table.Column(nil), columns...)
	table.ApplySortHeader(cols, m.sortCol, m.sortAsc, func(i int) bool { return i > 0 })
	m.tbl.SetColumns(cols)

	rows := make([]table.Row, 0, len(m.visible))
	for i, l := range m.visible {
		rows = append(rows, table.Row{
			strconv.Itoa(i + 1),
			l.Service, l.UsageType, billing.FormatQty(l.Quantity), l.Unit,
			billing.FormatAmount(l.Amount, currency),
			formatDelta(m.deltas[l.Key()], currency),
		})
	}
	m.tbl.SetRows(rows)
	if c := m.tbl.Cursor(); c >= len(rows) && len(rows) > 0 {
		m.tbl.SetCursor(len(rows) - 1)
	}
	m.layoutTable() // the zero-cost footer comes and goes; re-measure for it
}

// rebuildSummary lays out the per-service rollup over the same filtered lines
// the detailed view shows, so the two always describe the same subset of the
// bill.
func (m *Model) rebuildSummary() {
	// Rolled up from everything that matched the filter, free lines included:
	// they add nothing to a total, and starting from them is what lets the
	// count of hidden services be the true one. Dropping free lines first
	// would make a service that is entirely free disappear before it could be
	// counted — and would still leave a $0.00 row for a service whose charge
	// and credit cancel out.
	currency := ""
	if m.bill != nil {
		currency = m.bill.Currency
	}
	m.totals = summarizeByService(m.filtered)
	m.zeroSvc = 0
	if m.hideZero {
		kept := make([]ServiceTotal, 0, len(m.totals))
		for _, t := range m.totals {
			if costsNothing(t.Amount, currency) {
				m.zeroSvc++
				continue
			}
			kept = append(kept, t)
		}
		m.totals = kept
	}
	m.sortTotals()

	cols := append([]table.Column(nil), summaryColumns...)
	table.ApplySortHeader(cols, m.sortCol, m.sortAsc, func(i int) bool { return i > 0 })
	m.tbl.SetColumns(cols)

	// Share is of the rows on screen, matching the footer's total: under a
	// filter, a percentage of the whole bill would not add up to the 100% the
	// column implies.
	total := totalOf(m.totals)
	rows := make([]table.Row, 0, len(m.totals))
	for i, t := range m.totals {
		rows = append(rows, table.Row{
			strconv.Itoa(i + 1),
			t.Service,
			billing.FormatAmount(t.Amount, currency),
			fmt.Sprintf("%.1f%%", shareOf(t.Amount, total)),
		})
	}
	m.tbl.SetRows(rows)
	if c := m.tbl.Cursor(); c >= len(rows) && len(rows) > 0 {
		m.tbl.SetCursor(len(rows) - 1)
	}
}

// sortTotals orders the rollup; col -1 keeps summarizeByService's cost-
// descending ranking. Column indices match summaryColumns (1=SERVICE, 2=COST,
// 3=SHARE); column 0 ("#") is positional and never a sort target.
func (m *Model) sortTotals() {
	col, asc := m.sortCol, m.sortAsc
	if col <= 0 {
		return
	}
	less := func(a, b ServiceTotal) bool {
		if col == 1 {
			return a.Service < b.Service
		}
		// COST and SHARE rank identically: share is cost over one total.
		return a.Amount < b.Amount
	}
	sort.SliceStable(m.totals, func(i, j int) bool {
		if asc {
			return less(m.totals[i], m.totals[j])
		}
		return less(m.totals[j], m.totals[i])
	})
}

// diffBills maps each line key to its amount change between two fetches.
// Lines that newly appeared count with their full amount; unchanged lines
// are absent.
func diffBills(prev, next *billing.Bill) map[string]float64 {
	if prev == nil || next == nil {
		return nil
	}
	old := make(map[string]float64, len(prev.Lines))
	for _, l := range prev.Lines {
		old[l.Key()] = l.Amount
	}
	deltas := map[string]float64{}
	for _, l := range next.Lines {
		if d := l.Amount - old[l.Key()]; d != 0 {
			deltas[l.Key()] = d
		}
	}
	return deltas
}

// formatDelta renders an amount change for the CHANGE column ("+$0.42"); zero
// or untracked is blank so a quiet bill reads quiet.
func formatDelta(d float64, currency string) string {
	if d == 0 {
		return ""
	}
	if d > 0 {
		return "+" + billing.FormatAmount(d, currency)
	}
	return billing.FormatAmount(d, currency)
}

// filterLines keeps lines matching the query in any field (case-insensitive
// substring), preserving order.
func filterLines(lines []billing.Line, query string) []billing.Line {
	out := make([]billing.Line, 0, len(lines))
	q := strings.ToLower(strings.TrimSpace(query))
	for _, l := range lines {
		if q == "" || strings.Contains(strings.ToLower(l.Service+" "+l.UsageType+" "+l.Unit), q) {
			out = append(out, l)
		}
	}
	return out
}

// sortVisible orders by the chosen column; col -1 keeps the cost-descending
// order lines arrive in. Column indices match the table header (1=SERVICE …
// 6=CHANGE); column 0 ("#") is positional and never a sort target.
func (m *Model) sortVisible() {
	col, asc := m.sortCol, m.sortAsc
	if col <= 0 {
		return
	}
	less := func(a, b billing.Line) bool {
		switch col {
		case 1:
			return a.Service < b.Service
		case 2:
			return a.UsageType < b.UsageType
		case 3:
			return a.Quantity < b.Quantity
		case 4:
			return a.Unit < b.Unit
		case 6:
			return m.deltas[a.Key()] < m.deltas[b.Key()]
		default:
			return a.Amount < b.Amount
		}
	}
	sort.SliceStable(m.visible, func(i, j int) bool {
		if asc {
			return less(m.visible[i], m.visible[j])
		}
		return less(m.visible[j], m.visible[i])
	})
}

// friendlyError prefers the SSO login hint over the raw SDK error chain.
func friendlyError(err error, profile string) string {
	if hint, ok := awserr.LoginHint(err, profile); ok {
		return hint
	}
	return err.Error()
}
