package cwtui

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"charm.land/bubbles/v2/spinner"
	"charm.land/bubbles/v2/textinput"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/atotto/clipboard"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs/types"
	"github.com/charmbracelet/x/ansi"
	"github.com/dustin/go-humanize"

	"github.com/ryandam9/aws_explorer/internal/config"
	"github.com/ryandam9/aws_explorer/internal/consolelink"
	"github.com/ryandam9/aws_explorer/internal/debugpane"
	"github.com/ryandam9/aws_explorer/internal/downloads"
	"github.com/ryandam9/aws_explorer/internal/table"
	"github.com/ryandam9/aws_explorer/internal/ui"
)

type focusArea int

const (
	focusGroups focusArea = iota
	focusStreams
	focusEvents
)

type activeView int

const (
	viewStreams activeView = iota
	viewEvents
)

type model struct {
	ctx        context.Context
	awsCfg     *config.AWSConfig
	regions    []string
	allRegions bool
	configPath string
	appCfg     *config.Config
	client     *CWLogsClient

	// Window dimension
	width  int
	height int

	// Navigation & State
	focus focusArea
	view  activeView

	// Log Groups Panel
	groups            []LogGroup
	filteredGroups    []LogGroup
	selectedGroupIdx  int
	groupSearch       textinput.Model
	groupSearchActive bool
	groupsLoading     bool

	// Log Streams Panel
	streams            []types.LogStream
	filteredStreams    []types.LogStream
	selectedStreamIdx  int
	streamSearch       textinput.Model
	streamSearchActive bool
	streamsLoading     bool

	// Log Events Panel
	events            []types.FilteredLogEvent
	selectedEventIdx  int
	eventSearch       textinput.Model
	eventSearchActive bool
	eventsLoading     bool
	groupLevelSearch  bool          // If true, queries entire group instead of specific stream
	lookback          time.Duration // server-side query window (FilterLogEvents StartTime)
	maxEvents         int           // full log viewer's event ceiling (0 = unlimited)

	// streamMatch is the [2] Log streams panel's "which streams contain this
	// string?" mode (F): one group-wide query, tallied per stream.
	streamMatch streamMatchState

	// Table rendering of the events panel ("t"): the shared table widget with
	// zebra striping, like every other data grid in the app. It shows Time and
	// Message only — the stream and each JSON field's full value live in the
	// record view (v) — and a message too long for its column wraps onto
	// continuation rows rather than being cut off. eventsJSON ("J") expands
	// embedded JSON into indented lines inside the Message cell, the same
	// thing J does to the viewer's log lines.
	eventsTableMode bool
	eventsJSON      bool
	eventsTable     table.Model

	// Full log viewer (opened with Enter on an event)
	viewer logViewer

	// Event record view ("v" on an event): the selected event vertically with
	// every field's full value, unclipped.
	recordActive bool
	recordVP     viewport.Model
	recordText   string // plain text of the open record, for y (copy)

	// Watch Mode (Live tailing)
	watchMode bool

	// downloading guards the "D" full-window event download: one at a time,
	// and the status bar shows progress while it runs.
	downloading bool

	// showAbout toggles the "what is this page" overlay ("i"), shown over the
	// group/stream browser.
	showAbout bool

	// showHelp toggles the "?" key-reference overlay. Unlike showAbout it also
	// works over the full log viewer, since the viewer has its own key set.
	showHelp bool

	// TUI Utilities
	spinner  spinner.Model
	shimmer  ui.Shimmer
	reveal   ui.TableReveal
	err      error
	toast    string
	toastExp time.Time

	debug debugpane.Model // "~" live activity overlay
}

// Msg types
type groupsMsg struct {
	groups []LogGroup
	err    error
}

type streamsMsg struct {
	groupName string
	region    string
	streams   []types.LogStream
	err       error
}

type eventsMsg struct {
	events []types.FilteredLogEvent
	err    error
}

// downloadMsg reports the outcome of a "D" download: the full-window event
// fetch plus the file write, both done off the UI loop.
type downloadMsg struct {
	path      string
	count     int
	truncated bool
	err       error
}

type clearToastMsg struct{}
type watchTickMsg struct{}

// NewModel builds the CloudWatch Logs explorer over one or more regions (all
// enabled regions when allRegions is true). groupFilter, streamFilter and
// eventPattern pre-populate the three search inputs (the event pattern is
// applied server-side on the first event query). since bounds how far back
// event queries scan (0 means the 24h default); the "p" key cycles it later.
func NewModel(ctx context.Context, awsCfg *config.AWSConfig, regions []string, allRegions bool, configPath string, appCfg *config.Config, groupFilter, streamFilter, eventPattern string, since time.Duration, maxEvents int) (tea.Model, error) {
	client, err := NewCWLogsClient(ctx, awsCfg, regions, allRegions)
	if err != nil {
		return nil, err
	}

	s := spinner.New()
	s.Spinner = spinner.Dot
	s.Style = lipgloss.NewStyle().Foreground(lipgloss.Color(ui.ColorAccent()))

	gSearch := textinput.New()
	gSearch.Placeholder = "Filter log groups…"
	gSearch.SetWidth(30)

	sSearch := textinput.New()
	sSearch.Placeholder = "Filter log streams…"
	sSearch.SetWidth(30)

	eSearch := textinput.New()
	eSearch.Placeholder = "CloudWatch pattern(s); ; = OR (e.g. ERROR; timeout)…"
	eSearch.SetWidth(40)

	vSearch := textinput.New()
	vSearch.Placeholder = "Find in log…"
	vSearch.SetWidth(40)

	vGrep := textinput.New()
	vGrep.Placeholder = "grep regex (smart case; e.g. error|timeout)…"
	vGrep.SetWidth(40)

	mSearch := textinput.New()
	mSearch.Placeholder = "string or pattern to find across every stream…"
	mSearch.SetWidth(40)

	gSearch.SetValue(groupFilter)
	sSearch.SetValue(streamFilter)
	eSearch.SetValue(eventPattern)

	if since <= 0 {
		since = defaultLookback
	}

	// The flag wins over cw.maxEvents, which wins over the built-in default;
	// 0 here means "unlimited" (see ResolveMaxEvents).
	cfgMaxEvents := 0
	if appCfg != nil {
		cfgMaxEvents = appCfg.CW.MaxEvents
	}
	resolvedMaxEvents := ResolveMaxEvents(maxEvents, cfgMaxEvents)

	m := &model{
		ctx:          ctx,
		awsCfg:       awsCfg,
		regions:      client.Regions(),
		allRegions:   allRegions,
		configPath:   configPath,
		appCfg:       appCfg,
		client:       client,
		focus:        focusGroups,
		view:         viewStreams,
		spinner:      s,
		groupSearch:  gSearch,
		streamSearch: sSearch,
		eventSearch:  eSearch,
		lookback:     since,
		maxEvents:    resolvedMaxEvents,
		viewer:       logViewer{search: vSearch, grepInput: vGrep},
		streamMatch:  streamMatchState{input: mSearch},
	}

	return m, nil
}

