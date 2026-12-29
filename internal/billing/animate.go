package billing

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"math"
	"os"
	"strings"
	"sync"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/mattn/go-isatty"
)

var progressSpinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

const (
	cliProgressInterval = 60 * time.Millisecond
	cliFrameInterval    = 18 * time.Millisecond
	cliRowRevealMin     = 120 * time.Millisecond
	cliRowRevealMax     = 550 * time.Millisecond
	cliPerRowPace       = 26 * time.Millisecond
	cliTotalRollFrames  = 10
	cliTotalRollStep    = 22 * time.Millisecond
)

// StartProgress renders a smooth animated spinner and sweeping pulse bar to w
// while a bill fetch is in flight. Call the returned stop function once the
// fetch ends to halt the goroutine cleanly and erase the progress line before
// writing results. Safe to call stop more than once.
func StartProgress(w io.Writer, label string) (stop func()) {
	return startProgress(w, label, cliProgressInterval)
}

func startProgress(w io.Writer, label string, interval time.Duration) (stop func()) {
	out := colorprofile.NewWriter(w, os.Environ())
	quit := make(chan struct{})
	done := make(chan struct{})

	renderFrame := func(step int) {
		frame := progressSpinnerFrames[step%len(progressSpinnerFrames)]
		bar := cliPulseBar(14, step)
		spin := lipgloss.NewStyle().Foreground(lipgloss.Color("6")).Render(frame)
		text := lipgloss.NewStyle().Faint(true).Render(label)
		// Write the line-clear CSI directly to w so NO_COLOR never strips it.
		_, _ = io.WriteString(w, "\r\x1b[2K")
		fmt.Fprintf(out, "%s %s  %s", spin, text, bar)
	}

	// Draw frame 0 synchronously so even a fast fetch renders cleanly and
	// without racing the caller's stop().
	renderFrame(0)

	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		step := 1
		for {
			select {
			case <-quit:
				_, _ = io.WriteString(w, "\r\x1b[2K")
				return
			case <-ticker.C:
				renderFrame(step)
				step++
			}
		}
	}()

	var once sync.Once
	return func() {
		once.Do(func() {
			close(quit)
			<-done
		})
	}
}

func cliPulseBar(width, step int) string {
	const win = 4
	span := width - win
	if span <= 0 {
		return ""
	}
	ph := step % (2 * span)
	pos := ph
	if pos > span {
		pos = 2*span - pos
	}
	muted := lipgloss.NewStyle().Faint(true)
	accent := lipgloss.NewStyle().Foreground(lipgloss.Color("6"))
	var b strings.Builder
	if pos > 0 {
		b.WriteString(muted.Render(strings.Repeat("░", pos)))
	}
	b.WriteString(accent.Render("▒▓▓▒"))
	if tail := width - pos - win; tail > 0 {
		b.WriteString(muted.Render(strings.Repeat("░", tail)))
	}
	return b.String()
}

type animateConfig struct {
	frameInterval time.Duration
	rowRevealMin  time.Duration
	rowRevealMax  time.Duration
	perRowPace    time.Duration
	totalFrames   int
	totalStep     time.Duration
	inPlaceTotal  bool
	enableStyling bool
}

func defaultAnimateConfig(w io.Writer) animateConfig {
	tty := false
	if f, ok := w.(*os.File); ok {
		tty = isatty.IsTerminal(f.Fd())
	}
	return animateConfig{
		frameInterval: cliFrameInterval,
		rowRevealMin:  cliRowRevealMin,
		rowRevealMax:  cliRowRevealMax,
		perRowPace:    cliPerRowPace,
		totalFrames:   cliTotalRollFrames,
		totalStep:     cliTotalRollStep,
		inPlaceTotal:  tty,
		enableStyling: tty,
	}
}

// RenderAnimated writes the bill table smoothly to w: column widths are
// pre-computed across the whole bill so alignment never shifts, rows cascade
// in with an ease-out curve capped at ~550ms, and the grand total rolls up
// smoothly on the final line. Only intended for interactive table output;
// callers should keep Render for piped/scripted or machine-readable formats.
func RenderAnimated(ctx context.Context, w io.Writer, b *Bill, noHeader bool) error {
	return renderAnimated(ctx, w, b, noHeader, defaultAnimateConfig(w))
}

