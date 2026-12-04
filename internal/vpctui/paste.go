package vpctui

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

// The order matches the key handler's order of precedence, so a paste lands in
// whichever of this page's four inputs already has the keyboard. Each of them
// takes something that is normally copied from elsewhere — an IP and port, a
// pair of resource IDs, a VPC ID — rather than typed.
func (m *Model) handlePaste(msg tea.PasteMsg) tea.Cmd {
	var cmd tea.Cmd
	switch {
	case m.showTraceInput:
		m.traceInput, cmd = m.traceInput.Update(msg)
	case m.inResourceFilter:
		m.resourceFilter, cmd = m.resourceFilter.Update(msg)
		m.rebuildResourceTable()
	case m.focus == focusVPCSearch || m.inVPCSearch:
		m.vpcSearch, cmd = m.vpcSearch.Update(msg)
		m.filterVPCTable(m.vpcSearch.Value())
	case m.showAnalyzer && m.analyzerInputMode:
		m.analyzerInput, cmd = m.analyzerInput.Update(msg)
	default:
		return nil
	}
	return cmd
}
