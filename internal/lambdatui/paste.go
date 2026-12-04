package lambdatui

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

// The order matches the key handler's: the activity form floats over whichever
// screen opened it and claims keys first, so it claims a paste first too.
func (mm *m) handlePaste(msg tea.PasteMsg) tea.Cmd {
	var cmd tea.Cmd
	switch {
	case mm.act.formActive:
		// The form's fields include a date and a log pattern — both things
		// that get copied from somewhere else rather than typed.
		mm.act.inputs[mm.act.focus], cmd = mm.act.inputs[mm.act.focus].Update(msg)
		mm.act.formErr = ""
	case mm.filterActive:
		mm.filter, cmd = mm.filter.Update(msg)
		mm.rebuild()
	default:
		return nil
	}
	return cmd
}
