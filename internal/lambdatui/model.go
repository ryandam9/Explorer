package lambdatui

import (
	"context"
	"log/slog"
	"math"
	"os"
	"os/exec"
	"time"

	"charm.land/bubbles/v2/spinner"
	"charm.land/bubbles/v2/textinput"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/atotto/clipboard"

	"github.com/ryandam9/aws_explorer/internal/config"
	"github.com/ryandam9/aws_explorer/internal/consolelink"
	"github.com/ryandam9/aws_explorer/internal/debugpane"
	"github.com/ryandam9/aws_explorer/internal/findings"
	"github.com/ryandam9/aws_explorer/internal/table"
	"github.com/ryandam9/aws_explorer/internal/ui"
)

type tab int

const (
	tabFunctions tab = iota
	tabLayers
	tabEventSources
	tabCount
)

var tabNames = [tabCount]string{"Functions", "Layers", "Event sources"}

// Fetch deadlines bound every load so a slow or hung AWS call surfaces a
// retryable error instead of spinning forever. The inventory fans out across
// every region; the per-function detail is a single call and gets less.
const (
	inventoryTimeout = 2 * time.Minute
	drillTimeout     = 45 * time.Second
)

type m struct {
	ctx        context.Context
	client     *Client
	regions    []string
	allRegions bool
	appCfg     *config.Config
	configPath string

	width, height int

	inv     Inventory
	loading bool
	err     error

	tab tab
	// sel remembers each tab's cursor so switching tabs restores the selection.
	sel  [tabCount]int
	tbl  table.Model
	view []rowT // active tab's filtered rows, parallel to the table's rows

	// Column sort for the active tab: sortCol -1 keeps the natural (name, region)
	// order; otherwise it indexes the tab's columns and sortAsc flips direction.
	// It resets to natural order on a tab switch (each tab has its own columns).
	sortCol int
	sortAsc bool

	filter       textinput.Model
	filterActive bool

	// Resource-detail view (Enter on a row): one scrolling page of titled
	// panels (detail_panels.go) — for a function a header band, summary cards
	// and the sections. Functions fetch GetFunction on demand (detailLoading
	// until the detailMsg lands); layers and event sources build their sections
	// synchronously from the loaded inventory. detailFocus is the focused panel,
	// detailOffset the page's scroll position.
	detailActive   bool
	detailTitle    string
	detailKey      string         // region/name of the function being described (stale-adopt guard)
	detailFunc     FunctionDetail // the loaded detail (for the code browser's CodeLocation)
	detailSections []section
	detailOffset   int
	detailFocus    int
	detailLoading  bool
	detailErr      error

	// Code browser (v on a function detail): an opt-in download of the
	// deployment package, then a file list plus a scrollable source viewer.
	// Because it fetches the package over the network (outside the AWS API) it is
	// gated behind a confirmation modal (codeConfirm) that states the size.
	codeConfirm  bool // confirmation modal shown before downloading
	codeActive   bool // the browser is open
	codeLoading  bool // download/unzip in flight
	codeErr      error
	codeKey      string // region/name guard for the async download
	codeTitle    string
	codeSizeNote string // human size shown in the confirmation
	codeFiles    []codeFile
	codeTbl      table.Model
	codeViewing  bool // a file is open in the viewport
	codeViewport viewport.Model
	codeFileName string
	codeFileIdx  int
	codeFileText string // the open file's display text (syntax-highlighted)

	// Findings panel (f) — deterministic runtime/health checks over the loaded
	// functions, computed synchronously (no AWS call).
	findingsActive bool
	findingList    []findings.Finding
	findingsTbl    table.Model

	// Activity view (a on a function): invocation counts for a day plus a regex
	// scan of that day's logs. See activity_view.go.
	act activityState

	// Usage and posture (usage.go), loaded in the background after each
	// inventory load: 30-day invocations, log retention, policy and URLs.
	// usage is nil until the load lands; usageNotes lists reads that failed.
	usage        map[string]*FunctionUsage
	usageLoading bool
	usageNotes   []string

	// loadGen tags each load so a refresh's stragglers can't patch a newer load.
	loadGen int

	// debug is the shared "~" activity overlay (live view of the tool's scan
	// logging), composited over the frame like every other TUI.
	debug debugpane.Model

	spinner   spinner.Model
	shimmer   ui.Shimmer
	reveal    ui.TableReveal
	toast     string
	toastExp  time.Time
	showAbout bool
}

