package s3tui

import (
	"fmt"
	"sort"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/ryandam9/aws_explorer/internal/table"
	"github.com/ryandam9/aws_explorer/internal/ui"
)

type location struct {
	bucket, prefix string
	flat           bool
}
type listingResult struct {
	generation int
	result     tea.Msg
}
type position struct {
	name string
	line int
}
type clearChanged int
type dismissToast int
type interactions struct {
	metaPage                    int
	confirmation                string
	changed                     map[string]bool
	restoreLine                 *int
	palette                     *ui.Palette
	destinations                map[int]location
	layout                      string
	motion                      ui.Motion
	shimmer                     ui.Shimmer
	tableReveal                 ui.TableReveal
	pendingRevealTag            string
	pendingRevealFrom           int
	toast                       string
	toastID                     int
	listingID                   int
	loadingSince, downloadSince time.Time
	refreshing, appending       bool
	positions                   map[location]position
	recent, stars               []location
	searchOrigin                int
	returnBucket                string
}

func (m *Model) reduced() bool  { return m.cfg != nil && m.cfg.UI.ReducedMotion }
func (m *Model) here() location { return location{m.bucket, m.prefix, m.flatMode} }

func (m *Model) needsShimmer() bool {
	if m.loading && ((m.state == stateBucketList && len(m.bucketTable.Rows()) == 0) ||
		(m.state == stateObjectList && len(m.objectMaps) == 0)) {
		return true
	}
	return (m.showCSV && m.previewLoading) || (m.showArchive && m.archiveLoading)
}

func (m *Model) queueTableReveal(tag string, fromRow int) {
	m.pendingRevealTag = tag
	m.pendingRevealFrom = fromRow
}

func (m *Model) flushTableReveal() tea.Cmd {
	tag := m.pendingRevealTag
	if tag == "" {
		return nil
	}
	fromRow := m.pendingRevealFrom
	m.pendingRevealTag = ""
	m.pendingRevealFrom = 0

	var tbl *table.Model
	switch tag {
	case "buckets":
		tbl = &m.bucketTable
	case "objects":
		tbl = &m.objectTable
	case "csv":
		tbl = &m.csvTable
	case "archive":
		tbl = &m.archiveTable
	default:
		return nil
	}
	n := len(tbl.Rows())
	if n == 0 {
		m.tableReveal.Stop()
		return nil
	}
	start := ui.ViewportStart(tbl)
	vis := min(n-start, max(1, tbl.Height()))
	if fromRow > 0 {
		return m.tableReveal.StartFrom(tag, fromRow, start, vis, m.reduced())
	}
	return m.tableReveal.Start(tag, start, vis, m.reduced())
}

func (m *Model) renderTablePanel(tag string, tbl *table.Model, focused bool, title string) string {
	return m.tableReveal.RenderTablePanel(tbl, tag, focused, title, m.shimmer.Step)
}

func (m *Model) loadingTablePanel(title, label string, width, bodyHeight int, focused bool, cols []int) string {
	return ui.LoadingPanel(title, m.loadingLine(label), width, bodyHeight, m.shimmer.Step, focused, m.reduced(), cols)
}

// previewAnimationStyle replays the active table's reveal immediately when the
// user cycles animation styles with Ctrl+G, so the new effect is visible right
// away without reloading from AWS.
func (m *Model) previewAnimationStyle() tea.Cmd {
	switch {
	case m.showCSV:
		m.queueTableReveal("csv", 0)
	case m.showArchive:
		m.queueTableReveal("archive", 0)
	case m.state == stateObjectList && len(m.objectTable.Rows()) > 0:
		m.queueTableReveal("objects", 0)
	case m.state == stateBucketList && len(m.bucketTable.Rows()) > 0:
		m.queueTableReveal("buckets", 0)
	default:
		m.tableReveal.Stop()
		return nil
	}
	return m.flushTableReveal()
}
func (m *Model) currentName() string {
	i := m.objectTable.Cursor()
	if i >= 0 && i < len(m.objectMaps) {
		return m.objectMaps[i]["name"]
	}
	return ""
}
func (m *Model) remember(at location, pos position) {
	if at.bucket == "" {
		return
	}
	if m.positions == nil {
		m.positions = make(map[location]position)
	}
	m.positions[at] = pos
	for i, old := range m.recent {
		if old == at {
			m.recent = append(m.recent[:i], m.recent[i+1:]...)
			break
		}
	}
	m.recent = append([]location{at}, m.recent...)
	if len(m.recent) > 16 {
		delete(m.positions, m.recent[16])
		m.recent = m.recent[:16]
	}
}

