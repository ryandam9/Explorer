package s3tui

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/ryandam9/aws_explorer/internal/ui"
)

type archiveFrame struct {
	key           string
	data          []byte
	members       []archiveMember
	truncated     bool
	cursor        int
	prefix, query string
	tree          bool
}
type browserState struct {
	archiveCount           int
	archivePhase           string
	saving                 bool
	parents                []archiveFrame
	archiveRows            []archiveMember
	archiveQuery           textinput.Model
	searchingArchive, tree bool
	folder                 string
	memberID               int
	memberBusy             bool
	notice                 string
	pdfData                []byte
	visual                 pdfVisual
}
type memberResult struct {
	id                       int
	file                     archiveMember
	data                     []byte
	text                     string
	truncated, repaired, pdf bool
	nested                   []archiveMember
	err                      error
}

func (m *Model) selectedMember() (archiveMember, bool) {
	i := m.archiveTable.Cursor()
	if i < 0 || i >= len(m.archiveRows) {
		return archiveMember{}, false
	}
	return m.archiveRows[i], true
}

func (m *Model) resetArchiveFilter() {
	m.archiveQuery = textinput.New()
	m.archiveQuery.Placeholder = "Filter paths…"
	m.archiveQuery.CharLimit = 256
	m.archiveQuery.SetWidth(max(12, min(60, m.width-20)))
	ui.StyleTextInput(&m.archiveQuery)
	m.folder = ""
	m.tree = false
	m.searchingArchive = false
}

func (m *Model) visibleMembers() []archiveMember {
	var rows []archiveMember
	seen := map[string]bool{}
	query := strings.ToLower(m.archiveQuery.Value())
	for _, file := range m.archiveMembers {
		if !strings.Contains(strings.ToLower(file.Name), query) {
			continue
		}
		if m.tree && query == "" {
			if !strings.HasPrefix(file.Name, m.folder) {
				continue
			}
			part := strings.TrimPrefix(file.Name, m.folder)
			if i := strings.IndexByte(part, '/'); i >= 0 {
				folder := m.folder + part[:i+1]
				if !seen[folder] {
					rows = append(rows, archiveMember{Name: folder, Dir: true})
					seen[folder] = true
				}
				continue
			}
		}
		if !file.Dir {
			rows = append(rows, file)
		}
	}
	return rows
}

func (m *Model) archiveInput(msg tea.Msg) tea.Cmd {
	if k, ok := msg.(tea.KeyPressMsg); ok {
		switch k.String() {
		case "ctrl+c":
			return tea.Quit
		case "esc", "enter":
			if k.String() == "esc" {
				m.archiveQuery.SetValue("")
				m.buildArchiveTable()
			}
			m.searchingArchive = false
			m.archiveQuery.Blur()
			return nil
		}
	}
	var cmd tea.Cmd
	m.archiveQuery, cmd = m.archiveQuery.Update(msg)
	m.buildArchiveTable()
	return cmd
}

func readMember(id int, key string, data []byte, file archiveMember, limits previewLimits) memberResult {
	r := memberResult{id: id, file: file}
	limit := limits.member
	switch {
	case looksLikePDF(file.Name):
		limit = limits.pdf
	case looksLikeZip(file.Name):
		limit = limits.archive
	}
	r.data, r.truncated, r.repaired, r.err = file.read(key, data, limit)
	if r.err != nil {
		return r
	}
	r.pdf = looksLikePDF(file.Name) || (!looksLikeZip(file.Name) && looksLikePDFContent(r.data))
	if r.pdf {
		if r.truncated && limit < limits.pdf {
			r.data, r.truncated, r.repaired, r.err = file.read(key, data, limits.pdf)
			if r.err != nil {
				return r
			}
		}
		if r.truncated || int64(len(r.data)) > limits.pdf {
			r.err = fmt.Errorf("PDF exceeds %s preview limit · D saves the file (up to 64 MB)", formatSize(limits.pdf))
			r.data = nil
			return r
		}
		r.text, r.err = pdfPreviewContent(r.data, r.truncated, errPDFMemberTooLarge)
	} else if looksLikeZip(file.Name) {
		if r.truncated {
			r.err = errors.New("nested ZIP exceeds archive preview limit")
			return r
		}
		r.nested, r.err = zipMembers(r.data)
	}
	return r
}

// Extract and parse off the Bubble Tea event loop. The generation also
// protects a newly opened archive against a late result from its predecessor.
func (m *Model) startMember() tea.Cmd {
	f, ok := m.selectedMember()
	if !ok || m.memberBusy || m.archiveLoading {
		return nil
	}
	if f.Dir {
		m.folder = f.Name
		m.buildArchiveTable()
		return nil
	}
	if looksLikeZip(f.Name) && len(m.parents) >= 3 {
		m.notice = "Nested ZIP limit reached · D saves this ZIP"
		return nil
	}
	m.memberID++
	id, key, data, limits := m.memberID, m.archiveKey, m.archiveData, m.limits()
	m.memberBusy = true
	m.pdfData = nil
	m.notice = ""
	return tea.Batch(m.startSpinner(), func() tea.Msg { return readMember(id, key, data, f, limits) })
}

