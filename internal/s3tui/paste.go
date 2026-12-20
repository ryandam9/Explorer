package s3tui

import (
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/ryandam9/aws_explorer/internal/table"
)

// Bracketed paste.
//
// Bubble Tea v2 delivers a paste as its own tea.PasteMsg, not as a run of key
// presses, so a model that only forwards tea.KeyPressMsg to its text inputs
// drops pasted text on the floor — silently, which is the worst way to drop
// it. That is what made the fixed-width layout prompt ("L") impossible to use:
// it asks for a filesystem path, which is exactly the kind of thing nobody
// types by hand.
//
// The cw page fixed the same bug for its own inputs; this is the S3 page's
// half, kept deliberately parallel to it (CLAUDE.md §16).
//
// Two rules hold the whole thing together:
//
//   - The order below mirrors the key handler's order of precedence, so the
//     paste lands in whichever input the keyboard is already in. A new input
//     needs a line here as well as there.
//   - With no input focused the paste is dropped, never forwarded. Pasted text
//     routed anywhere else would replay as navigation keys — "d" deleting,
//     "q" quitting — which is how a paste into the wrong pane becomes a
//     destructive accident.
func (m *Model) handlePaste(msg tea.PasteMsg, cmds *[]tea.Cmd) {
	var cmd tea.Cmd
	switch {
	case m.confirmingDelete:
		// The confirmation deliberately requires the word to be typed, so a
		// paste must not be able to arm the delete.
		return

	case m.enteringLayout:
		m.layoutInput, cmd = m.layoutInput.Update(msg)
		m.layoutErr = ""

	case m.showPreview && m.previewSearching:
		m.previewSearchInput, cmd = m.previewSearchInput.Update(msg)
		m.setPreviewSearchTerm(m.previewSearchInput.Value())

	case m.showPreview && m.previewGrepActive:
		m.previewGrepInput, cmd = m.previewGrepInput.Update(msg)
		m.setPreviewGrep(m.previewGrepInput.Value())

	case m.showCSV && m.csvPrompt != csvPromptNone:
		m.csvInput, cmd = m.csvInput.Update(msg)
		m.csvPromptErr = ""

	case m.modSinceActive:
		m.modSinceInput, cmd = m.modSinceInput.Update(msg)
		m.modSinceErr = ""

	case m.finding:
		m.findInput, cmd = m.findInput.Update(msg)
		m.jumpToMatch(m.findInput.Value(), 0, 1)

	case m.inBucketSearch:
		m.bucketSearch, cmd = m.bucketSearch.Update(msg)
		m.filterBucketRows()

	case m.focus == focusPrefixInput:
		m.prefixInput, cmd = m.prefixInput.Update(msg)

	default:
		return
	}
	*cmds = append(*cmds, cmd)
}

// filterBucketRows narrows the bucket table to the rows matching the search
// box, the live side effect of typing in it. Factored out so a paste applies
// it too rather than leaving the text and the table disagreeing.
func (m *Model) filterBucketRows() {
	query := strings.ToLower(m.bucketSearch.Value())
	var filtered []table.Row
	for _, r := range m.allBucketRows {
		if strings.Contains(strings.ToLower(r[1]), query) {
			filtered = append(filtered, r)
		}
	}
	m.bucketTable.SetRows(seqRows(filtered))
	if len(filtered) > 0 {
		m.bucketTable.SetCursor(0)
		m.syncListSelection()
	}
}
