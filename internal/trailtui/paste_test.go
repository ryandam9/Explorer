package trailtui

import (
	"testing"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
)

// A bracketed paste arrives as tea.PasteMsg, not key presses, so it has to be
// routed into the focused input explicitly. Calling the real side effects on
// the way also proves they survive a paste on a bare model.
func TestPasteIntoFilter(t *testing.T) {
	in := textinput.New()
	in.Focus()
	m := Model{filtering: true, filterIn: in}

	m.handlePaste(tea.PasteMsg{Content: "prod-cluster"})
	if got := m.filterIn.Value(); got != "prod-cluster" {
		t.Fatalf("filter = %q, want the pasted text", got)
	}
}

// With the input closed the paste is dropped: forwarded anywhere else its
// characters would replay as navigation keys.
func TestPasteDroppedWhenFilterClosed(t *testing.T) {
	in := textinput.New()
	m := Model{filterIn: in}

	m.handlePaste(tea.PasteMsg{Content: "qqq"})
	if got := m.filterIn.Value(); got != "" {
		t.Errorf("a paste reached a closed filter: %q", got)
	}
}