func (m *Model) beginListing() int {
	if m.changed != nil {
		m.changed = nil
		m.objectTable.UpdateViewport()
	}
	m.listingID++
	m.loading = true
	m.loadingSince = time.Now()
	m.err = nil
	m.appending = false
	m.refreshing = false
	return m.listingID
}

func (m *Model) notify(s string) tea.Cmd {
	if m.cfg != nil && m.cfg.UI.DisableToasts {
		m.statusMsg = s
		return nil
	}
	m.toastID++
	id := m.toastID
	m.toast = s
	return tea.Batch(m.motion.Start(m.reduced()), tea.Tick(3*time.Second, func(time.Time) tea.Msg { return dismissToast(id) }))
}

func (m *Model) toggleStar() {
	at := m.here()
	for i, item := range m.stars {
		if item == at {
			m.stars = append(m.stars[:i], m.stars[i+1:]...)
			m.confirmation = "Removed favourite"
			return
		}
	}
	m.stars = append(m.stars, at)
	m.confirmation = "Added favourite"
}

func (m *Model) openCommands() {
	m.destinations = nil
	a := []ui.KeyHint{ui.H(":", "Jump to a name"), ui.H("r", "Refresh listing"), ui.H("ctrl+l", "Cycle layout"), ui.H("ctrl+g", "Cycle animation style"), ui.H("S", "Theme settings"), ui.H("?", "Keyboard shortcuts")}
	if m.state == stateBucketList {
		a = append(a, ui.H("/", "Filter buckets"))
		if len(m.bucketTable.SelectedRow()) > 0 {
			a = append(a, ui.H("enter", "Open bucket"), ui.H("d", "Bucket details"), ui.H("o", "Open AWS console"))
		}
	} else {
		a = append(a, ui.H("/", "Edit path or open key"), ui.H("M", "Filter by modified date"), ui.H("s", "Change sort column"), ui.H("R", "Reverse sort"), ui.H("f", "Toggle flat listing"), ui.H("C", "Export CSV"), ui.H("*", "Toggle favourite folder"), ui.H("o", "Open AWS console"))
		if m.objectsNextToken != nil {
			a = append(a, ui.H("L", "Load more objects"))
		}
		if _, ok := m.selectedObjectKey(); ok {
			a = append(a, ui.H("p", "Preview object"), ui.H("d", "Object details"), ui.H("y", "Copy S3 URI"), ui.H("g", "Create presigned URL"))
			a = append(a, ui.H("D", "Download object"))
		} else if m.currentName() != "" {
			a = append(a, ui.H("enter", "Open folder"))
		}
		// Limit jumps to this bucket. A different bucket needs its own regional client.
		m.destinations = make(map[int]location)
		for _, group := range []struct {
			label string
			items []location
		}{{"Favourite", m.stars}, {"Recent", m.recent}} {
			for _, at := range group.items {
				if at.bucket != m.bucket || at == m.here() {
					continue
				}
				m.destinations[len(a)] = at
				label := group.label + " /" + at.prefix
				if at.flat {
					label += " [flat]"
				}
				a = append(a, ui.H("↵", label))
			}
		}
	}
	m.palette = ui.NewPalette(a)
}

func (m *Model) handleCommand(msg tea.Msg) (tea.Model, tea.Cmd) {
	idx, closeMenu, cmd := m.palette.Handle(msg)
	if !closeMenu {
		return m, cmd
	}
	menu := m.palette
	m.palette = nil
	if idx < 0 {
		return m, nil
	}
	if at, ok := m.destinations[idx]; ok && m.state == stateObjectList && m.bucket == at.bucket {
		m.prefix, m.flatMode = at.prefix, at.flat
		m.prefixInput.SetValue(m.prefix)
		return m, tea.Batch(m.loadObjects(), m.startSpinner())
	}
	key := menu.Actions[idx].Key
	k := tea.KeyPressMsg{}
	switch key {
	case "ctrl+l":
		k.Code = 'l'
		k.Mod = tea.ModCtrl
	case "ctrl+g":
		next := ui.CycleAnimationStyle(1)
		m.confirmation = "Animation: " + string(next)
		return m, m.previewAnimationStyle()
	case "enter":
		k.Code = tea.KeyEnter
	default:
		k.Code = []rune(key)[0]
		k.Text = key
	}
	return m.update(k)
}

func (m *Model) wide() bool {
	return m.width >= 160 && m.height >= 36 && (m.layout == "" || m.layout == "auto" || m.layout == "wide")
}

const inspectorWidth = 50