func (m *model) Init() tea.Cmd {
	m.groupsLoading = true
	return tea.Batch(
		m.spinner.Tick,
		m.loadGroupsCmd(""),
		m.shimmer.Start(false),
	)
}

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmds []tea.Cmd

	// While the debug overlay is open, it consumes key/mouse input; every other
	// message falls through so loads keep streaming underneath.
	if m.debug.Visible() {
		if m.debug.HandleInput(msg) {
			return m, nil
		}
	}

	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		// Both table layouts size their Message column from the width, and the
		// message wraps into it — so a resize has to rebuild them, not just
		// re-render, or the text stays wrapped for the old width.
		if m.viewer.active {
			m.viewer.rebuild(m.viewerWrapWidth())
			if m.viewer.tableMode {
				m.viewer.tableWidth = m.viewerTableWidth()
				m.viewer.rebuildTable()
			}
		}
		if m.eventsTableMode {
			m.buildEventsTable()
		}

	case spinner.TickMsg:
		m.debug.Refresh()
		var cmd tea.Cmd
		m.spinner, cmd = m.spinner.Update(msg)
		cmds = append(cmds, cmd)

	case ui.ShimmerTick:
		if !m.cwAnyLoading() {
			m.shimmer.Stop()
		} else if cmd := m.shimmer.Advance(msg); cmd != nil {
			cmds = append(cmds, cmd)
		}

	case ui.TableRevealTick:
		if cmd := m.reveal.Advance(msg); cmd != nil {
			cmds = append(cmds, cmd)
		}

	case ui.AnimationChangedMsg:
		if m.cwAnyLoading() {
			if cmd := m.shimmer.Start(false); cmd != nil {
				cmds = append(cmds, cmd)
			}
		} else if m.viewer.active && m.viewer.tableMode {
			if cmd := m.reveal.StartTable("viewer", &m.viewer.table, false); cmd != nil {
				cmds = append(cmds, cmd)
			}
		} else if m.eventsTableMode && len(m.events) > 0 {
			if cmd := m.reveal.StartTable("events", &m.eventsTable, false); cmd != nil {
				cmds = append(cmds, cmd)
			}
		}

	case clearToastMsg:
		m.toast = ""

	case watchTickMsg:
		if m.watchMode && m.view == viewEvents {
			cmds = append(cmds, m.loadEventsCmd())
			cmds = append(cmds, m.watchTickCmd())
		}

	case groupsMsg:
		m.groupsLoading = false
		if msg.err != nil {
			m.err = msg.err
		} else {
			m.groups = msg.groups
			m.filterGroups()
		}

	case streamsMsg:
		// Drop responses for groups no longer selected (eager loads while
		// arrowing through the group list race each other). The same group
		// name can exist in several regions, so match on both.
		sel, ok := m.selectedGroup()
		if !ok ||
			msg.groupName != aws.ToString(sel.LogGroupName) ||
			msg.region != sel.Region {
			return m, tea.Batch(cmds...)
		}
		m.streamsLoading = false
		if msg.err != nil {
			m.err = msg.err
		} else {
			m.streams = msg.streams
			m.filterStreams()
		}

	case eventsMsg:
		m.eventsLoading = false
		if msg.err != nil && len(msg.events) == 0 {
			m.err = msg.err
		} else {
			if msg.err != nil {
				// Partial multi-pattern result: show what succeeded, but a
				// failed pattern must never pass silently as "no matches".
				m.setToast("Some patterns failed: " + clipToastText(msg.err.Error()))
				cmds = append(cmds, toastCmd(5*time.Second))
			}
			m.events = msg.events
			// Keep selected index in bounds
			if m.selectedEventIdx >= len(m.events) {
				m.selectedEventIdx = max(0, len(m.events)-1)
			}
			if m.eventsTableMode {
				m.buildEventsTable()
				if cmd := m.reveal.StartTable("events", &m.eventsTable, false); cmd != nil {
					cmds = append(cmds, cmd)
				}
			}
		}

	case downloadMsg:
		m.downloading = false
		if msg.err != nil {
			m.setToast("Download failed: " + msg.err.Error())
		} else {
			note := ""
			if msg.truncated {
				note = fmt.Sprintf(" (truncated at %d events)", downloadMaxEvents)
			}
			m.setToast(fmt.Sprintf("Downloaded %d events to %s%s", msg.count, msg.path, note))
		}
		cmds = append(cmds, toastCmd(4*time.Second))

	case streamMatchMsg:
		m.handleStreamMatchResult(msg, &cmds)

	case matchedStreamMsg:
		m.handleMatchedStream(msg, &cmds)

	case viewerEventsMsg:
		m.handleViewerEvents(msg, &cmds)

	case viewerTickMsg:
		// Stream new events while the viewer stays open on the same target.
		// The initial backfill sweeps the whole query window and can outlast a
		// tick; re-issuing it every 3s would multiply the same scan (and its
		// cost) for nothing, so keep ticking but wait for it to land.
		if m.viewer.active && msg.key == m.viewer.key {
			if !m.viewer.loading {
				cmds = append(cmds, m.loadViewerEventsCmd(false))
			}
			cmds = append(cmds, m.viewerTickCmd())
		}

	case tea.PasteMsg:
		// Bracketed paste arrives as its own message, not as key presses, so
		// it has to be routed to the focused input explicitly.
		m.handlePaste(msg, &cmds)

	case tea.KeyPressMsg:
		m.reveal.Stop()
		// Error screen: Enter/Esc clears the error and retries, q quits.
		if m.err != nil {
			switch msg.String() {
			case "q", "ctrl+c":
				return m, tea.Quit
			case "enter", "esc":
				m.err = nil
				if len(m.groups) == 0 {
					m.groupsLoading = true
					cmds = append(cmds, m.loadGroupsCmd(""))
				}
			}
			return m, tea.Batch(cmds...)
		}

		// About overlay: static text, any key closes it. Checked before the
		// viewer/search guards since it floats over the browser only.
		if m.showAbout {
			m.showAbout = false
			return m, tea.Batch(cmds...)
		}

		// Help overlay: static key reference, any key closes it. Checked
		// before the viewer guard so it also closes over the full log viewer.
		if m.showHelp {
			m.showHelp = false
			return m, tea.Batch(cmds...)
		}

		// Event record view: owns its scroll/copy/close keys; everything else
		// is ignored so a stray key can't mutate the browser underneath.
		if m.recordActive {
			m.handleRecordKeys(msg, &cmds)
			return m, tea.Batch(cmds...)
		}

		// Full log viewer captures all keys while open
		if m.viewer.active {
			m.handleViewerKeys(msg, &cmds)
			return m, tea.Batch(cmds...)
		}

		// If search inputs are active, direct keys to them
		if m.groupSearchActive && m.focus == focusGroups {
			switch msg.String() {
			case "enter":
				m.groupSearchActive = false
				m.filterGroups()
			case "esc":
				m.groupSearchActive = false
				m.groupSearch.SetValue("")
				m.filterGroups()
			default:
				var cmd tea.Cmd
				m.groupSearch, cmd = m.groupSearch.Update(msg)
				cmds = append(cmds, cmd)
				m.filterGroups()
			}
			return m, tea.Batch(cmds...)
		}

		if m.streamSearchActive && m.focus == focusStreams {
			switch msg.String() {
			case "enter":
				m.streamSearchActive = false
				m.filterStreams()
			case "esc":
				m.streamSearchActive = false
				m.streamSearch.SetValue("")
				m.filterStreams()
			default:
				var cmd tea.Cmd
				m.streamSearch, cmd = m.streamSearch.Update(msg)
				cmds = append(cmds, cmd)
				m.filterStreams()
			}
			return m, tea.Batch(cmds...)
		}

		if m.eventSearchActive && m.focus == focusEvents {
			switch msg.String() {
			case "enter":
				m.eventSearchActive = false
				m.eventsLoading = true
				cmds = append(cmds, m.loadEventsCmd())
			case "esc":
				m.eventSearchActive = false
				if m.eventSearch.Value() == "" && len(m.events) == 0 && !m.eventsLoading {
					// Backing out of the G pattern prompt before any query
					// ran: return to the streams panel instead of firing
					// the unfiltered everything-query Esc normally means.
					m.handleBack(&cmds)
					return m, tea.Batch(cmds...)
				}
				m.eventSearch.SetValue("")
				m.eventsLoading = true
				cmds = append(cmds, m.loadEventsCmd())
			default:
				var cmd tea.Cmd
				m.eventSearch, cmd = m.eventSearch.Update(msg)
				cmds = append(cmds, cmd)
			}
			return m, tea.Batch(cmds...)
		}

		// The stream-match mode owns the streams panel while it is showing;
		// anything it doesn't own falls through to the global keys below.
		if m.streamMatch.visible() && m.focus == focusStreams {
			if m.handleStreamMatchKeys(msg, &cmds) {
				return m, tea.Batch(cmds...)
			}
		}

		// Global navigation
		switch msg.String() {
		case "q", "ctrl+c":
			return m, tea.Quit

		case "tab":
			m.cycleFocus(true)
		case "shift+tab":
			m.cycleFocus(false)

		case "up", "k":
			cmds = append(cmds, m.navigateList(-1))
		case "down", "j":
			cmds = append(cmds, m.navigateList(1))

		case "/":
			m.activateSearch()

		case "enter":
			m.handleSelection(&cmds)

		case "esc", "backspace":
			m.handleBack(&cmds)

		case "y":
			m.handleCopy(&cmds)

		case "o":
			// Console URL for the selected log group: copy, and open in a
			// browser when the session is local.
			if grp, ok := m.selectedGroup(); ok && grp.LogGroupName != nil {
				url := consolelink.LogGroupURL(grp.Region, *grp.LogGroupName)
				_ = clipboard.WriteAll(url)
				if consolelink.CanOpenBrowser() && consolelink.Open(url) == nil {
					m.setToast("Opened in browser · copied console URL")
				} else {
					m.setToast("Copied console URL")
				}
				cmds = append(cmds, toastCmd(3*time.Second))
			}

		case "s":
			m.handleExport(&cmds)

		case "D":
			m.handleDownload(&cmds)

		case "C":
			m.clearAllFilters(&cmds)

		case ui.KeyDebug:
			m.debug.Open(m.width, m.height)

		case ui.KeyAbout:
			m.showAbout = true

		case ui.KeyHelp:
			m.showHelp = true

		case "W":
			if m.view == viewEvents {
				m.watchMode = !m.watchMode
				if m.watchMode {
					m.setToast("Live tail watch mode active")
					cmds = append(cmds, toastCmd(3*time.Second), m.watchTickCmd())
				} else {
					m.setToast("Live tail watch mode deactivated")
					cmds = append(cmds, toastCmd(3*time.Second))
				}
			}

		case "F":
			// Which streams contain this string? One group-wide query,
			// tallied per stream — no per-stream fan-out.
			if m.focus == focusStreams && m.view == viewStreams {
				m.openStreamMatch()
			}

		case "G":
			if len(m.filteredGroups) > 0 {
				m.groupLevelSearch = !m.groupLevelSearch
				m.view = viewEvents
				m.focus = focusEvents
				m.watchMode = false
				if m.groupLevelSearch && m.eventSearch.Value() == "" {
					// G is a *search* across the whole group: with no
					// pattern set yet, prompt for one instead of dumping
					// every stream's events. Enter on the empty prompt
					// still browses everything — but explicitly.
					m.events = nil
					m.selectedEventIdx = 0
					m.eventsLoading = false
					m.eventSearchActive = true
					m.eventSearch.Focus()
					break
				}
				m.eventsLoading = true
				cmds = append(cmds, m.loadEventsCmd())
			}

		case "t":
			// Toggle the events panel between the plain list and the shared
			// zebra-striped table (Time / [Stream] / Message columns).
			if m.view == viewEvents {
				m.eventsTableMode = !m.eventsTableMode
				if m.eventsTableMode {
					m.buildEventsTable()
				}
			}

		case "J":
			// In table mode, expand JSON embedded in each message into
			// indented lines inside the Message cell (the viewer's J does the
			// same to its log lines).
			if m.view == viewEvents && m.eventsTableMode {
				m.eventsJSON = !m.eventsJSON
				m.buildEventsTable()
			}

		case "p":
			// Cycle the server-side query window (30m → … → 7d). Narrower
			// windows scan less data, so busy groups answer faster.
			if m.view == viewEvents {
				m.lookback = nextLookback(m.lookback)
				m.eventsLoading = true
				cmds = append(cmds, m.loadEventsCmd())
			}

		case "v":
			// Record view: the selected event vertically, every field's full
			// value unclipped — the escape hatch from table-cell truncation.
			if m.view == viewEvents {
				m.openEventRecord()
			}
		}
	}

	if m.cwAnyLoading() {
		if cmd := m.shimmer.Start(false); cmd != nil {
			cmds = append(cmds, cmd)
		}
	} else if m.shimmer.Active {
		m.shimmer.Stop()
	}

	return m, tea.Batch(cmds...)
}

