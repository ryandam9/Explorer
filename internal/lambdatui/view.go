package lambdatui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/ryandam9/aws_explorer/internal/findings"
	"github.com/ryandam9/aws_explorer/internal/ui"
)

func (mm *m) viewString() string {
	if mm.err != nil {
		return mm.renderError()
	}

	var sb strings.Builder
	if badge := ui.RegionBadge(mm.regions, mm.allRegions); badge != "" {
		sb.WriteString(badge + "\n")
	}

	if mm.act.active {
		sb.WriteString(mm.renderActivity())
	} else if mm.codeActive {
		sb.WriteString(mm.renderCode())
	} else if mm.detailActive {
		sb.WriteString(mm.renderDetail())
	} else if mm.findingsActive {
		sb.WriteString(mm.renderFindings())
	} else {
		sb.WriteString(mm.renderTabBar() + "\n")
		sb.WriteString(mm.renderTable())
	}

	// Pin the status bar to the bottom: pad the body with blank lines so the body
	// + the blank separator + the status bar always reach the full terminal
	// height (otherwise a short/empty tab floats the status bar up).
	body := sb.String()
	status := ui.StatusBar(mm.width, mm.statusLeft(), mm.helpHints())
	sep := "\n"
	if mm.height > 0 {
		if n := mm.height - lipgloss.Height(body) - lipgloss.Height(status) + 1; n > 1 {
			sep = strings.Repeat("\n", n)
		}
	}

	frame := mm.applyToast(ui.ClipToSize(body+sep+status, mm.width, mm.height))
	if mm.codeConfirm {
		frame = ui.OverlayCenterBlank(mm.renderCodeConfirm(), mm.width, mm.height)
	}
	if mm.act.formActive {
		frame = ui.OverlayCenterBlank(mm.renderActivityForm(), mm.width, mm.height)
	}
	if mm.showAbout {
		frame = ui.OverlayCenterBlank(ui.AboutView("About — AWS Lambda", lambdaAboutText, ui.AboutWidth(mm.width)), mm.width, mm.height)
	}
	// The debug pane floats over everything (including the detail grid), so its
	// live activity is visible even while the inventory is still loading.
	frame = mm.debug.Overlay(frame, mm.width, mm.height)
	return frame
}

const lambdaAboutText = "This is the AWS Lambda dashboard. Tab across Functions, Layers and Event " +
	"sources; each row shows health at a glance — a function's runtime, memory, " +
	"timeout and state, a layer's latest version and compatible runtimes, an event-" +
	"source mapping's source, state and batch size.\n\n" +
	"Press Enter on a function to open its detail page (fetched on demand): a header with " +
	"its state and key settings; Health, Usage (30 days) and Findings cards; then " +
	"configuration, triggers (event-source mappings and the resource policy's callers), " +
	"versions & aliases, function URL, async invocation, permissions, networking, " +
	"environment-variable keys (values are never shown), layers, code and tags — empty " +
	"ones folded into one Not configured card. The page scrolls; Tab moves between " +
	"panels and y copies the focused one. On a " +
	"Zip function, v downloads the deployment package (opt-in, after a confirmation) and " +
	"lets you browse and read its syntax-highlighted source files. Enter on a layer or " +
	"event source opens its panels from the loaded data.\n\n" +
	"The INVOKES 30D and LAST INVOKED columns fill in after the list loads (one batched " +
	"CloudWatch read per region; ? means it couldn't be read). Press f for the findings " +
	"panel — deprecated runtimes, missing dead-letter queues, failed state, idle functions, " +
	"log groups that never expire, public function URLs and policies, arm64 candidates; " +
	"y copies the suggested fix.\n\n" +
	"On a function, a opens its activity for a day or a range (7d, A..B): the invocation " +
	"count (per hour, or per day for a range), duration/memory/cold-start figures and an " +
	"estimated cost from the REPORT lines, and a table of the log events — those a regex " +
	"matches, or every event when it is left empty. Enter opens a match's whole " +
	"invocation, E jumps to the next failed one, [ and ] step the window, e re-edits the " +
	"query, X exports the rows to an Excel workbook.\n\n" +
	"On a function, L opens its CloudWatch logs (/aws/lambda/<name>). Press S to cycle " +
	"the column the active tab is sorted by (R reverses the direction), o on any row to " +
	"open it in the AWS console, / to filter, r to refresh, and ~ for the live debug pane."

func (mm *m) renderTabBar() string {
	var parts []string
	for t := tab(0); t < tabCount; t++ {
		label := fmt.Sprintf(" %s (%d) ", tabNames[t], mm.tabCount(t))
		if t == mm.tab {
			parts = append(parts, lipgloss.NewStyle().
				Background(lipgloss.Color(ui.ColorHighlight())).
				Foreground(lipgloss.Color(ui.ColorHighlightText())).
				Bold(true).Render(label))
		} else {
			parts = append(parts, lipgloss.NewStyle().
				Foreground(lipgloss.Color(ui.ColorText())).Render(label))
		}
	}
	bar := ui.Icon("lambda") + "Lambda ▸ " + strings.Join(parts, " ")
	if mm.width > 0 {
		bar = ansi.Truncate(bar, mm.width, "…")
	}
	return bar
}

