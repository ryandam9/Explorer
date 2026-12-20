package s3tui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/ryandam9/aws_explorer/internal/consolelink"
	"github.com/ryandam9/aws_explorer/internal/ui"
)

type pdfVisual struct {
	active, busy         bool
	id, page, zoom, x, y int
	img                  image.Image
	err                  error
}

func (v *pdfVisual) reset() { *v = pdfVisual{id: v.id + 1} }

type renderedPage struct {
	id, page int
	img      image.Image
	err      error
}

func pdfMessage(key string, data []byte, truncated bool, limit int64) objectPreviewMsg {
	if truncated || int64(len(data)) > limit {
		return objectPreviewMsg{key: key, err: fmt.Errorf("PDF exceeds %s preview limit · Esc then D downloads the original", formatSize(limit))}
	}
	text, err := pdfPreviewContent(data, truncated, errPDFTruncated)
	return objectPreviewMsg{key: key, content: text, pdf: data, err: err}
}

// Rendering is opt-in. Pipe the bytes through Poppler without writing an
// intermediate document or passing an S3 key to a shell.
func renderPDFPage(data []byte, page int) (image.Image, error) {
	if _, err := exec.LookPath("pdftoppm"); err != nil {
		return nil, errors.New("visual preview requires Poppler (pdftoppm) · v returns to text")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	n := strconv.Itoa(page)
	cmd := exec.CommandContext(ctx, "pdftoppm", "-f", n, "-l", n, "-singlefile", "-scale-to", "1400", "-png", "-")
	cmd.Stdin = bytes.NewReader(data)
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil || len(out) == 0 {
		return nil, fmt.Errorf("cannot render page %d · check the page number or open in a local reader", page)
	}
	return png.Decode(bytes.NewReader(out))
}

func (m *Model) requestPage(page int) tea.Cmd {
	v := &m.visual
	if v.busy || page < 1 {
		return nil
	}
	v.active, v.busy = true, true
	v.id++
	v.err = nil
	id, data := v.id, m.pdfData
	return tea.Batch(m.startSpinner(), func() tea.Msg {
		img, err := renderPDFPage(data, page)
		return renderedPage{id, page, img, err}
	})
}

func (m *Model) applyPage(r renderedPage) {
	v := &m.visual
	if !v.active || v.id != r.id {
		return
	}
	v.busy = false
	v.err = r.err
	if r.err == nil {
		v.page, v.img, v.x, v.y = r.page, r.img, 0, 0
	}
}

func (m *Model) openPDF() tea.Cmd {
	if m.saving {
		return nil
	}
	if !consolelink.CanOpenBrowser() {
		m.notice = "No local desktop · D saves the file"
		return nil
	}
	dir, data, name := m.downloadDir, m.pdfData, m.previewKey
	if m.previewFromArchive {
		if f, ok := m.selectedMember(); ok {
			name = f.Name
		}
	}
	if !looksLikePDF(name) {
		name += ".pdf"
	}
	if !looksLikePDFContent(data) || m.previewRepaired {
		m.notice = "Unverified PDF · open the original archive locally"
		return nil
	}
	m.saving = true
	return func() tea.Msg {
		path, err := saveLocal(dir, name, data)
		if err != nil {
			return savedMember{"Save failed · " + err.Error()}
		}
		full, err := filepath.Abs(path)
		if err == nil {
			err = consolelink.Open(full)
		}
		if err != nil {
			return savedMember{"Open failed · saved " + path}
		}
		return savedMember{"Opened local copy · " + path}
	}
}

func (m *Model) documentKey(key string) (bool, tea.Cmd) {
	if m.previewSearching || m.previewGrepActive || m.enteringLayout {
		return false, nil
	}
	v := &m.visual
	if key == "D" {
		if m.previewFromArchive {
			return true, m.saveMember()
		}
		if !m.previewLoading {
			return true, m.queueDownload(transfer{m.bucket, m.previewKey, m.client})
		}
	}
	if len(m.pdfData) > 0 {
		switch key {
		case "o":
			return true, m.openPDF()
		case "v":
			if v.active {
				v.reset()
				return true, nil
			}
			return true, m.requestPage(1)
		}
	}
	if v.active {
		switch key {
		case "esc":
			v.reset()
		case "pgdown", "n":
			return true, m.requestPage(v.page + 1)
		case "pgup", "p":
			return true, m.requestPage(v.page - 1)
		case "+", "=":
			v.zoom = min(5, v.zoom+1)
		case "-":
			v.zoom = max(0, v.zoom-1)
		case "0":
			v.zoom, v.x, v.y = 0, 0, 0
		case "up", "k":
			v.y -= 4
		case "down", "j":
			v.y += 4
		case "left", "h":
			v.x -= 8
		case "right", "l":
			v.x += 8
		}
		m.clampPan()
		return true, nil
	}
	if m.previewFromArchive && (key == "[" || key == "]") {
		delta := 1
		if key == "[" {
			delta = -1
		}
		for i := m.archiveTable.Cursor() + delta; i >= 0 && i < len(m.archiveRows); i += delta {
			f := m.archiveRows[i]
			if f.Dir || looksLikeZip(f.Name) {
				continue
			}
			m.archiveTable.SetCursor(i)
			m.archiveTable.EnsureCursorVisible()
			m.showPreview = false
			m.showArchive = true
			m.previewFromArchive = false
			return true, m.startMember()
		}
		return true, nil
	}
	return false, nil
}

// Each terminal cell draws two vertically adjacent pixel samples. Average
// each source rectangle to retain thin strokes at fit-to-page scale.
func pageDimensions(img image.Image, w, h, zoom int) (int, int) {
	b := img.Bounds()
	scale := min(float64(w)/float64(b.Dx()), float64(2*h)/float64(b.Dy())) * float64(int(1)<<zoom)
	return max(1, int(float64(b.Dx())*scale)), max(2, int(float64(b.Dy())*scale)/2*2)
}
func (m *Model) clampPan() {
	v := &m.visual
	if v.img == nil {
		return
	}
	w, h := max(1, m.width-6), max(1, m.height-6)
	pw, ph := pageDimensions(v.img, w, h, v.zoom)
	v.x = min(max(0, v.x), max(0, pw-w))
	v.y = min(max(0, v.y), max(0, ph/2-h))
}
func samplePDF(img image.Image, x, y, w, h int) color.RGBA {
	b := img.Bounds()
	x0, y0 := x*b.Dx()/w, y*b.Dy()/h
	x1, y1 := max(x0+1, (x+1)*b.Dx()/w), max(y0+1, (y+1)*b.Dy()/h)
	var r, g, blue, n uint64
	for j := y0; j < y1; j++ {
		for i := x0; i < x1; i++ {
			cr, cg, cb, _ := img.At(b.Min.X+i, b.Min.Y+j).RGBA()
			r += uint64(cr)
			g += uint64(cg)
			blue += uint64(cb)
			n++
		}
	}
	return color.RGBA{uint8((r / n) >> 8), uint8((g / n) >> 8), uint8((blue / n) >> 8), 255}
}
func (v pdfVisual) raster(w, h int) string {
	pw, ph := pageDimensions(v.img, w, h, v.zoom)
	var lines []string
	for y := v.y * 2; y < min(ph, (v.y+h)*2); y += 2 {
		var row strings.Builder
		for x := v.x; x < min(pw, v.x+w); x++ {
			top, bottom := samplePDF(v.img, x, y, pw, ph), samplePDF(v.img, x, y+1, pw, ph)
			row.WriteString(lipgloss.NewStyle().Foreground(top).Background(bottom).Render("▀"))
		}
		lines = append(lines, row.String())
	}
	return strings.Join(lines, "\n")
}
func (m *Model) visualView() string {
	v := m.visual
	w, h := max(1, m.width-6), max(1, m.height-6)
	title := fmt.Sprintf("PDF   Page %d   %d×    %s", max(1, v.page), 1<<v.zoom, m.previewKey)
	body := ""
	switch {
	case v.busy:
		body = m.loadingLine("Rendering PDF page…")
	case v.img != nil:
		body = v.raster(w, h)
	}
	if v.err != nil {
		title = v.err.Error()
	}
	if m.downloading {
		title = m.transferStatus(w)
	}
	if m.notice != "" {
		title = m.notice
	}
	hint := "PgUp/PgDn pages   +/- zoom   arrows pan   0 fit   v text   o open   D save"
	return ui.ClipToSize(m.pinStatusBar(ui.PanelTitleStyle().Render(ansi.Truncate(title, w, "…"))+"\n"+lipgloss.Place(w, h, lipgloss.Center, lipgloss.Center, body), ui.MutedStyle().Render(ansi.Truncate(hint, w, "…"))), m.width, m.height)
}
