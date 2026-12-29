package billtui

import (
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/ryandam9/aws_explorer/internal/billing"
	"github.com/ryandam9/aws_explorer/internal/uitest"
)

// TestRenderSizes checks the bill TUI across terminal sizes in its loading,
// revealing, settled detail, and summary states so layout/border regressions
// are caught before they clip the status bar (CLAUDE.md §9).
func TestRenderSizes(t *testing.T) {
	start := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 6, 14, 0, 0, 0, 0, time.UTC)
	sampleBill := &billing.Bill{
		Start: start, End: end, Currency: "USD", Estimated: true, Total: 12.75,
		Lines: []billing.Line{
			{Service: "Amazon EC2", UsageType: "EBS:VolumeUsage.gp3", Quantity: 100, Unit: "GB-Mo", Amount: 8.0},
			{Service: "Amazon EC2", UsageType: "BoxUsage:t3.micro", Quantity: 744, Unit: "Hrs", Amount: 4.5},
			{Service: "Amazon S3", UsageType: "TimedStorage-ByteHrs", Quantity: 10, Unit: "GB-Mo", Amount: 0.25},
			{Service: "AWS Lambda", UsageType: "Requests", Quantity: 500, Unit: "Requests", Amount: 0},
		},
	}

	t.Run("loading skeleton", func(t *testing.T) {
		uitest.SweepSizes(t, uitest.Sweep{
			Render: func(w, h int) string {
				m := New(nil, nil, start, end, "June 2026 (month-to-date)", 5*time.Minute, "default")
				mm, _ := m.Update(tea.WindowSizeMsg{Width: w, Height: h})
				return mm.(Model).View().Content
			},
			StatusBar: "quit",
		})
	})

	t.Run("mid reveal", func(t *testing.T) {
		uitest.SweepSizes(t, uitest.Sweep{
			Render: func(w, h int) string {
				m := New(nil, nil, start, end, "June 2026 (month-to-date)", 5*time.Minute, "default")
				mm, _ := m.Update(tea.WindowSizeMsg{Width: w, Height: h})
				mm, _ = mm.(Model).Update(billMsg{bill: sampleBill})
				return mm.(Model).View().Content
			},
			StatusBar: "quit",
		})
	})

	t.Run("settled detail", func(t *testing.T) {
		uitest.SweepSizes(t, uitest.Sweep{
			Render: func(w, h int) string {
				m := New(nil, nil, start, end, "June 2026 (month-to-date)", 5*time.Minute, "default", WithReducedMotion(true))
				mm, _ := m.Update(tea.WindowSizeMsg{Width: w, Height: h})
				mm, _ = mm.(Model).Update(billMsg{bill: sampleBill})
				return mm.(Model).View().Content
			},
			StatusBar: "quit",
		})
	})

	t.Run("summary view", func(t *testing.T) {
		uitest.SweepSizes(t, uitest.Sweep{
			Render: func(w, h int) string {
				m := New(nil, nil, start, end, "June 2026 (month-to-date)", 5*time.Minute, "default", WithReducedMotion(true))
				mm, _ := m.Update(tea.WindowSizeMsg{Width: w, Height: h})
				mm, _ = mm.(Model).Update(billMsg{bill: sampleBill})
				mm, _ = mm.(Model).Update(key("T"))
				return mm.(Model).View().Content
			},
			StatusBar: "quit",
		})
	})
}
