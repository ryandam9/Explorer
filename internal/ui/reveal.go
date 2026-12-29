package ui

import (
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/ryandam9/aws_explorer/internal/table"
)

const (
	// revealFrameInterval drives staggered table reveals at ~40fps.
	revealFrameInterval = 25 * time.Millisecond
	// shimmerFrameInterval drives loading shimmer waves at ~22fps while a
	// network call is in flight.
	shimmerFrameInterval = 45 * time.Millisecond

	defaultRevealFrames = 16 // ~400ms smooth waterfall settle
)

// TableRevealTick advances an active TableReveal transition. Stale IDs are
// ignored so overlapping loads or rapid navigation never double-step.
type TableRevealTick struct {
	id  int
	tag string
}

// ShimmerTick advances an active Shimmer loading wave.
type ShimmerTick struct{ id int }

// Shimmer tracks a continuous indeterminate loading phase that runs only while
// a fetch is in flight (zero ticks at rest).
type Shimmer struct {
	id     int
	Step   int
	Active bool
}

// Start activates the shimmer wave unless reduced motion is enabled. Calling
// Start when already active is a no-op so overlapping loads don't stack ticks.
func (s *Shimmer) Start(reduced bool) tea.Cmd {
	if reduced {
		s.Stop()
		return nil
	}
	if s.Active {
		return nil
	}
	s.id++
	s.Active = true
	return s.nextCmd()
}

// TickCmd returns the next tick command without mutating state (safe to call
// from value-receiver Init methods when Active was set during construction).
func (s Shimmer) TickCmd() tea.Cmd {
	if !s.Active {
		return nil
	}
	return s.nextCmd()
}

// Advance steps the shimmer phase if the tick matches the current generation.
func (s *Shimmer) Advance(t ShimmerTick) tea.Cmd {
	if !s.Active || t.id != s.id {
		return nil
	}
	s.Step++
	return s.nextCmd()
}

// Stop halts the shimmer and invalidates any in-flight tick.
func (s *Shimmer) Stop() {
	s.id++
	s.Active = false
}

func (s Shimmer) nextCmd() tea.Cmd {
	id := s.id
	return tea.Tick(shimmerFrameInterval, func(time.Time) tea.Msg {
		return ShimmerTick{id: id}
	})
}

// TableReveal manages a finite, ease-out staggered row reveal for any shared
// table.Model. Underlying table rows are never mutated — the reveal only
// transforms cell presentation during the ~400ms transition, and costs zero
// CPU once settled.
type TableReveal struct {
	id            int
	tag           string
	frame         int
	totalFrames   int
	fromRow       int
	viewportStart int
	viewportRows  int
	withStubs     bool
}

// Active reports whether a reveal transition is currently mid-flight.
func (r TableReveal) Active() bool {
	return r.frame > 0 && r.frame < r.totalFrames
}

// ActiveFor reports whether a reveal transition is active for the named table.
func (r TableReveal) ActiveFor(tag string) bool {
	return r.Active() && r.tag == tag
}

// Progress returns linear transition progress in [0, 1] (1 when idle).
func (r TableReveal) Progress() float64 {
	if !r.Active() || r.totalFrames <= 0 {
		return 1
	}
	return float64(r.frame) / float64(r.totalFrames)
}

// Start begins a smooth staggered reveal across the currently visible viewport
// rows [viewportStart, viewportStart+viewportRows).
func (r *TableReveal) Start(tag string, viewportStart, viewportRows int, reduced bool) tea.Cmd {
	return r.start(tag, 0, viewportStart, viewportRows, defaultRevealFrames, true, reduced)
}

// StartFrom begins a staggered reveal affecting only rows at index >= fromRow
// (used for paginated "load more" appends so already-visible rows stay steady).
func (r *TableReveal) StartFrom(tag string, fromRow, viewportStart, viewportRows int, reduced bool) tea.Cmd {
	return r.start(tag, fromRow, viewportStart, viewportRows, defaultRevealFrames, false, reduced)
}

func (r *TableReveal) start(tag string, fromRow, viewportStart, viewportRows, frames int, withStubs, reduced bool) tea.Cmd {
	r.id++
	if reduced || frames <= 0 || viewportRows <= 0 {
		r.tag = ""
		r.frame = 0
		r.totalFrames = 0
		return nil
	}
	if viewportStart < 0 {
		viewportStart = 0
	}
	if fromRow < 0 {
		fromRow = 0
	}
	r.tag = tag
	r.frame = 1
	r.totalFrames = frames
	r.fromRow = fromRow
	r.viewportStart = viewportStart
	r.viewportRows = viewportRows
	r.withStubs = withStubs
	return r.nextCmd()
}

