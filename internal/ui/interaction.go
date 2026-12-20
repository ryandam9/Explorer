package ui

import (
	"fmt"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// Palette filters a fixed set of actions. The caller dispatches the selected
// index, so typing or pasting a shortcut never executes it.
type Palette struct {
	Input   textinput.Model
	Actions []KeyHint
	cursor  int
}

func NewPalette(actions []KeyHint) *Palette {
	in := textinput.New()
	in.Placeholder = "Find a command…"
	in.CharLimit = 100
	StyleTextInput(&in)
	in.Focus()
	return &Palette{Input: in, Actions: actions}
}

func (p *Palette) matches() []int {
	var indices []int
	for i, a := range p.Actions {
		if strings.Contains(strings.ToLower(a.Action+" "+a.Key), strings.ToLower(strings.TrimSpace(p.Input.Value()))) {
			indices = append(indices, i)
		}
	}
	return indices
}

// Handle returns the chosen action index (-1 on cancel) and whether to close.
func (p *Palette) Handle(msg tea.Msg) (int, bool, tea.Cmd) {
	matches := p.matches()
	if k, ok := msg.(tea.KeyPressMsg); ok {
		switch k.String() {
		case "esc", "ctrl+k":
			return -1, true, nil
		case "enter":
			if len(matches) > 0 {
				return matches[p.cursor], true, nil
			}
			return -1, false, nil
		case "down":
			p.cursor = min(p.cursor+1, max(0, len(matches)-1))
			return -1, false, nil
		case "up":
			p.cursor = max(0, p.cursor-1)
			return -1, false, nil
		}
	}
	old := p.Input.Value()
	var cmd tea.Cmd
	p.Input, cmd = p.Input.Update(msg)
	if old != p.Input.Value() {
		p.cursor = 0
	}
	return -1, false, cmd
}

func (p *Palette) View(w, h int) string {
	width := max(10, min(66, w-10))
	p.Input.SetWidth(max(4, width-4))
	matches := p.matches()
	n := min(len(matches), max(1, min(8, h-9)))
	start := max(0, p.cursor-n+1)
	lines := []string{PanelTitleStyle().Render(fmt.Sprintf("Commands  ·  %d", len(matches))), p.Input.View(), ""}
	if n == 0 {
		lines = append(lines, MutedStyle().Render("No matching commands"))
	}
	for i := start; i < start+n; i++ {
		a := p.Actions[matches[i]]
		label := ansi.Truncate(a.Action, max(1, width-4-ansi.StringWidth(a.Key)), "…")
		line := label + strings.Repeat(" ", max(1, width-2-ansi.StringWidth(label+a.Key))) + a.Key
		if i == p.cursor {
			line = BadgeStyle().Padding(0).Render("› " + line)
		} else {
			line = "  " + line
		}
		lines = append(lines, line)
	}
	lines = append(lines, "", MutedStyle().Render("↑↓ select   Enter run   Esc close"))
	return lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color(ColorBorderFocus())).Width(width+4).Padding(0, 1).Render(strings.Join(lines, "\n"))
}

// TransferLine uses actual byte counts. Rates are averages since start.
// Suppress estimates while sampling or when the object size is unknown.
func TransferLine(done, total int64, elapsed time.Duration, width int, format func(int64) string) string {
	text := "↓ " + format(done)
	if total > 0 {
		frac := min(1, float64(done)/float64(total))
		text = fmt.Sprintf("↓ %d%%  %s / %s", int(frac*100), format(done), format(total))
		if width >= 64 {
			text = ProgressBar(frac, min(20, width-54)) + " " + text
		}
	}
	if elapsed >= time.Second && done > 0 {
		rate := float64(done) / elapsed.Seconds()
		text += "  " + format(int64(rate)) + "/s"
		if total > done {
			seconds := float64(total-done) / rate
			if seconds < 86400 {
				text += "  ETA " + (time.Duration(seconds+0.999) * time.Second).String()
			}
		}
	}
	return ansi.Truncate(text, max(1, width), "…")
}

// Motion advances only while the transition is active. A new generation
// invalidates outstanding frames, including those from rapid navigation.
type Motion struct {
	id    int
	Frame int
}
type MotionTick struct{ id int }

func (a *Motion) Start(reduced bool) tea.Cmd {
	a.id++
	a.Frame = 0
	if reduced {
		return nil
	}
	a.Frame = 1
	return a.next()
}
func (a Motion) next() tea.Cmd {
	return tea.Tick(40*time.Millisecond, func(time.Time) tea.Msg { return MotionTick{a.id} })
}
func (a *Motion) Advance(t MotionTick) tea.Cmd {
	if t.id != a.id || a.Frame == 0 {
		return nil
	}
	a.Frame++
	if a.Frame > 4 {
		a.Frame = 0
		return nil
	}
	return a.next()
}

// Toast sits in the spare line above the footer so it cannot cover a row.
func Toast(view, message string, w, h, frame int) string {
	if h < 4 || w < 16 || message == "" {
		return view
	}
	offset := 0
	if frame > 0 {
		offset = 5 - frame
	}
	line := SuccessStyle().Render("✓ " + ansi.Truncate(strings.Join(strings.Fields(message), " "), w-8-offset, "…"))
	return Overlay(view, line, w-2-offset-lipgloss.Width(line), h-2)
}