func (mm *m) renderTable() string {
	var b strings.Builder

	// Filter line.
	if mm.filterActive {
		b.WriteString(" " + mm.filter.View() + "\n")
	} else if v := mm.filter.Value(); v != "" {
		b.WriteString("  filter: " + lipgloss.NewStyle().Foreground(lipgloss.Color(ui.ColorAccent())).Render(v) + "  (/ to edit)\n")
	} else {
		b.WriteString("  (/ to filter)\n")
	}

	switch {
	case mm.loading:
		mm.fitTable(&mm.tbl, 2, 0)
		b.WriteString(ui.LoadingPanel(tabNames[mm.tab], fmt.Sprintf("%s Loading Lambda resources…", mm.spinner.View()), mm.width, max(3, lipgloss.Height(mm.tbl.View())), mm.shimmer.Step, true, false, nil))
	case len(mm.view) == 0:
		b.WriteString("\n  No " + strings.ToLower(tabNames[mm.tab]) + " found in scope.")
	default:
		// fitTable accounts for the tab bar (1) and filter line (1) above; the
		// row position and hidden-column marker sit in the panel's bottom border.
		mm.fitTable(&mm.tbl, 2, 0)
		b.WriteString(mm.reveal.RenderTablePanel(&mm.tbl, "main", true, fmt.Sprintf("%s (%d)", tabNames[mm.tab], len(mm.view)), mm.shimmer.Step))
	}
	return b.String()
}

// renderFindings draws the deterministic runtime/health panel over the loaded
// functions. The selected finding's detail and suggested fix sit in the footer.
func (mm *m) renderFindings() string {
	muted := lipgloss.NewStyle().Foreground(lipgloss.Color(ui.ColorMuted()))
	head := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(ui.ColorHeading())).
		Render(" Findings — runtime, health, usage & access checks") + "\n" +
		muted.Render("  deterministic checks over the loaded functions · y copies the fix")
	w := max(mm.width-4, 20)
	switch {
	case mm.usageLoading:
		head += "\n" + muted.Render("  "+mm.spinner.View()+" still reading usage, log groups and policies — those checks will appear when it lands")
	case len(mm.usageNotes) > 0:
		warn := lipgloss.NewStyle().Foreground(lipgloss.Color(ui.ColorWarning()))
		for _, n := range mm.usageNotes {
			head += "\n" + warn.Render(ansi.Truncate("  ⚠ "+n+" — the checks that need it stay silent", w, "…"))
		}
	}

	if len(mm.findingList) == 0 {
		return head + "\n\n  " + lipgloss.NewStyle().Foreground(lipgloss.Color(ui.ColorSuccess())).
			Render("✓ No findings for the loaded functions.")
	}

	foot := mm.findingsFooter()
	mm.fitTable(&mm.findingsTbl, lipgloss.Height(head), lipgloss.Height(foot))
	return head + "\n" + mm.reveal.RenderTablePanel(&mm.findingsTbl, "findings", true, "Findings", mm.shimmer.Step, findings.Summary(mm.findingList)) + "\n" + foot
}

func (mm *m) startActiveReveal() tea.Cmd {
	if mm.findingsActive {
		return mm.reveal.StartTable("findings", &mm.findingsTbl, false)
	}
	return mm.reveal.StartTable("main", &mm.tbl, false)
}

// findingsFooter renders the selected finding's detail and suggested fix.
func (mm *m) findingsFooter() string {
	f, ok := mm.selectedFinding()
	if !ok {
		return ""
	}
	w := mm.width - 6
	detail := strings.Split(ansi.Wrap(f.Detail, max(w, 20), ""), "\n")
	if len(detail) > 3 {
		detail = detail[:3]
		detail[2] = ansi.Truncate(detail[2], max(w-1, 19), "") + "…"
	}
	out := lipgloss.NewStyle().Foreground(lipgloss.Color(ui.ColorText())).Render("  " + strings.Join(detail, "\n  "))
	if f.Fix != "" {
		out += "\n" + lipgloss.NewStyle().Foreground(lipgloss.Color(ui.ColorMuted())).
			Render("    fix: "+truncate(f.Fix, w-6))
	}
	return out
}

func (mm *m) renderError() string {
	b := "\n" + lipgloss.NewStyle().Foreground(lipgloss.Color(ui.ColorError())).Bold(true).
		Render("  AWS Lambda dashboard error") + "\n\n"
	b += fmt.Sprintf("  %v\n\n", mm.err)
	b += "  Enter/Esc — retry · q — quit\n"
	return boxStyle(mm.width, mm.height-4).
		BorderForeground(lipgloss.Color(ui.ColorError())).Render(b)
}

