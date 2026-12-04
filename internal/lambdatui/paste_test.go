package lambdatui

import (
	"testing"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
)

func TestPasteIntoFilter(t *testing.T) {
	in := textinput.New()
	in.Focus()
	mm := &m{filterActive: true, filter: in}

	mm.handlePaste(tea.PasteMsg{Content: "payments-api"})
	if got := mm.filter.Value(); got != "payments-api" {
		t.Fatalf("filter = %q, want the pasted text", got)
	}
}

// The activity form's fields take a date range and a log regex — both copied
// from somewhere else far more often than typed. It floats over whichever
// screen opened it, so it claims a paste ahead of the filter behind it.
func TestPasteIntoActivityFormFocusedField(t *testing.T) {
	mm := &m{act: activityState{formActive: true, inputs: newActivityInputs(), formErr: "bad date"}}
	mm.focusActivityField(actFieldPattern)

	mm.handlePaste(tea.PasteMsg{Content: "ERROR|Timeout"})
	if got := mm.act.inputs[actFieldPattern].Value(); got != "ERROR|Timeout" {
		t.Fatalf("pattern field = %q, want the pasted regex", got)
	}
	// The date field ships with a default ("today"); the paste must not
	// have touched it.
	if v, want := mm.act.inputs[actFieldDate].Value(), newActivityInputs()[actFieldDate].Value(); v != want {
		t.Errorf("date field = %q, want it left at its default %q", v, want)
	}
	if mm.act.formErr != "" {
		t.Errorf("a stale form error survived the paste: %q", mm.act.formErr)
	}
}

// The form wins over the filter, matching the key handler's precedence.
func TestPasteGoesToTheFormNotTheFilterBehindIt(t *testing.T) {
	in := textinput.New()
	in.Focus()
	mm := &m{filterActive: true, filter: in,
		act: activityState{formActive: true, inputs: newActivityInputs()}}
	mm.focusActivityField(actFieldDate)
	mm.act.inputs[actFieldDate].SetValue("") // clear the default so the check is exact

	mm.handlePaste(tea.PasteMsg{Content: "2026-12-01"})
	if got := mm.act.inputs[actFieldDate].Value(); got != "2026-12-01" {
		t.Errorf("date field = %q, want the paste", got)
	}
	if got := mm.filter.Value(); got != "" {
		t.Errorf("the paste leaked into the filter behind the form: %q", got)
	}
}

func TestPasteDroppedWhenNothingFocused(t *testing.T) {
	in := textinput.New()
	mm := &m{filter: in, act: activityState{inputs: newActivityInputs()}}

	mm.handlePaste(tea.PasteMsg{Content: "qqq"})
	if mm.filter.Value() != "" {
		t.Errorf("a paste reached the closed filter: %q", mm.filter.Value())
	}
	fresh := newActivityInputs()
	for i, field := range mm.act.inputs {
		if got, want := field.Value(), fresh[i].Value(); got != want {
			t.Errorf("a paste changed form field %d: %q, want %q", i, got, want)
		}
	}
}
