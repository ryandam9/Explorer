package ui

import "charm.land/lipgloss/v2"

// Global key bindings shared by every TUI in the application. Keeping these in
// one place means a key means the same thing everywhere (e.g. "S" always opens
// Settings, "?" always toggles help), and new per-service browsers can reuse
// them instead of inventing their own conventions.
const (
	// KeySettings opens the shared theme/colors settings panel.
	KeySettings = "S"
	// KeyHelp toggles the help overlay.
	KeyHelp = "?"
	// KeyQuit exits the application.
	KeyQuit = "q"
	// KeyDebug toggles the debug activity overlay, which shows the live stream
	// of what the tool is doing (regions, services, API calls and errors).
	KeyDebug = "~"
	// KeyAppearance opens the Appearance panel (theme, icons, background) over
	// any screen of any TUI. It is handled by the application shell
	// (WithWindowTitle), not by the individual TUIs, and is a control chord so
	// it never collides with typing in a filter or a screen's letter keys.
	KeyAppearance = "ctrl+t"
	// KeyAnimation cycles the live loading & table-reveal animation style
	// (aurora → beam → slide → subtle → off) across any TUI via the shell.
	KeyAnimation = "ctrl+g"
)

// HelpView renders a bordered, themed help overlay from a title and a block of
// pre-formatted body lines. Shared by all TUIs so every help screen looks and
// behaves the same.
func HelpView(title, body string, width int) string {
	inner := lipgloss.JoinVertical(lipgloss.Left,
		lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(ColorHeading())).Render(title),
		"",
		body,
	)
	// Lip Gloss v2 counts the border inside Width/Height (v1 did not), so the
	// border's two cells are added back to keep the inner size callers asked for.
	return lipgloss.NewStyle().
		Width(width+2).
		BorderStyle(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color(ColorBorderFocus())).
		Foreground(lipgloss.Color(ColorText())).
		Padding(1, 2).
		Render(inner)
}
