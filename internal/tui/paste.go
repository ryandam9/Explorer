package tui

import (
	tea "charm.land/bubbletea/v2"
)

// Bracketed paste.
//
// Bubble Tea v2 delivers a paste as its own tea.PasteMsg, not a run of key
// presses, so a model that only forwards tea.KeyPressMsg to its text inputs
// drops pasted text silently. Route it to the input that already has the
// keyboard, with the same live side effects typing has, and drop it when no
// input is focused: forwarded anywhere else the characters would replay as
// navigation keys. The S3 and cw pages do the same (CLAUDE.md §16).

// The huh filter form handles tea.PasteMsg itself and already receives every
// message, so it is skipped here rather than fed twice; what needs routing are
// the two bubbles inputs, in the key handler's order of precedence.
func (m *tuiModel) handlePaste(msg tea.PasteMsg) tea.Cmd {
	if m.showSettings || (m.showFilter && m.filterForm != nil) {
		return nil
	}
	var cmd tea.Cmd
	switch {
	case m.showFinder:
		m.finderInput, cmd = m.finderInput.Update(msg)
		m.computeFinderHits()
	case m.filtering:
		m.filterInput, cmd = m.filterInput.Update(msg)
		m.filterText = m.filterInput.Value()
		m.invalidateRows()
		m.updateTableRows()
	default:
		return nil
	}
	return cmd
}
