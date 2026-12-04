package sqstui

import (
	"testing"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
)

func TestPasteIntoQueueSearch(t *testing.T) {
	in := textinput.New()
	in.Focus()
	m := &model{searchActive: true, search: in}

	m.handlePaste(tea.PasteMsg{Content: "orders-dlq"})
	if got := m.search.Value(); got != "orders-dlq" {
		t.Fatalf("search = %q, want the pasted text", got)
	}
}

func TestPasteDroppedWhenSearchClosed(t *testing.T) {
	in := textinput.New()
	m := &model{search: in}

	m.handlePaste(tea.PasteMsg{Content: "qqq"})
	if got := m.search.Value(); got != "" {
		t.Errorf("a paste reached a closed search: %q", got)
	}
}

// The peek confirmation is a y/n prompt, not a field. A paste must not reach
// the search box behind it — peeking a queue costs a receive call.
func TestPasteDroppedWhilePeekConfirming(t *testing.T) {
	in := textinput.New()
	in.Focus()
	m := &model{searchActive: true, search: in, peekConfirm: true}

	m.handlePaste(tea.PasteMsg{Content: "yyy"})
	if got := m.search.Value(); got != "" {
		t.Errorf("a paste reached the search behind the confirmation: %q", got)
	}
}
