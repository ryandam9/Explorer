package s3tui

import (
	"os"
	"strings"
	"testing"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"

	"github.com/ryandam9/aws_explorer/internal/table"
)

// The reported bug: the fixed-width layout prompt asks for a filesystem path,
// and a path is pasted, not typed. The paste arrives as its own message, so
// without routing it the prompt silently ignored it.
func TestPasteIntoLayoutPrompt(t *testing.T) {
	m := previewModel(t, "aaabbbccc\n")
	m.startLayoutPrompt()

	const path = "/home/user/layouts/fixed.txt"
	m.Update(tea.PasteMsg{Content: path})

	if got := m.layoutInput.Value(); got != path {
		t.Fatalf("layout input = %q, want the pasted path %q", got, path)
	}
	if !m.enteringLayout {
		t.Error("the prompt closed on a paste")
	}
	// Pasting onto an existing value appends at the cursor rather than
	// replacing, so a path can be built up in pieces.
	m.Update(tea.PasteMsg{Content: ".bak"})
	if got := m.layoutInput.Value(); got != path+".bak" {
		t.Errorf("second paste gave %q, want it appended", got)
	}
}

// A stale error from a previous attempt must not sit under newly pasted text.
func TestPasteClearsLayoutError(t *testing.T) {
	m := previewModel(t, "aaabbbccc\n")
	m.startLayoutPrompt()
	m.layoutErr = "cannot read layout file: no such file or directory"

	m.Update(tea.PasteMsg{Content: "/tmp/other.txt"})
	if m.layoutErr != "" {
		t.Errorf("layout error survived a paste: %q", m.layoutErr)
	}
}

// The preview's Find and grep inputs take a paste with the same live side
// effects typing has: matches recomputed, filter applied.
func TestPasteIntoPreviewSearchAndGrep(t *testing.T) {
	m := previewModel(t, "alpha\nbeta\nalpha beta\ngamma")

	m.startPreviewSearch()
	m.Update(tea.PasteMsg{Content: "alpha"})
	if got := m.previewSearchInput.Value(); got != "alpha" {
		t.Fatalf("find input = %q, want the pasted term", got)
	}
	if m.previewSearchTerm != "alpha" {
		t.Errorf("term = %q, want the paste applied live", m.previewSearchTerm)
	}
	if len(m.previewMatches) != 2 {
		t.Errorf("matches = %v, want the two alpha lines", m.previewMatches)
	}
	m.cancelPreviewSearch()

	m.startPreviewGrep()
	m.Update(tea.PasteMsg{Content: "^alpha"})
	if got := m.previewGrepInput.Value(); got != "^alpha" {
		t.Fatalf("grep input = %q, want the pasted pattern", got)
	}
	if m.previewGrepRe == nil {
		t.Error("grep filter was not applied from the paste")
	}
	if m.previewGrepKept != 2 {
		t.Errorf("kept %d lines, want 2", m.previewGrepKept)
	}
}

// The bucket search box filters as you type; a paste must leave the text and
// the table agreeing, not one without the other.
func TestPasteIntoBucketSearchFiltersRows(t *testing.T) {
	search := textinput.New()
	search.Focus()
	m := &Model{
		width: 100, height: 30,
		state: stateBucketList, focus: focusBuckets,
		inBucketSearch: true,
		bucketSearch:   search,
		allBucketRows: []table.Row{
			{"1", "prod-logs", "us-east-1", ""},
			{"2", "prod-data", "us-east-1", ""},
			{"3", "dev-scratch", "us-east-1", ""},
		},
	}
	m.bucketTable = table.New(table.WithColumns([]table.Column{
		{Title: "#", Width: 4}, {Title: "Name", Width: 20},
		{Title: "Region", Width: 12}, {Title: "Created", Width: 12},
	}), table.WithRows(m.allBucketRows))

	m.Update(tea.PasteMsg{Content: "prod"})
	if got := m.bucketSearch.Value(); got != "prod" {
		t.Fatalf("bucket search = %q, want the pasted text", got)
	}
	if n := len(m.bucketTable.Rows()); n != 2 {
		t.Errorf("table shows %d rows, want the 2 prod buckets", n)
	}
}

// With no input focused a paste is dropped. Forwarding it would replay the
// characters as navigation keys — "d" is delete on the object list — so a
// paste into the wrong pane must do nothing at all.
func TestPasteWithNoInputFocusedIsDropped(t *testing.T) {
	m := previewModel(t, "line one\nline two\n")
	m.showPreview = true // the preview is open, but nothing is being typed into

	before := m.previewViewport.YOffset()
	m.Update(tea.PasteMsg{Content: "dddGGqqq"})

	if m.previewSearchInput.Value() != "" || m.previewGrepInput.Value() != "" {
		t.Error("a paste reached an unfocused input")
	}
	if m.layoutInput.Value() != "" {
		t.Error("a paste reached the layout prompt while it was closed")
	}
	if m.previewViewport.YOffset() != before {
		t.Error("a paste moved the viewport — it was replayed as navigation")
	}
}

// The delete confirmation deliberately makes you type the word; a paste must
// not be able to arm it.
func TestPasteCannotArmDeleteConfirmation(t *testing.T) {
	confirm := textinput.New()
	confirm.Focus()
	m := &Model{
		width: 100, height: 30,
		confirmingDelete: true,
		deleteConfirm:    confirm,
		deleteKey:        "logs/important.log",
	}

	m.Update(tea.PasteMsg{Content: "delete"})
	if got := m.deleteConfirm.Value(); got != "" {
		t.Errorf("delete confirmation accepted a paste: %q", got)
	}
}

// Every input the key handler routes to needs a line in handlePaste as well;
// this fails if one is added to the model and not to the paste switch.
func TestPasteCoversEveryRoutedInput(t *testing.T) {
	raw, err := os.ReadFile("paste.go")
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	for _, input := range []string{
		"m.layoutInput", "m.previewSearchInput", "m.previewGrepInput",
		"m.csvInput", "m.modSinceInput", "m.findInput",
		"m.bucketSearch", "m.prefixInput",
	} {
		if !strings.Contains(src, input+".Update(msg)") {
			t.Errorf("handlePaste does not route a paste into %s", input)
		}
	}
	// deleteConfirm is deliberately excluded — see the test above.
	if strings.Contains(src, "m.deleteConfirm.Update(msg)") {
		t.Error("handlePaste must not feed the delete confirmation")
	}
}