func (m *model) cwAnyLoading() bool {
	return m.groupsLoading || m.streamsLoading || m.eventsLoading || m.viewer.loading || m.streamMatch.loading
}

func (m *model) cycleFocus(forward bool) {
	if m.view == viewStreams {
		if forward {
			if m.focus == focusGroups {
				m.focus = focusStreams
			} else {
				m.focus = focusGroups
			}
		} else {
			if m.focus == focusStreams {
				m.focus = focusGroups
			} else {
				m.focus = focusStreams
			}
		}
	} else { // viewEvents
		if forward {
			if m.focus == focusGroups {
				m.focus = focusEvents
			} else {
				m.focus = focusGroups
			}
		} else {
			if m.focus == focusEvents {
				m.focus = focusGroups
			} else {
				m.focus = focusEvents
			}
		}
	}
}

func (m *model) navigateList(dir int) tea.Cmd {
	switch m.focus {
	case focusGroups:
		if len(m.filteredGroups) == 0 {
			return nil
		}
		m.selectedGroupIdx = (m.selectedGroupIdx + dir + len(m.filteredGroups)) % len(m.filteredGroups)
		// A stream tally belongs to the group it was run against — moving to
		// another group drops it rather than letting it describe the wrong one.
		m.streamMatch.reset()
		// Eagerly query streams for the newly selected group; the streamsMsg
		// handler drops responses for groups that are no longer selected.
		m.streamsLoading = true
		m.streams = nil
		m.filteredStreams = nil
		m.selectedStreamIdx = 0
		m.events = nil
		m.selectedEventIdx = 0
		m.view = viewStreams
		return m.loadStreamsCmd()
	case focusStreams:
		if len(m.filteredStreams) == 0 {
			return nil
		}
		m.selectedStreamIdx = (m.selectedStreamIdx + dir + len(m.filteredStreams)) % len(m.filteredStreams)
	case focusEvents:
		if len(m.events) == 0 {
			return nil
		}
		m.selectedEventIdx = (m.selectedEventIdx + dir + len(m.events)) % len(m.events)
		if m.eventsTableMode {
			m.syncEventsTableCursor()
		}
	}
	return nil
}

// handlePaste feeds a bracketed paste to whichever text input currently has
// the keyboard, mirroring the per-keystroke side effects of the key handlers
// (live filtering, match recompute). With no input focused it is dropped, so
// pasted text can never be replayed as navigation keys.
func (m *model) handlePaste(msg tea.PasteMsg, cmds *[]tea.Cmd) {
	if m.err != nil || m.showAbout || m.showHelp || m.recordActive {
		return
	}
	var cmd tea.Cmd
	switch v := &m.viewer; {
	case v.active && v.searchActive:
		v.search, cmd = v.search.Update(msg)
		v.term = v.search.Value()
		v.computeMatches()
	case v.active && v.grepActive:
		v.grepInput, cmd = v.grepInput.Update(msg)
		v.setGrep(v.grepInput.Value())
		if v.follow {
			v.scrollToBottom(m.viewerBodyHeight())
		} else {
			v.clampOffsetFor(m.viewerBodyHeight())
		}
	case v.active:
		return
	case m.groupSearchActive && m.focus == focusGroups:
		m.groupSearch, cmd = m.groupSearch.Update(msg)
		m.filterGroups()
	case m.streamSearchActive && m.focus == focusStreams:
		m.streamSearch, cmd = m.streamSearch.Update(msg)
		m.filterStreams()
	case m.eventSearchActive && m.focus == focusEvents:
		m.eventSearch, cmd = m.eventSearch.Update(msg)
	case m.streamMatch.visible() && m.streamMatch.prompting && m.focus == focusStreams:
		m.streamMatch.input, cmd = m.streamMatch.input.Update(msg)
		m.streamMatch.errNote = ""
	default:
		return
	}
	*cmds = append(*cmds, cmd)
}

