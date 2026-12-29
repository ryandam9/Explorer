package billtui

import (
	"fmt"
	"math"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/mattn/go-runewidth"

	"github.com/ryandam9/aws_explorer/internal/billing"
	"github.com/ryandam9/aws_explorer/internal/ui"
)

const (
	// animFrameInterval drives reveal transitions at ~40fps — smooth in
	// terminals without spinning the CPU when idle.
	animFrameInterval = 25 * time.Millisecond
	// shimmerFrameInterval drives the loading shimmer wave at ~22fps while a
	// Cost Explorer fetch is in flight.
	shimmerFrameInterval = 45 * time.Millisecond

	initialRevealFrames = 22 // ~550ms smooth waterfall + total count-up
	refreshRevealFrames = 16 // ~400ms smooth delta interpolation
	switchRevealFrames  = 14 // ~350ms snappy view-toggle cascade
	resRevealFrames     = 14 // ~350ms per-resource overlay cascade
)

// animTickMsg advances an active data-reveal transition. Stale IDs are
// ignored so overlapping refreshes or toggles never double-step.
type animTickMsg struct {
	id     int
	target animTarget
}

type animTarget int

const (
	animTargetMain animTarget = iota
	animTargetResources
)

// shimmerTickMsg advances the indeterminate shimmer while fetching.
type shimmerTickMsg struct{ id int }

type revealKind int

const (
	revealNone revealKind = iota
	revealInitial
	revealRefresh
	revealSwitch
)

// revealAnim tracks a finite, ease-out data reveal transition.
type revealAnim struct {
	id           int
	kind         revealKind
	frame        int
	totalFrames  int
	fromTotal    float64
	toTotal      float64
	viewportRows int
	prevAmounts  map[string]float64
}

func (a revealAnim) active() bool {
	return a.kind != revealNone && a.frame > 0 && a.frame < a.totalFrames
}

// progress returns linear progress in [0, 1]. When idle it returns 1.
func (a revealAnim) progress() float64 {
	if !a.active() || a.totalFrames <= 0 {
		return 1
	}
	return float64(a.frame) / float64(a.totalFrames)
}

func (a *revealAnim) start(kind revealKind, frames int, fromTotal, toTotal float64, viewportRows int, prevAmounts map[string]float64, reduced bool, target animTarget) tea.Cmd {
	a.id++
	style := ui.ActiveAnimationStyle()
	if reduced || style == ui.AnimOff || frames <= 0 {
		a.kind = revealNone
		a.frame = 0
		a.totalFrames = 0
		a.prevAmounts = nil
		return nil
	}
	if style == ui.AnimSubtle && frames > 10 {
		frames = 10
	}
	a.kind = kind
	a.frame = 1
	a.totalFrames = frames
	a.fromTotal = fromTotal
	a.toTotal = toTotal
	a.viewportRows = max(1, viewportRows)
	a.prevAmounts = prevAmounts
	return a.nextCmd(target)
}

func (a *revealAnim) advance(id int, target animTarget) tea.Cmd {
	if id != a.id || !a.active() {
		return nil
	}
	a.frame++
	if a.frame >= a.totalFrames {
		a.stop()
		return nil
	}
	return a.nextCmd(target)
}

func (a *revealAnim) stop() {
	a.id++
	a.kind = revealNone
	a.frame = 0
	a.totalFrames = 0
	a.prevAmounts = nil
}

func (a revealAnim) nextCmd(target animTarget) tea.Cmd {
	id := a.id
	return tea.Tick(animFrameInterval, func(time.Time) tea.Msg {
		return animTickMsg{id: id, target: target}
	})
}

// shimmerAnim advances a continuous phase counter only while a fetch is active.
type shimmerAnim struct {
	id     int
	step   int
	active bool
}

func (s *shimmerAnim) start(reduced bool) tea.Cmd {
	style := ui.ActiveAnimationStyle()
	if reduced || style == ui.AnimOff || style == ui.AnimSubtle {
		s.stop()
		return nil
	}
	if s.active {
		return nil
	}
	s.id++
	s.active = true
	return s.nextCmd()
}

func (s *shimmerAnim) advance(id int) tea.Cmd {
	if !s.active || id != s.id {
		return nil
	}
	s.step++
	return s.nextCmd()
}

func (s *shimmerAnim) stop() {
	s.id++
	s.active = false
}

func (s shimmerAnim) tickCmd() tea.Cmd {
	if !s.active {
		return nil
	}
	return s.nextCmd()
}

