package ui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/ryandam9/aws_explorer/internal/table"
)

func TestShimmerLifecycleAndReducedMotion(t *testing.T) {
	var s Shimmer
	if cmd := s.Start(true); cmd != nil || s.Active {
		t.Fatal("shimmer should stay inactive under reduced motion")
	}

	cmd := s.Start(false)
	if cmd == nil || !s.Active {
		t.Fatal("shimmer did not start")
	}
	// Starting again while active is a no-op so ticks do not stack.
	if dup := s.Start(false); dup != nil {
		t.Fatal("duplicate Start should be a no-op")
	}
	staleID := s.id + 99
	if got := s.Advance(ShimmerTick{id: staleID}); got != nil || s.Step != 0 {
		t.Fatal("stale tick advanced shimmer")
	}
	if got := s.Advance(ShimmerTick{id: s.id}); got == nil || s.Step != 1 {
		t.Fatalf("valid tick did not advance shimmer: step=%d cmd=%v", s.Step, got)
	}
	s.Stop()
	if s.Active || s.Advance(ShimmerTick{id: s.id}) != nil {
		t.Fatal("shimmer did not stop cleanly")
	}
}

func TestTableRevealStaggerComposeAndSnap(t *testing.T) {
	cols := []table.Column{{Title: "#", Width: 4}, {Title: "Name", Width: 20}, {Title: "Size", Width: 10}}
	rows := []table.Row{
		{"1", "alpha", "10 B"},
		{"2", "beta", "20 B"},
		{"3", "gamma", "30 B"},
		{"4", "delta", "40 B"},
	}
	tbl := table.New(table.WithColumns(cols), table.WithRows(rows), table.WithHeight(8))
	tbl.SetWidth(40)
	tbl.SetCursor(0)
	tbl.FormatCell = func(_, col, width int, v string) string {
		if col == 2 {
			return strings.Repeat(" ", max(0, width-ansi.StringWidth(v))) + v
		}
		return v
	}

	var r TableReveal
	if cmd := r.Start("items", 0, 4, true); cmd != nil || r.Active() {
		t.Fatal("reduced motion should not start reveal")
	}

	cmd := r.Start("items", 0, 4, false)
	if cmd == nil || !r.ActiveFor("items") || r.ActiveFor("other") {
		t.Fatal("reveal did not start for tag")
	}
	// Cursor row (row 0) stays readable even on frame 1; later row still waiting.
	frame1 := ansi.Strip(r.RenderTablePanel(&tbl, "items", true, "Items", 0))
	if !strings.Contains(frame1, "alpha") {
		t.Errorf("cursor row should stay readable on frame 1:\n%s", frame1)
	}
	if r.RowProgress(3) != 0 {
		t.Errorf("bottom row on frame 1 should still be waiting, got %v", r.RowProgress(3))
	}
	// Underlying table rows stay untouched.
	if len(tbl.Rows()) != 4 || tbl.Rows()[3][1] != "delta" {
		t.Fatal("reveal mutated underlying table rows")
	}

	// StartFrom leaves earlier rows immediately revealed.
	r.StartFrom("items", 2, 0, 4, false)
	if r.RowProgress(0) != 1 || r.RowProgress(1) != 1 {
		t.Errorf("StartFrom(2) should leave rows < 2 revealed: %v, %v", r.RowProgress(0), r.RowProgress(1))
	}

	// Advance to completion.
	for r.Active() {
		r.Advance(TableRevealTick{id: r.id, tag: "items"})
	}
	settled := ansi.Strip(r.RenderTablePanel(&tbl, "items", true, "Items", 0))
	for _, want := range []string{"alpha", "beta", "gamma", "delta"} {
		if !strings.Contains(settled, want) {
			t.Errorf("settled panel missing %q:\n%s", want, settled)
		}
	}
}

func TestScannerBarAndLoadingPanelDimensions(t *testing.T) {
	for _, w := range []int{6, 14, 30, 38} {
		for step := range 12 {
			bar := ScannerBar(w, step, false)
			if got := ansi.StringWidth(bar); got != w {
				t.Fatalf("ScannerBar(%d, %d) width = %d, want %d", w, step, got, w)
			}
		}
	}

	panel := LoadingPanel("Objects", "⠋ Listing objects…", 60, 10, 3, true, false, nil)
	lines := strings.Split(panel, "\n")
	if len(lines) != 12 { // 10 body + top/bottom borders
		t.Fatalf("LoadingPanel height = %d, want 12", len(lines))
	}
	for i, l := range lines {
		if w := ansi.StringWidth(l); w != 60 {
			t.Fatalf("LoadingPanel line %d width = %d, want 60", i, w)
		}
	}
}