func (m *Model) objectWidth() int {
	if m.wide() {
		return m.tableViewWidth() - inspectorWidth
	}
	return m.tableViewWidth()
}
func (m *Model) cycleLayout() {
	switch m.layout {
	case "compact":
		m.layout = "standard"
	case "standard":
		m.layout = "wide"
	case "wide":
		m.layout = "focus"
	case "focus":
		m.layout = "auto"
	default:
		m.layout = "compact"
	}
	m.metaPage = 0
	m.updateObjectColumns()
	m.objectTable.SetWidth(m.objectWidth())
	m.confirmation = "Layout: " + m.layout
	if m.layout == "wide" && !m.wide() {
		m.confirmation += " (needs 160×36)"
	}
}

func (m *Model) listStatus() string {
	if m.loading {
		label := "Loading"
		if m.refreshing {
			label = "Refreshing"
		}
		if m.appending {
			label = fmt.Sprintf("Loading more · %d loaded", m.objCount)
		}
		return m.loadingLine(label + "  " + time.Since(m.loadingSince).Truncate(time.Second).String())
	}
	if m.finding {
		count := fmt.Sprintf("%d matches", m.findMatches)
		if m.findMatches == 1 {
			count = "1 match"
		}
		if m.findMatches == 0 {
			count = "no match"
		}
		if m.findInput.Value() == "" {
			count = ""
		}
		return "Jump " + m.findInput.View() + "  " + count
	}
	if m.inBucketSearch {
		return fmt.Sprintf("Filter %s  %d results", m.bucketSearch.View(), len(m.bucketTable.Rows()))
	}
	return ""
}

func (m *Model) rail() string {
	w := max(12, m.width-4)
	if m.motion.Frame == 0 {
		return ui.FeatherRail(w)
	}
	n := w * m.motion.Frame / 4
	return ui.FeatherRail(n) + ui.MutedStyle().Render(strings.Repeat("─", w-n))
}
func (m *Model) decorate(view string) string {
	if m.palette != nil {
		panel := m.palette.View(m.width, m.height)
		y := (m.height - lipgloss.Height(panel)) / 2
		if m.motion.Frame > 0 {
			y -= (5 - m.motion.Frame) / 2
		}
		return ui.ClipToSize(ui.Overlay(view, panel, (m.width-lipgloss.Width(panel))/2, y), m.width, m.height)
	}
	if m.copyMenuActive || m.showHelp || m.showAbout || m.showPreview || m.showPresigned || m.confirmingDelete || m.showSettings || m.debug.Visible() {
		return view
	}
	return ui.Toast(view, m.toast, m.width, m.height, m.motion.Frame)
}

func (m *Model) transferStatus(w int) string {
	ds := m.downloadState
	if ds == nil {
		return "Downloading…"
	}
	prefix := ""
	if n := len(m.downloadQueue); n > 0 {
		prefix = fmt.Sprintf("+%d queued  ", n)
		w -= len(prefix)
	}
	text := ui.TransferLine(ds.Written(), ds.Total(), time.Since(m.downloadSince), w, formatSize)
	if spare := w - ansi.StringWidth(text) - 2; spare >= 8 {
		text += "  " + ansi.Truncate(m.downloadKey, spare, "…")
	}
	return prefix + text
}

func (m *Model) syncListSelection() {
	if m.state == stateObjectList {
		m.syncSelectionDetails()
		return
	}
	if r := m.bucketTable.SelectedRow(); len(r) > 1 {
		m.bucket = r[1]
		m.selectedBucketDetails = m.bucketDetailsCache[m.bucket]
	}
}
func (m *Model) restoreSelection(pos position) {
	idx := 0
	if pos.name != "" {
		idx = max(0, objectRowIndex(m.objectMaps, pos.name))
		m.restoreLine = &pos.line
	}
	m.objectTable.SetCursor(idx)
	m.syncSelectionDetails()
}

// Settings owns input but listing, metadata and download results must still
// reach the browser while the panel is open.
func settingsInput(msg tea.Msg) bool {
	switch msg.(type) {
	case tea.KeyPressMsg, tea.PasteMsg, tea.MouseMsg, ui.SettingsSavedMsg, ui.SettingsErrMsg:
		return true
	}
	return false
}

func (m *Model) isStarred() bool {
	for _, at := range m.stars {
		if at == m.here() {
			return true
		}
	}
	return false
}

func relativeAge(iso string, now time.Time) string {
	t, err := time.Parse(time.RFC3339, iso)
	if err != nil || t.After(now) {
		return ""
	}
	d := now.Sub(t)
	if d < time.Minute {
		return " · just now"
	}
	if d < time.Hour {
		return fmt.Sprintf(" · %dm ago", int(d.Minutes()))
	}
	if d < 24*time.Hour {
		return fmt.Sprintf(" · %dh ago", int(d.Hours()))
	}
	return fmt.Sprintf(" · %dd ago", int(d.Hours()/24))
}

