package trailtui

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

// handlePaste feeds a bracketed paste to the quick-filter input while it has
// the keyboard, re-filtering as a keystroke would. With the filter closed the
// paste is dropped.
func (m *Model) handlePaste(msg tea.PasteMsg) tea.Cmd {
	if !m.filtering {
		return nil
	}
	var cmd tea.Cmd
	m.filterIn, cmd = m.filterIn.Update(msg)
	m.rebuild()
	return cmd
}
