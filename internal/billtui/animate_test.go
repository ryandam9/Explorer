package billtui

import (
	"math"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/ryandam9/aws_explorer/internal/billing"
)

func TestEasingAndRowProgressBounds(t *testing.T) {
	if got := easeOutCubic(0); got != 0 {
		t.Errorf("easeOutCubic(0) = %v, want 0", got)
	}
	if got := easeOutCubic(1); got != 1 {
		t.Errorf("easeOutCubic(1) = %v, want 1", got)
	}
	if got := easeOutCubic(0.5); got <= 0.5 || got >= 1 {
		t.Errorf("easeOutCubic(0.5) = %v, want in (0.5, 1)", got)
	}
	if got := easeOutQuart(0.5); got <= easeOutCubic(0.5) {
		t.Errorf("easeOutQuart(0.5) = %v should accelerate faster than easeOutCubic(0.5) = %v", got, easeOutCubic(0.5))
	}

	// Row 0 starts immediately; bottom row starts after stagger and finishes at t=1.
	if got := rowProgress(0, 10, 0.2); got <= 0 {
		t.Errorf("row 0 at t=0.2 should already be revealing, got %v", got)
	}
	if got := rowProgress(9, 10, 0.2); got != 0 {
		t.Errorf("last row at t=0.2 should still be waiting, got %v", got)
	}
	if got := rowProgress(9, 10, 1.0); math.Abs(got-1.0) > 1e-9 {
		t.Errorf("last row at t=1.0 = %v, want 1", got)
	}
	// Rows past the viewport report 1 so scrolling is never blocked.
	if got := rowProgress(25, 10, 0.1); got != 1 {
		t.Errorf("offscreen row progress = %v, want 1", got)
	}
}

func TestInitialFetchShowsShimmerThenRevealsSmoothly(t *testing.T) {
	start := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 6, 14, 0, 0, 0, 0, time.UTC)
	m := New(nil, nil, start, end, "June 2026 (month-to-date)", 5*time.Minute, "default")
	mm, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 24})
	m = mm.(Model)

	// While fetching before data arrives, the loading skeleton renders and
	// shimmer ticks advance cleanly.
	if !m.shimmer.active {
		t.Fatal("expected shimmer to be active during initial fetch")
	}
	loadingView := ansi.Strip(m.View().Content)
	if !strings.Contains(loadingView, "Fetching bill from Cost Explorer") {
		t.Errorf("loading view missing fetching banner:\n%s", loadingView)
	}
	step0 := m.shimmer.step
	mm, cmd := m.Update(shimmerTickMsg{id: m.shimmer.id})
	m = mm.(Model)
	if m.shimmer.step != step0+1 || cmd == nil {
		t.Fatalf("shimmer tick did not advance: step=%d cmd=%v", m.shimmer.step, cmd)
	}

	// Deliver the bill: shimmer stops and smooth reveal starts.
	bill := &billing.Bill{
		Start: start, End: end, Currency: "USD", Total: 100.0,
		Lines: []billing.Line{
			{Service: "Amazon EC2", UsageType: "BoxUsage:m6i.large", Quantity: 720, Unit: "Hrs", Amount: 60.0},
			{Service: "Amazon RDS", UsageType: "InstanceUsage", Quantity: 720, Unit: "Hrs", Amount: 30.0},
			{Service: "Amazon S3", UsageType: "TimedStorage", Quantity: 400, Unit: "GB-Mo", Amount: 10.0},
		},
	}
	mm, _ = m.Update(billMsg{bill: bill})
	m = mm.(Model)

	if m.shimmer.active {
		t.Error("shimmer should stop once bill arrives")
	}
	if !m.reveal.active() || m.reveal.kind != revealInitial {
		t.Fatalf("expected active initial reveal, got kind=%v active=%v", m.reveal.kind, m.reveal.active())
	}
	// On frame 1, displayed total is rolling up (strictly less than final $100).
	if got := m.displayTotal(); got <= 0 || got >= 100.0 {
		t.Errorf("frame 1 displayTotal = %v, want in (0, 100)", got)
	}
	// Underlying table rows are always complete and accurate immediately.
	if len(m.tbl.Rows()) != 3 || m.tbl.Rows()[0][5] != "$60.00" {
		t.Errorf("underlying table rows should stay intact during reveal: %+v", m.tbl.Rows())
	}

	// Stale animTick IDs must be ignored.
	frameBefore := m.reveal.frame
	mm, _ = m.Update(animTickMsg{id: m.reveal.id + 99, target: animTargetMain})
	m = mm.(Model)
	if m.reveal.frame != frameBefore {
		t.Error("stale animTickMsg advanced the reveal")
	}

	// Stepping to completion settles the total and stops ticking.
	prevTotal := m.displayTotal()
	for m.reveal.active() {
		mm, _ = m.Update(animTickMsg{id: m.reveal.id, target: animTargetMain})
		m = mm.(Model)
		cur := m.displayTotal()
		if cur < prevTotal {
			t.Fatalf("displayTotal moved backwards: %v -> %v", prevTotal, cur)
		}
		prevTotal = cur
	}
	if got := m.displayTotal(); got != 100.0 {
		t.Errorf("settled displayTotal = %v, want 100.0", got)
	}
	settledView := ansi.Strip(m.View().Content)
	if !strings.Contains(settledView, "$100.00") || !strings.Contains(settledView, "Amazon EC2") {
		t.Errorf("settled view missing final data:\n%s", settledView)
	}
}

