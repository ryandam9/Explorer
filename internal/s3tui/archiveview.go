package s3tui

import (
	"fmt"
	"path"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/ryandam9/aws_explorer/internal/table"
	"github.com/ryandam9/aws_explorer/internal/ui"
)

// applyArchiveLoaded stores a loaded archive and builds the member table.
func (m *Model) applyArchiveLoaded(msg archiveLoadedMsg) {
	m.archiveLoading = false
	m.archiveErr = msg.err
	if msg.err != nil {
		return
	}
	m.archiveData = msg.data
	m.archiveMembers = msg.members
	m.archiveCount = len(m.fileMembers())
	m.archiveTruncated = msg.truncated
	m.buildArchiveTable()
	if len(m.archiveRows) > 0 {
		m.queueTableReveal("archive", 0)
	}
}

func archiveLabel(s string) string { return strings.Join(strings.Fields(ansi.Strip(s)), " ") }

// Keep display labels separate from the exact archive paths used for reading.
func (m *Model) buildArchiveTable() {
	m.archiveRows = m.visibleMembers()
	cols := []table.Column{{Title: "#", Width: 4}, {Title: "Member", Width: max(24, m.tableViewWidth()-57)}, {Title: "Size", Width: 12}, {Title: "Packed", Width: 12}, {Title: "Saved", Width: 7}, {Title: "Codec", Width: 10}}
	rows := make([]table.Row, 0, len(m.archiveRows))
	for i, mem := range m.archiveRows {
		name := mem.Name
		if m.tree && m.archiveQuery.Value() == "" {
			name = strings.TrimPrefix(name, m.folder)
		}
		name = archiveLabel(name)
		size, packed, ratio, method := formatSize(mem.Size), "—", "—", mem.Method
		if mem.Dir {
			name = "▸ " + name
			size = "Folder"
		} else if method != "" {
			packed = formatSize(int64(min(mem.Packed, 1<<63-1)))
			if mem.Size > 0 {
				ratio = fmt.Sprintf("%.0f%%", 100-100*float64(mem.Packed)/float64(mem.Size))
			}
			if mem.Encrypted {
				method = "Encrypted"
			}
		}
		rows = append(rows, table.Row{fmt.Sprint(i + 1), name, size, packed, ratio, method})
	}
	m.archiveTable = table.New(
		table.WithColumns(cols),
		table.WithRows(rows),
		table.WithFocused(true),
		table.WithStyles(ui.TableStyles()),
		table.WithFrozenColumns(1),
	)
	m.layoutArchiveTable()
}

// fileMembers returns just the regular-file members (the openable ones).
func (m *Model) fileMembers() []archiveMember {
	out := make([]archiveMember, 0, len(m.archiveMembers))
	for _, mem := range m.archiveMembers {
		if !mem.Dir {
			out = append(out, mem)
		}
	}
	return out
}

func (m *Model) layoutArchiveTable() {
	if m.width <= 0 || m.height <= 0 {
		return
	}
	cols := m.archiveTable.Columns()
	if len(cols) > 1 && cols[1].Width != max(24, m.tableViewWidth()-57) {
		cols[1].Width = max(24, m.tableViewWidth()-57)
		m.archiveTable.SetColumns(cols)
	}
	m.archiveTable.SetWidth(m.tableViewWidth())
	h := m.height - 9
	if h < 3 {
		h = 3
	}
	m.archiveTable.SetHeight(h)
	m.archiveTable.EnsureCursorVisible()
}

// archiveMemberContent extracts one member, reading the archive in whichever
// format its key names. The third result reports that a malformed zip index
// had to be worked around to find the member (see ziprepair.go); a tar is read
// from the front and has no such index, so it never reports one.
func archiveMemberContent(archiveKey string, data []byte, name string, maxOut int64) (out []byte, truncated, repaired bool, err error) {
	if looksLikeZip(archiveKey) {
		return zipMemberContent(data, name, maxOut)
	}
	out, truncated, err = tarMemberContent(data, name, maxOut)
	return out, truncated, false, err
}