func (m *model) activateSearch() {
	switch m.focus {
	case focusGroups:
		m.groupSearchActive = true
		m.groupSearch.Focus()
	case focusStreams:
		m.streamSearchActive = true
		m.streamSearch.Focus()
	case focusEvents:
		m.eventSearchActive = true
		m.eventSearch.Focus()
	}
}

func (m *model) handleSelection(cmds *[]tea.Cmd) {
	switch m.focus {
	case focusGroups:
		if len(m.filteredGroups) == 0 {
			return
		}
		m.streamsLoading = true
		m.view = viewStreams
		m.focus = focusStreams
		*cmds = append(*cmds, m.loadStreamsCmd())
	case focusStreams:
		if len(m.filteredStreams) == 0 {
			return
		}
		m.eventsLoading = true
		m.view = viewEvents
		m.focus = focusEvents
		m.groupLevelSearch = false
		m.watchMode = false
		*cmds = append(*cmds, m.loadEventsCmd())
	case focusEvents:
		if len(m.events) == 0 {
			return
		}
		m.openViewer(cmds)
	}
}

func (m *model) handleBack(cmds *[]tea.Cmd) {
	m.watchMode = false
	m.streamMatch.reset()
	if m.focus == focusEvents {
		if m.groupLevelSearch {
			m.groupLevelSearch = false
			m.view = viewStreams
			m.focus = focusGroups
		} else {
			m.view = viewStreams
			m.focus = focusStreams
		}
	} else if m.focus == focusStreams {
		m.view = viewStreams
		m.focus = focusGroups
	}
}

func (m *model) handleCopy(cmds *[]tea.Cmd) {
	if m.focus == focusEvents && len(m.events) > 0 {
		msg := aws.ToString(m.events[m.selectedEventIdx].Message)
		_ = clipboard.WriteAll(msg)
		m.setToast("Copied log event to clipboard")
		*cmds = append(*cmds, toastCmd(3*time.Second))
	}
}

func (m *model) handleExport(cmds *[]tea.Cmd) {
	grpName := "unknown-group"
	if grp, ok := m.selectedGroup(); ok {
		grpName = sanitizeFilename(grp.Region + "-" + aws.ToString(grp.LogGroupName))
	}
	streamName := "all_streams"
	if !m.groupLevelSearch && len(m.filteredStreams) > 0 {
		streamName = sanitizeFilename(aws.ToString(m.filteredStreams[m.selectedStreamIdx].LogStreamName))
	}

	path, err := exportEvents(m.events, grpName, streamName)
	if err != nil {
		m.setToast("Export failed: " + err.Error())
	} else {
		m.setToast("Exported logs to " + path)
	}
	*cmds = append(*cmds, toastCmd(4*time.Second))
}

// clearAllFilters ("C") resets every text filter at once — the group and
// stream list filters and the server-side event pattern — because several
// filters silently combining is how "no results" mysteries happen. The
// selection is re-pointed at the same group/stream in the widened lists, and
// the event query re-runs when the events panel is showing (its pattern
// changed).
func (m *model) clearAllFilters(cmds *[]tea.Cmd) {
	if m.groupSearch.Value() == "" && m.streamSearch.Value() == "" && m.eventSearch.Value() == "" &&
		!m.streamMatch.visible() {
		m.setToast("No filters active")
		*cmds = append(*cmds, toastCmd(3*time.Second))
		return
	}
	m.streamMatch.reset()
	selGroup, hadGroup := m.selectedGroup()
	var selStream string
	if len(m.filteredStreams) > 0 && m.selectedStreamIdx < len(m.filteredStreams) {
		selStream = aws.ToString(m.filteredStreams[m.selectedStreamIdx].LogStreamName)
	}

	m.groupSearch.SetValue("")
	m.streamSearch.SetValue("")
	m.eventSearch.SetValue("")
	m.filterGroups()
	m.filterStreams()

	if hadGroup {
		for i, g := range m.filteredGroups {
			if aws.ToString(g.LogGroupName) == aws.ToString(selGroup.LogGroupName) && g.Region == selGroup.Region {
				m.selectedGroupIdx = i
				break
			}
		}
	}
	if selStream != "" {
		for i, s := range m.filteredStreams {
			if aws.ToString(s.LogStreamName) == selStream {
				m.selectedStreamIdx = i
				break
			}
		}
	}

	if m.view == viewEvents {
		m.eventsLoading = true
		*cmds = append(*cmds, m.loadEventsCmd())
	}
	m.setToast("Cleared all filters")
	*cmds = append(*cmds, toastCmd(3*time.Second))
}

// anyFilterActive reports whether any of the three browser filters is set,
// for the status-bar hint and the x/y counts.
func (m *model) anyFilterActive() bool {
	return m.groupSearch.Value() != "" || m.streamSearch.Value() != "" || m.eventSearch.Value() != "" ||
		m.streamMatch.visible()
}

// countLabel renders a list count for the status bar: plain when unfiltered,
// "shown/total" when a filter is narrowing the list so the filtering is
// visible at a glance.
func countLabel(shown, total int, filtered bool) string {
	if filtered {
		return fmt.Sprintf("%d/%d", shown, total)
	}
	return fmt.Sprintf("%d", shown)
}

// handleDownload ("D") fetches every event for the current selection over the
// query window — not just the ~100 the events panel lists — and writes them to
// the downloads directory. The scope follows the focused panel: the whole
// group from the sidebar, the highlighted stream from the streams panel, and
// whatever the events panel is showing (stream or whole group). The fetch runs
// async so the UI keeps responding; the status bar shows progress and a toast
// reports the file path (or the failure).
func (m *model) handleDownload(cmds *[]tea.Cmd) {
	if m.downloading {
		m.setToast("A download is already running…")
		*cmds = append(*cmds, toastCmd(3*time.Second))
		return
	}
	grp, ok := m.selectedGroup()
	if !ok {
		return
	}
	var stream *types.LogStream
	switch m.focus {
	case focusStreams:
		if len(m.filteredStreams) == 0 {
			return
		}
		stream = &m.filteredStreams[m.selectedStreamIdx]
	case focusEvents:
		stream = m.selectedStream()
	}
	var streamName string
	if stream != nil {
		streamName = aws.ToString(stream.LogStreamName)
	}

	// The server-side query pattern applies to the download too (it is what
	// the events panel shows); say so up front so a leftover pattern can't
	// silently shrink the file.
	win := windowFor(m.lookback, time.Now(), stream)
	toast := "Downloading events (window " + win.short() + ")…"
	if p := m.eventSearch.Value(); p != "" {
		toast = "Downloading events matching " + p + " (window " + win.short() + ")…"
	}
	m.downloading = true
	m.setToast(toast)
	*cmds = append(*cmds, toastCmd(3*time.Second), m.downloadEventsCmd(grp, streamName, win))
}

// downloadEventsCmd runs the full-window fetch and the file write off the UI
// loop, reporting back via downloadMsg.
func (m *model) downloadEventsCmd(grp LogGroup, streamName string, win queryWindow) tea.Cmd {
	grpName := aws.ToString(grp.LogGroupName)
	region := grp.Region
	pattern := m.eventSearch.Value()
	return func() tea.Msg {
		slog.Info("Downloading log events", "group", grpName, "region", region, "stream", streamName, "pattern", pattern, "window", win.short())
		events, truncated, err := m.client.DownloadLogEvents(m.ctx, region, grpName, streamName, SplitPatterns(pattern), win.start)
		if err != nil {
			slog.Warn("Downloading log events failed", "group", grpName, "region", region, "error", err.Error())
			return downloadMsg{err: err}
		}
		if len(events) == 0 {
			return downloadMsg{err: fmt.Errorf("no matching events in the window (%s)", win.label())}
		}
		grpLabel := sanitizeFilename(region + "-" + grpName)
		streamLabel := "all_streams"
		if streamName != "" {
			streamLabel = sanitizeFilename(streamName)
		}
		path, err := exportEvents(events, grpLabel, streamLabel)
		return downloadMsg{path: path, count: len(events), truncated: truncated, err: err}
	}
}

