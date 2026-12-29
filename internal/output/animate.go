package output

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

var cliSpinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

const (
	cliProgressTick = 55 * time.Millisecond
	cliRevealTick   = 18 * time.Millisecond
	cliRevealMin    = 100 * time.Millisecond
	cliRevealMax    = 480 * time.Millisecond
	cliRevealPerRow = 22 * time.Millisecond
)

// StartProgress renders a smooth animated spinner and glowing beam on w (when
// w is a TTY and reduced is false) while a CLI fetch/scan is running. Call the
// returned stop function before writing output so the goroutine exits cleanly
// and erases its line. Safe to call stop more than once.
func StartProgress(w io.Writer, label string, reduced bool) (stop func()) {
	tty := false
	if f, ok := w.(*os.File); ok {
		tty = isatty.IsTerminal(f.Fd())
	}
	if reduced || !tty {
		return func() {}
	}
	return startProgress(w, label, cliProgressTick)
}

func startProgress(w io.Writer, label string, interval time.Duration) (stop func()) {
	out := colorprofile.NewWriter(w, os.Environ())
	quit := make(chan struct{})
	done := make(chan struct{})

	renderFrame := func(step int) {
		frame := cliSpinnerFrames[step%len(cliSpinnerFrames)]
		bar := cliBeam(16, step)
		spin := lipgloss.NewStyle().Foreground(lipgloss.Color("6")).Render(frame)
		text := lipgloss.NewStyle().Faint(true).Render(label)
		_, _ = io.WriteString(w, "\r\x1b[2K")
		fmt.Fprintf(out, "%s %s  %s", spin, text, bar)
	}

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

func cliBeam(w, step int) string {
	center := (0.5 - 0.5*math.Cos(float64(step)*0.22)) * float64(max(1, w-1))
	const sigma = 2.0
	faint := lipgloss.NewStyle().Faint(true)
	accent := lipgloss.NewStyle().Foreground(lipgloss.Color("6"))
	bright := lipgloss.NewStyle().Foreground(lipgloss.Color("14")).Bold(true)

	var b strings.Builder
	for i := 0; i < w; i++ {
		d := float64(i) - center
		g := math.Exp(-(d * d) / (2 * sigma * sigma))
		switch {
		case g < 0.15:
			b.WriteString(faint.Render("─"))
		case g < 0.65:
			b.WriteString(accent.Render("━"))
		default:
			b.WriteString(bright.Render("━"))
		}
	}
	return b.String()
}

// RenderAnimatedTable runs render into w. When format is "table", w is an
// interactive TTY, and reduced is false, rows cascade onto stdout smoothly
// with an ease-out curve (capped at ~480ms so large tables stay snappy) while
// preserving exact pre-computed column alignment. Non-table formats, piped
// output, and reduced-motion runs bypass animation completely.
func RenderAnimatedTable(ctx context.Context, w io.Writer, format string, noHeader, reduced bool, render func(io.Writer) error) error {
	if !strings.EqualFold(format, "table") || reduced {
		return render(w)
	}
	f, ok := w.(*os.File)
	if !ok || !isatty.IsTerminal(f.Fd()) {
		return render(w)
	}
	return renderAnimatedTable(ctx, w, noHeader, true, cliRevealTick, cliRevealMin, cliRevealMax, cliRevealPerRow, render)
}

func renderAnimatedTable(ctx context.Context, w io.Writer, noHeader, styleHeader bool, tick, minDur, maxDur, perRow time.Duration, render func(io.Writer) error) error {
	var buf bytes.Buffer
	if err := render(&buf); err != nil {
		return err
	}
	raw := buf.String()
	if raw == "" {
		return nil
	}
	lines := strings.Split(strings.TrimSuffix(raw, "\n"), "\n")
	if len(lines) <= 1 {
		_, err := io.WriteString(w, raw)
		return err
	}

	out := w
	if styleHeader {
		out = colorprofile.NewWriter(w, os.Environ())
	}
	idx := 0
	if !noHeader {
		hdr := lines[0]
		if styleHeader {
			hdr = lipgloss.NewStyle().Bold(true).Render(hdr)
		}
		if _, err := fmt.Fprintln(out, hdr); err != nil {
			return err
		}
		idx = 1
	}

	body := lines[idx:]
	if len(body) == 0 {
		return nil
	}

	budget := time.Duration(len(body)) * perRow
	if budget < minDur {
		budget = minDur
	}
	if budget > maxDur {
		budget = maxDur
	}
	frames := max(1, int(budget/max(time.Millisecond, tick)))
	if frames > len(body) {
		frames = len(body)
	}
	stepDur := budget / time.Duration(frames)

	printed := 0
	for frame := 1; frame <= frames; frame++ {
		if err := sleepContext(ctx, stepDur); err != nil {
			return err
		}
		t := float64(frame) / float64(frames)
		u := 1 - t
		eased := 1 - u*u*u
		target := int(math.Round(eased * float64(len(body))))
		if target <= printed {
			target = printed + 1
		}
		if frame == frames || target > len(body) {
			target = len(body)
		}
		for ; printed < target; printed++ {
			if _, err := fmt.Fprintln(out, body[printed]); err != nil {
				return err
			}
		}
		if printed >= len(body) {
			break
		}
	}
	return nil
}

func sleepContext(ctx context.Context, d time.Duration) error {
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
