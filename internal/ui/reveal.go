package ui

import (
	"math"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/mattn/go-runewidth"

	"github.com/ryandam9/aws_explorer/internal/table"
)

const (
	// revealFrameInterval drives staggered table reveals at ~40fps.
	revealFrameInterval = 25 * time.Millisecond
	// shimmerFrameInterval drives loading animations at ~25fps while a
	// network call is in flight.
	shimmerFrameInterval = 40 * time.Millisecond

	defaultRevealFrames = 16 // ~400ms smooth waterfall settle
	subtleRevealFrames  = 9  // ~225ms brisk fade-in
)

// TableRevealTick advances an active TableReveal transition. Stale IDs are
// ignored so overlapping loads or rapid navigation never double-step.
type TableRevealTick struct {
	id  int
	tag string
}

// ShimmerTick advances an active Shimmer loading animation.
type ShimmerTick struct{ id int }

// Shimmer tracks a continuous indeterminate loading phase that runs only while
// a fetch is in flight (zero ticks at rest).
type Shimmer struct {
	id     int
	Step   int
	Active bool
}

// Start activates the loading wave unless reduced motion is enabled or the
// active animation style needs no loading wave (subtle / off). Calling Start
// when already active is a no-op so overlapping loads don't stack ticks.
func (s *Shimmer) Start(reduced bool) tea.Cmd {
	style := ActiveAnimationStyle()
	if reduced || ReducedMotionEnabled() || style == AnimOff || style == AnimSubtle {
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

// Advance steps the loading phase if the tick matches the current generation.
func (s *Shimmer) Advance(t ShimmerTick) tea.Cmd {
	if !s.Active || t.id != s.id {
		return nil
	}
	s.Step++
	return s.nextCmd()
}

// Stop halts the loading wave and invalidates any in-flight tick.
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
// transforms cell presentation during the ~225–400ms transition, and costs
// zero CPU once settled.
type TableReveal struct {
	id            int
	tag           string
	style         AnimationStyle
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
	style := ActiveAnimationStyle()
	frames := defaultRevealFrames
	if style == AnimSubtle {
		frames = subtleRevealFrames
	}
	withStubs := style == AnimSlide
	return r.start(tag, style, 0, viewportStart, viewportRows, frames, withStubs, reduced)
}

// StartFrom begins a staggered reveal affecting only rows at index >= fromRow
// (used for paginated "load more" appends so already-visible rows stay steady).
func (r *TableReveal) StartFrom(tag string, fromRow, viewportStart, viewportRows int, reduced bool) tea.Cmd {
	style := ActiveAnimationStyle()
	frames := defaultRevealFrames
	if style == AnimSubtle {
		frames = subtleRevealFrames
	}
	return r.start(tag, style, fromRow, viewportStart, viewportRows, frames, false, reduced)
}

func (r *TableReveal) start(tag string, style AnimationStyle, fromRow, viewportStart, viewportRows, frames int, withStubs, reduced bool) tea.Cmd {
	r.id++
	if reduced || ReducedMotionEnabled() || style == AnimOff || frames <= 0 || viewportRows <= 0 {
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
	r.style = style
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
	const staggerSpan = 0.52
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

// RenderTableView returns t.View() with the active reveal transition applied
// for tag, preserving existing FormatCell callbacks and keeping the cursor row
// readable. Use this when the caller renders its own Box around the table.
func (r TableReveal) RenderTableView(t *table.Model, tag string, shimmerStep int) string {
	if !r.ActiveFor(tag) || len(t.Rows()) == 0 {
		return t.View()
	}
	tbl := r.animatedCopy(t, shimmerStep)
	return tbl.View()
}

// RenderTablePanel renders t in the standard TablePanel frame, applying the
// active animation style's true-color fade / glide transition when active for
// tag. Existing FormatCell callbacks are preserved and composed cleanly, and
// the cursor row always stays readable.
func (r TableReveal) RenderTablePanel(t *table.Model, tag string, focused bool, title string, shimmerStep int, info ...string) string {
	if !r.ActiveFor(tag) || len(t.Rows()) == 0 {
		return TablePanel(t, focused, title, info...)
	}
	tbl := r.animatedCopy(t, shimmerStep)
	return TablePanel(&tbl, focused, title, info...)
}

func (r TableReveal) animatedCopy(t *table.Model, shimmerStep int) table.Model {
	tbl := *t
	prevFmt := tbl.FormatCell
	cursor := tbl.Cursor()
	style := r.style
	if style == "" {
		style = ActiveAnimationStyle()
	}
	targetHex := ColorTableText()
	accentHex := ColorAccent()
	baseHex := FadeBaseColor()

	tbl.FormatCell = func(row, col, width int, value string) string {
		if prevFmt != nil {
			value = prevFmt(row, col, width, value)
		}
		if row == cursor {
			return value
		}
		rp := r.RowProgress(row)
		if rp >= 0.96 {
			return value
		}

		eased := EaseOutCubic(rp)
		plain := ansi.Strip(value)

		// Slide mode adds a gentle 2-column horizontal glide on the primary
		// column as the row fades in.
		if style == AnimSlide && col == 1 && width > 3 {
			shift := int(math.Round((1 - eased) * 2))
			if shift > 0 {
				plain = runewidth.Truncate(strings.Repeat(" ", shift)+plain, width, "…")
			}
		}

		// True-color opacity fade from the theme's canvas base (0% opacity at
		// rp=0) smoothly into text color. Aurora adds a soft leading-edge
		// accent glow on the primary column before settling into crisp text.
		var hex string
		if rp <= 0 {
			hex = baseHex
		} else if style == AnimAurora && col == 1 && rp < 0.78 {
			if rp < 0.40 {
				hex = BlendHex(baseHex, accentHex, eased/EaseOutCubic(0.40))
			} else {
				hex = BlendHex(accentHex, targetHex, (rp-0.40)/0.38)
			}
		} else {
			hex = BlendHex(baseHex, targetHex, eased)
		}
		return lipgloss.NewStyle().Foreground(lipgloss.Color(hex)).Render(plain)
	}
	tbl.UpdateViewport()
	return tbl
}

// StartTable begins a smooth staggered reveal over t's currently visible
// viewport rows. It is a no-op when t has no rows or animations are off.
func (r *TableReveal) StartTable(tag string, t *table.Model, reduced bool) tea.Cmd {
	if t == nil || len(t.Rows()) == 0 {
		r.Stop()
		return nil
	}
	start := ViewportStart(t)
	vis := min(len(t.Rows())-start, max(1, t.Height()))
	return r.Start(tag, start, vis, reduced)
}

// StartTableFrom begins a staggered reveal affecting only newly appended rows
// (index >= fromRow) that fall within t's visible viewport, leaving rows
// already on screen untouched.
func (r *TableReveal) StartTableFrom(tag string, t *table.Model, fromRow int, reduced bool) tea.Cmd {
	if t == nil || len(t.Rows()) <= fromRow {
		return nil
	}
	start := ViewportStart(t)
	vis := min(len(t.Rows())-start, max(1, t.Height()))
	if fromRow >= start+vis {
		return nil // appended rows are below the visible viewport
	}
	return r.StartFrom(tag, fromRow, start, vis, reduced)
}

// ViewportStart returns the topmost visible row index of t, so a staggered
// reveal sweeps cleanly across what is currently on screen even when the cursor
// was restored partway down a long list.
func ViewportStart(t *table.Model) int {
	return max(0, t.Cursor()-t.CursorLine())
}

// ShimmerCellStub renders a sleek thin-line placeholder for a cell waiting for
// the reveal curtain in Slide mode.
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
	wave := 0.5 + 0.5*math.Sin(float64(row)*0.8-float64(step)*0.35)
	hex := BlendHex(ColorBorder(), ColorMuted(), 0.25+0.45*wave)
	return lipgloss.NewStyle().Foreground(lipgloss.Color(hex)).Render(strings.Repeat("━", barLen))
}

// ScannerBar draws a glowing progress wave of exact width w, matching the
// active animation style (Gaussian true-color beam by default, static rule
// under reduced motion or AnimOff).
func ScannerBar(w, step int, reduced bool) string {
	if w <= 0 {
		return ""
	}
	if reduced || ReducedMotionEnabled() || w < 6 || ActiveAnimationStyle() == AnimOff {
		return lipgloss.NewStyle().Foreground(lipgloss.Color(ColorBorder())).Render(strings.Repeat("─", w))
	}
	return GlowingBeam(w, step)
}

// SkeletonRow renders one sleek true-color skeleton row with a diagonal sheen.
func SkeletonRow(row, maxW int, colWidths []int, step int) string {
	return SilkSkeletonRow(row, maxW, colWidths, step)
}

// LoadingBody renders the inner content of a loading panel using the active
// AnimationStyle, for callers that frame the body inside their own Box.
func LoadingBody(headline string, innerW, bodyH, step int, reduced bool, colWidths []int) string {
	innerW = max(4, innerW)
	bodyH = max(3, bodyH)
	style := ActiveAnimationStyle()
	if reduced || ReducedMotionEnabled() {
		style = AnimOff
	}
	switch style {
	case AnimAurora:
		return renderAuroraLoadingBody(headline, innerW, bodyH, step)
	case AnimBeam:
		return renderBeamLoadingBody(headline, innerW, bodyH, step)
	case AnimSlide:
		return renderSlideLoadingBody(headline, innerW, bodyH, step, colWidths)
	case AnimSubtle, AnimOff:
		return renderCenteredCaption(headline, innerW, bodyH)
	default:
		return renderAuroraLoadingBody(headline, innerW, bodyH, step)
	}
}

// LoadingPanel renders the table loading panel inside the standard Box frame
// using the currently selected AnimationStyle (Aurora wave, Minimalist beam,
// Sleek true-color skeleton, Subtle spinner, or static Off), preserving exact
// panel dimensions so there is zero layout shift when data arrives.
func LoadingPanel(title, headline string, width, bodyHeight, step int, focused, reduced bool, colWidths []int) string {
	panelW := max(8, width)
	bodyH := max(3, bodyHeight)
	innerW := max(4, panelW-4)
	body := LoadingBody(headline, innerW, bodyH, step, reduced, colWidths)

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
	}.Render(body)
}

func centerLine(s string, width int) string {
	s = ansi.Truncate(s, width, "…")
	w := ansi.StringWidth(s)
	if w >= width {
		return s
	}
	return strings.Repeat(" ", (width-w)/2) + s
}

func padCenteredBlock(block []string, bodyH int) string {
	if len(block) >= bodyH {
		return strings.Join(block[:bodyH], "\n")
	}
	topPad := (bodyH - len(block)) / 2
	lines := make([]string, 0, bodyH)
	for i := 0; i < topPad; i++ {
		lines = append(lines, "")
	}
	lines = append(lines, block...)
	for len(lines) < bodyH {
		lines = append(lines, "")
	}
	return strings.Join(lines, "\n")
}

func renderAuroraLoadingBody(headline string, innerW, bodyH, step int) string {
	waveW := min(innerW, 44)
	var block []string
	if bodyH >= 4 && waveW >= 6 {
		for _, line := range AuroraWave(waveW, step) {
			block = append(block, centerLine(line, innerW))
		}
		block = append(block, "")
		block = append(block, centerLine(headline, innerW))
	} else if bodyH >= 3 && waveW >= 6 {
		wave := AuroraWave(waveW, step)
		block = append(block, centerLine(wave[0], innerW))
		block = append(block, centerLine(headline, innerW))
	} else {
		block = append(block, centerLine(headline, innerW))
	}
	return padCenteredBlock(block, bodyH)
}

func renderBeamLoadingBody(headline string, innerW, bodyH, step int) string {
	if bodyH < 3 {
		return padCenteredBlock([]string{centerLine(headline, innerW)}, bodyH)
	}
	// Razor-thin true-color beam along the top rule + quiet centered caption.
	beam := GlowingBeam(innerW, step)
	rest := padCenteredBlock([]string{centerLine(headline, innerW)}, bodyH-1)
	return beam + "\n" + rest
}

func renderSlideLoadingBody(headline string, innerW, bodyH, step int, colWidths []int) string {
	lines := make([]string, 0, bodyH)
	lines = append(lines, ansi.Truncate(headline, innerW, "…"))
	if bodyH >= 2 {
		lines = append(lines, GlowingBeam(min(innerW, 44), step))
	}
	if bodyH >= 3 {
		lines = append(lines, "")
	}
	if bodyH >= 4 {
		if len(colWidths) == 0 {
			colWidths = []int{3, min(28, max(8, innerW/3)), 12, 16}
		}
		for r := 0; len(lines) < bodyH; r++ {
			lines = append(lines, SilkSkeletonRow(r, innerW, colWidths, step))
		}
	}
	return strings.Join(lines, "\n")
}

func renderCenteredCaption(headline string, innerW, bodyH int) string {
	return padCenteredBlock([]string{centerLine(headline, innerW)}, bodyH)
}