// formatEvents renders events as timestamped plain-text lines, the shared
// format for clipboard copies and file exports. Blank lines are dropped:
// CloudWatch messages near-universally end with a trailing newline (which
// would otherwise put an empty line after every event), and interior empty
// lines add nothing to line-per-entry log data. Leading indentation on
// continuation lines (stack traces) is preserved; only trailing whitespace
// and carriage returns are trimmed.
func formatEvents(events []types.FilteredLogEvent) string {
	var sb strings.Builder
	for _, ev := range events {
		t := time.Unix(0, aws.ToInt64(ev.Timestamp)*int64(time.Millisecond))
		prefix := "[" + t.Format("2006-01-02 15:04:05.000") + "]"
		wrote := false
		for _, line := range strings.Split(aws.ToString(ev.Message), "\n") {
			line = strings.TrimRight(line, "\r \t")
			if line == "" {
				continue
			}
			if !wrote {
				sb.WriteString(prefix + " " + line + "\n")
				wrote = true
			} else {
				sb.WriteString(line + "\n")
			}
		}
		if !wrote {
			// A wholly blank message still marks that an event happened at
			// this time — the timestamp line is kept, just with no text.
			sb.WriteString(prefix + "\n")
		}
	}
	return sb.String()
}

// exportEvents writes events to the downloads directory and returns the path.
func exportEvents(events []types.FilteredLogEvent, grpLabel, streamLabel string) (string, error) {
	if len(events) == 0 {
		return "", fmt.Errorf("no events to export")
	}
	return exportText(formatEvents(events), grpLabel, streamLabel)
}

// exportText writes already-rendered log text (e.g. the grep-filtered lines)
// to the shared downloads directory and returns the path.
func exportText(content, grpLabel, streamLabel string) (string, error) {
	if strings.TrimSpace(content) == "" {
		return "", fmt.Errorf("no log lines to export")
	}
	dir, err := downloads.Dir()
	if err != nil {
		return "", err
	}
	filename := fmt.Sprintf("cw-logs-%s-%s-%s.log", grpLabel, streamLabel, time.Now().Format("20060102-150405"))
	path := filepath.Join(dir, filename)
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		return "", err
	}
	return path, nil
}

func (m *model) filterGroups() {
	term := strings.ToLower(m.groupSearch.Value())
	if term == "" {
		m.filteredGroups = m.groups
	} else {
		var list []LogGroup
		for _, g := range m.groups {
			if strings.Contains(strings.ToLower(aws.ToString(g.LogGroupName)), term) ||
				strings.Contains(g.Region, term) {
				list = append(list, g)
			}
		}
		m.filteredGroups = list
	}

	if m.selectedGroupIdx >= len(m.filteredGroups) {
		m.selectedGroupIdx = max(0, len(m.filteredGroups)-1)
	}
}

func (m *model) filterStreams() {
	term := strings.ToLower(m.streamSearch.Value())
	if term == "" {
		m.filteredStreams = m.streams
	} else {
		var list []types.LogStream
		for _, s := range m.streams {
			if strings.Contains(strings.ToLower(aws.ToString(s.LogStreamName)), term) {
				list = append(list, s)
			}
		}
		m.filteredStreams = list
	}

	if m.selectedStreamIdx >= len(m.filteredStreams) {
		m.selectedStreamIdx = max(0, len(m.filteredStreams)-1)
	}
}

func (m *model) loadGroupsCmd(prefix string) tea.Cmd {
	return func() tea.Msg {
		slog.Info("Listing CloudWatch log groups", "prefix", prefix)
		groups, err := m.client.ListLogGroups(m.ctx, prefix)
		if err != nil {
			slog.Warn("Listing log groups failed", "error", err.Error())
		} else {
			slog.Info("Listed CloudWatch log groups", "count", len(groups))
		}
		return groupsMsg{groups: groups, err: err}
	}
}

// selectedGroup returns the highlighted log group, or false when the filtered
// list is empty.
// selectedStream is the stream the events pane is scoped to, or nil when it
// searches the whole group.
func (m *model) selectedStream() *types.LogStream {
	if m.groupLevelSearch || len(m.filteredStreams) == 0 {
		return nil
	}
	return &m.filteredStreams[m.selectedStreamIdx]
}

// window is the events pane's current query window (see windowFor).
func (m *model) window() queryWindow {
	return windowFor(m.lookback, time.Now(), m.selectedStream())
}

func (m *model) selectedGroup() (LogGroup, bool) {
	if len(m.filteredGroups) == 0 {
		return LogGroup{}, false
	}
	return m.filteredGroups[m.selectedGroupIdx], true
}

// PageTitle names the current screen for the terminal window/tab title, so
// every page has a unique, shareable name (see ui.WithWindowTitle).
func (m *model) PageTitle() string {
	const base = "CloudWatch Logs"
	if m.viewer.active {
		return base + " › " + m.viewer.title
	}
	grp, ok := m.selectedGroup()
	if !ok || m.focus == focusGroups {
		return base + " › Log groups"
	}
	title := base + " › " + aws.ToString(grp.LogGroupName)
	if m.focus == focusEvents && !m.groupLevelSearch &&
		m.selectedStreamIdx < len(m.filteredStreams) {
		title += " › " + aws.ToString(m.filteredStreams[m.selectedStreamIdx].LogStreamName)
	}
	return title
}

func (m *model) loadStreamsCmd() tea.Cmd {
	grp, ok := m.selectedGroup()
	if !ok {
		return nil
	}
	grpName := aws.ToString(grp.LogGroupName)
	region := grp.Region
	return func() tea.Msg {
		slog.Info("Listing log streams", "group", grpName, "region", region)
		streams, err := m.client.ListLogStreams(m.ctx, region, grpName, "")
		if err != nil {
			slog.Warn("Listing log streams failed", "group", grpName, "region", region, "error", err.Error())
		}
		return streamsMsg{groupName: grpName, region: region, streams: streams, err: err}
	}
}

func (m *model) loadEventsCmd() tea.Cmd {
	grp, ok := m.selectedGroup()
	if !ok {
		return nil
	}
	grpName := aws.ToString(grp.LogGroupName)
	region := grp.Region
	var streamName string
	if !m.groupLevelSearch && len(m.filteredStreams) > 0 {
		streamName = aws.ToString(m.filteredStreams[m.selectedStreamIdx].LogStreamName)
	}
	pattern := m.eventSearch.Value()
	win := m.window()

	return func() tea.Msg {
		slog.Info("Fetching log events", "group", grpName, "region", region, "stream", streamName, "pattern", pattern, "window", win.short())
		events, err := m.client.GetLogEventsSinceMulti(m.ctx, region, grpName, streamName, SplitPatterns(pattern), win.start, 100)
		if err != nil {
			slog.Warn("Fetching log events failed", "group", grpName, "region", region, "error", err.Error())
		}
		return eventsMsg{events: events, err: err}
	}
}

func (m *model) watchTickCmd() tea.Cmd {
	return tea.Tick(3*time.Second, func(time.Time) tea.Msg { return watchTickMsg{} })
}

// sidebarSideWidth is the fixed width of the [1] Log groups sidebar; the
// right-hand panel takes what is left.
const sidebarSideWidth = 42