type invMsg struct {
	gen int
	inv Inventory
	err error
}

type usageMsg struct {
	gen    int
	report UsageReport
}

// usageTimeout bounds the background usage/posture load.
const usageTimeout = 3 * time.Minute

type detailMsg struct {
	key    string // region/name of the function this describes (guards stale adopts)
	detail FunctionDetail
	err    error
}

type codeMsg struct {
	key   string // region/name guard so a stale download can't patch a newer view
	files []codeFile
	err   error
}

// codeDownloadTimeout bounds the package download + unzip.
const codeDownloadTimeout = 60 * time.Second

// cwJumpDoneMsg is delivered after the suspended cw TUI exits.
type cwJumpDoneMsg struct{ err error }

type clearToastMsg struct{}

// NewModel builds the Lambda dashboard over one or more regions. configPath is
// passed through to the child cw process for the logs jump.
func NewModel(ctx context.Context, awsCfg *config.AWSConfig, regions []string, allRegions bool, appCfg *config.Config, configPath string) (tea.Model, error) {
	client, err := NewClient(ctx, awsCfg, regions, allRegions)
	if err != nil {
		return nil, err
	}

	s := spinner.New()
	s.Spinner = spinner.Dot
	s.Style = lipgloss.NewStyle().Foreground(lipgloss.Color(ui.ColorAccent()))

	f := textinput.New()
	f.Placeholder = "Filter…"
	f.SetWidth(30)

	activeRegions := client.Regions()
	return &m{
		ctx:         ctx,
		client:      client,
		regions:     activeRegions,
		allRegions:  allRegions,
		appCfg:      appCfg,
		configPath:  configPath,
		filter:      f,
		spinner:     s,
		tbl:         newLambdaTable(tabColumns(tabFunctions, len(activeRegions) > 1)),
		findingsTbl: newLambdaTable(findingsColumns(len(activeRegions) > 1)),
		act:         activityState{inputs: newActivityInputs()},
		loading:     true,
		sortCol:     -1,
	}, nil
}

// rebuild recomputes the active tab's filtered rows and pushes them into the
// shared table, swapping in the tab's columns and restoring its cursor.
func (mm *m) rebuild() {
	mm.view = mm.buildView()
	cols := tabColumns(mm.tab, len(mm.regions) > 1)
	if mm.sortCol >= len(cols) {
		mm.sortCol = -1
	}
	table.ApplySortHeader(cols, mm.sortCol, mm.sortAsc, func(int) bool { return true })
	mm.tbl.SetColumns(cols)
	rows := make([]table.Row, 0, len(mm.view))
	for _, r := range mm.view {
		rows = append(rows, r.cells)
	}
	mm.tbl.SetRows(rows)
	if mm.sel[mm.tab] >= len(rows) {
		mm.sel[mm.tab] = max(0, len(rows)-1)
	}
	mm.tbl.SetCursor(mm.sel[mm.tab])
}

// switchTab moves to the next/previous tab, remembering the current cursor and
// restoring the destination tab's.
func (mm *m) switchTab(next bool) {
	mm.sel[mm.tab] = mm.tbl.Cursor()
	if next {
		mm.tab = (mm.tab + 1) % tabCount
	} else {
		mm.tab = (mm.tab + tabCount - 1) % tabCount
	}
	mm.filter.SetValue("")
	mm.filterActive = false
	mm.filter.Blur()
	mm.sortCol = -1 // each tab has its own columns; start in natural order
	mm.rebuild()
}

// cycleSort advances the active tab's sort: natural order → each column in turn
// → back to natural order. Each column starts ascending; press R to reverse.
func (mm *m) cycleSort() {
	mm.sortCol++
	if mm.sortCol >= len(tabColumns(mm.tab, len(mm.regions) > 1)) {
		mm.sortCol = -1
	}
	mm.sortAsc = true
	mm.sel[mm.tab] = 0
	mm.tbl.SetCursor(0)
	mm.rebuild()
}

func (mm *m) Init() tea.Cmd {
	return tea.Batch(mm.spinner.Tick, mm.beginLoad(), mm.shimmer.Start(false))
}

// beginLoad starts a fresh load: it bumps the generation, clears the inventory
// and returns the load command.
func (mm *m) beginLoad() tea.Cmd {
	mm.loadGen++
	mm.loading = true
	mm.inv = Inventory{}
	return mm.loadInventoryCmd(mm.loadGen)
}