func (s shimmerAnim) nextCmd() tea.Cmd {
	id := s.id
	return tea.Tick(shimmerFrameInterval, func(time.Time) tea.Msg {
		return shimmerTickMsg{id: id}
	})
}

// easeOutCubic starts brisk and decelerates smoothly into 1.0.
func easeOutCubic(t float64) float64 {
	if t <= 0 {
		return 0
	}
	if t >= 1 {
		return 1
	}
	u := 1 - t
	return 1 - u*u*u
}

// easeOutQuart gives a gentler settle for rolling totals.
func easeOutQuart(t float64) float64 {
	if t <= 0 {
		return 0
	}
	if t >= 1 {
		return 1
	}
	u := 1 - t
	return 1 - u*u*u*u
}

func lerp(a, b, t float64) float64 {
	return a + (b-a)*t
}

// rowProgress maps overall transition progress t in [0, 1] to a single row's
// staggered entrance progress in [0, 1]. Rows outside the initial viewport
// (row >= totalVis) report 1 so scrolling immediately reveals full data.
func rowProgress(row, totalVis int, t float64) float64 {
	if totalVis <= 1 || row >= totalVis {
		return 1
	}
	if row < 0 {
		row = 0
	}
	// Spread row starts across the first 55% of the transition so each row has
	// a generous 45% window to glide in and settle.
	const staggerSpan = 0.55
	const rowWindow = 1.0 - staggerSpan
	start := staggerSpan * float64(row) / float64(totalVis-1)
	p := (t - start) / rowWindow
	if p <= 0 {
		return 0
	}
	if p >= 1 {
		return 1
	}
	return p
}

// displayTotal returns the grand total to show in the header, smoothly rolling
// from the previous total on initial load and refresh, and exact otherwise.
func (m Model) displayTotal() float64 {
	if m.bill == nil {
		return 0
	}
	if !m.reveal.active() || (m.reveal.kind != revealInitial && m.reveal.kind != revealRefresh) {
		return m.bill.Total
	}
	return lerp(m.reveal.fromTotal, m.reveal.toTotal, easeOutQuart(m.reveal.progress()))
}

// displayLineCount returns the line-item count shown in the header, rolling up
// from 0 during the initial bill reveal.
func (m Model) displayLineCount() int {
	if m.bill == nil {
		return 0
	}
	if !m.reveal.active() || m.reveal.kind != revealInitial {
		return len(m.bill.Lines)
	}
	return int(math.Round(lerp(0, float64(len(m.bill.Lines)), easeOutCubic(m.reveal.progress()))))
}

// formatRevealCell animates table cells while a reveal transition is active
// without ever mutating m.tbl.Rows(). Selected rows keep their native high-
// contrast foreground so the cursor always remains crisp.
func (m Model) formatRevealCell(row, col, width int, value string) string {
	if !m.reveal.active() {
		return value
	}

	currency := ""
	if m.bill != nil {
		currency = m.bill.Currency
	}
	isSelected := row == m.tbl.Cursor()
	t := m.reveal.progress()

	if m.reveal.kind == revealRefresh {
		return m.formatRefreshCell(row, col, width, value, currency, isSelected, t)
	}

	rp := rowProgress(row, m.reveal.viewportRows, t)
	style := ui.ActiveAnimationStyle()
	if rp <= 0 {
		// In Slide mode on initial load, unresolved rows below the reveal
		// curtain show a sleek thin bar so the skeleton melts into real data.
		if style == ui.AnimSlide && m.reveal.kind == revealInitial && !isSelected {
			return ui.ShimmerCellStub(col, width, row, m.shimmer.step)
		}
		return ""
	}

	eased := easeOutCubic(rp)
	display := value

	if m.summary {
		if row >= 0 && row < len(m.totals) {
			tot := m.totals[row]
			switch col {
			case 2: // COST
				display = billing.FormatAmount(tot.Amount*eased, currency)
			case 3: // SHARE
				total := totalOf(m.totals)
				display = fmt.Sprintf("%.1f%%", shareOf(tot.Amount, total)*eased)
			}
		}
	} else if row >= 0 && row < len(m.visible) {
		l := m.visible[row]
		switch col {
		case 3: // USAGE
			display = billing.FormatQty(l.Quantity * eased)
		case 5: // COST
			display = billing.FormatAmount(l.Amount*eased, currency)
		}
	}

	if style == ui.AnimSlide && col == 1 && !isSelected && width > 3 {
		shift := int(math.Round((1 - eased) * 2))
		if shift > 0 {
			display = strings.Repeat(" ", shift) + display
		}
	}
	display = runewidth.Truncate(display, width, "…")
	if isSelected || rp >= 0.95 {
		return display
	}

	// True-color opacity fade from the theme's canvas base into crisp text,
	// with a gentle accent crest on cost columns as numbers lock in.
	baseHex := ui.FadeBaseColor()
	targetHex := ui.ColorTableText()
	isCostCol := (m.summary && (col == 2 || col == 3)) || (!m.summary && col == 5)
	var hex string
	if isCostCol && (style == ui.AnimAurora || style == ui.AnimSlide) && rp < 0.85 {
		if rp < 0.45 {
			hex = ui.BlendHex(baseHex, ui.ColorAccent(), eased/easeOutCubic(0.45))
		} else {
			hex = ui.BlendHex(ui.ColorAccent(), targetHex, (rp-0.45)/0.40)
		}
	} else {
		hex = ui.BlendHex(baseHex, targetHex, eased)
	}
	return lipgloss.NewStyle().Foreground(lipgloss.Color(hex)).Render(display)
}