// streamsPanelWidth is the usable width of the right-hand panel, shared by the
// panel renderers and the stream-match table so they can't disagree about how
// much room there is.
func (m *model) streamsPanelWidth() int {
	return max(20, m.width-sidebarSideWidth-4)
}

func (m *model) viewString() string {
	if m.err != nil {
		return m.debug.Overlay(m.renderErrorView(), m.width, m.height)
	}

	if m.viewer.active {
		frame := m.applyToast(m.renderViewer())
		switch {
		case m.showHelp:
			frame = ui.OverlayCenterBlank(m.helpOverlay(), m.width, m.height)
		case m.recordActive:
			// Record view opened from the viewer's table mode (v).
			frame = ui.OverlayCenterBlank(m.renderEventRecord(), m.width, m.height)
		}
		return m.debug.Overlay(frame, m.width, m.height)
	}

	var sb strings.Builder

	// Spotlight the active region scope at the top when not in all-regions
	// mode, so a single-region session can't be mistaken for the whole account.
	if badge := ui.RegionBadge(m.regions, m.allRegions); badge != "" {
		sb.WriteString(badge + "\n")
	}

	// Main Layout: Sidebar & Content Panel
	contentW := m.streamsPanelWidth()

	sidebar := m.renderSidebar(sidebarSideWidth)
	var content string

	if m.view == viewStreams {
		content = m.renderStreamsPanel(contentW)
	} else {
		content = m.renderEventsPanel(contentW)
	}

	mainLayout := lipgloss.JoinHorizontal(
		lipgloss.Top,
		sidebar,
		lipgloss.NewStyle().Width(2).Render(" "),
		content,
	)

	sb.WriteString(mainLayout + "\n")

	// Status bar
	regionLabel := "all (" + fmt.Sprintf("%d", len(m.regions)) + " regions)"
	if len(m.regions) == 1 {
		regionLabel = m.regions[0]
	}
	statusText := fmt.Sprintf("Region: %s  ·  Groups: %s  ·  Streams: %s  ·  Events: %d",
		regionLabel,
		countLabel(len(m.filteredGroups), len(m.groups), m.groupSearch.Value() != ""),
		countLabel(len(m.filteredStreams), len(m.streams), m.streamSearch.Value() != ""),
		len(m.events))
	if m.view == viewEvents {
		statusText += "  ·  Window: " + m.window().short()
	}
	if m.watchMode {
		statusText += "  ·  [WATCH ACTIVE]"
	}
	if m.downloading {
		statusText += "  ·  Downloading events…"
	}

	sb.WriteString(ui.StatusBar(m.width, statusText, m.getHelpHints()))

	frame := m.applyToast(sb.String())
	switch {
	case m.showAbout:
		frame = ui.OverlayCenterBlank(ui.AboutView("About — CloudWatch Logs", cwAboutText, ui.AboutWidth(m.width)), m.width, m.height)
	case m.showHelp:
		frame = ui.OverlayCenterBlank(m.helpOverlay(), m.width, m.height)
	case m.recordActive:
		frame = ui.OverlayCenterBlank(m.renderEventRecord(), m.width, m.height)
	}
	return m.debug.Overlay(frame, m.width, m.height)
}

// cwAboutText explains what the CloudWatch Logs TUI is for, shown in the About
// overlay ("i").
const cwAboutText = "This is the CloudWatch Logs explorer. Its surfaces have fixed names so " +
	"they're easy to refer to: the Browser screen holds the [1] Log groups " +
	"sidebar, the [2] Log streams panel, and the [3] Log events panel (Tab " +
	"cycles them, in that order). Enter on an event opens the full-screen Log " +
	"viewer, and v opens the Event record overlay.\n\n" +
	"Pick a group to see its streams, and open a stream (or the whole group " +
	"via G) into the live-tailing Log viewer.\n\n" +
	"On the events page, t switches between the plain list and a zebra-striped " +
	"table, and p cycles the server-side query window (30m up to 7d) — narrower " +
	"windows scan less data, so busy groups answer faster.\n\n" +
	"In the log page you can search within the log (/), grep-filter lines (&), " +
	"pretty-print embedded JSON (J), switch to the table view (t), follow new " +
	"events (f), and copy or export what you see. Lines are tinted by severity " +
	"so errors stand out.\n\n" +
	"You often arrive here by pressing L on a resource in the Summary or VPC " +
	"explorer, which pre-filters to that resource's log group. The status bar " +
	"shows the keys usable right now; ? opens the full key reference."

// applyToast paints the active toast notification over the rendered view.
func (m *model) applyToast(rendered string) string {
	if m.toast == "" || !time.Now().Before(m.toastExp) {
		return rendered
	}
	toastRendered := lipgloss.NewStyle().
		Background(lipgloss.Color(ui.ColorSuccess())).
		Foreground(lipgloss.Color(ui.ColorHighlightText())).
		Padding(0, 2).
		Bold(true).
		Render("✓ " + m.toast)
	lines := strings.Split(rendered, "\n")
	if len(lines) >= 2 {
		tl := lipgloss.PlaceHorizontal(m.width, lipgloss.Right, toastRendered)
		lines[1] = tl
		rendered = strings.Join(lines, "\n")
	}
	return rendered
}

func (m *model) renderSidebar(width int) string {
	var b strings.Builder

	headingStyle := lipgloss.NewStyle().
		Foreground(lipgloss.Color(ui.ColorHeading())).
		Bold(true)

	// Every pane carries a fixed, numbered name (the Tab order) so "the
	// [1] Log groups pane" is unambiguous in docs, help, and conversation.
	b.WriteString(headingStyle.Render(" [1] Log groups") + "\n")

	if m.groupSearchActive {
		b.WriteString(" " + m.groupSearch.View() + "\n")
	} else if v := m.groupSearch.Value(); v != "" {
		// An applied filter must stay visible — an invisible filter is how
		// "where did my groups go" mysteries happen.
		accent := lipgloss.NewStyle().Foreground(lipgloss.Color(ui.ColorAccent()))
		b.WriteString(" Filter: " + accent.Render(v) + "  (/ edits · C clears)\n")
	} else {
		b.WriteString("  (Press / to filter)\n")
	}

	b.WriteString("\n")

	if m.groupsLoading {
		b.WriteString(ui.LoadingBody(fmt.Sprintf("%s Loading log groups…", m.spinner.View()), max(8, width-4), max(3, m.height-10), m.shimmer.Step, false, nil) + "\n")
	} else if len(m.filteredGroups) == 0 {
		b.WriteString("  No log groups found.\n")
	} else {
		// Scrolled listing window
		visibleHeight := m.height - 8
		if visibleHeight < 5 {
			visibleHeight = 5
		}
		start, end := getVisibleRange(m.selectedGroupIdx, len(m.filteredGroups), visibleHeight)

		// Single region: show stored size. Multiple regions: the region
		// column matters more than size in the narrow sidebar.
		multiRegion := len(m.regions) > 1
		metaW := 6
		if multiRegion {
			metaW = 14
		}

		for i := start; i < end; i++ {
			g := m.filteredGroups[i]
			name := aws.ToString(g.LogGroupName)
			// Truncate name to fit
			maxNameW := width - metaW - 5
			if len(name) > maxNameW {
				name = name[len(name)-maxNameW+3:] // keep the end as it has the function/service names
				name = "..." + name
			}

			meta := humanize.Bytes(uint64(aws.ToInt64(g.StoredBytes)))
			if multiRegion {
				meta = g.Region
			}
			item := fmt.Sprintf(" %-*s %*s", maxNameW, name, metaW, meta)

			if i == m.selectedGroupIdx && m.focus == focusGroups {
				b.WriteString(lipgloss.NewStyle().
					Background(lipgloss.Color(ui.ColorHighlight())).
					Foreground(lipgloss.Color(ui.ColorHighlightText())).
					Render("> "+item) + "\n")
			} else if i == m.selectedGroupIdx {
				b.WriteString(lipgloss.NewStyle().
					Foreground(lipgloss.Color(ui.ColorHeading())).
					Render("• "+item) + "\n")
			} else {
				b.WriteString("  " + item + "\n")
			}
		}
	}

	borderStyle := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color(m.getBorderColor(focusGroups))).
		Width(width + 2).
		Height(m.height - 2)

	return borderStyle.Render(b.String())
}