func renderAnimated(ctx context.Context, w io.Writer, b *Bill, noHeader bool, cfg animateConfig) error {
	var buf bytes.Buffer
	if err := renderTable(&buf, b, noHeader); err != nil {
		return err
	}
	rawLines := strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n")
	if len(rawLines) == 0 {
		return nil
	}

	out := w
	if cfg.enableStyling {
		out = colorprofile.NewWriter(w, os.Environ())
	}
	headerStyle := lipgloss.NewStyle().Bold(true)
	totalStyle := lipgloss.NewStyle().Bold(true)
	rollStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("6")).Bold(true)

	idx := 0
	if !noHeader && idx < len(rawLines) {
		line := rawLines[idx]
		if cfg.enableStyling {
			line = headerStyle.Render(line)
		}
		if _, err := fmt.Fprintln(out, line); err != nil {
			return err
		}
		idx++
	}

	// Everything except the last line (TOTAL) is a data row.
	var dataLines []string
	var totalLine string
	if idx < len(rawLines) {
		dataLines = rawLines[idx : len(rawLines)-1]
		totalLine = rawLines[len(rawLines)-1]
	}

	if len(dataLines) > 0 {
		budget := time.Duration(len(dataLines)) * cfg.perRowPace
		if budget < cfg.rowRevealMin {
			budget = cfg.rowRevealMin
		}
		if budget > cfg.rowRevealMax {
			budget = cfg.rowRevealMax
		}
		frames := max(1, int(budget/max(time.Millisecond, cfg.frameInterval)))
		if frames > len(dataLines) {
			frames = len(dataLines)
		}
		stepDur := budget / time.Duration(frames)

		printed := 0
		for f := 1; f <= frames; f++ {
			if err := sleepCtx(ctx, stepDur); err != nil {
				return err
			}
			t := float64(f) / float64(frames)
			target := int(math.Round(easeOutCubic(t) * float64(len(dataLines))))
			if target <= printed {
				target = printed + 1
			}
			if f == frames || target > len(dataLines) {
				target = len(dataLines)
			}
			for ; printed < target; printed++ {
				if _, err := fmt.Fprintln(out, dataLines[printed]); err != nil {
					return err
				}
			}
			if printed >= len(dataLines) {
				break
			}
		}
	}

	if totalLine == "" {
		return nil
	}

	finalAmt := FormatAmount(b.Total, b.Currency)
	if cfg.inPlaceTotal && cfg.totalFrames > 1 && b.Total != 0 && strings.HasSuffix(totalLine, finalAmt) {
		prefix := strings.TrimSuffix(totalLine, finalAmt)
		wroteInPlace := false
		for f := 1; f < cfg.totalFrames; f++ {
			if err := sleepCtx(ctx, cfg.totalStep); err != nil {
				if wroteInPlace {
					_, _ = fmt.Fprintln(out)
				}
				return err
			}
			t := float64(f) / float64(cfg.totalFrames)
			amt := FormatAmount(b.Total*easeOutCubic(t), b.Currency)
			line := prefix + amt
			if cfg.enableStyling {
				line = rollStyle.Render(line)
			}
			if _, err := io.WriteString(w, "\r\x1b[2K"); err != nil {
				return err
			}
			if _, err := io.WriteString(out, line); err != nil {
				return err
			}
			wroteInPlace = true
		}
		if err := sleepCtx(ctx, cfg.totalStep); err != nil {
			if wroteInPlace {
				_, _ = fmt.Fprintln(out)
			}
			return err
		}
		finalOut := totalLine
		if cfg.enableStyling {
			finalOut = totalStyle.Render(finalOut)
		}
		if _, err := io.WriteString(w, "\r\x1b[2K"); err != nil {
			return err
		}
		_, err := fmt.Fprintln(out, finalOut)
		return err
	}

	finalOut := totalLine
	if cfg.enableStyling {
		finalOut = totalStyle.Render(finalOut)
	}
	_, err := fmt.Fprintln(out, finalOut)
	return err
}

func easeOutCubic(t float64) float64 {
	if t <= 0 {
		return 0
	}
	if t >= 1 {
		return 1
	}
	u := 1 - t
	return 1 - u*u*u
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
