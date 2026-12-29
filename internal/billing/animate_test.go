package billing

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestStartProgressDrawsAndClearsCleanly(t *testing.T) {
	var buf lockedBuffer
	stop := startProgress(&buf, "Fetching the bill for June 2026", 5*time.Millisecond)
	time.Sleep(20 * time.Millisecond)
	stop()
	// Calling stop a second time must be a safe no-op.
	stop()

	out := buf.String()
	if !strings.Contains(out, "Fetching the bill for June 2026") {
		t.Errorf("progress output missing label: %q", out)
	}
	if !strings.HasSuffix(out, "\r\x1b[2K") {
		t.Errorf("progress output did not erase its line on stop: %q", out)
	}
}

func TestRenderAnimatedMatchesRenderOutput(t *testing.T) {
	bill := &Bill{
		Start:     time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC),
		End:       time.Date(2026, 6, 13, 0, 0, 0, 0, time.UTC),
		Currency:  "USD",
		Estimated: true,
		Lines: []Line{
			{Service: "Amazon EC2", UsageType: "EBS:VolumeUsage.gp3", Quantity: 100, Unit: "GB-Mo", Amount: 8.0},
			{Service: "Amazon EC2", UsageType: "BoxUsage:t3.micro", Quantity: 744, Unit: "Hrs", Amount: 1.5},
			{Service: "Amazon S3", UsageType: "TimedStorage-ByteHrs", Quantity: 10, Unit: "GB-Mo", Amount: 0.25},
		},
		Total: 9.75,
	}

	var plain bytes.Buffer
	if err := Render(&plain, bill, "table", false); err != nil {
		t.Fatal(err)
	}

	var anim bytes.Buffer
	cfg := animateConfig{
		frameInterval: time.Millisecond,
		rowRevealMin:  2 * time.Millisecond,
		rowRevealMax:  5 * time.Millisecond,
		perRowPace:    time.Millisecond,
		totalFrames:   4,
		totalStep:     time.Millisecond,
		inPlaceTotal:  false,
		enableStyling: false,
	}
	if err := renderAnimated(context.Background(), &anim, bill, false, cfg); err != nil {
		t.Fatal(err)
	}

	if anim.String() != plain.String() {
		t.Errorf("animated table output differs from Render:\ngot:\n%s\nwant:\n%s", anim.String(), plain.String())
	}
}

func TestRenderAnimatedInPlaceTotalRollsUpToExactFinalLine(t *testing.T) {
	bill := &Bill{
		Start:    time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC),
		End:      time.Date(2026, 6, 13, 0, 0, 0, 0, time.UTC),
		Currency: "USD",
		Lines:    []Line{{Service: "Amazon EC2", UsageType: "BoxUsage", Quantity: 10, Unit: "Hrs", Amount: 50.0}},
		Total:    50.0,
	}

	var buf bytes.Buffer
	cfg := animateConfig{
		frameInterval: time.Millisecond,
		rowRevealMin:  time.Millisecond,
		rowRevealMax:  2 * time.Millisecond,
		perRowPace:    time.Millisecond,
		totalFrames:   4,
		totalStep:     time.Millisecond,
		inPlaceTotal:  true,
		enableStyling: false,
	}
	if err := renderAnimated(context.Background(), &buf, bill, false, cfg); err != nil {
		t.Fatal(err)
	}

	out := buf.String()
	// Multiple carriage returns show intermediate roll-up frames before the final total.
	if n := strings.Count(out, "\r\x1b[2K"); n != 4 {
		t.Errorf("got %d in-place total frames, want 4", n)
	}
	if !strings.HasSuffix(out, "$50.00\n") {
		t.Errorf("final line should end with exact total $50.00, got %q", out)
	}
}

func TestRenderAnimatedRespectsContextCancel(t *testing.T) {
	bill := &Bill{
		Start:    time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC),
		End:      time.Date(2026, 6, 13, 0, 0, 0, 0, time.UTC),
		Currency: "USD",
		Lines: []Line{
			{Service: "Amazon EC2", UsageType: "A", Quantity: 1, Unit: "Hrs", Amount: 1},
			{Service: "Amazon S3", UsageType: "B", Quantity: 1, Unit: "GB", Amount: 2},
		},
		Total: 3,
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	var buf bytes.Buffer
	err := renderAnimated(ctx, &buf, bill, false, animateConfig{
		frameInterval: 50 * time.Millisecond,
		rowRevealMin:  100 * time.Millisecond,
		rowRevealMax:  200 * time.Millisecond,
		perRowPace:    50 * time.Millisecond,
	})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}