func (m *model) renderStreamsPanel(width int) string {
	var b strings.Builder

	headingStyle := lipgloss.NewStyle().
		Foreground(lipgloss.Color(ui.ColorHeading())).
		Bold(true)

	if grp, ok := m.selectedGroup(); ok {
		b.WriteString(headingStyle.Render(" [2] Log streams — "+aws.ToString(grp.LogGroupName)+" ["+grp.Region+"]") + "\n")
	} else {
		b.WriteString(headingStyle.Render(" [2] Log streams") + "\n")
	}

	if m.streamMatch.visible() {
		b.WriteString(m.renderStreamMatch(width))
		return lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(lipgloss.Color(m.getBorderColor(focusStreams))).
			Width(width + 2).
			Height(m.height - 2).
			Render(b.String())
	}

	if m.streamSearchActive {
		b.WriteString(" " + m.streamSearch.View() + "\n")
	} else if v := m.streamSearch.Value(); v != "" {
		accent := lipgloss.NewStyle().Foreground(lipgloss.Color(ui.ColorAccent()))
		b.WriteString(" Filter: " + accent.Render(v) + "  (/ edits · C clears)\n")
	} else {
		b.WriteString("  (Press / to filter streams by name · F to find which streams contain a string)\n")
	}

	b.WriteString("\n")

	if m.streamsLoading {
		b.WriteString(ui.LoadingBody(fmt.Sprintf("%s Loading log streams…", m.spinner.View()), max(10, width-4), max(3, m.height-10), m.shimmer.Step, false, nil) + "\n")
	} else if len(m.filteredStreams) == 0 {
		b.WriteString("  No log streams found.\n")
	} else {
		visibleHeight := m.height - 8
		if visibleHeight < 5 {
			visibleHeight = 5
		}
		start, end := getVisibleRange(m.selectedStreamIdx, len(m.filteredStreams), visibleHeight)

		for i := start; i < end; i++ {
			s := m.filteredStreams[i]
			name := aws.ToString(s.LogStreamName)
			if len(name) > width-25 {
				name = name[:width-28] + "..."
			}

			lastTime := time.Unix(0, aws.ToInt64(s.LastEventTimestamp)*int64(time.Millisecond))
			timeStr := lastTime.Format("2006-01-02 15:04:05")
			if aws.ToInt64(s.LastEventTimestamp) == 0 {
				timeStr = "No events"
			}

			item := fmt.Sprintf(" %-*s  %s", width-25, name, timeStr)

			if i == m.selectedStreamIdx && m.focus == focusStreams {
				b.WriteString(lipgloss.NewStyle().
					Background(lipgloss.Color(ui.ColorHighlight())).
					Foreground(lipgloss.Color(ui.ColorHighlightText())).
					Render("> "+item) + "\n")
			} else {
				b.WriteString("  " + item + "\n")
			}
		}
	}

	borderStyle := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color(m.getBorderColor(focusStreams))).
		Width(width + 2).
		Height(m.height - 2)

	return borderStyle.Render(b.String())
}

func (m *model) renderEventsPanel(width int) string {
	var b strings.Builder

	headingStyle := lipgloss.NewStyle().
		Foreground(lipgloss.Color(ui.ColorHeading())).
		Bold(true)

	grpName, grpRegion := "", ""
	if grp, ok := m.selectedGroup(); ok {
		grpName = aws.ToString(grp.LogGroupName)
		grpRegion = " [" + grp.Region + "]"
	}
	// One pane name regardless of scope — the scope is the suffix, so "the
	// [3] Log events pane" always refers to this panel.
	title := " [3] Log events"
	if !m.groupLevelSearch && len(m.filteredStreams) > 0 {
		title += " — " + aws.ToString(m.filteredStreams[m.selectedStreamIdx].LogStreamName) + grpRegion
	} else if grpName != "" {
		title += " — " + grpName + " (all streams)" + grpRegion
	}
	if len(title) > width-10 {
		title = title[:width-13] + "..."
	}
	b.WriteString(headingStyle.Render(title) + "\n")

	accent := lipgloss.NewStyle().Foreground(lipgloss.Color(ui.ColorAccent()))
	// The pattern line, degrading to fit the panel (measured, so it never
	// wraps): the full window description first, then its compact form, then
	// a shorter key hint.
	win := m.window()
	hint, shortHint := "  (Press / to set serverside query pattern)", "  (/ sets a pattern)"
	if m.eventSearch.Value() != "" {
		hint, shortHint = "  (/ edits · C clears all filters)", "  (/ edits · C clears)"
	}
	lead := func(hint string) string {
		if m.eventSearchActive {
			return " Query pattern: " + m.eventSearch.View()
		}
		return "  Pattern filter: " + accent.Render(m.eventSearch.Value()) + hint
	}
	windowPart := func(desc string) string { return "  ·  Window: " + accent.Render(desc) + " (p)" }
	line := lead(hint) + windowPart(win.label())
	for _, alt := range []string{lead(hint) + windowPart(win.short()), lead(shortHint) + windowPart(win.short())} {
		if ansi.StringWidth(line) <= width {
			break
		}
		line = alt
	}
	b.WriteString(line + "\n")

	b.WriteString("\n")

	if m.eventsLoading {
		b.WriteString(ui.LoadingBody(fmt.Sprintf("%s Filtering and loading log events…", m.spinner.View()), max(10, width-4), max(4, m.height-12), m.shimmer.Step, false, nil) + "\n")
	} else if len(m.events) == 0 && m.eventSearchActive {
		b.WriteString("  Type pattern(s) — ; separates OR'd patterns — and press Enter.\n")
		b.WriteString("  An empty pattern browses every stream's events; Esc backs out.\n")
	} else if len(m.events) == 0 {
		b.WriteString("  " + win.emptyNote() + "\n")
	} else if m.eventsTableMode {
		// Shared zebra-striped table. Size it against what the header block
		// actually renders as (measure, don't assume), leaving one line for
		// the more-columns indicator so toggling it never reflows the table.
		// The block ends in "\n", so the consumed lines equal the newline
		// count (lipgloss.Height would count the empty line after it too).
		hdrLines := strings.Count(b.String(), "\n")
		innerH := m.height - 4 // the panel border style pins this content height
		tableH := innerH - hdrLines - 1
		if tableH < 3 {
			tableH = 3
		}
		m.eventsTable.SetWidth(width - 2)
		m.eventsTable.SetHeight(tableH)
		b.WriteString(m.reveal.RenderTableView(&m.eventsTable, "events", m.shimmer.Step) + "\n")
		b.WriteString(" " + ui.TableScrollIndicator(&m.eventsTable))
	} else {
		visibleHeight := m.height - 8
		if visibleHeight < 5 {
			visibleHeight = 5
		}
		start, end := getVisibleRange(m.selectedEventIdx, len(m.events), visibleHeight)

		for i := start; i < end; i++ {
			ev := m.events[i]
			t := time.Unix(0, aws.ToInt64(ev.Timestamp)*int64(time.Millisecond))
			timeStr := t.Format("15:04:05")

			msg := aws.ToString(ev.Message)
			msg = strings.ReplaceAll(msg, "\n", " ") // flatten newlines for inline view
			// Soft truncation to fit panel width
			maxMsgW := width - 15
			if len(msg) > maxMsgW {
				msg = msg[:maxMsgW] + "..."
			}

			item := fmt.Sprintf("[%s] %s", timeStr, msg)

			if i == m.selectedEventIdx && m.focus == focusEvents {
				b.WriteString(lipgloss.NewStyle().
					Background(lipgloss.Color(ui.ColorHighlight())).
					Foreground(lipgloss.Color(ui.ColorHighlightText())).
					Render("> "+item) + "\n")
			} else {
				// Highlight errors/warnings in the stream
				style := lipgloss.NewStyle()
				lowMsg := strings.ToLower(msg)
				if strings.Contains(lowMsg, "error") || strings.Contains(lowMsg, "fail") || strings.Contains(lowMsg, "panic") {
					style = style.Foreground(lipgloss.Color(ui.ColorError()))
				} else if strings.Contains(lowMsg, "warn") {
					style = style.Foreground(lipgloss.Color(ui.ColorWarning()))
				} else {
					style = style.Foreground(lipgloss.Color(ui.ColorText()))
				}
				b.WriteString("  " + style.Render(item) + "\n")
			}
		}
	}

	borderStyle := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color(m.getBorderColor(focusEvents))).
		Width(width + 2).
		Height(m.height - 2)

	return borderStyle.Render(b.String())
}

