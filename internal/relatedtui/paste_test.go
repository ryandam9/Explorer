package relatedtui

import (
	"testing"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
)

// The search narrows the panes live, so a paste has to apply the filter too —
// not just leave the text sitting in the box.
func TestPasteIntoSearchAppliesFilter(t *testing.T) {
	in := textinput.New()
	in.Focus()
	mm := &m{filtering: true, search: in}

	mm.handlePaste(tea.PasteMsg{Content: "arn:aws:s3:::my-bucket"})
	if got := mm.search.Value(); got != "arn:aws:s3:::my-bucket" {
		t.Fatalf("search = %q, want the pasted ARN", got)
	}
	if mm.filter != "arn:aws:s3:::my-bucket" {
		t.Errorf("filter = %q, want the paste applied live", mm.filter)
	}
}

func TestPasteDroppedWhenSearchClosed(t *testing.T) {
	in := textinput.New()
	mm := &m{search: in}

	mm.handlePaste(tea.PasteMsg{Content: "qqq"})
	if mm.search.Value() != "" || mm.filter != "" {
		t.Errorf("a paste reached a closed search: input %q filter %q", mm.search.Value(), mm.filter)
	}
}
