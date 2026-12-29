package output

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

type safeBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *safeBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *safeBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestStartProgressDrawsAndClears(t *testing.T) {
	var buf safeBuf
	stop := startProgress(&buf, "Scanning quotas", 5*time.Millisecond)
	time.Sleep(18 * time.Millisecond)
	stop()
	stop() // idempotent

	out := buf.String()
	if !strings.Contains(out, "Scanning quotas") {
		t.Errorf("missing progress label: %q", out)
	}
	if !strings.HasSuffix(out, "\r\x1b[2K") {
		t.Errorf("progress did not clear line on stop: %q", out)
	}
}

func TestRenderAnimatedTablePreservesExactOutput(t *testing.T) {
	want := "SNO  NAME   STATE\n1    alpha  active\n2    beta   idle\n3    gamma  active\n"
	render := func(w io.Writer) error {
		_, err := io.WriteString(w, want)
		return err
	}

	var got bytes.Buffer
	if err := renderAnimatedTable(context.Background(), &got, false, false, time.Millisecond, 2*time.Millisecond, 4*time.Millisecond, time.Millisecond, render); err != nil {
		t.Fatal(err)
	}
	if got.String() != want {
		t.Errorf("got:\n%s\nwant:\n%s", got.String(), want)
	}

	// Non-table formats or non-TTY writers pass straight through without delay.
	var direct bytes.Buffer
	if err := RenderAnimatedTable(context.Background(), &direct, "json", false, false, render); err != nil {
		t.Fatal(err)
	}
	if direct.String() != want {
		t.Errorf("direct passthrough mismatch: %q", direct.String())
	}
}

func TestRenderAnimatedTableRespectsContextCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var buf bytes.Buffer
	err := renderAnimatedTable(ctx, &buf, false, false, 20*time.Millisecond, 50*time.Millisecond, 100*time.Millisecond, 20*time.Millisecond, func(w io.Writer) error {
		_, err := io.WriteString(w, "H\nrow1\nrow2\n")
		return err
	})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}
