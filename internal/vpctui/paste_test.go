package vpctui

import (
	"testing"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
)

// Every input on this page takes something that is copied, not typed: an IP
// and port for the trace, a pair of resource IDs for the analyzer, a VPC ID
// for the search.
func TestPasteIntoTraceInput(t *testing.T) {
	in := textinput.New()
	in.Focus()
	m := &Model{width: 100, height: 30, showTraceInput: true, traceInput: in}

	m.handlePaste(tea.PasteMsg{Content: "10.0.4.17:443"})
	if got := m.traceInput.Value(); got != "10.0.4.17:443" {
		t.Fatalf("trace input = %q, want the pasted target", got)
	}
}

func TestPasteIntoAnalyzerInput(t *testing.T) {
	in := textinput.New()
	in.Focus()
	m := &Model{width: 100, height: 30,
		showAnalyzer: true, analyzerInputMode: true, analyzerInput: in}

	const spec = "eni-0abc123 i-0def456 443"
	m.handlePaste(tea.PasteMsg{Content: spec})
	if got := m.analyzerInput.Value(); got != spec {
		t.Fatalf("analyzer input = %q, want the pasted spec", got)
	}
}

// The trace prompt floats over the page, so it claims a paste ahead of the
// analyzer behind it — the key handler's precedence.
func TestPasteGoesToTraceAheadOfAnalyzer(t *testing.T) {
	trace, analyzer := textinput.New(), textinput.New()
	trace.Focus()
	m := &Model{width: 100, height: 30,
		showTraceInput: true, traceInput: trace,
		showAnalyzer: true, analyzerInputMode: true, analyzerInput: analyzer}

	m.handlePaste(tea.PasteMsg{Content: "10.0.0.1"})
	if got := m.traceInput.Value(); got != "10.0.0.1" {
		t.Errorf("trace input = %q, want the paste", got)
	}
	if got := m.analyzerInput.Value(); got != "" {
		t.Errorf("the paste leaked into the analyzer input: %q", got)
	}
}

// With nothing focused the paste is dropped: "q" would quit, "D" would open
// the DNS overlay.
func TestPasteDroppedWithNoInputFocused(t *testing.T) {
	trace, analyzer, search, filter := textinput.New(), textinput.New(), textinput.New(), textinput.New()
	m := &Model{width: 100, height: 30, focus: focusVPCList,
		traceInput: trace, analyzerInput: analyzer,
		vpcSearch: search, resourceFilter: filter}

	m.handlePaste(tea.PasteMsg{Content: "qDqD"})
	for name, in := range map[string]textinput.Model{
		"traceInput": m.traceInput, "analyzerInput": m.analyzerInput,
		"vpcSearch": m.vpcSearch, "resourceFilter": m.resourceFilter,
	} {
		if in.Value() != "" {
			t.Errorf("a paste reached %s: %q", name, in.Value())
		}
	}
}
