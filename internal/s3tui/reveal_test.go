package s3tui

import (
	"strings"
	"testing"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/aws/aws-sdk-go-v2/aws"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/charmbracelet/x/ansi"

	"github.com/ryandam9/aws_explorer/internal/config"
	"github.com/ryandam9/aws_explorer/internal/ui"
)

func TestBucketLoadingShimmerAndReveal(t *testing.T) {
	m := &Model{
		state:             stateBucketList,
		focus:             focusBuckets,
		loading:           true,
		bucketRegionCache: map[string]string{},
		findInput:         textinput.New(),
		prefixInput:       textinput.New(),
		bucketSearch:      textinput.New(),
	}
	m.initBucketTable()
	m.initObjectTable()
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 32})

	if !m.shimmer.Active {
		t.Fatal("expected shimmer to activate while bucket list is loading")
	}
	loadingView := ansi.Strip(m.viewString())
	if !strings.Contains(loadingView, "Listing buckets") || !strings.Contains(loadingView, "loading") {
		t.Errorf("loading view missing shimmer panel:\n%s", loadingView)
	}

	now := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	m.Update(bucketsScannedMsg{buckets: []s3types.Bucket{
		{Name: aws.String("alpha-bucket"), BucketRegion: aws.String("us-east-1"), CreationDate: &now},
		{Name: aws.String("beta-bucket"), BucketRegion: aws.String("us-west-2"), CreationDate: &now},
		{Name: aws.String("gamma-bucket"), BucketRegion: aws.String("eu-west-1"), CreationDate: &now},
	}})

	if m.shimmer.Active {
		t.Error("shimmer should stop once buckets arrive")
	}
	if !m.tableReveal.ActiveFor("buckets") {
		t.Fatal("expected active bucket table reveal after bucketsScannedMsg")
	}
	// Cursor row stays readable immediately; underlying rows are complete.
	if len(m.bucketTable.Rows()) != 3 {
		t.Fatalf("got %d bucket rows, want 3", len(m.bucketTable.Rows()))
	}
	if v := ansi.Strip(m.viewString()); !strings.Contains(v, "alpha-bucket") {
		t.Errorf("cursor row should be readable on frame 1:\n%s", v)
	}

	// Navigating snaps the reveal immediately.
	m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	if m.tableReveal.Active() {
		t.Error("cursor navigation should snap active reveal")
	}
}

func TestObjectRevealLoadMoreAndRefreshBehavior(t *testing.T) {
	m := interactionModel(120, 36)

	// Fresh folder load starts a full reveal from row 0.
	m.loading = true
	m.refreshing = false
	m.appending = false
	m.Update(objectsLoadedMsg{
		count: 3,
		maps: []map[string]string{
			{"name": "a.txt", "type": "FILE", "size": "10 B"},
			{"name": "b.txt", "type": "FILE", "size": "20 B"},
			{"name": "c.txt", "type": "FILE", "size": "30 B"},
		},
	})
	if !m.tableReveal.ActiveFor("objects") {
		t.Fatal("fresh object listing should start reveal")
	}
	if m.tableReveal.RowProgress(2) != 0 {
		t.Errorf("last row on frame 1 should still be waiting, got %v", m.tableReveal.RowProgress(2))
	}

	// Snap, then simulate "L" load more: existing rows stay immediately revealed,
	// only newly appended rows animate.
	m.tableReveal.Stop()
	m.loading = true
	m.appending = true
	m.Update(objectsLoadedMsg{
		appended: true,
		count:    2,
		maps: []map[string]string{
			{"name": "d.txt", "type": "FILE", "size": "40 B"},
			{"name": "e.txt", "type": "FILE", "size": "50 B"},
		},
	})
	if !m.tableReveal.ActiveFor("objects") {
		t.Fatal("appended object rows should start partial reveal")
	}
	if m.tableReveal.RowProgress(0) != 1 || m.tableReveal.RowProgress(2) != 1 {
		t.Error("already-loaded rows should stay revealed on Load More")
	}

	// Refresh ("r") keeps existing rows steady (markChanges handles highlights).
	m.tableReveal.Stop()
	m.loading = true
	m.refreshing = true
	m.Update(objectsLoadedMsg{
		count: 3,
		maps: []map[string]string{
			{"name": "a.txt", "type": "FILE", "size": "10 B"},
			{"name": "b.txt", "type": "FILE", "size": "20 B"},
			{"name": "c.txt", "type": "FILE", "size": "30 B"},
		},
	})
	if m.tableReveal.Active() {
		t.Error("refresh should keep rows steady instead of re-hiding them")
	}
}

func TestCSVAndArchiveRevealAndReducedMotion(t *testing.T) {
	m := interactionModel(120, 36)
	m.showCSV = true
	m.previewKey = "report.csv"
	m.previewLoading = true
	m.Update(nil)
	if !m.shimmer.Active {
		t.Fatal("expected shimmer while CSV preview is loading")
	}
	if v := ansi.Strip(m.csvView()); !strings.Contains(v, "Loading CSV") || !strings.Contains(v, "loading") {
		t.Errorf("CSV loading view missing shimmer panel:\n%s", v)
	}

	m.Update(objectPreviewMsg{
		key:     "report.csv",
		content: "name,value\nalpha,1\nbeta,2\ngamma,3\n",
	})
	if m.shimmer.Active {
		t.Error("shimmer should stop after CSV loads")
	}
	if !m.tableReveal.ActiveFor("csv") {
		t.Fatal("CSV load should start table reveal")
	}

	// Archive load triggers reveal; reducedMotion disables it cleanly.
	m.showCSV = false
	m.showArchive = true
	m.archiveKey = "bundle.tar"
	m.archiveLoading = true
	m.Update(nil)
	if !m.shimmer.Active {
		t.Fatal("expected shimmer while archive is loading")
	}
	m.Update(archiveLoadedMsg{
		key: "bundle.tar",
		members: []archiveMember{
			{Name: "one.txt", Size: 10},
			{Name: "two.txt", Size: 20},
		},
	})
	if !m.tableReveal.ActiveFor("archive") {
		t.Fatal("archive load should start table reveal")
	}

	// Reduced motion skips shimmer and reveal completely.
	m.cfg = &config.Config{}
	m.cfg.UI.ReducedMotion = true
	m.tableReveal.Stop()
	m.loading = true
	m.Update(objectsLoadedMsg{
		count: 2,
		maps: []map[string]string{
			{"name": "x.txt", "type": "FILE"},
			{"name": "y.txt", "type": "FILE"},
		},
	})
	if m.tableReveal.Active() || m.shimmer.Active {
		t.Fatal("reduced motion should disable reveal and shimmer")
	}

	// Advancing a stale tick must be a no-op.
	m.Update(ui.TableRevealTick{})
	m.Update(ui.ShimmerTick{})

	// AnimationChangedMsg previews the new style immediately on the active table.
	m.cfg.UI.ReducedMotion = false
	m.showArchive = false
	m.state = stateObjectList
	origAnim := ui.AnimationStyleName()
	t.Cleanup(func() { ui.SetAnimationStyle(origAnim) })
	ui.SetAnimationStyle("beam")
	m.Update(ui.AnimationChangedMsg{Style: ui.AnimBeam})
	if !m.tableReveal.ActiveFor("objects") {
		t.Fatal("AnimationChangedMsg should immediately preview reveal on active object table")
	}
}
