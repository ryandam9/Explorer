package gluetui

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

	if mm.runsActive {
		sb.WriteString(mm.renderRuns())
	} else if mm.findingsActive {
		sb.WriteString(mm.renderFindings())
	} else {
		sb.WriteString(mm.renderTabBar() + "\n")
		sb.WriteString(mm.renderTable())
	}

	// Pin the status bar to the bottom of the terminal. When a tab has data the
	// table is fit to fill the height, but on an empty/loading tab the body is
	// short and the status bar would otherwise float up to the top (issue #237).
	// Pad the body with blank lines so the body + the blank separator + the
	// status bar always reach the full terminal height.
	body := sb.String()
	status := ui.StatusBar(mm.width, mm.statusLeft(), mm.helpHints())
	sep := "\n"
	if mm.height > 0 {
		// n newlines between the body and status bar so the two together exactly
		// fill the terminal height (lipgloss.Height = newline count + 1).
		if n := mm.height - lipgloss.Height(body) - lipgloss.Height(status) + 1; n > 1 {
			sep = strings.Repeat("\n", n)
		}
	}

	frame := mm.applyToast(ui.ClipToSize(body+sep+status, mm.width, mm.height))
	if mm.defActive {
		if mm.defLoading || mm.defErr != nil {
			frame = ui.OverlayCenterBlank(ui.AboutView("Job definition", mm.defBody(), ui.AboutWidth(mm.width)), mm.width, mm.height)
		} else {
			frame = ui.OverlayCenterBlank(mm.scrollOverlay("Job — "+mm.def.Name, mm.defBody()), mm.width, mm.height)
		}
	}
	if mm.detailActive {
		if mm.detailLoading || mm.detailErr != nil {
			frame = ui.OverlayCenterBlank(ui.AboutView(mm.detailTitle, mm.detailBody(), ui.AboutWidth(mm.width)), mm.width, mm.height)
		} else {
			frame = ui.OverlayCenterBlank(mm.scrollOverlay(mm.detailTitle, mm.detailBody()), mm.width, mm.height)
		}
	}
	if mm.showAbout {
		frame = ui.OverlayCenterBlank(ui.AboutView("About — AWS Glue", glueAboutText, ui.AboutWidth(mm.width)), mm.width, mm.height)
	}
	return frame
}

// scrollOverlay renders a loaded detail overlay: it sizes and fills the shared
// viewport with content (preserving the scroll offset), then frames the
// windowed body plus a scroll hint to match the help overlay.
func (mm *m) scrollOverlay(title, content string) string {
	mm.layoutOverlayVP(content)
	hint := lipgloss.NewStyle().Foreground(lipgloss.Color(ui.ColorMuted())).Render("↑/↓ scroll · Esc close")
	body := lipgloss.JoinVertical(lipgloss.Left, mm.overlayVP.View(), "", hint)
	return ui.HelpView(title, body, mm.overlayVP.Width()+4)
}