func TestRefreshAnimatesChangedTotalAndRows(t *testing.T) {
	m := billModel(t,
		line("Amazon EC2", "BoxUsage", 10.0),
		line("Amazon S3", "Storage", 2.0),
	)
	m.bill.Total = 12.0

	next := &billing.Bill{
		Start: m.start, End: m.end, Currency: "USD", Total: 20.0,
		Lines: []billing.Line{
			line("Amazon EC2", "BoxUsage", 18.0),
			line("Amazon S3", "Storage", 2.0),
		},
	}
	mm, _ := m.Update(billMsg{bill: next})
	m = mm.(Model)

	if !m.reveal.active() || m.reveal.kind != revealRefresh {
		t.Fatalf("expected refresh reveal, got kind=%v active=%v", m.reveal.kind, m.reveal.active())
	}
	// Total smoothly interpolates from 12 toward 20 (never drops back to 0).
	if got := m.displayTotal(); got <= 12.0 || got >= 20.0 {
		t.Errorf("refresh frame 1 displayTotal = %v, want in (12, 20)", got)
	}
	// Unchanged S3 row stays untouched on refresh.
	if got := ansi.Strip(m.formatRevealCell(1, 5, 12, "$2.00")); got != "$2.00" {
		t.Errorf("unchanged row cell = %q, want $2.00", got)
	}
	// Changed EC2 row interpolates between $10.00 and $18.00.
	if got := ansi.Strip(m.formatRevealCell(0, 5, 12, "$18.00")); got == "$18.00" || got == "$0.00" {
		t.Errorf("changed row cell on frame 1 = %q, want intermediate value between $10 and $18", got)
	}
}

func TestReducedMotionSkipsAnimations(t *testing.T) {
	start := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 6, 14, 0, 0, 0, 0, time.UTC)
	m := New(nil, nil, start, end, "June 2026", 5*time.Minute, "default", WithReducedMotion(true))
	mm, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 24})
	m = mm.(Model)

	if m.shimmer.active {
		t.Error("shimmer should stay inactive under reduced motion")
	}

	bill := &billing.Bill{
		Start: start, End: end, Currency: "USD", Total: 42.0,
		Lines: []billing.Line{line("Amazon EC2", "BoxUsage", 42.0)},
	}
	mm, _ = m.Update(billMsg{bill: bill})
	m = mm.(Model)

	if m.reveal.active() {
		t.Error("reveal should not activate under reduced motion")
	}
	if got := m.displayTotal(); got != 42.0 {
		t.Errorf("displayTotal under reduced motion = %v, want 42.0 immediately", got)
	}
}

func TestUserNavigationSnapsActiveReveal(t *testing.T) {
	m := billModel(t,
		line("Amazon EC2", "BoxUsage", 10.0),
		line("Amazon S3", "Storage", 5.0),
	)
	mm, _ := m.Update(key("T"))
	m = mm.(Model)
	if !m.reveal.active() {
		t.Fatal("expected switch reveal after toggling summary")
	}
	// Moving the cursor snaps the reveal immediately so navigation is never delayed.
	mm, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	m = mm.(Model)
	if m.reveal.active() {
		t.Error("cursor navigation should snap active reveal")
	}
}

func TestResourcesOverlayRevealsSmoothly(t *testing.T) {
	m := billModel(t, line("Amazon EC2", "BoxUsage", 10.0))
	mm, _ := m.Update(key("x"))
	m = mm.(Model)
	if !m.resFetching || !m.shimmer.active {
		t.Fatalf("expected resFetching & shimmer active, got fetching=%v shimmer=%v", m.resFetching, m.shimmer.active)
	}

	rows := []billing.ResourceCost{
		{Resource: "i-001", Quantity: 24, Unit: "Hrs", Amount: 6.0},
		{Resource: "i-002", Quantity: 12, Unit: "Hrs", Amount: 4.0},
	}
	mm, cmd := m.Update(resourcesMsg{service: "Amazon EC2", rows: rows, start: m.start})
	m = mm.(Model)
	if !m.resReveal.active() || cmd == nil {
		t.Fatal("expected resource reveal animation to start on resourcesMsg")
	}
	for m.resReveal.active() {
		mm, _ = m.Update(animTickMsg{id: m.resReveal.id, target: animTargetResources})
		m = mm.(Model)
	}
	got := ansi.Strip(m.resourcesOverlay())
	if !strings.Contains(got, "$10.00") || !strings.Contains(got, "i-001") {
		t.Errorf("settled resource overlay missing final data:\n%s", got)
	}
}
