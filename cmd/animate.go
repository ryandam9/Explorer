package cmd

import (
	"context"
	"errors"
	"io"
	"os"
	"os/signal"

	"github.com/ryandam9/aws_explorer/internal/output"
	"github.com/ryandam9/aws_explorer/internal/ui"
)

func cliReducedMotion() bool {
	if AppConfig != nil {
		if AppConfig.UI.ReducedMotion {
			return true
		}
		if AppConfig.UI.Animation == string(ui.AnimOff) {
			return true
		}
	}
	return ui.ReducedMotionEnabled() || ui.ActiveAnimationStyle() == ui.AnimOff
}

// renderCLITable smoothly reveals interactive TTY table output with an
// ease-out row cascade; piped output, machine-readable formats (json, ndjson,
// csv, sarif, …), and reduced-motion runs pass straight through untouched.
func renderCLITable(ctx context.Context, format string, noHeader bool, render func(io.Writer) error) error {
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = signal.NotifyContext(context.Background(), os.Interrupt)
		defer cancel()
	}
	err := output.RenderAnimatedTable(ctx, os.Stdout, format, noHeader, cliReducedMotion(), render)
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}