// defBody renders the job-definition overlay's contents (loading / error /
// detail). Kept pure over the model's def state so it is straightforward to read.
func (mm *m) defBody() string {
	if mm.defLoading {
		return mm.spinner.View() + " Loading job definition…"
	}
	if mm.defErr != nil {
		return "Could not load definition: " + mm.defErr.Error()
	}
	d := mm.def
	var b strings.Builder
	row := func(label, value string) {
		if value == "" {
			value = "—"
		}
		b.WriteString(fmt.Sprintf("%-16s %s\n", label, value))
	}
	row("Role", d.Role)
	row("Glue version", d.GlueVersion)
	row("Execution class", d.ExecutionClass)
	row("Worker", d.Worker)
	timeout := "—"
	if d.TimeoutMinutes > 0 {
		timeout = fmt.Sprintf("%d min", d.TimeoutMinutes)
	}
	row("Timeout", timeout)
	row("Max retries", fmt.Sprintf("%d", d.MaxRetries))
	row("Job bookmark", map[bool]string{true: "enabled", false: "disabled"}[d.BookmarkEnabled])
	row("Script", d.Script)
	row("Connections", strings.Join(d.Connections, ", "))
	row("Security config", d.SecurityConfig)
	if len(d.DefaultArguments) > 0 {
		b.WriteString("\nDefault arguments (secrets redacted):\n")
		for _, k := range sortedKeys(d.DefaultArguments) {
			b.WriteString(fmt.Sprintf("  %s = %s\n", k, d.DefaultArguments[k]))
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

// detailBody renders the resource-detail overlay's contents (loading / error /
// the flattened rows). A row's shape selects its rendering: an aligned
// label/value line, a section header, an indented bullet, or a blank separator.
func (mm *m) detailBody() string {
	if mm.detailLoading {
		return mm.spinner.View() + " Loading details…"
	}
	if mm.detailErr != nil {
		return "Could not load details: " + mm.detailErr.Error()
	}
	if len(mm.detail.Rows) == 0 {
		return "No additional details available."
	}
	var b strings.Builder
	for _, r := range mm.detail.Rows {
		switch {
		case r.Section:
			b.WriteString(r.Label + "\n")
		case r.Label == "" && r.Value == "":
			b.WriteString("\n")
		case r.Label == "":
			b.WriteString("  " + r.Value + "\n")
		default:
			value := r.Value
			if value == "" {
				value = "—"
			}
			b.WriteString(fmt.Sprintf("%-18s %s\n", r.Label, value))
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

const glueAboutText = "This is the AWS Glue dashboard. Tab across Jobs, Crawlers, Triggers, " +
	"Workflows, Connections and the Catalog (databases); each row shows health " +
	"at a glance — a job's last run state and duration, a crawler's last-crawl " +
	"status.\n\n" +
	"Press Enter on a job to see its run history: state, duration, DPU-hours and " +
	"an estimated cost per run, with the error message inline on failures. In the " +
	"run history, L opens that run's CloudWatch logs.\n\n" +
	"Press f for the findings panel — deterministic posture/cost checks (failing or " +
	"stale jobs, failed crawls) over the loaded jobs and crawlers.\n\n" +
	"On the other tabs, press Enter for a detail overlay of the selected crawler, " +
	"trigger, workflow, connection or database (configuration, targets/actions and " +
	"last-run status, fetched on demand).\n\n" +
	"Press S to cycle the column the active tab is sorted by (R reverses the " +
	"direction), o on any row to open it in the AWS console, / to filter, and r to refresh."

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
	bar := ui.Icon("glue") + "Glue ▸ " + strings.Join(parts, " ")
	// Clip to the terminal width so a wide tab set never wraps onto a second line.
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
		b.WriteString(ui.LoadingPanel(tabNames[mm.tab], fmt.Sprintf("%s Loading Glue resources…", mm.spinner.View()), mm.width, max(3, lipgloss.Height(mm.tbl.View())), mm.shimmer.Step, true, false, nil))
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

func (mm *m) renderRuns() string {
	head := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(ui.ColorHeading())).
		Render(fmt.Sprintf(" Runs — %s [%s]", mm.runsJob.Name, mm.runsJob.Region))

	switch {
	case mm.runsLoading:
		mm.fitTable(&mm.runsTbl, 1, 0)
		return head + "\n" + ui.LoadingPanel("Runs", fmt.Sprintf("%s Loading run history…", mm.spinner.View()), mm.width, max(3, lipgloss.Height(mm.runsTbl.View())), mm.shimmer.Step, true, false, nil)
	case mm.runsErr != nil:
		return head + "\n\n  " + lipgloss.NewStyle().Foreground(lipgloss.Color(ui.ColorError())).
			Render("Could not load runs: "+mm.runsErr.Error())
	case len(mm.runs) == 0:
		return head + "\n\n  No runs recorded for this job."
	default:
		var foot strings.Builder
		if r, ok := mm.selectedRun(); ok && r.Error != "" {
			foot.WriteString(lipgloss.NewStyle().Foreground(lipgloss.Color(ui.ColorError())).
				Render("  ✗ "+truncate(r.Error, mm.width-6)) + "\n")
		}
		dpu, cost := runsTotals(mm.runs)
		foot.WriteString(lipgloss.NewStyle().Foreground(lipgloss.Color(ui.ColorText())).
			Render(fmt.Sprintf("  %d runs · %.2f DPU-hrs ≈ $%.2f %s", len(mm.runs), dpu, cost, costEstimateNote(mm.runsJob.Region))))

		footStr := foot.String()
		mm.fitTable(&mm.runsTbl, 1, lipgloss.Height(footStr))
		return head + "\n" + mm.reveal.RenderTablePanel(&mm.runsTbl, "runs", true, "Runs", mm.shimmer.Step) + "\n" + footStr
	}
}

// renderFindings draws the deterministic posture/cost panel over the loaded
// inventory (jobs + crawlers). The selected finding's detail and suggested fix
// sit in the footer.
func (mm *m) renderFindings() string {
	head := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(ui.ColorHeading())).
		Render(" Findings — posture & cost checks") + "\n" +
		lipgloss.NewStyle().Foreground(lipgloss.Color(ui.ColorMuted())).
			Render("  deterministic checks over the loaded jobs & crawlers · y copies the fix")

	if len(mm.findingList) == 0 {
		return head + "\n\n  " + lipgloss.NewStyle().Foreground(lipgloss.Color(ui.ColorSuccess())).
			Render("✓ No findings for the loaded resources.")
	}

	foot := mm.findingsFooter()
	mm.fitTable(&mm.findingsTbl, lipgloss.Height(head), lipgloss.Height(foot))
	return head + "\n" + mm.reveal.RenderTablePanel(&mm.findingsTbl, "findings", true, "Findings", mm.shimmer.Step) + "\n" + foot
}

// findingsFooter renders the selected finding's detail and suggested fix.
func (mm *m) findingsFooter() string {
	f, ok := mm.selectedFinding()
	if !ok {
		return ""
	}
	w := mm.width - 6
	out := lipgloss.NewStyle().Foreground(lipgloss.Color(ui.ColorText())).Render("  " + truncate(f.Detail, w))
	if f.Fix != "" {
		out += "\n" + lipgloss.NewStyle().Foreground(lipgloss.Color(ui.ColorMuted())).
			Render("    fix: "+truncate(f.Fix, w-6))
	}
	return out
}

func (mm *m) renderError() string {
	b := "\n" + lipgloss.NewStyle().Foreground(lipgloss.Color(ui.ColorError())).Bold(true).
		Render("  AWS Glue dashboard error") + "\n\n"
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
	if mm.runsActive {
		return fmt.Sprintf("Job: %s  ·  Runs: %d", mm.runsJob.Name, len(mm.runs))
	}
	if mm.findingsActive {
		return "Findings: " + findings.Summary(mm.findingList)
	}
	regionLabel := mm.regions[0]
	if len(mm.regions) != 1 {
		regionLabel = fmt.Sprintf("all (%d regions)", len(mm.regions))
	}
	left := fmt.Sprintf("Region: %s  ·  %s: %d", regionLabel, tabNames[mm.tab], mm.rowCount())
	if mm.enrichPending > 0 {
		left += "  ·  enriching…" // phase 2 still filling jobs' last-run state
	}
	return left
}

func (mm *m) helpHints() []ui.KeyHint {
	if mm.runsActive {
		return []ui.KeyHint{
			ui.H("↑/↓", "runs"),
			ui.H("L", "logs"),
			ui.H("y", "copy error"),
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
	}
	if mm.tab == tabJobs {
		hints = append(hints, ui.H("Enter", "runs"), ui.H("d", "definition"))
	} else {
		hints = append(hints, ui.H("Enter", "detail"))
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
		Padding(0, 2).Bold(true).Render("✓ " + mm.toast)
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