// Advance steps the transition by one frame, stopping automatically at the end.
func (r *TableReveal) Advance(t TableRevealTick) tea.Cmd {
	if t.id != r.id || !r.Active() {
		return nil
	}
	r.frame++
	if r.frame >= r.totalFrames {
		r.Stop()
		return nil
	}
	return r.nextCmd()
}

// Stop snaps the reveal to its final settled state immediately.
func (r *TableReveal) Stop() {
	r.id++
	r.tag = ""
	r.frame = 0
	r.totalFrames = 0
}

func (r TableReveal) nextCmd() tea.Cmd {
	id, tag := r.id, r.tag
	return tea.Tick(revealFrameInterval, func(time.Time) tea.Msg {
		return TableRevealTick{id: id, tag: tag}
	})
}

// RowProgress returns the staggered entrance progress in [0, 1] for absolute
// row index row. Rows outside the animated viewport window or before fromRow
// report 1 so scrolling and existing rows are never obscured.
func (r TableReveal) RowProgress(row int) float64 {
	if !r.Active() || row < r.fromRow {
		return 1
	}
	startIdx := max(r.viewportStart, r.fromRow)
	endIdx := r.viewportStart + r.viewportRows
	if row < startIdx || row >= endIdx {
		return 1
	}
	span := endIdx - startIdx
	if span <= 1 {
		return r.Progress()
	}
	rel := row - startIdx
	const staggerSpan = 0.55
	const rowWindow = 1.0 - staggerSpan
	start := staggerSpan * float64(rel) / float64(span-1)
	p := (r.Progress() - start) / rowWindow
	if p <= 0 {
		return 0
	}
	if p >= 1 {
		return 1
	}
	return p
}

// RenderTablePanel renders t in the standard TablePanel frame, applying the
// smooth staggered reveal when active for tag. Existing FormatCell callbacks
// are preserved and composed cleanly, and the cursor row always stays readable.
func (r TableReveal) RenderTablePanel(t *table.Model, tag string, focused bool, title string, shimmerStep int, info ...string) string {
	if !r.ActiveFor(tag) || len(t.Rows()) == 0 {
		return TablePanel(t, focused, title, info...)
	}
	tbl := *t
	prevFmt := tbl.FormatCell
	cursor := tbl.Cursor()
	accent := lipgloss.NewStyle().Foreground(lipgloss.Color(ColorAccent()))
	muted := MutedStyle()

	tbl.FormatCell = func(row, col, width int, value string) string {
		if prevFmt != nil {
			value = prevFmt(row, col, width, value)
		}
		if row == cursor {
			return value
		}
		rp := r.RowProgress(row)
		if rp >= 0.92 {
			return value
		}
		if rp <= 0 {
			if r.withStubs {
				return ShimmerCellStub(col, width, row, shimmerStep)
			}
			return ""
		}
		plain := ansi.Strip(value)
		if rp < 0.35 {
			return muted.Render(plain)
		}
		if col == 1 && rp < 0.72 {
			return accent.Render(plain)
		}
		return value
	}
	tbl.UpdateViewport()
	return TablePanel(&tbl, focused, title, info...)
}

// ViewportStart returns the topmost visible row index of t, so a staggered
// reveal sweeps cleanly across what is currently on screen even when the cursor
// was restored partway down a long list.
func ViewportStart(t *table.Model) int {
	return max(0, t.Cursor()-t.CursorLine())
}

// ShimmerCellStub renders a compact muted placeholder bar for a cell waiting
// for the reveal wave to reach its row.
func ShimmerCellStub(col, width, row, step int) string {
	if width <= 1 {
		return ""
	}
	barLen := width / 2
	switch col {
	case 0:
		barLen = min(2, width)
	case 1:
		barLen = min(width-1, 10+(row*7)%max(1, min(14, width-10)))
	default:
		barLen = min(width-1, 5+(row*3)%max(1, min(6, width-5)))
	}
	if barLen < 1 {
		barLen = 1
	}
	ch := "░"
	if (row+step)%6 <= 1 {
		ch = "▒"
	}
	return MutedStyle().Render(strings.Repeat(ch, barLen))
}