func boxStyle(width, height int) lipgloss.Style {
	if height < 3 {
		height = 3
	}
	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color(ui.ColorBorder())).
		Width(width - 2).
		Height(height + 2)
}

func (mm *m) statusLeft() string {
	if mm.act.formActive {
		return "Activity: " + mm.act.fn.Name + "  ·  enter a day and a regex"
	}
	if mm.act.active {
		return mm.activityStatusLeft()
	}
	if mm.codeActive {
		if mm.codeLoading {
			return mm.codeTitle + "  ·  downloading…"
		}
		if mm.codeViewing {
			return mm.codeTitle + "  ·  " + mm.codeFileName
		}
		return fmt.Sprintf("%s  ·  %d files", mm.codeTitle, len(mm.codeFiles))
	}
	if mm.detailActive {
		if mm.detailLoading {
			return mm.detailTitle + "  ·  loading…"
		}
		cards, secs := mm.panelSet()
		return fmt.Sprintf("%s  ·  panel %d/%d", mm.detailTitle, mm.detailFocus+1, len(cards)+len(secs))
	}
	if mm.findingsActive {
		return "Findings: " + findings.Summary(mm.findingList)
	}
	regionLabel := mm.regions[0]
	if len(mm.regions) != 1 {
		regionLabel = fmt.Sprintf("all (%d regions)", len(mm.regions))
	}
	return fmt.Sprintf("Region: %s  ·  %s: %d", regionLabel, tabNames[mm.tab], mm.rowCount())
}

func (mm *m) helpHints() []ui.KeyHint {
	if mm.act.formActive {
		return []ui.KeyHint{ui.H("Tab", "field"), ui.H("Enter", "run"), ui.H("Esc", "cancel")}
	}
	if mm.act.active {
		return mm.activityHints()
	}
	if mm.codeActive {
		if mm.codeViewing {
			return []ui.KeyHint{ui.H("↑/↓", "scroll"), ui.H("y", "copy"), ui.H("Esc", "back"), ui.H("q", "quit")}
		}
		return []ui.KeyHint{ui.H("↑/↓", "files"), ui.H("Enter", "open"), ui.H("y", "copy"), ui.H("Esc", "back"), ui.H("q", "quit")}
	}
	if mm.detailActive {
		return []ui.KeyHint{
			ui.H("Tab", "next panel"),
			ui.H("↑/↓", "scroll"),
			ui.H("y", "copy panel"),
			ui.H("v", "view code"),
			ui.H("Esc", "back"),
			ui.H("i", "about"),
			ui.H("q", "quit"),
		}
	}
	if mm.findingsActive {
		return []ui.KeyHint{
			ui.H("↑/↓", "findings"),
			ui.H("y", "copy fix"),
			ui.H("Esc", "back"),
			ui.H("i", "about"),
			ui.H("q", "quit"),
		}
	}
	hints := []ui.KeyHint{
		ui.H("Tab", "pane"),
		ui.H("↑/↓", "rows"),
		ui.H("Enter", "detail"),
	}
	if mm.tab == tabFunctions {
		hints = append(hints, ui.H("a", "activity"), ui.H("L", "logs"))
	}
	hints = append(hints, ui.H("f", "findings"), ui.H("S", "sort"))
	if mm.sortCol >= 0 {
		hints = append(hints, ui.H("R", "reverse"))
	}
	if hl, hr := mm.tbl.ColScrollInfo(); hl+hr > 0 {
		hints = append(hints, ui.H("</>", "columns"))
	}
	hints = append(hints,
		ui.H("/", "filter"),
		ui.H("o", "console"),
		ui.H("r", "refresh"),
		ui.H("~", "debug"),
		ui.H("i", "about"),
		ui.H("q", "quit"),
	)
	return hints
}

func (mm *m) applyToast(rendered string) string {
	if mm.toast == "" {
		return rendered
	}
	toast := lipgloss.NewStyle().
		Background(lipgloss.Color(ui.ColorSuccess())).
		Foreground(lipgloss.Color(ui.ColorHighlightText())).
		Padding(0, 2).Bold(true).Render(ansi.Truncate("✓ "+mm.toast, max(mm.width-4, 1), "…")) // never wider than the screen, or the frame wraps
	lines := strings.Split(rendered, "\n")
	if len(lines) >= 1 {
		lines[0] = lipgloss.PlaceHorizontal(mm.width, lipgloss.Right, toast)
	}
	return strings.Join(lines, "\n")
}

// View renders the frame for Bubble Tea v2. The terminal modes (alt screen,
// mouse, window title) are declared by the application shell that wraps every
// TUI (ui.WithWindowTitle); tests read the frame via View().Content.
func (mm *m) View() tea.View { return tea.NewView(mm.viewString()) }