// closeArchive leaves the archive browser, freeing the in-memory archive.
func (m *Model) closeArchive() {
	m.showArchive = false
	m.archiveKey = ""
	m.archiveErr = nil
	m.archiveLoading = false
	m.archiveRows = nil
	m.pdfData = nil
	m.parents = nil
	m.archiveTable = table.Model{}
	m.archiveData = nil
	m.archiveMembers = nil
}

// handleArchiveKey routes a key press in the archive browser; returns true when
// consumed.
func (m *Model) handleArchiveKey(key string) bool {
	switch key {
	case "/":
		m.searchingArchive = true
		m.archiveQuery.Focus()
		return true
	case "t":
		m.tree = !m.tree
		m.folder = ""
		m.archiveQuery.SetValue("")
		m.buildArchiveTable()
		if len(m.archiveRows) > 0 {
			m.queueTableReveal("archive", 0)
		}
		return true
	case "<", ",":
		m.archiveTable.ScrollLeft()
		return true
	case ">", ".":
		m.archiveTable.ScrollRight()
		return true
	}
	return false
}

// archiveView renders the full-screen archive member browser.
func (m *Model) archiveView() string {
	title := ui.PanelTitleStyle().Render("ARCHIVE: " + m.archiveKey)

	if m.archiveLoading {
		panel := m.loadingTablePanel("Files", m.archivePhase, max(8, m.width-4), max(3, m.height-9), true, []int{3, 28, 10, 10, 6, 8})
		return lipgloss.JoinVertical(lipgloss.Left, title, "", panel)
	}
	if m.archiveErr != nil {
		return lipgloss.JoinVertical(lipgloss.Left, title, "",
			ui.ErrorStyle().Render("Could not read archive: "+summarizeS3Error(m.archiveErr)))
	}

	info := m.archiveInfoLine()
	if m.tree {
		info += "   Tree /" + archiveLabel(m.folder)
	}
	if m.archiveQuery.Value() != "" {
		info += "   Filter " + m.archiveQuery.Value()
	}
	if m.searchingArchive {
		info = "Filter  " + m.archiveQuery.View()
	}
	panel := m.renderTablePanel("archive", &m.archiveTable, true, "Files")
	if len(m.archiveRows) == 0 {
		panel = ui.MutedStyle().Render("No matching files · Esc clears filter or returns")
	}
	hints := "↑↓ select   Enter open   / filter   t tree   D save   </> columns   Esc back"
	if m.searchingArchive {
		hints = "Enter keep filter   Esc clear"
	}
	if m.memberBusy {
		hints = m.loadingLine("Extracting and reading file…  Esc back")
	}
	if m.notice != "" {
		hints = archiveLabel(m.notice)
	}
	active := ""
	if f, ok := m.selectedMember(); ok {
		active = ui.Icon("file") + archiveLabel(f.Name)
		if f.Dir {
			active = ui.Icon("folder") + archiveLabel(f.Name)
		}
	}
	w := max(10, m.width-4)
	return lipgloss.JoinVertical(lipgloss.Left, ansi.Truncate(title, w, "…"), ansi.Truncate(ui.MutedStyle().Render(info), w, "…"), panel, ansi.Truncate(active, w, "…"), ansi.Truncate(ui.BoldStyle().Render(hints), w, "…"))
}

func (m *Model) memberRail(height int) string {
	idx := m.archiveTable.Cursor()
	start := max(0, idx-height/2)
	lines := []string{ui.PanelTitleStyle().Render("FILES")}
	for i := start; i < len(m.archiveRows) && len(lines) < height; i++ {
		f := m.archiveRows[i]
		label := ansi.Truncate(archiveLabel(path.Base(f.Name)), 23, "…")
		if i == idx {
			label = ui.BadgeStyle().Render("› " + label)
		} else {
			label = "  " + label
		}
		lines = append(lines, label)
	}
	return lipgloss.NewStyle().Width(28).Render(strings.Join(lines, "\n"))
}

func (m *Model) archiveInfoLine() string {
	files := m.archiveCount
	dirs := len(m.archiveMembers) - files
	line := fmt.Sprintf("%d file(s)", files)
	if dirs > 0 {
		line += fmt.Sprintf(" · %d folder(s)", dirs)
	}
	if m.archiveTruncated {
		line += "   ·   archive truncated — some members may be missing"
	}
	return line
}
