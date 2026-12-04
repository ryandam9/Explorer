package tui

import (
	"testing"

	tea "charm.land/bubbletea/v2"
)

// Driven through Update, so this covers the routing as well as the handler:
// the message has to reach handlePaste in the first place.
func TestPasteIntoFinder(t *testing.T) {
	m := newTestModel(t, 140, 40)
	m = update(m, ctrlP())
	if !m.showFinder {
		t.Fatal("ctrl+p should open the finder")
	}

	m = update(m, tea.PasteMsg{Content: "i-abc123"})
	if got := m.finderInput.Value(); got != "i-abc123" {
		t.Fatalf("finder input = %q, want the pasted id", got)
	}
	// The hits recompute as they would on a keystroke, so the paste narrows
	// the list instead of leaving a stale one under new text.
	if len(m.finderHits) != 1 {
		t.Errorf("finder hits = %d, want the one instance matching the paste", len(m.finderHits))
	}
}

func TestPasteIntoQuickFilter(t *testing.T) {
	m := newTestModel(t, 140, 40)
	m = update(m, key("/"))
	if !m.filtering {
		t.Fatal("/ should open the quick filter")
	}

	m = update(m, tea.PasteMsg{Content: "web-2"})
	if got := m.filterInput.Value(); got != "web-2" {
		t.Fatalf("filter input = %q, want the pasted text", got)
	}
	if m.filterText != "web-2" {
		t.Errorf("filterText = %q, want the paste applied to the table filter", m.filterText)
	}
}

// With nothing focused the paste is dropped rather than replayed: on this
// screen "q" quits.
func TestPasteDroppedWithNoInputFocused(t *testing.T) {
	m := newTestModel(t, 140, 40)

	m = update(m, tea.PasteMsg{Content: "qqq/"})
	if m.finderInput.Value() != "" || m.filterInput.Value() != "" {
		t.Errorf("a paste reached an unfocused input: finder %q filter %q",
			m.finderInput.Value(), m.filterInput.Value())
	}
	if m.filterText != "" {
		t.Errorf("filterText = %q, want untouched", m.filterText)
	}
	if m.showFinder || m.filtering {
		t.Error("a paste opened an input — it was replayed as keys")
	}
}
