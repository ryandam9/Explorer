package s3tui

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/ryandam9/aws_explorer/internal/config"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func testArchive(t *testing.T, data []byte) *Model {
	t.Helper()
	members, err := zipMembers(data)
	if err != nil {
		t.Fatal(err)
	}
	m := interactionModel(135, 36)
	m.downloadDir = t.TempDir()
	m.showArchive = true
	m.archiveKey = "bundle.zip"
	m.resetArchiveFilter()
	m.applyArchiveLoaded(archiveLoadedMsg{key: m.archiveKey, data: data, members: members})
	return m
}

// Run the non-spinner command from the asynchronous member-open path.
func openSelected(t *testing.T, m *Model) {
	t.Helper()
	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("no extraction command")
	}
	batch := cmd().(tea.BatchMsg)
	m.Update(batch[len(batch)-1]())
}

func TestLargeArchivePDF(t *testing.T) {
	b := fixture(t, "sample.pdf")
	i := bytes.Index(b, []byte("xref\n"))
	padding := bytes.Repeat([]byte("% padding\n"), 420000)
	pdf := append(bytes.Clone(b[:i]), padding...)
	pdf = append(pdf, bytes.Replace(b[i:], []byte(fmt.Sprintf("startxref\n%d", i)), []byte(fmt.Sprintf("startxref\n%d", i+len(padding))), 1)...)
	for _, name := range []string{"invoice.PDF", "invoice"} {
		m := testArchive(t, zipBytes(t, map[string]string{name: string(pdf)}))
		openSelected(t, m)
		if m.previewErr != nil || !strings.Contains(m.previewContent, "Hello from page one") {
			t.Fatalf("%s %v", name, m.previewErr)
		}
		if !strings.Contains(ansi.Strip(m.viewString()), "FILES") {
			t.Fatal("missing sidebar")
		}
		m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
		m.cfg = &config.Config{}
		m.cfg.App.PDFMaxSize = "4MB"
		openSelected(t, m)
		if m.previewErr == nil || !strings.Contains(m.previewErr.Error(), "4.0 MB") {
			t.Fatalf("limit: %v", m.previewErr)
		}
		_, cmd := m.Update(tea.KeyPressMsg{Code: 'D', Text: "D"})
		m.Update(cmd())
		saved, err := os.ReadFile(filepath.Join(m.downloadDir, name))
		if err != nil || !bytes.Equal(saved, pdf) {
			t.Fatalf("save: %v", err)
		}
	}
}

func TestZipCodecsAndEncryption(t *testing.T) {
	for _, name := range []string{"bzip.zip", "lzma.zip"} {
		m := testArchive(t, fixture(t, name))
		openSelected(t, m)
		if m.previewErr != nil || !bytes.Equal(m.pdfData, fixture(t, "sample.pdf")) {
			t.Fatal(name, m.previewErr)
		}
	}
	z := fixture(t, "bzip.zip")
	off := bytes.Index(z, []byte("PK\x01\x02"))
	z[off+8] |= 1
	m := testArchive(t, z)
	openSelected(t, m)
	if m.previewErr == nil || !strings.Contains(m.previewErr.Error(), "encrypted") {
		t.Fatal(m.previewErr)
	}
	z[off+8] &= 254
	binary.LittleEndian.PutUint16(z[off+10:], 123)
	m = testArchive(t, z)
	openSelected(t, m)
	if m.previewErr == nil || !strings.Contains(m.previewErr.Error(), "unsupported") {
		t.Fatal(m.previewErr)
	}
}