func (mm *m) loadInventoryCmd(gen int) tea.Cmd {
	return func() tea.Msg {
		slog.Info("Listing Lambda resources", "regions", len(mm.regions))
		ctx, cancel := context.WithTimeout(mm.ctx, inventoryTimeout)
		defer cancel()
		inv, err := mm.client.LoadInventory(ctx)
		return invMsg{gen: gen, inv: inv, err: err}
	}
}

func (mm *m) loadUsageCmd(gen int, fns []Function) tea.Cmd {
	return func() tea.Msg {
		slog.Info("Loading Lambda usage and posture", "functions", len(fns))
		ctx, cancel := context.WithTimeout(mm.ctx, usageTimeout)
		defer cancel()
		return usageMsg{gen: gen, report: mm.client.LoadUsage(ctx, fns, time.Now())}
	}
}

func (mm *m) loadDetailCmd(region, name string) tea.Cmd {
	key := region + "/" + name
	return func() tea.Msg {
		slog.Info("Loading Lambda function detail", "function", name, "region", region)
		ctx, cancel := context.WithTimeout(mm.ctx, drillTimeout)
		defer cancel()
		d, err := mm.client.FunctionDetail(ctx, region, name)
		return detailMsg{key: key, detail: d, err: err}
	}
}

// jumpToLogsCmd suspends the dashboard and runs the cw Logs TUI as a child of
// this same binary, pre-filtered to the function's CloudWatch log group.
func (mm *m) jumpToLogsCmd(group, region string) tea.Cmd {
	self, err := os.Executable()
	if err != nil {
		return func() tea.Msg { return cwJumpDoneMsg{err: err} }
	}
	var profile string
	if mm.appCfg != nil {
		profile = mm.appCfg.AWS.Profile
	}
	args := cwJumpArgs(group, region, profile, ui.ConfigArgPath(mm.configPath))
	return tea.ExecProcess(exec.Command(self, args...), func(err error) tea.Msg {
		return cwJumpDoneMsg{err: err}
	})
}

// cwJumpArgs builds the argv for the child `cw` invocation that opens a
// function's logs. Pure, so it is table-tested.
func cwJumpArgs(group, region, profile, configPath string) []string {
	args := []string{"cw", "--group", group}
	if region != "" && region != "global" {
		args = append(args, "--region", region)
	}
	if profile != "" {
		args = append(args, "--profile", profile)
	}
	if configPath != "" {
		args = append(args, "--config", configPath)
	}
	return args
}

func toastCmd(d time.Duration) tea.Cmd {
	return tea.Tick(d, func(time.Time) tea.Msg { return clearToastMsg{} })
}

func (mm *m) setToast(s string) {
	mm.toast = s
	mm.toastExp = time.Now().Add(3 * time.Second)
}