// Mark new or updated keys relative to the previous loaded window only.
func (m *Model) markChanges(rows []map[string]string) tea.Cmd {
	old := make(map[string]map[string]string, len(m.objectMapsAll))
	for _, r := range m.objectMapsAll {
		old[r["name"]] = r
	}
	m.changed = make(map[string]bool)
	for _, r := range rows {
		prev := old[r["name"]]
		if prev == nil || prev["etag"] != r["etag"] || prev["last_modified_iso"] != r["last_modified_iso"] || prev["size"] != r["size"] {
			m.changed[r["name"]] = true
			delete(m.objectDetailsCache, m.prefix+r["name"])
		}
	}
	if m.reduced() {
		m.changed = nil
		return nil
	}
	if len(m.changed) == 0 {
		return nil
	}
	id := m.listingID
	return tea.Tick(1200*time.Millisecond, func(time.Time) tea.Msg { return clearChanged(id) })
}

func (m *Model) selectionTitle() string {
	name := m.currentName()
	if i := m.objectTable.Cursor(); i >= 0 && i < len(m.objectMaps) && m.objectMaps[i]["type"] == "DIR" {
		return ui.Icon("folder") + "FOLDER DETAILS"
	}
	title := ui.Icon("file") + "OBJECT DETAILS"
	if i := strings.LastIndexByte(name, '.'); i > 0 && len(name)-i <= 10 && i < len(name)-1 {
		title += " · " + strings.ToUpper(name[i+1:])
	}
	return title
}

// Capture the regional client at enqueue time. Browsing another bucket must
// never redirect a pending transfer. Serial execution preserves uniquePath.
type transfer struct {
	bucket, key string
	client      *S3Client
}

func (m *Model) queueDownload(job transfer) tea.Cmd {
	if !m.downloading {
		return m.startDownload(job)
	}
	if m.downloadBucket == job.bucket && m.downloadKey == job.key {
		m.confirmation = "Already downloading"
		return nil
	}
	for _, pending := range m.downloadQueue {
		if pending.bucket == job.bucket && pending.key == job.key {
			m.confirmation = "Already queued"
			return nil
		}
	}
	m.downloadQueue = append(m.downloadQueue, job)
	m.confirmation = "Queued " + job.key
	return nil
}
func (m *Model) startDownload(job transfer) tea.Cmd {
	m.downloading = true
	m.downloadSince = time.Now()
	m.downloadBucket, m.downloadKey = job.bucket, job.key
	m.downloadState = &DownloadProgress{}
	m.statusMsg = ""
	return tea.Batch(m.downloadObjectCmd(job), downloadTickCmd(m.downloadState))
}

func (m *Model) detailWidth() int {
	if m.wide() {
		return inspectorWidth - 4
	}
	return max(20, m.width/2-5)
}

// Pack metadata into pages of wrapped lines. Sorting is important here:
// Go's map iteration order would otherwise move fields between pages.
func (m *Model) metadataLines(width int) []string {
	d := m.selectedDetails
	var lines []string
	add := func(label, value string) {
		if value == "" {
			value = "—"
		}
		lines = append(lines, strings.Split(ansi.Hardwrap(label+"  "+value, width, true), "\n")...)
	}
	if d.LoadError != "" {
		add("⚠ d to retry", d.LoadError)
	}
	add("Content-Type", d.ContentType)
	add("SSE", d.SSE)
	add("Version", d.VersionID)
	for _, group := range []struct {
		name string
		data map[string]string
	}{{"Tags", d.Tags}, {"Metadata", d.Metadata}} {
		var keys []string
		for k := range group.data {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		add(group.name, fmt.Sprint(len(keys)))
		for _, k := range keys {
			add("  "+k, group.data[k])
		}
	}
	add("Storage class", d.StorageClass)
	add("Encoding", d.ContentEncoding)
	add("Cache-Control", d.CacheControl)
	add("Disposition", d.ContentDisposition)
	add("KMS key", d.KMSKeyID)
	add("Restore", d.RestoreStatus)
	add("ACL", d.ACLGrants)
	add("Retention", d.Retention)
	add("Legal hold", d.LegalHold)
	return lines
}

const metadataRows = s3DetailsHeight - 2

func (m *Model) metadataPageCount() int {
	return (len(m.metadataLines(m.detailWidth()-2)) + metadataRows - 1) / metadataRows
}
func (m *Model) metadataPage(width int) (string, string) {
	lines := m.metadataLines(width)
	pages := (len(lines) + metadataRows - 1) / metadataRows
	page := min(m.metaPage, pages-1)
	start := page * metadataRows
	title := fmt.Sprintf("TAGS & METADATA  [ ] %d/%d", page+1, pages)
	return title, strings.Join(lines[start:min(start+metadataRows, len(lines))], "\n")
}
