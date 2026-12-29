package s3tui

import (
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/ryandam9/aws_explorer/internal/uitest"
)

// TestRenderSizes renders the screen at many terminal sizes and checks that
// it never panics, always fits the terminal, and keeps the status bar as the
// last line (see internal/uitest).
func TestRenderSizes(t *testing.T) {
	t.Run("object list settled", func(t *testing.T) {
		uitest.SweepSizes(t, uitest.Sweep{
			Render: func(w, h int) string {
				m := newObjectListModel()
				m.Update(tea.WindowSizeMsg{Width: w, Height: h})
				return m.View().Content
			},
			StatusBar: "help",
		})
	})

	t.Run("object list loading shimmer", func(t *testing.T) {
		uitest.SweepSizes(t, uitest.Sweep{
			Render: func(w, h int) string {
				m := newObjectListModel()
				m.objectMaps = nil
				m.objectMapsAll = nil
				m.objectTable.SetRows(nil)
				m.loading = true
				m.loadingSince = time.Now()
				m.Update(tea.WindowSizeMsg{Width: w, Height: h})
				return m.View().Content
			},
			StatusBar: "quit",
		})
	})

	t.Run("object list mid reveal", func(t *testing.T) {
		uitest.SweepSizes(t, uitest.Sweep{
			Render: func(w, h int) string {
				m := newObjectListModel()
				m.Update(tea.WindowSizeMsg{Width: w, Height: h})
				m.queueTableReveal("objects", 0)
				m.flushTableReveal()
				return m.View().Content
			},
			StatusBar: "help",
		})
	})
}