func (mm *m) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmds []tea.Cmd

	// The debug overlay ("~") intercepts only its own key/mouse input; every other
	// message (the streaming load, spinner ticks) falls through so background work
	// keeps progressing while it is open (rule #10).
	if mm.debug.Visible() {
		if mm.debug.HandleInput(msg) {
			return mm, nil
		}
	}

	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		mm.width = msg.Width
		mm.height = msg.Height
		if mm.act.active {
			mm.refreshActivityRows() // the MESSAGE column fills the new width
			if mm.act.inv.active && !mm.act.inv.loading {
				mm.refreshInvocationRows()
			}
		}

	case spinner.TickMsg:
		mm.debug.Refresh()
		var cmd tea.Cmd
		mm.spinner, cmd = mm.spinner.Update(msg)
		cmds = append(cmds, cmd)

	case ui.ShimmerTick:
		if !mm.loading {
			mm.shimmer.Stop()
		} else if cmd := mm.shimmer.Advance(msg); cmd != nil {
			cmds = append(cmds, cmd)
		}

	case ui.TableRevealTick:
		if cmd := mm.reveal.Advance(msg); cmd != nil {
			cmds = append(cmds, cmd)
		}

	case ui.AnimationChangedMsg:
		if mm.loading {
			if cmd := mm.shimmer.Start(false); cmd != nil {
				cmds = append(cmds, cmd)
			}
		} else if cmd := mm.startActiveReveal(); cmd != nil {
			cmds = append(cmds, cmd)
		}

	case clearToastMsg:
		mm.toast = ""

	case cwJumpDoneMsg:
		if msg.err != nil {
			mm.setToast("Could not open logs: " + msg.err.Error())
			cmds = append(cmds, toastCmd(4*time.Second))
		}

	case invMsg:
		if msg.gen != mm.loadGen {
			break // a newer load superseded this one
		}
		mm.loading = false
		mm.shimmer.Stop()
		if msg.err != nil {
			mm.err = msg.err
		} else {
			mm.inv = msg.inv
			mm.usage, mm.usageNotes, mm.usageLoading = nil, nil, len(msg.inv.Functions) > 0
			mm.rebuild()
			if cmd := mm.reveal.StartTable("main", &mm.tbl, false); cmd != nil {
				cmds = append(cmds, cmd)
			}
			if mm.usageLoading {
				cmds = append(cmds, mm.loadUsageCmd(msg.gen, msg.inv.Functions))
			}
		}

	case usageMsg:
		if msg.gen != mm.loadGen {
			break // a newer load superseded this one
		}
		mm.usageLoading = false
		mm.usage, mm.usageNotes = msg.report.ByKey, msg.report.Notes
		mm.rebuild()
		if mm.findingsActive {
			mm.openFindings() // the new checks now have their inputs
		}

	case detailMsg:
		// A stale detail can arrive after the view was closed or moved to another
		// function; only adopt it while the matching function detail is still open.
		if mm.detailActive && mm.detailLoading && msg.key == mm.detailKey {
			mm.detailLoading = false
			mm.detailErr = msg.err
			if msg.err == nil {
				msg.detail.Triggers = triggersFor(mm.inv, msg.detail.Region, msg.detail.Name)
				mm.detailFunc = msg.detail
				mm.setDetailSections(msg.detail.sections())
			}
		}

	case codeMsg:
		// Adopt only while the matching code browser is still open and loading.
		if mm.codeActive && mm.codeLoading && msg.key == mm.codeKey {
			mm.codeLoading = false
			mm.codeErr = msg.err
			if msg.err == nil {
				mm.setCodeFiles(msg.files)
			}
		}

	case activityMetricsMsg:
		mm.handleActivityMetrics(msg)

	case activityPageMsg:
		mm.handleActivityPage(msg, &cmds)

	case invocationMsg:
		mm.handleInvocationMsg(msg)

	case tea.PasteMsg:
		// A paste is its own message, not key presses (paste.go).
		cmds = append(cmds, mm.handlePaste(msg))

	case tea.KeyPressMsg:
		mm.reveal.Stop()
		prevTab, prevFindings := mm.tab, mm.findingsActive
		cmds = append(cmds, mm.handleKey(msg)...)
		if mm.tab != prevTab && !mm.findingsActive && !mm.act.active && !mm.codeActive {
			if cmd := mm.reveal.StartTable("main", &mm.tbl, false); cmd != nil {
				cmds = append(cmds, cmd)
			}
		} else if mm.findingsActive && !prevFindings {
			if cmd := mm.reveal.StartTable("findings", &mm.findingsTbl, false); cmd != nil {
				cmds = append(cmds, cmd)
			}
		}
		if mm.loading {
			if cmd := mm.shimmer.Start(false); cmd != nil {
				cmds = append(cmds, cmd)
			}
		}

	default:
		// The activity form's text inputs blink their cursor via their own
		// messages; route those to the focused field.
		if mm.act.formActive {
			var cmd tea.Cmd
			mm.act.inputs[mm.act.focus], cmd = mm.act.inputs[mm.act.focus].Update(msg)
			cmds = append(cmds, cmd)
		}
	}

	return mm, tea.Batch(cmds...)
}

