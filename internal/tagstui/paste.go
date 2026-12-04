package tagstui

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

// handlePaste feeds a bracketed paste to the query input while it has the
// keyboard. The query runs on Enter rather than per keystroke, so there is no
// live side effect to mirror. With the input closed the paste is dropped.
func (mm *m) handlePaste(msg tea.PasteMsg) tea.Cmd {
	if !mm.filterActive {
		return nil
	}
	var cmd tea.Cmd
	mm.filter, cmd = mm.filter.Update(msg)
	return cmd
}