func (m *Model) applyMember(r memberResult) {
	if r.id != m.memberID {
		return
	}
	m.memberBusy = false
	m.notice = ""
	m.pdfData = nil
	m.visual.reset()
	m.previewIsParquet = false
	m.previewIsFixed = false
	if r.err == nil && r.nested != nil {
		m.parents = append(m.parents, archiveFrame{m.archiveKey, m.archiveData, m.archiveMembers, m.archiveTruncated, m.archiveTable.Cursor(), m.folder, m.archiveQuery.Value(), m.tree})
		m.archiveKey += " › " + archiveLabel(r.file.Name)
		m.resetArchiveFilter()
		m.showArchive = true
		m.showPreview = false
		m.previewFromArchive = false
		m.applyArchiveLoaded(archiveLoadedMsg{key: m.archiveKey, data: r.data, members: r.nested})
		return
	}
	m.previewRepaired = r.repaired
	m.previewKey = m.archiveKey + " › " + archiveLabel(r.file.Name)
	m.previewFromArchive = true
	m.previewLoading = false
	m.previewTruncated = false
	m.showArchive = false
	m.showCSV = false
	m.showPreview = true
	m.previewErr = r.err
	m.previewContent = r.text
	if r.pdf && !r.truncated {
		m.pdfData = r.data
	}
	if r.err == nil && !r.pdf {
		delimited := looksDelimited(r.file.Name, string(r.data))
		m.previewContent = decompressedPreview(r.data, r.truncated, delimited)
		if delimited && m.initCSV(m.previewContent) {
			m.showCSV = true
			m.showPreview = false
			return
		}
	}
	m.initPreviewViewport(m.previewContent, r.err)
}

func (m *Model) archiveBack() {
	m.notice = ""
	m.memberID++
	if m.memberBusy {
		m.memberBusy = false
		return
	}
	if m.archiveQuery.Value() != "" {
		m.archiveQuery.SetValue("")
		m.buildArchiveTable()
		return
	}
	if m.folder != "" {
		old := m.folder
		m.folder = parentPrefix(old)
		m.buildArchiveTable()
		for i, f := range m.archiveRows {
			if f.Name == old {
				m.archiveTable.SetCursor(i)
				m.archiveTable.EnsureCursorVisible()
				break
			}
		}
		return
	}
	if n := len(m.parents); n > 0 {
		p := m.parents[n-1]
		m.parents[n-1] = archiveFrame{}
		m.parents = m.parents[:n-1]
		m.resetArchiveFilter()
		m.folder, m.tree = p.prefix, p.tree
		m.archiveQuery.SetValue(p.query)
		m.archiveKey = p.key
		m.applyArchiveLoaded(archiveLoadedMsg{key: p.key, data: p.data, members: p.members, truncated: p.truncated})
		m.archiveTable.SetCursor(p.cursor)
		m.archiveTable.EnsureCursorVisible()
		return
	}
	m.closeArchive()
}

type savedMember struct{ message string }

func (m *Model) saveMember() tea.Cmd {
	f, ok := m.selectedMember()
	if !ok || f.Dir || m.memberBusy || m.saving {
		return nil
	}
	key, data, dir := m.archiveKey, m.archiveData, m.downloadDir
	m.notice = "Saving file…"
	m.saving = true
	return func() tea.Msg {
		b, tr, repaired, err := f.read(key, data, maxTextPreviewCap)
		if err == nil && tr {
			err = errors.New("entry exceeds 64 MB · download the original archive from the object list")
		}
		if err == nil && repaired {
			err = errors.New("recovered preview only · download the original archive to verify it")
		}
		if err != nil {
			return savedMember{"Save failed · " + err.Error()}
		}
		path, err := saveLocal(dir, f.Name, b)
		if err != nil {
			return savedMember{"Save failed · " + err.Error()}
		}
		return savedMember{"Saved " + path}
	}
}

// Never recreate archive paths, follow an existing symlink or replace a file.
func saveLocal(dir, name string, data []byte) (string, error) {
	base := filepath.Base(strings.ReplaceAll(name, "\\", "/"))
	if !filepath.IsLocal(base) || base == "." || strings.ContainsAny(base, ":\r\n\x00") {
		return "", errors.New("invalid file name")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	ext := filepath.Ext(base)
	for i := 0; i < 10000; i++ {
		candidate := base
		if i > 0 {
			candidate = fmt.Sprintf("%s (%d)%s", strings.TrimSuffix(base, ext), i, ext)
		}
		path := filepath.Join(dir, candidate)
		file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		_, err = file.Write(data)
		closeErr := file.Close()
		if err == nil {
			err = closeErr
		}
		if err != nil {
			_ = os.Remove(path)
			return "", err
		}
		return path, nil
	}
	return "", errors.New("too many files with the same name")
}

type clearNotice string

func (m *Model) saved(msg savedMember) tea.Cmd {
	m.saving = false
	m.notice = msg.message
	if !m.showPreview && !m.showArchive && !m.showCSV {
		m.statusMsg = msg.message
	}
	return tea.Tick(6*time.Second, func(time.Time) tea.Msg { return clearNotice(msg.message) })
}