func (mm *m) handleKey(msg tea.KeyPressMsg) []tea.Cmd {
	var cmds []tea.Cmd

	// Error screen: Enter/Esc retries, q quits.
	if mm.err != nil {
		switch msg.String() {
		case "q", "ctrl+c":
			return []tea.Cmd{tea.Quit}
		case "enter", "esc":
			mm.err = nil
			cmds = append(cmds, mm.beginLoad(), mm.spinner.Tick)
		}
		return cmds
	}

	if mm.showAbout {
		mm.showAbout = false
		return cmds
	}

	// The activity form floats over whichever screen opened it, and the activity
	// report owns the whole screen, so both claim keys first.
	if mm.act.formActive {
		mm.handleActivityFormKey(msg, &cmds)
		return cmds
	}
	if mm.act.active {
		mm.handleActivityKey(msg, &cmds)
		return cmds
	}

	// The code browser and its download confirmation are layered on top of the
	// detail view (detailActive stays true underneath), so they must claim keys
	// before the detail handler — otherwise the detail view swallows them.
	if mm.codeConfirm {
		switch msg.String() {
		case "y", "enter":
			mm.startCodeDownload(&cmds)
		case "esc", "n", "q":
			mm.codeConfirm = false
		}
		return cmds
	}
	if mm.codeActive {
		mm.handleCodeKey(msg, &cmds)
		return cmds
	}

	// Full-screen detail view: a grid of per-section panels. Tab/Shift+Tab (and
	// arrows) move focus between tiles; the focused tile scrolls; Esc/Enter close.
	// Checked before the other guards since it owns the whole screen.
	if mm.detailActive {
		switch msg.String() {
		case "q", "ctrl+c":
			return []tea.Cmd{tea.Quit}
		case "esc", "enter", "backspace":
			mm.detailActive = false
		case "tab", "right", "l", "n":
			mm.focusDetailPanel(1)
		case "shift+tab", "left", "h", "p":
			mm.focusDetailPanel(-1)
		case "up", "k":
			mm.scrollDetail(-1)
		case "down", "j":
			mm.scrollDetail(1)
		case "pgup":
			mm.scrollDetail(-(mm.detailPageHeight() - 2))
		case "pgdown", "pgdn", "space":
			mm.scrollDetail(mm.detailPageHeight() - 2)
		case "g", "home":
			mm.detailOffset, mm.detailFocus = 0, 0
		case "G", "end":
			mm.scrollDetail(math.MaxInt32)
		case "y":
			if txt := mm.focusedPanelText(); txt != "" {
				_ = clipboard.WriteAll(txt)
				mm.setToast("Copied the panel's text")
				cmds = append(cmds, toastCmd(3*time.Second))
			}
		case "v":
			mm.requestCode(&cmds)
		case ui.KeyAbout:
			mm.showAbout = true
		}
		return cmds
	}

	// Filter input captures keys while active.
	if mm.filterActive {
		switch msg.String() {
		case "enter", "esc":
			if msg.String() == "esc" {
				mm.filter.SetValue("")
			}
			mm.filterActive = false
			mm.filter.Blur()
			mm.rebuild()
		default:
			var cmd tea.Cmd
			mm.filter, cmd = mm.filter.Update(msg)
			cmds = append(cmds, cmd)
			mm.rebuild()
		}
		return cmds
	}

	// Findings panel sub-view.
	if mm.findingsActive {
		switch msg.String() {
		case "q", "ctrl+c":
			return []tea.Cmd{tea.Quit}
		case "esc", "backspace", "left":
			mm.findingsActive = false
		case "up", "k":
			mm.findingsTbl.MoveUp(1)
		case "down", "j":
			mm.findingsTbl.MoveDown(1)
		case "g", "home":
			mm.findingsTbl.GotoTop()
		case "G", "end":
			mm.findingsTbl.GotoBottom()
		case "<", ",":
			mm.findingsTbl.ScrollLeft()
		case ">", ".":
			mm.findingsTbl.ScrollRight()
		case "y":
			if f, ok := mm.selectedFinding(); ok && f.Fix != "" {
				_ = clipboard.WriteAll(f.Fix)
				mm.setToast("Copied suggested fix")
				cmds = append(cmds, toastCmd(3*time.Second))
			}
		case ui.KeyAbout:
			mm.showAbout = true
		}
		return cmds
	}

	// Dashboard.
	switch msg.String() {
	case "q", "ctrl+c":
		return []tea.Cmd{tea.Quit}
	case "tab", "right", "l":
		mm.switchTab(true)
	case "shift+tab", "left", "h":
		mm.switchTab(false)
	case "up", "k":
		mm.tbl.MoveUp(1)
	case "down", "j":
		mm.tbl.MoveDown(1)
	case "g", "home":
		mm.tbl.GotoTop()
	case "G", "end":
		mm.tbl.GotoBottom()
	case "<", ",":
		mm.tbl.ScrollLeft()
	case ">", ".":
		mm.tbl.ScrollRight()
	case "/":
		mm.filterActive = true
		mm.filter.Focus()
	case "r":
		mm.startReload(&cmds)
	case "enter":
		mm.openDetail(&cmds)
	case "f":
		mm.openFindings()
	case "S":
		mm.cycleSort()
	case "R":
		if mm.sortCol >= 0 {
			mm.sortAsc = !mm.sortAsc
			mm.tbl.SetCursor(0)
			mm.rebuild()
		}
	case "a":
		mm.openActivityForm()
	case "L":
		if fn, ok := mm.selectedFunction(); ok {
			cmds = append(cmds, mm.jumpToLogsCmd(fn.LogGroup, fn.Region))
		}
	case "o":
		mm.openConsole(&cmds)
	case ui.KeyDebug:
		mm.debug.Open(mm.width, mm.height)
	case ui.KeyAbout:
		mm.showAbout = true
	}
	return cmds
}

