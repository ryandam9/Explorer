package ui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/ryandam9/aws_explorer/internal/table"
)

func TestAnimationStyleSelectionAndValidation(t *testing.T) {
	orig := AnimationStyleName()
	t.Cleanup(func() { SetAnimationStyle(orig) })

	SetAnimationStyle("")
	if got := ActiveAnimationStyle(); got != AnimAurora {
		t.Fatalf("empty name should default to aurora, got %q", got)
	}
	SetAnimationStyle("BEAM")
	if got := ActiveAnimationStyle(); got != AnimBeam {
		t.Fatalf("case-insensitive beam failed, got %q", got)
	}
	if got := CycleAnimationStyle(1); got != AnimSlide {
		t.Fatalf("cycle +1 from beam = %q, want slide", got)
	}
	if got := CycleAnimationStyle(-1); got != AnimBeam {
		t.Fatalf("cycle -1 from slide = %q, want beam", got)
	}
	SetAnimationStyle("aurora")
	if got := CycleAnimationStyle(-1); got != AnimOff {
		t.Fatalf("cycle -1 from first should wrap to off, got %q", got)
	}

	for _, valid := range []string{"", "aurora", "beam", "slide", "subtle", "off", "AURORA"} {
		if err := ValidateAnimationStyle(valid); err != nil {
			t.Errorf("ValidateAnimationStyle(%q) unexpected error: %v", valid, err)
		}
	}
	if err := ValidateAnimationStyle("sparkle"); err == nil {
		t.Error("expected error for unknown animation style")
	}
}

func TestBlendHexInterpolation(t *testing.T) {
	if got := BlendHex("#000000", "#ffffff", 0); got != "#000000" {
		t.Errorf("t=0: got %q, want #000000", got)
	}
	if got := BlendHex("#000000", "#ffffff", 1); got != "#ffffff" {
		t.Errorf("t=1: got %q, want #ffffff", got)
	}
	if got := BlendHex("#000000", "#ffffff", 0.5); got != "#808080" {
		t.Errorf("t=0.5: got %q, want #808080", got)
	}
}

func TestAllAnimationStylesRenderExactDimensions(t *testing.T) {
	orig := AnimationStyleName()
	t.Cleanup(func() { SetAnimationStyle(orig) })

	for _, w := range []int{6, 18, 44} {
		for step := 0; step < 10; step += 3 {
			wave := AuroraWave(w, step)
			if len(wave) != 2 {
				t.Fatalf("AuroraWave(%d) returned %d lines, want 2", w, len(wave))
			}
			for i, ln := range wave {
				if got := ansi.StringWidth(ln); got != w {
					t.Fatalf("AuroraWave(%d, %d)[%d] width = %d, want %d", w, step, i, got, w)
				}
			}
			if got := ansi.StringWidth(GlowingBeam(w, step)); got != w {
				t.Fatalf("GlowingBeam(%d, %d) width = %d, want %d", w, step, got, w)
			}
		}
	}

	cols := []table.Column{{Title: "#", Width: 4}, {Title: "Name", Width: 24}, {Title: "Size", Width: 10}}
	rows := []table.Row{
		{"1", "alpha", "10 B"},
		{"2", "beta", "20 B"},
		{"3", "gamma", "30 B"},
	}
	tbl := table.New(table.WithColumns(cols), table.WithRows(rows), table.WithHeight(8))
	tbl.SetWidth(42)

	for _, spec := range AnimationStyles {
		SetAnimationStyle(string(spec.Style))

		// LoadingPanel keeps exact box dimensions in every style.
		panel := LoadingPanel("Objects", "⠋ Listing objects…", 64, 10, 4, true, false, nil)
		lines := strings.Split(panel, "\n")
		if len(lines) != 12 {
			t.Errorf("style %s: LoadingPanel height = %d, want 12", spec.Style, len(lines))
		}
		for i, ln := range lines {
			if got := ansi.StringWidth(ln); got != 64 {
				t.Errorf("style %s: LoadingPanel line %d width = %d, want 64", spec.Style, i, got)
				break
			}
		}

		// TableReveal respects AnimOff and animates cleanly for all other styles.
		var r TableReveal
		cmd := r.Start("s3", 0, 3, false)
		if spec.Style == AnimOff {
			if cmd != nil || r.Active() {
				t.Errorf("AnimOff should not start TableReveal")
			}
			continue
		}
		if cmd == nil || !r.Active() {
			t.Errorf("style %s: expected active TableReveal", spec.Style)
		}
		if spec.Style == AnimSubtle && r.totalFrames != subtleRevealFrames {
			t.Errorf("AnimSubtle frames = %d, want %d", r.totalFrames, subtleRevealFrames)
		}
		out := r.RenderTablePanel(&tbl, "s3", true, "Objects", 2)
		if !strings.Contains(ansi.Strip(out), "alpha") {
			t.Errorf("style %s: cursor row alpha missing on frame 1", spec.Style)
		}
	}
}

func TestShimmerSkipsWaveForSubtleAndOff(t *testing.T) {
	orig := AnimationStyleName()
	t.Cleanup(func() { SetAnimationStyle(orig) })

	for _, style := range []AnimationStyle{AnimSubtle, AnimOff} {
		SetAnimationStyle(string(style))
		var s Shimmer
		if cmd := s.Start(false); cmd != nil || s.Active {
			t.Errorf("style %s should not run shimmer ticks", style)
		}
	}
	for _, style := range []AnimationStyle{AnimAurora, AnimBeam, AnimSlide} {
		SetAnimationStyle(string(style))
		var s Shimmer
		if cmd := s.Start(false); cmd == nil || !s.Active {
			t.Errorf("style %s should activate shimmer", style)
		}
	}
}
