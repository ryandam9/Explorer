package s3tui

import (
	"strings"
	"testing"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/ryandam9/aws_explorer/internal/config"
)

func interactionModel(w, h int) *Model {
	m := layoutModel(w, h)
	m.state, m.focus = stateObjectList, focusObjects
	m.findInput = textinput.New()
	m.prefixInput = textinput.New()
	m.bucketSearch = textinput.New()
	m.objectMapsAll = m.objectMaps
	m.objCount = len(m.objectMaps)
	m.Update(tea.WindowSizeMsg{Width: w, Height: h})
	return m
}

func press(m *Model, c rune) { m.Update(tea.KeyPressMsg{Code: c, Text: string(c)}) }
func ctrl(m *Model, c rune)  { m.Update(tea.KeyPressMsg{Code: c, Mod: tea.ModCtrl}) }

func TestInlineJumpAndCommands(t *testing.T) {
	m := interactionModel(80, 24)
	press(m, ':')
	m.Update(tea.PasteMsg{Content: "key-72"})
	if v := ansi.Strip(m.viewString()); !strings.Contains(v, "key-72") || !strings.Contains(v, "Jump") || m.objectTable.Cursor() != 72 {
		t.Fatal(v)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if m.objectTable.Cursor() != 0 {
		t.Fatal("Escape lost starting row")
	}
	ctrl(m, 'k')
	m.Update(tea.PasteMsg{Content: "layout"})
	if v := ansi.Strip(m.viewString()); !strings.Contains(v, "Cycle layout") {
		t.Fatal(v)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.layout != "compact" || m.palette != nil {
		t.Fatal("layout action failed")
	}
}

func TestListingContinuity(t *testing.T) {
	m := interactionModel(120, 36)
	m.objectTable.SetCursor(34)
	press(m, 'r')
	id := m.listingID
	if v := ansi.Strip(m.viewString()); !strings.Contains(v, "key-34") || !strings.Contains(v, "Refreshing") {
		t.Fatal(v)
	}
	m.Update(listingResult{id - 1, objectsLoadedMsg{}})
	if !m.loading || len(m.objectMaps) != 80 {
		t.Fatal("accepted stale listing")
	}
	next := "token"
	m.Update(listingResult{id, objectsLoadedMsg{maps: m.objectMapsAll, count: 80, nextToken: &next}})
	if m.currentName() != "key-34" {
		t.Fatal("refresh lost selection")
	}
	press(m, 'L')
	if v := ansi.Strip(m.viewString()); !strings.Contains(v, "key-34") || !strings.Contains(v, "Loading more") {
		t.Fatal(v)
	}
	m.Update(objectsLoadedMsg{appended: true, maps: []map[string]string{dirRow("a/")}})
	if m.currentName() != "key-34" {
		t.Fatal("append lost selection")
	}
}

func TestFolderHistory(t *testing.T) {
	m := interactionModel(120, 36)
	m.objectMaps[2] = dirRow("summer/")
	m.objectTable.SetCursor(2)
	original := m.objectMaps
	press(m, '*')
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m.Update(objectsLoadedMsg{maps: []map[string]string{dirRow("..")}})
	ctrl(m, 'k')
	m.Update(tea.PasteMsg{Content: "favourite /"})
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.prefix != "" || !m.loading {
		t.Fatal("favourite did not navigate")
	}
	m.Update(objectsLoadedMsg{maps: original})
	if m.currentName() != "summer/" {
		t.Fatal("lost parent selection")
	}
}

func TestReducedMotionAndToastExpiry(t *testing.T) {
	m := interactionModel(160, 45)
	m.cfg = &config.Config{}
	m.cfg.UI.ReducedMotion = true
	press(m, '*')
	first := m.toastID
	press(m, '*')
	m.Update(dismissToast(first))
	if m.motion.Frame != 0 || m.toast != "Removed favourite" {
		t.Fatal("motion or stale timer")
	}
	m.Update(dismissToast(m.toastID))
	if m.toast != "" {
		t.Fatal("toast did not expire")
	}
	m.downloading = true
	m.downloadSince = time.Now().Add(-5 * time.Second)
	m.downloadState = &DownloadProgress{}
	m.downloadState.SetTotal(100)
	_, _ = m.downloadState.Write(make([]byte, 50))
	if v := ansi.Strip(m.viewString()); !strings.Contains(v, "50%") || !strings.Contains(v, "ETA") {
		t.Fatal(v)
	}
}

func TestQueueCapturesSourceAndRejectsDuplicates(t *testing.T) {
	m := interactionModel(120, 36)
	m.bucket = "first"
	press(m, 'D')
	first := m.downloadState
	press(m, 'D')
	if len(m.downloadQueue) != 0 {
		t.Fatal("duplicate accepted")
	}
	m.objectTable.SetCursor(1)
	press(m, 'D')
	press(m, 'D')
	if len(m.downloadQueue) != 1 {
		t.Fatal("expected one queued file")
	}
	m.bucket = "second"
	m.Update(downloadDoneMsg{path: "first.txt"})
	if !m.downloading || m.downloadBucket != "first" || m.downloadKey != "key-1" || first == m.downloadState {
		t.Fatal("queued transfer changed source")
	}
	m.Update(downloadDoneMsg{path: "second.txt"})
	if m.downloading || len(m.downloadQueue) != 0 {
		t.Fatal("queue did not drain")
	}
}

func TestLayoutModes(t *testing.T) {
	for _, size := range [][2]int{{80, 24}, {120, 36}, {160, 36}, {180, 48}} {
		m := interactionModel(size[0], size[1])
		for _, mode := range []string{"compact", "standard", "wide", "focus", "auto"} {
			ctrl(m, 'l')
			if m.layout != mode {
				t.Fatalf("got %s want %s", m.layout, mode)
			}
			v := ansi.Strip(m.viewString())
			lines := strings.Split(v, "\n")
			if len(lines) != size[1] || !strings.Contains(lines[len(lines)-1], "help") || !strings.Contains(v, "key-0") {
				t.Fatal(v)
			}
			if mode == "focus" && strings.Contains(v, "S3 TUI") {
				t.Fatal("focus header")
			}
			if m.wide() && !strings.Contains(v, "TAGS & METADATA") {
				t.Fatal(v)
			}
		}
	}
}

func TestBucketSearchKeepsRowsAndFocus(t *testing.T) {
	m := interactionModel(120, 36)
	m.state, m.focus = stateBucketList, focusBuckets
	m.bucketTable.SetCursor(6)
	if v := ansi.Strip(m.viewString()); !strings.Contains(v, "Creation Date") {
		t.Fatal(v)
	}
	press(m, '/')
	m.Update(tea.PasteMsg{Content: "bucket-72"})
	if v := ansi.Strip(m.viewString()); !strings.Contains(v, "bucket-72") || len(m.bucketTable.Rows()) != 1 {
		t.Fatal(v)
	}
	press(m, 'z')
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !m.inBucketSearch {
		t.Fatal("empty result dismissed search")
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if len(m.bucketTable.Rows()) != 80 || m.bucketTable.Cursor() != 6 || m.focus != focusBuckets {
		t.Fatal("lost bucket selection")
	}
}

func TestInspectorPagesAndRefresh(t *testing.T) {
	m := interactionModel(160, 36)
	m.objectDetailsCache = map[string]*ObjectDetails{"key-0": {Tags: map[string]string{"z": "last", "a": "first"}, LegalHold: "ON"}}
	m.syncSelectionDetails()
	_, page := m.metadataPage(m.detailWidth() - 2)
	if !strings.Contains(page, "first") || strings.Index(page, "first") > strings.Index(page, "last") {
		t.Fatal(page)
	}
	press(m, ']')
	if v := ansi.Strip(m.viewString()); !strings.Contains(v, "Legal hold") {
		t.Fatal(v)
	}
	press(m, '[')
	if m.metaPage != 0 {
		t.Fatal("page back failed")
	}
	press(m, 'r')
	m.Update(objectsLoadedMsg{maps: []map[string]string{{"name": "key-0", "type": "FILE", "etag": "changed"}}})
	if !m.changed["key-0"] || m.selectedDetails != nil {
		t.Fatal("stale metadata after refresh")
	}
	m.Update(clearChanged(m.listingID))
	if m.changed != nil {
		t.Fatal("refresh marker did not expire")
	}
}

func TestEmptyFilteredWindowCanLoadMore(t *testing.T) {
	m := interactionModel(80, 24)
	next := "next"
	m.modSince = time.Now()
	m.modSinceLabel = "1h"
	m.Update(objectsLoadedMsg{nextToken: &next, maps: []map[string]string{{"name": "old", "type": "FILE", "last_modified_iso": "2001-01-01T00:00:00Z"}}})
	if v := ansi.Strip(m.viewString()); !strings.Contains(v, "No matching files") || !strings.Contains(v, "press L") {
		t.Fatal(v)
	}
}