func (m *model) renderErrorView() string {
	var b strings.Builder
	b.WriteString("\n" + lipgloss.NewStyle().Foreground(lipgloss.Color(ui.ColorError())).Bold(true).Render("  CloudWatch Logs explorer exception") + "\n\n")
	b.WriteString(fmt.Sprintf("  An error occurred: %v\n\n", m.err))
	b.WriteString("  Shortcuts:\n")
	b.WriteString("    Enter, Esc  - Attempt to return or retry\n")
	b.WriteString("    q, Ctrl+C   - Quit\n")

	borderStyle := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color(ui.ColorError())).
		Width(m.width - 2).
		Height(m.height - 2)

	return borderStyle.Render(b.String())
}

func (m *model) getBorderColor(area focusArea) string {
	if m.focus == area {
		return ui.ColorBorderFocus()
	}
	return ui.ColorBorder()
}

func (m *model) getHelpHints() []ui.KeyHint {
	var hints []ui.KeyHint

	if m.recordActive {
		return []ui.KeyHint{
			ui.H("↑/↓", "scroll"),
			ui.H("PgUp/PgDn", "page"),
			ui.H("y", "copy record"),
			ui.H("Esc", "close"),
		}
	}

	if m.viewer.active {
		if m.viewer.searchActive {
			return []ui.KeyHint{
				ui.H("Enter", "jump to match"),
				ui.H("Esc", "cancel"),
			}
		}
		if m.viewer.grepActive {
			return []ui.KeyHint{
				ui.H("type", "regex filter"),
				ui.H("Enter", "keep filter"),
				ui.H("Esc", "clear"),
			}
		}
		if m.viewer.tableMode {
			jsonHint := "format json"
			if m.viewer.formatJSON {
				jsonHint = "raw message"
			}
			return []ui.KeyHint{
				ui.H("↑/↓", "rows"),
				ui.H("J", jsonHint),
				ui.H("v", "record"),
				ui.H("G", "tail"),
				ui.H("f", "follow"),
				ui.H("y", "copy event"),
				ui.H("s", "export"),
				ui.H("t", "log view"),
				ui.H("?", "help"),
				ui.H("Esc", "close"),
			}
		}
		copyHint, exportHint := "copy all", "export"
		if m.viewer.grepRe != nil {
			copyHint, exportHint = "copy matches", "export matches"
		}
		hints := []ui.KeyHint{
			ui.H("↑/↓", "scroll"),
			ui.H("PgUp/PgDn", "page"),
			ui.H("/", "find"),
			ui.H("&", "grep"),
			ui.H("n/N", "next/prev"),
		}
		if m.viewer.term != "" || m.viewer.grepRe != nil {
			hints = append(hints, ui.H("C", "clear find/grep"))
		}
		return append(hints,
			ui.H("t", "table view"),
			ui.H("G", "tail"),
			ui.H("f", "follow"),
			ui.H("J", "format json"),
			ui.H("y", copyHint),
			ui.H("s", exportHint),
			ui.H("?", "help"),
			ui.H("Esc", "close"),
		)
	}

	switch m.focus {
	case focusGroups:
		hints = append(hints,
			ui.H("↑/↓", "groups"),
			ui.H("Enter", "select"),
			ui.H("/", "filter"),
			ui.H("G", "search entire group"),
			ui.H("D", "download events"),
			ui.H("o", "console"),
		)
	case focusStreams:
		// The status bar is ordered by importance, so the mode's own keys
		// come first while it owns the panel.
		if m.streamMatch.prompting {
			return []ui.KeyHint{
				ui.H("Enter", "search all streams"),
				ui.H("Esc", "cancel"),
			}
		}
		if m.streamMatch.active {
			hints = append(hints,
				ui.H("↑/↓", "matched streams"),
				ui.H("Enter", "open stream"),
				ui.H("F", "edit search"),
				ui.H("p", "window "+formatLookback(m.lookback)),
				ui.H("Esc", "clear matches"),
			)
			break
		}
		hints = append(hints,
			ui.H("↑/↓", "streams"),
			ui.H("Enter", "events"),
			ui.H("/", "filter"),
			ui.H("F", "find in streams"),
			ui.H("D", "download events"),
			ui.H("Esc", "back"),
		)
	case focusEvents:
		tableHint := "table view"
		if m.eventsTableMode {
			tableHint = "list view"
		}
		hints = append(hints,
			ui.H("↑/↓", "events"),
			ui.H("Enter", "full log"),
			ui.H("v", "record"),
			ui.H("/", "pattern"),
			ui.H("p", "window "+formatLookback(m.lookback)),
			ui.H("t", tableHint),
		)
		if m.eventsTableMode {
			jsonHint := "format json"
			if m.eventsJSON {
				jsonHint = "raw message"
			}
			hints = append(hints, ui.H("J", jsonHint))
		}
		hints = append(hints,
			ui.H("W", "tail watch"),
			ui.H("y", "copy"),
			ui.H("s", "export"),
			ui.H("D", "download all"),
			ui.H("Esc", "back"),
		)
	}

	if m.anyFilterActive() {
		hints = append(hints, ui.H("C", "clear filters"))
	}
	hints = append(hints,
		ui.H("Tab", "panel"),
		ui.H("?", "help"),
		ui.H("~", "debug"),
		ui.H("i", "about"),
		ui.H("q", "quit"),
	)
	return hints
}

// Helper math and slice functions
func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func getVisibleRange(current, total, maxVisible int) (int, int) {
	if total <= maxVisible {
		return 0, total
	}
	half := maxVisible / 2
	start := current - half
	if start < 0 {
		start = 0
	}
	end := start + maxVisible
	if end > total {
		end = total
		start = end - maxVisible
	}
	return start, end
}

func sanitizeFilename(s string) string {
	s = strings.ReplaceAll(s, "/", "_")
	s = strings.ReplaceAll(s, " ", "_")
	s = strings.ReplaceAll(s, ":", "-")
	return s
}

// clipToastText keeps a toast one-line-sized; joined multi-pattern errors
// can be long.
func clipToastText(s string) string {
	s = strings.ReplaceAll(s, "\n", " · ")
	if r := []rune(s); len(r) > 120 {
		return string(r[:119]) + "…"
	}
	return s
}

func toastCmd(d time.Duration) tea.Cmd {
	return tea.Tick(d, func(time.Time) tea.Msg { return clearToastMsg{} })
}

func (m *model) setToast(msg string) {
	m.toast = msg
	m.toastExp = time.Now().Add(3 * time.Second)
}

// View renders the frame for Bubble Tea v2. The terminal modes (alt screen,
// mouse, window title) are declared by the application shell that wraps every
// TUI (ui.WithWindowTitle); tests read the frame via View().Content.
func (m *model) View() tea.View { return tea.NewView(m.viewString()) }
