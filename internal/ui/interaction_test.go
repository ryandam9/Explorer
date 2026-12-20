package ui

import (
	tea "charm.land/bubbletea/v2"
	"fmt"
	"github.com/charmbracelet/x/ansi"
	"strings"
	"testing"
	"time"
)

func TestTransferLine(t *testing.T) {
	format := func(n int64) string { return fmt.Sprintf("%d B", n) }
	s := ansi.Strip(TransferLine(50, 100, 5*time.Second, 96, format))
	for _, want := range []string{"50%", "10 B/s", "ETA 5s"} {
		if !strings.Contains(s, want) {
			t.Fatal(s)
		}
	}
	s = TransferLine(76, 0, time.Second, 60, format)
	if strings.Contains(s, "%") || strings.Contains(s, "ETA") || !strings.Contains(s, "76 B") {
		t.Fatal(s)
	}
}

func TestPaletteSelectionDoesNotWrap(t *testing.T) {
	p := NewPalette([]KeyHint{H("D", "Download object"), H("p", "Preview object")})
	v := ansi.Strip(p.View(80, 24))
	for _, line := range strings.Split(v, "\n") {
		if strings.Contains(line, "Download") && !strings.Contains(line, " D") {
			t.Fatal(v)
		}
	}
	p.Handle(tea.PasteMsg{Content: "unmatched"})
	if _, closed, _ := p.Handle(tea.KeyPressMsg{Code: tea.KeyEnter}); closed {
		t.Fatal("empty search submitted")
	}
}

func TestMotionStopsAndIgnoresOldFrames(t *testing.T) {
	var a Motion
	a.Start(false)
	tick := MotionTick{a.id}
	a.Start(false)
	a.Advance(tick)
	if a.Frame != 1 {
		t.Fatal("stale frame advanced animation")
	}
	for range 4 {
		a.Advance(MotionTick{a.id})
	}
	if a.Frame != 0 || a.Start(true) != nil {
		t.Fatal("motion should be idle")
	}
}