// formatRefreshCell keeps unchanged rows steady on refresh while smoothly
// rolling changed amounts from their prior values with a brief accent pulse.
func (m Model) formatRefreshCell(row, col, width int, value, currency string, isSelected bool, t float64) string {
	eased := easeOutCubic(t)
	if m.summary {
		if row < 0 || row >= len(m.totals) {
			return value
		}
		tot := m.totals[row]
		prev, hasPrev := m.reveal.prevAmounts[tot.Service]
		if !hasPrev && len(m.reveal.prevAmounts) > 0 {
			prev = 0
		}
		delta := tot.Amount - prev
		if math.Abs(delta) < 1e-9 {
			return value
		}
		display := value
		if col == 2 {
			display = runewidth.Truncate(billing.FormatAmount(lerp(prev, tot.Amount, eased), currency), width, "…")
		}
		if !isSelected && (col == 2 || col == 3) && t < 0.85 {
			return deltaPulseStyle(delta).Render(display)
		}
		return display
	}

	if row < 0 || row >= len(m.visible) {
		return value
	}
	l := m.visible[row]
	delta := m.deltas[l.Key()]
	if delta == 0 {
		return value
	}
	prev := m.reveal.prevAmounts[l.Key()]
	display := value
	if col == 5 {
		display = runewidth.Truncate(billing.FormatAmount(lerp(prev, l.Amount, eased), currency), width, "…")
	}
	if !isSelected && (col == 5 || col == 6) && t < 0.85 {
		return deltaPulseStyle(delta).Render(display)
	}
	return display
}

func deltaPulseStyle(delta float64) lipgloss.Style {
	color := ui.ColorAccent()
	if delta > 0 {
		color = ui.ColorWarning()
	} else if delta < 0 {
		color = ui.ColorSuccess()
	}
	return lipgloss.NewStyle().Foreground(lipgloss.Color(color))
}

// renderScannerBar delegates to the shared true-color scanner beam.
func renderScannerBar(w, step int, reduced bool) string {
	return ui.ScannerBar(w, step, reduced)
}

// renderSkeletonRow delegates to the shared sleek true-color skeleton row.
func renderSkeletonRow(row, maxW int, colWidths []int, step int) string {
	return ui.SkeletonRow(row, maxW, colWidths, step)
}

// renderFetchingPanel renders the loading panel inside the exact same ui.Box
// frame as the bill table using the active true-color animation style.
func (m Model) renderFetchingPanel(title string) string {
	panelW := max(8, m.width)
	bodyH := max(3, lipgloss.Height(m.tbl.View()))
	innerW := max(4, panelW-4)

	muted := lipgloss.NewStyle().Foreground(lipgloss.Color(ui.ColorMuted()))
	accent := lipgloss.NewStyle().Foreground(lipgloss.Color(ui.ColorAccent()))
	statusLine := m.spin.View() + " " + accent.Render("Fetching bill from Cost Explorer…")
	if m.reducedMotion || ui.ActiveAnimationStyle() == ui.AnimOff {
		statusLine = muted.Render("… Fetching bill from Cost Explorer…")
	}

	colWidths := []int{3, min(22, max(6, innerW/4)), min(24, max(6, innerW/3)), 8, 8}
	return ui.LoadingPanel(title, statusLine, panelW, bodyH, m.shimmer.step, true, m.reducedMotion, colWidths)
}