func TestDuplicateEntriesAndNestedNavigation(t *testing.T) {
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, val := range []string{"first", "second"} {
		f, err := w.Create("docs/same.txt")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.Write([]byte(val)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	m := testArchive(t, zipBytes(t, map[string]string{"inner.zip": buf.String()}))
	openSelected(t, m)
	if len(m.parents) != 1 {
		t.Fatal("no nested ZIP")
	}
	press(m, 't')
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.folder != "docs/" {
		t.Fatal(m.folder)
	}
	press(m, '/')
	m.Update(tea.PasteMsg{Content: "SAME"})
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if len(m.archiveRows) != 2 {
		t.Fatal("lost a duplicate entry")
	}
	m.archiveTable.SetCursor(1)
	openSelected(t, m)
	if m.previewContent != "second" {
		t.Fatal(m.previewContent)
	}
	_, cmd := m.Update(tea.KeyPressMsg{Code: '[', Text: "["})
	batch := cmd().(tea.BatchMsg)
	m.Update(batch[len(batch)-1]())
	if m.previewContent != "first" {
		t.Fatal(m.previewContent)
	}
	for range 4 {
		m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	}
	if !m.showArchive || m.archiveKey != "bundle.zip" {
		t.Fatal(m.archiveKey)
	}
}

func TestMemberSaveStaysLocal(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"../../a.txt", "..\\..\\a.txt"} {
		path, err := saveLocal(dir, name, []byte(name))
		if err != nil || filepath.Dir(path) != dir {
			t.Fatal(path, err)
		}
	}
	first, err := os.ReadFile(filepath.Join(dir, "a.txt"))
	if err != nil || string(first) != "../../a.txt" {
		t.Fatal("overwritten")
	}
}

func TestPDFRaster(t *testing.T) {
	if _, err := exec.LookPath("pdftoppm"); err != nil {
		t.Skip("Poppler not installed")
	}
	data := fixture(t, "layout.pdf")
	img, err := renderPDFPage(data, 1)
	if err != nil {
		t.Fatal(err)
	}
	m := interactionModel(100, 30)
	m.showPreview = true
	m.pdfData = data
	m.visual.active = true
	m.applyPage(renderedPage{img: img, page: 1})
	v := m.viewString()
	if !strings.Contains(v, "▀") || !strings.Contains(v, "Page 1") {
		t.Fatal("missing rendered page")
	}
	press(m, '+')
	if m.visual.zoom != 1 {
		t.Fatal("zoom failed")
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if m.visual.active || !m.showPreview {
		t.Fatal("lost text preview")
	}
}

func TestArchiveCancellationAndResize(t *testing.T) {
	data := fixture(t, "lzma.zip")
	m := testArchive(t, data)
	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	jobs := cmd().(tea.BatchMsg)
	m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	m.Update(jobs[len(jobs)-1]())
	if m.showPreview || !m.showArchive || m.memberBusy {
		t.Fatal("late result reopened cancelled preview")
	}
	openSelected(t, m)
	for _, w := range []int{80, 160, 100} {
		m.Update(tea.WindowSizeMsg{Width: w, Height: 30})
		view := m.viewString()
		if strings.Contains(ansi.Strip(view), "FILES") != (w >= 125) {
			t.Fatal("sidebar at", w)
		}
		for _, line := range strings.Split(view, "\n") {
			if ansi.StringWidth(line) > w {
				t.Fatalf("line exceeds %d columns", w)
			}
		}
		if !strings.Contains(view, "Hello from page one") {
			t.Fatal("preview lost on resize", w)
		}
	}
	m.visual.active = true
	m.visual.busy = true
	id := m.visual.id
	m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	m.Update(renderedPage{id: id, page: 3})
	if m.visual.page != 0 || m.visual.active {
		t.Fatal("late page reopened visual preview")
	}
}

func TestDamagedEntryIsNotSaved(t *testing.T) {
	data := fixture(t, "bzip.zip")
	offset := bytes.Index(data, []byte("PK\x01\x02"))
	data[offset+16] ^= 1 // Corrupt the central-directory checksum only.
	m := testArchive(t, data)
	openSelected(t, m)
	if m.previewErr == nil || m.previewRepaired {
		t.Fatal("corrupt checksum was accepted")
	}
	m.Update(m.saveMember()())
	files, err := os.ReadDir(m.downloadDir)
	if err != nil || len(files) > 0 || !strings.Contains(m.notice, "failed") {
		t.Fatal(m.notice, files, err)
	}
}

func TestPreviewLimitSettings(t *testing.T) {
	m := &Model{cfg: &config.Config{}}
	m.cfg.App.ArchiveMaxSize = "128MB"
	m.cfg.App.MemberMaxSize = "bad"
	m.cfg.App.PDFMaxSize = "8MB"
	if got := m.limits(); got != (previewLimits{64 << 20, 4 << 20, 8 << 20}) {
		t.Fatal(got)
	}
	msg := archiveBytes{key: "oversized.zip", data: []byte("partial"), limit: 64 << 20, truncated: true}
	if r := msg.index(); r.err == nil || !strings.Contains(r.err.Error(), "64.0 MB") {
		t.Fatal(r.err)
	}
}

func TestVisualWithoutPoppler(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	_, err := renderPDFPage(fixture(t, "sample.pdf"), 1)
	if err == nil || !strings.Contains(err.Error(), "pdftoppm") {
		t.Fatal(err)
	}
}