// ScannerBar draws an indeterminate ping-pong glowing wave bar of exact width w.
func ScannerBar(w, step int, reduced bool) string {
	if w <= 0 {
		return ""
	}
	muted := lipgloss.NewStyle().Foreground(lipgloss.Color(ColorMuted()))
	if reduced || w < 6 {
		return muted.Render(strings.Repeat("─", w))
	}
	accent := lipgloss.NewStyle().Foreground(lipgloss.Color(ColorAccent()))
	heading := lipgloss.NewStyle().Foreground(lipgloss.Color(ColorHeading()))

	win := max(4, min(10, w/4))
	span := w - win
	if span <= 0 {
		return accent.Render(strings.Repeat("━", w))
	}
	ph := step % (2 * span)
	pos := ph
	if pos > span {
		pos = 2*span - pos
	}

	var b strings.Builder
	if pos > 0 {
		b.WriteString(muted.Render(strings.Repeat("░", pos)))
	}
	core := max(1, win-2)
	b.WriteString(accent.Render("▒"))
	b.WriteString(heading.Render(strings.Repeat("▓", core)))
	if win >= 2 {
		b.WriteString(accent.Render("▒"))
	}
	if tail := w - pos - win; tail > 0 {
		b.WriteString(muted.Render(strings.Repeat("░", tail)))
	}
	return b.String()
}

// SkeletonRow renders one shimmering placeholder table row with a diagonal
// accent wave advancing with step.
func SkeletonRow(row, maxW int, colWidths []int, step int) string {
	muted := lipgloss.NewStyle().Foreground(lipgloss.Color(ColorMuted()))
	accent := lipgloss.NewStyle().Foreground(lipgloss.Color(ColorAccent()))

	var b strings.Builder
	used := 0
	for c, cw := range colWidths {
		if used >= maxW {
			break
		}
		gap := 2
		if c == 0 {
			gap = 0
		}
		if used+gap >= maxW {
			break
		}
		if gap > 0 {
			b.WriteString(strings.Repeat(" ", gap))
			used += gap
		}
		avail := min(cw, maxW-used)
		if avail <= 0 {
			break
		}
		fill := avail
		if c > 0 && avail > 4 {
			fill = max(4, avail-((row*5+c*3)%(avail/2+1)))
		}
		dist := (row*2 + c*3 - step) % 14
		if dist < 0 {
			dist += 14
		}
		switch {
		case dist == 0 || dist == 1:
			b.WriteString(accent.Render(strings.Repeat("▒", fill)))
		case dist == 2 || dist == 13:
			b.WriteString(muted.Render(strings.Repeat("▒", fill)))
		default:
			b.WriteString(muted.Render(strings.Repeat("░", fill)))
		}
		if pad := avail - fill; pad > 0 {
			b.WriteString(strings.Repeat(" ", pad))
		}
		used += avail
	}
	return b.String()
}

// LoadingPanel renders a smoothly shimmering table loading skeleton inside the
// standard Box frame so the panel keeps its exact dimensions before and after
// data arrives.
func LoadingPanel(title, headline string, width, bodyHeight, step int, focused, reduced bool, colWidths []int) string {
	panelW := max(8, width)
	bodyH := max(3, bodyHeight)
	innerW := max(4, panelW-4)

	lines := make([]string, 0, bodyH)
	lines = append(lines, ansi.Truncate(headline, innerW, "…"))
	if bodyH >= 2 {
		lines = append(lines, ScannerBar(min(innerW, 38), step, reduced))
	}
	if bodyH >= 3 {
		lines = append(lines, "")
	}
	if bodyH >= 4 && !reduced {
		if len(colWidths) == 0 {
			colWidths = []int{3, min(28, max(8, innerW/3)), 12, 16}
		}
		for r := 0; len(lines) < bodyH; r++ {
			lines = append(lines, SkeletonRow(r, innerW, colWidths, step))
		}
	}

	bc := ColorTableBorder()
	if focused {
		bc = ColorBorderFocus()
	}
	return Box{
		Title:       title,
		Info:        []string{"loading"},
		Focused:     focused,
		Width:       panelW,
		Height:      bodyH,
		BorderColor: bc,
	}.Render(strings.Join(lines, "\n"))
}