// openDetail opens the full-screen detail view for the selected row. Functions
// fetch GetFunction on demand (the panels are built when the data arrives);
// layers and event sources build their sections straight from the loaded
// inventory, so their grid is ready immediately.
func (mm *m) openDetail(cmds *[]tea.Cmd) {
	r, ok := mm.selectedRow()
	if !ok {
		return
	}
	mm.detailActive = true
	mm.detailErr = nil
	mm.detailFocus = 0
	mm.detailSections = nil
	mm.detailOffset = 0
	mm.detailFunc = FunctionDetail{} // repopulated only when a function's detail loads
	switch r.typ {
	case "function":
		mm.detailLoading = true
		mm.detailTitle = "Function — " + r.name
		mm.detailKey = r.region + "/" + r.name
		*cmds = append(*cmds, mm.loadDetailCmd(r.region, r.name), mm.spinner.Tick)
	case "layer":
		if r.layer == nil {
			mm.detailActive = false
			return
		}
		mm.detailLoading = false
		mm.detailTitle = "Layer — " + r.layer.Name
		mm.setDetailSections(layerSections(*r.layer))
	case "event-source-mapping":
		if r.es == nil {
			mm.detailActive = false
			return
		}
		mm.detailLoading = false
		mm.detailTitle = "Event source — " + r.es.FunctionName
		mm.setDetailSections(eventSourceSections(*r.es))
	}
}

// setDetailSections adopts a fresh set of sections, back at the top of the
// page with the first panel focused.
func (mm *m) setDetailSections(sections []section) {
	mm.detailSections = sections
	mm.detailOffset, mm.detailFocus = 0, 0
}

// startReload kicks off an inventory reload unless one is already running, so a
// double-press of r can't fire concurrent loads.
func (mm *m) startReload(cmds *[]tea.Cmd) {
	if mm.loading {
		return
	}
	*cmds = append(*cmds, mm.beginLoad(), mm.spinner.Tick)
}

// openFindings computes the deterministic findings over the loaded functions
// and opens the panel. Synchronous — no AWS call — so there is no loading state.
func (mm *m) openFindings() {
	mm.findingList = mm.computeFindings()
	mm.findingsActive = true
	multi := len(mm.regions) > 1
	mm.findingsTbl.SetColumns(findingsColumns(multi))
	rows := make([]table.Row, 0, len(mm.findingList))
	for _, f := range mm.findingList {
		rows = append(rows, findingRow(f, multi))
	}
	mm.findingsTbl.SetRows(rows)
	mm.findingsTbl.SetCursor(0)
}

// openConsole copies (and opens, when local) the console URL for the selected
// row.
func (mm *m) openConsole(cmds *[]tea.Cmd) {
	res, ok := mm.selectedResource()
	if !ok {
		return
	}
	url, _ := consolelink.URL(res)
	_ = clipboard.WriteAll(url)
	if consolelink.CanOpenBrowser() && consolelink.Open(url) == nil {
		mm.setToast("Opened in browser · copied console URL")
	} else {
		mm.setToast("Copied console URL")
	}
	*cmds = append(*cmds, toastCmd(3*time.Second))
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func (mm *m) PageTitle() string {
	base := "AWS Lambda"
	if mm.act.active {
		return base + " › Activity — " + mm.act.query.Function
	}
	if mm.codeActive {
		return base + " › " + mm.codeTitle
	}
	if mm.detailActive {
		return base + " › " + mm.detailTitle
	}
	if mm.findingsActive {
		return base + " › Findings"
	}
	return base + " › " + tabNames[mm.tab]
}
