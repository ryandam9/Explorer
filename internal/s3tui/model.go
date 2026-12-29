package s3tui

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"charm.land/bubbles/v2/spinner"
	"charm.land/bubbles/v2/textinput"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/atotto/clipboard"
	"github.com/aws/aws-sdk-go-v2/aws"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/charmbracelet/x/ansi"
	"github.com/ryandam9/aws_explorer/internal/config"
	"github.com/ryandam9/aws_explorer/internal/consolelink"
	"github.com/ryandam9/aws_explorer/internal/csvexport"
	"github.com/ryandam9/aws_explorer/internal/debugpane"
	"github.com/ryandam9/aws_explorer/internal/display"
	"github.com/ryandam9/aws_explorer/internal/downloads"
	"github.com/ryandam9/aws_explorer/internal/table"
	"github.com/ryandam9/aws_explorer/internal/ui"
)

// ---------------------------------------------------------------------------
// State / Focus enumerations
// ---------------------------------------------------------------------------

type state int

const (
	stateBucketList state = iota
	stateObjectList
	stateBucketDetail
)

type focus int

const (
	focusBuckets focus = iota
	focusObjects
	focusPrefixInput
	focusBucketSearch
	focusFind
)

// ---------------------------------------------------------------------------
// BucketDetails struct
// ---------------------------------------------------------------------------

type BucketDetails struct {
	Versioning        string
	Encryption        string
	Tags              map[string]string
	Policy            string
	LifecycleRules    int
	PublicAccessBlock string
	// Extended fields
	ACLSummary         string
	OwnershipControls  string
	PolicyStatus       string
	CORS               string
	Website            string
	Logging            string
	Notifications      string
	RequestPayment     string
	Acceleration       string
	ObjectLock         string
	Replication        string
	MultipartUploads   int
	IntelligentTiering string

	// Raw configuration kept for the full-screen JSON viewers (the summary
	// fields above stay short for the detail tabs). RawPolicy is the bucket
	// policy document as returned by S3 ("" when there is none); CORSJSON is the
	// CORS rules marshalled to JSON ("" when not configured).
	RawPolicy string
	CORSJSON  string

	// LoadError names the settings whose fetch genuinely failed (e.g. a
	// wrong-region or throttled call) so the detail view can flag a partial load
	// instead of presenting the defaults as fact. Empty when everything loaded.
	LoadError string
}

// ---------------------------------------------------------------------------
// Message types
// ---------------------------------------------------------------------------

// bucketsScannedMsg carries the result of the single, global s3:ListBuckets
// call. The listing reports every bucket the account owns, each with its
// region, so no per-region scan is needed.
type bucketsScannedMsg struct {
	buckets []s3types.Bucket
	err     error
}

type objectsLoadedMsg struct {
	maps  []map[string]string
	count int
	size  int64
	// nextToken is non-nil when the bucket has more keys than the page
	// window fetched; appended marks a "load more" continuation batch.
	nextToken *string
	appended  bool
}

type objectDetailsMsg struct {
	bucket  string
	key     string
	details *ObjectDetails
	err     error
}

type objectPreviewMsg struct {
	pdf       []byte
	key       string
	content   string
	truncated bool
	err       error
}

// parquetPreviewMsg carries the rows read from a Parquet object for the table
// view: the schema column names, the row window, and the file's total row count.
type parquetPreviewMsg struct {
	key    string
	header []string
	rows   [][]string
	total  int64
	err    error
}

// archiveLoadedMsg carries a fetched-and-listed tar archive (data is the raw,
// already-decompressed tar bytes used to extract members on demand).
type archiveLoadedMsg struct {
	id        int
	key       string
	data      []byte
	members   []archiveMember
	truncated bool
	err       error
}

type bucketDetailsMsg struct {
	bucket  string
	details *BucketDetails
	err     error
}

type bucketRegionMsg struct {
	idx    int
	name   string
	region string
}

type presignedURLMsg struct {
	key string
	url string
	err error
}

type downloadDoneMsg struct {
	key  string
	path string
	dir  string
	err  error
}

// downloadTickMsg drives the progress bar refresh while a download is running.
type downloadTickMsg struct{ progress *DownloadProgress }

type deleteObjectDoneMsg struct {
	key string
	err error
}

type errMsg struct{ err error }

// ---------------------------------------------------------------------------
// Model
// ---------------------------------------------------------------------------

type Model struct {
	browserState
	interactions
	client *S3Client
	state  state
	focus  focus

	awsCfg      *config.AWSConfig
	region      string
	bucket      string
	prefix      string
	endpointURL string

	// objectPathFallback holds a "/"-jump path the user entered without a
	// trailing slash. It was optimistically loaded as a folder; when that
	// listing comes back empty, the path is retried as a full object key —
	// its parent folder is listed and objectJumpTarget selects the entry.
	objectPathFallback string
	objectJumpTarget   string

	width   int
	height  int
	err     error
	loading bool

	sortCol int
	sortAsc bool

	// objectMapsAll is every row loaded so far; objectMaps is the subset on
	// screen after the "modified since" filter (M). They are the same slice
	// contents while no filter is set — everything downstream keeps reading
	// objectMaps, so the filter is invisible to the rest of the view.
	objectMapsAll []map[string]string
	objectMaps    []map[string]string

	// Modified-since filter: modSince is the cutoff (zero = off) and
	// modSinceLabel is what the user typed, shown so the header describes the
	// filter in their own words. It is CLIENT-side — S3's list API has no date
	// parameter and returns keys in name order, not date order — so it narrows
	// what has been loaded, never what was fetched, and the header says so.
	modSince       time.Time
	modSinceLabel  string
	modSinceInput  textinput.Model
	modSinceActive bool
	modSinceErr    string

	bucketTable table.Model
	objectTable table.Model
	// bucketTableH / objectTableH are the heights layoutTables last gave the
	// tables, so it only resizes them when the layout actually changes.
	bucketTableH, objectTableH int

	prefixInput textinput.Model
	spinner     spinner.Model

	// Stats
	objCount  int
	totalSize int64

	lastSelectedKey       string
	selectedDetails       *ObjectDetails
	compactDetails        bool                      // show object details on demand in short terminals
	objectDetailsCache    map[string]*ObjectDetails // on-demand object metadata, by key
	selectedBucketDetails *BucketDetails
	// objectsNextToken is set when the current listing was cut off by the
	// page window; "L" continues from it.
	objectsNextToken  *string
	detailsLoading    bool
	detailsErr        error // last on-demand metadata fetch error for the selection
	showHelp          bool
	showAbout         bool
	showPreview       bool
	previewKey        string
	previewContent    string
	previewMaxBytes   int64 // text/XML preview window, from config (App.PreviewMaxSize)
	previewTruncated  bool  // the object was larger than the preview window
	previewLoading    bool
	previewErr        error
	previewNotTabular bool // user pressed "t" but the text isn't table-shaped
	// previewRepaired marks content recovered from an archive whose index
	// was wrong (ziprepair.go). The reader is told, because "this came out
	// of a malformed archive" is not the same claim as "this is the file".
	previewRepaired bool

	// Text search inside the preview overlay ("/"), mirroring the CloudWatch
	// log viewer's in-page search (see previewsearch.go). previewLines holds
	// the styled display lines — wrapped two columns short of the viewport so
	// the "▸" match gutter never reflows them — and previewPlain the same
	// lines with ANSI stripped, so match highlighting indexes plain text and
	// can never drift inside an escape sequence. previewSearchTerm is the
	// live/accepted term ("" = no search); previewMatches are the matching
	// line indices, previewMatchIdx the current one.
	previewSearching   bool
	previewSearchInput textinput.Model
	previewSearchTerm  string
	previewLines       []string
	previewPlain       []string
	// previewCursor is the display line the reader is on — the highlighted
	// bar. It indexes previewLines, so it moves with the grep filter and
	// the wrap, like the search matches beside it.
	previewCursor   int
	previewMatches  []int
	previewMatchIdx int

	// Grep filter inside the preview overlay ("&"), mirroring the log
	// viewer's grep (see previewgrep.go): when previewGrepRe is set only
	// matching lines render. previewSrc / previewSrcPlain hold the formatted
	// but *unwrapped* logical lines (styled / ANSI-stripped) the filter
	// selects from, so a long matching line keeps its wrapped continuations.
	previewGrepActive bool
	previewGrepInput  textinput.Model
	previewGrepRe     *regexp.Regexp
	previewGrepPat    string // the typed pattern behind previewGrepRe, for display
	previewGrepErr    string
	previewSrc        []string
	previewSrcPlain   []string
	previewGrepTotal  int // logical lines before filtering
	previewGrepKept   int // logical lines after filtering

	// Full-screen CSV table view (a CSV/TSV object previewed with "p").
	showCSV      bool
	csvTable     table.Model
	csvDelim     rune
	csvAll       [][]string // parsed header + data rows
	csvRowCap    int        // first-N/last-N window (0 = all)
	csvRowCapSet bool
	csvTotal     int        // total data rows parsed
	csvHidden    int        // rows omitted by the window
	csvHeaderRow int        // 1-based header row; 0 = no header (synthesised column names)
	csvDisplay   [][]string // rows currently in the table (parallel to its cursor)
	csvNote      string     // transient confirmation shown in the CSV footer (e.g. after copy)

	// csvColFilter hides columns by whether they contain data, for wide files
	// where many columns are entirely empty. csvVisCols is the resulting list of
	// header column indices currently shown (cached by buildCSVTable so the
	// record and copy views stay consistent with the table).
	csvColFilter colFilter
	csvVisCols   []int

	// Parquet preview reuses the full-screen table machinery above. When
	// previewIsParquet is set, the schema is fixed (no delimiter/header
	// controls), parquetFileRows is the file's total row count, and parquetRows
	// is how many rows the next fetch should pull ("n" lets the user change it).
	previewIsParquet bool
	parquetFileRows  int64
	parquetRows      int

	// Fixed-width preview reuses the same full-screen table machinery. When
	// previewIsFixed is set, the schema comes from a local layout file
	// (name,start,length per line) rather than a delimiter, so the delimiter
	// and header-row controls are disabled (like Parquet). fixedBadRows counts
	// rows whose byte length did not match the layout. The layout-file prompt is
	// an overlay that can be opened over either the text or the table preview.
	previewIsFixed bool
	fixedBadRows   int
	fixedFields    []fixedField // the applied layout, for the position annotations
	layoutInput    textinput.Model
	enteringLayout bool
	layoutErr      string
	lastLayoutPath string

	// csvNames holds a names-only layout (one name per line via L) applied to a
	// delimited preview whose file has no header: the names become the column
	// titles, and the configured header row is skipped without being read.
	csvNames []string

	// Single-row "record" view (Enter on a table row) — Col : value pairs.
	csvRecordActive   bool
	csvRecordViewport viewport.Model
	csvRecordIndex    int

	// Typed prompt shared by the "S" (delimiter) and "h" (header row) actions.
	csvInput     textinput.Model
	csvPrompt    csvPromptKind
	csvPromptErr string

	// Full-screen archive browser (a .tar/.tar.gz/.tgz object). Selecting a
	// member opens its content in the CSV or text view.
	showArchive        bool
	archiveTable       table.Model
	archiveKey         string
	archiveData        []byte // decompressed tar bytes, for extracting members
	archiveMembers     []archiveMember
	archiveTruncated   bool
	archiveLoading     bool
	archiveErr         error
	previewFromArchive bool // the current preview/CSV came from an archive member

	bucketRegionCache map[string]string
	// bucketDetailsCache holds fetched bucket details for the session: each
	// fetch costs ~19 API calls and is triggered by every selection change in
	// the bucket list, so revisiting a bucket must not refetch. The refresh
	// keys invalidate it.
	bucketDetailsCache map[string]*BucketDetails
	themeIdx           int

	// Bucket search overlay
	inBucketSearch bool
	bucketSearch   textinput.Model
	allBucketRows  []table.Row

	// Type-ahead jump (":"): an inline prompt whose text moves the table cursor
	// to the first row whose name contains it (no filtering). Shared by the
	// bucket and object lists. finding gates the mode; findInput holds the query;
	// findMatches is the number of rows that matched the last query.
	finding     bool
	findInput   textinput.Model
	findMatches int

	// Bucket detail full-screen view
	detailBucket string
	detailTabIdx int

	// Full-screen JSON viewer overlaid on the bucket detail view (bucket policy
	// or CORS configuration), shown with pretty-printed, scrollable JSON.
	showBucketJSON     bool
	bucketJSONTitle    string
	bucketJSONContent  string // the formatted text (for copy)
	bucketJSONViewport viewport.Model
	bucketJSONNote     string // transient note (e.g. after copy)

	// Object browser extras
	flatMode     bool
	showVersions bool

	// Actions
	allowDelete         bool
	confirmingDelete    bool
	deleteConfirmErrMsg string // set when user presses Enter with wrong text
	deleteConfirm       textinput.Model
	deleteKey           string

	copyMenuActive bool
	copyContent    string

	// Object download state. downloadDir is resolved once from config; the
	// progress bar is driven by a ticking poll of downloadState while a
	// download is in flight.
	downloadDir    string
	downloading    bool
	downloadKey    string
	downloadBucket string
	downloadQueue  []transfer
	downloadError  string
	downloadState  *DownloadProgress

	presignedURL  string
	showPresigned bool

	previewViewport viewport.Model

	statusMsg string // transient status shown in footer

	// Shared settings panel (theme & colors). Opened with KeySettings.
	showSettings bool
	settings     ui.SettingsModel
	configPath   string
	cfg          *config.Config

	debug debugpane.Model // "~" live activity overlay
}

// authDisplayInfo returns a short human-readable label for the active auth method.
func authDisplayInfo(cfg *config.AWSConfig) string {
	if cfg == nil {
		return ""
	}
	switch cfg.AuthMethod {
	case "sts":
		if cfg.STS.RoleARN != "" {
			// Show only the role name portion of the ARN for brevity.
			parts := strings.Split(cfg.STS.RoleARN, "/")
			return "Role: " + parts[len(parts)-1]
		}
	case "static":
		return "Auth: static"
	case "env":
		return "Auth: env"
	case "profile":
		if cfg.Profile != "" {
			return "Profile: " + cfg.Profile
		}
	default:
		if cfg.Profile != "" && cfg.Profile != "default" {
			return "Profile: " + cfg.Profile
		}
	}
	return ""
}

// ---------------------------------------------------------------------------
// NewModel
// ---------------------------------------------------------------------------

// Version is the build version shown in the TUI header. cmd sets it from the
// same ldflags-injected value that `aws_explorer --version` reports so the
// header can't drift from the real binary; it defaults to "dev".
var Version = "dev"

func NewModel(ctx context.Context, awsCfg *config.AWSConfig, region, bucket, prefix, themeName string, allowDelete bool, endpointURL, configPath string, cfg *config.Config) (*Model, error) {
	client, err := NewS3Client(ctx, awsCfg, region, endpointURL)
	if err != nil {
		return nil, err
	}

	themeIdx := 0
	if idx, ok := ui.LookupTheme(themeName); ok {
		themeIdx = idx
	}
	ui.SetActiveTheme(themeIdx)

	m := &Model{
		client:             client,
		awsCfg:             awsCfg,
		region:             region,
		bucket:             bucket,
		prefix:             prefix,
		endpointURL:        endpointURL,
		sortAsc:            true,
		bucketRegionCache:  make(map[string]string),
		bucketDetailsCache: make(map[string]*BucketDetails),
		objectDetailsCache: make(map[string]*ObjectDetails),
		themeIdx:           themeIdx,
		allowDelete:        allowDelete,
		configPath:         configPath,
		cfg:                cfg,
	}
	m.previewMaxBytes = textPreviewCap
	if cfg != nil {
		m.layout = cfg.UI.S3Layout
		m.previewMaxBytes = parsePreviewCap(cfg.App.PreviewMaxSize)
	}
	m.settings = ui.NewSettingsModel(0, 0, configPath, cfg)

	m.initBucketTable()
	m.initObjectTable()

	m.prefixInput = textinput.New()
	m.prefixInput.Placeholder = "Enter prefix or object path (e.g. photos/2024/ or photos/2024/cat.jpg)"
	m.prefixInput.CharLimit = 256
	m.prefixInput.SetWidth(50)
	ui.StyleTextInput(&m.prefixInput)

	m.bucketSearch = textinput.New()
	m.bucketSearch.Placeholder = "Filter buckets…"
	m.bucketSearch.CharLimit = 128
	m.bucketSearch.SetWidth(40)
	ui.StyleTextInput(&m.bucketSearch)

	m.modSinceInput = textinput.New()
	m.modSinceInput.Placeholder = "30m, 12h, 7d, 2w, or 2026-09-01 [14:30] — empty clears"
	m.modSinceInput.CharLimit = 32
	m.modSinceInput.SetWidth(44)
	ui.StyleTextInput(&m.modSinceInput)

	m.findInput = textinput.New()
	m.findInput.Placeholder = "type to jump to a match…"
	m.findInput.CharLimit = 128
	m.findInput.SetWidth(40)
	ui.StyleTextInput(&m.findInput)

	m.previewSearchInput = textinput.New()
	m.previewSearchInput.Placeholder = "Find in preview…"
	m.previewSearchInput.CharLimit = 128
	m.previewSearchInput.SetWidth(40)

	m.previewGrepInput = textinput.New()
	m.previewGrepInput.Placeholder = "grep regex (smart case; e.g. error|timeout)…"
	m.previewGrepInput.CharLimit = 256
	m.previewGrepInput.SetWidth(40)
	ui.StyleTextInput(&m.previewSearchInput)

	m.deleteConfirm = textinput.New()
	m.deleteConfirm.Placeholder = "Type 'delete' to confirm"
	m.deleteConfirm.CharLimit = 32
	m.deleteConfirm.SetWidth(30)
	ui.StyleTextInputPrompt(&m.deleteConfirm, ui.ColorError())

	m.spinner = spinner.New(
		spinner.WithSpinner(spinner.MiniDot),
		spinner.WithStyle(lipgloss.NewStyle().Foreground(lipgloss.Color(ui.ColorHeading())).Bold(true)),
	)

	m.downloadDir = resolveDownloadDir(cfg)

	if bucket != "" {
		m.state = stateObjectList
		m.focus = focusObjects
	} else {
		m.state = stateBucketList
		m.focus = focusBuckets
	}

	return m, nil
}

// ---------------------------------------------------------------------------
// Table initialization
// ---------------------------------------------------------------------------

// objectColFields returns the resolved column fields for the object table.
func (m *Model) objectColFields() []display.FieldMeta {
	var cfgCols []string
	if m.cfg != nil {
		cfgCols = m.cfg.Display.S3.Objects.Columns
	}
	return display.ResolveColumns(display.S3ObjectFields, cfgCols)
}

// bucketColFields returns the resolved column fields for the bucket table.
func (m *Model) bucketColFields() []display.FieldMeta {
	var cfgCols []string
	if m.cfg != nil {
		cfgCols = m.cfg.Display.S3.Buckets.Columns
	}
	return display.ResolveColumns(display.S3BucketFields, cfgCols)
}

func (m *Model) applyTableStyle(t *table.Model) {
	t.SetStyles(ui.TableStyles())
}

// tableViewWidth is the inner width available to a full-width table: terminal
// width minus the AppStyle margins (2×2) and the panel border + padding (2+2).
func (m *Model) tableViewWidth() int {
	return max(30, m.width-8)
}

// activeTable returns the table the current state navigates, or nil when no
// table has focus (e.g. while typing into an input).
func (m *Model) activeTable() *table.Model {
	switch {
	case m.state == stateBucketList && m.focus == focusBuckets:
		return &m.bucketTable
	case m.state == stateObjectList && m.focus == focusObjects:
		return &m.objectTable
	}
	return nil
}

func (m *Model) initBucketTable() {
	cols := display.Columns(m.bucketColFields())
	m.bucketTable = table.New(table.WithColumns(cols), table.WithFocused(true), table.WithHeight(15))
	m.bucketTable.FormatCell = func(_, col, _ int, value string) string {
		if col == 1 && m.inBucketSearch {
			return highlightPreviewTerm(value, m.bucketSearch.Value())
		}
		if col == 1 && m.finding {
			return highlightPreviewTerm(value, m.findInput.Value())
		}
		return value
	}
	m.applyTableStyle(&m.bucketTable)
}

func (m *Model) initObjectTable() {
	cols := m.buildObjectColumns()
	m.objectTable = table.New(table.WithColumns(cols), table.WithFocused(true), table.WithHeight(10))
	fields := m.objectColFields()
	m.objectTable.FormatCell = func(row, col, width int, value string) string {
		if col == 0 || col > len(fields) {
			return value
		}
		switch fields[col-1].Key {
		case "name":
			if m.finding {
				return highlightPreviewTerm(value, m.findInput.Value())
			}
			if row < len(m.objectMaps) && m.changed[m.objectMaps[row]["name"]] {
				return ui.SuccessStyle().Render(value)
			}
		case "size":
			return strings.Repeat(" ", max(0, width-ansi.StringWidth(value))) + value
		}
		return value
	}
	m.applyTableStyle(&m.objectTable)
}

// buildObjectColumns produces columns with sort indicators on the active field.
func (m *Model) buildObjectColumns() []table.Column {
	fields := m.objectColFields()
	cols := make([]table.Column, 0, len(fields)+1)
	cols = append(cols, table.Column{Title: "#", Width: 4})
	for _, f := range fields {
		cols = append(cols, table.Column{Title: f.Title, Width: f.Width})
	}
	applyObjectSortHeader(cols, m.sortCol, m.sortAsc)
	return cols
}

// applyObjectSortHeader marks the active sort column (leading "#" at index 0 is
// not sortable, so the field index maps to display index field+1) and reserves
// the arrow's width so the table never reflows when the sort moves.
func applyObjectSortHeader(cols []table.Column, sortCol int, asc bool) {
	active := -1
	if sortCol >= 0 {
		active = sortCol + 1
	}
	table.ApplySortHeader(cols, active, asc, func(i int) bool { return i > 0 })
}

func (m *Model) restyleForTheme() {
	m.applyTableStyle(&m.bucketTable)
	m.applyTableStyle(&m.objectTable)
	for _, in := range []*textinput.Model{&m.prefixInput, &m.bucketSearch, &m.findInput, &m.modSinceInput, &m.previewSearchInput, &m.previewGrepInput, &m.deleteConfirm} {
		ui.StyleTextInput(in)
	}
}

// ---------------------------------------------------------------------------
// Sort
// ---------------------------------------------------------------------------

func (m *Model) sortObjects(objs []map[string]string) {
	if len(objs) <= 1 {
		return
	}
	fields := m.objectColFields()
	col := m.sortCol
	if col >= len(fields) {
		col = 0
	}
	fieldKey := fields[col].Key

	sort.SliceStable(objs, func(i, j int) bool {
		// The ".." up-dir entry stays pinned to the very first row.
		if objs[i]["name"] == ".." || objs[j]["name"] == ".." {
			return objs[i]["name"] == ".."
		}
		// Directories always sort before files regardless of direction.
		di, dj := objs[i]["type"] == "DIR", objs[j]["type"] == "DIR"
		if di != dj {
			return di
		}
		if di && dj {
			// Folders have no size/date, so they order by name — but honor
			// the sort direction so R visibly reverses folder-only listings.
			ni, nj := strings.ToLower(objs[i]["name"]), strings.ToLower(objs[j]["name"])
			if m.sortAsc {
				return ni < nj
			}
			return ni > nj
		}
		if fieldKey == "size" {
			li := parseSize(objs[i]["size"])
			lj := parseSize(objs[j]["size"])
			if m.sortAsc {
				return li < lj
			}
			return li > lj
		}
		li := objs[i][fieldKey]
		lj := objs[j][fieldKey]
		if fieldKey == "name" {
			li = strings.ToLower(li)
			lj = strings.ToLower(lj)
		}
		if m.sortAsc {
			return li < lj
		}
		return li > lj
	})
}

func (m *Model) updateObjectColumns() {
	fields := m.objectColFields()
	// Distribute any extra terminal width to the name column. Each column
	// also occupies 2 cells of padding, which must be subtracted so the
	// stretched table exactly fits the panel instead of overflowing into a
	// permanent one-column horizontal scroll.
	padding := 2 * (len(fields) + 1)
	fixedW := 4 // # col
	for _, f := range fields {
		if f.Key != "name" {
			fixedW += f.Width
		}
	}
	nameWidth := max(18, m.objectWidth()-fixedW-padding-2)
	cols := make([]table.Column, 0, len(fields)+1)
	cols = append(cols, table.Column{Title: "#", Width: 4})
	for _, f := range fields {
		w := f.Width
		if f.Key == "name" {
			w = nameWidth
		}
		cols = append(cols, table.Column{Title: f.Title, Width: w})
	}
	applyObjectSortHeader(cols, m.sortCol, m.sortAsc)
	m.objectTable.SetColumns(cols)
}

// ---------------------------------------------------------------------------
// Commands
// ---------------------------------------------------------------------------

func (m *Model) fetchBucketDetails(bucket string) tea.Cmd {
	m.detailsLoading = true
	// The bucket detail can be opened (via "d") for any bucket in the global
	// listing — including ones in a different region than the active client.
	// Per-bucket calls (GetBucketPolicy, GetBucketCors, …) fail against the
	// wrong region, so resolve the bucket's region and run the fetch through a
	// region-scoped client. Falls back to the active client when the region is
	// unknown or can't be created.
	region := m.bucketRegionForDetail(bucket)
	base := m.client
	awsCfg := m.awsCfg
	endpoint := m.endpointURL
	curRegion := m.region
	return func() tea.Msg {
		client := base
		if base != nil {
			r := region
			if r == "" || r == regionPending {
				// GetBucketLocation works from any region, so discover it.
				r = base.GetBucketRegion(bucket, curRegion)
			}
			if r != "" && r != curRegion {
				if rc, err := NewS3Client(base.ctx, awsCfg, r, endpoint); err == nil {
					client = rc
				}
			}
		}
		details := client.FetchBucketDetails(bucket)
		return bucketDetailsMsg{
			bucket:  bucket,
			details: details,
		}
	}
}

// bucketRegionForDetail returns the known region for a bucket from the region
// cache or the loaded listing rows, or "" when it isn't known yet.
func (m *Model) bucketRegionForDetail(bucket string) string {
	if r, ok := m.bucketRegionCache[bucket]; ok && r != "" && r != regionPending {
		return r
	}
	for _, row := range m.allBucketRows {
		if len(row) > 2 && row[1] == bucket && row[2] != "" && row[2] != regionPending {
			return row[2]
		}
	}
	return ""
}

// ensureBucketDetails makes bucket's details current, serving them from the
// session cache when possible. It returns nil when no fetch is needed (cache
// hit, or the same fetch is already in flight).
func (m *Model) ensureBucketDetails(bucket string) tea.Cmd {
	if d, ok := m.bucketDetailsCache[bucket]; ok {
		m.selectedBucketDetails = d
		m.detailsLoading = false
		return nil
	}
	if m.detailsLoading && m.bucket == bucket {
		return nil
	}
	m.selectedBucketDetails = nil
	return m.fetchBucketDetails(bucket)
}

func (m *Model) fetchObjectDetails(key string) tea.Cmd {
	m.detailsLoading = true
	bucket := m.bucket
	client := m.client
	return func() tea.Msg {
		details, err := client.GetObjectDetails(bucket, key)
		return objectDetailsMsg{bucket: bucket,
			key:     key,
			details: details,
			err:     err,
		}
	}
}

func (m *Model) fetchObjectPreview(key string) tea.Cmd {
	m.previewLoading = true
	m.previewErr = nil
	m.previewContent = ""
	bucket := m.bucket
	maxBytes := m.previewMaxBytes
	if maxBytes <= 0 {
		maxBytes = textPreviewCap
	}
	return func() tea.Msg {
		content, truncated, err := m.client.GetObjectPreview(bucket, key, maxBytes)
		return objectPreviewMsg{key: key, content: content, truncated: truncated, err: err}
	}
}

// fetchParquetPreview reads the leading rows of a Parquet object for the table
// view. The row count comes from m.parquetRows so the "n" prompt can re-fetch a
// different window.
func (m *Model) fetchParquetPreview(key string) tea.Cmd {
	m.previewLoading = true
	m.previewErr = nil
	m.previewContent = ""
	bucket := m.bucket
	client := m.client
	rows := m.parquetRows
	return func() tea.Msg {
		header, recs, total, err := client.GetObjectParquetPreview(bucket, key, rows)
		return parquetPreviewMsg{key: key, header: header, rows: recs, total: total, err: err}
	}
}

// openPreview starts previewing an object. A Parquet file reads its leading
// rows into the full-screen table; a tar archive opens the full-screen member
// browser; a plain .gz is decompressed and shown as a CSV table or text by its
// inner name; a CSV/TSV opens the table view; anything else opens the text
// overlay. Content is fetched asynchronously with a spinner.
func (m *Model) openPreview(key string) tea.Cmd {
	m.previewKey = key
	m.previewContent = ""
	m.visual.reset()
	m.pdfData = nil
	m.notice = ""
	m.previewFromArchive = false
	m.previewRepaired = false
	m.showCSV = false
	m.showPreview = false
	m.showArchive = false
	m.previewIsParquet = false
	m.previewIsFixed = false

	switch {
	case looksLikeParquet(key):
		// Parquet is binary with a schema; render it in the full-screen table
		// view (reusing the CSV table) rather than the raw text overlay.
		m.previewIsParquet = true
		m.showCSV = true
		if m.parquetRows <= 0 {
			m.parquetRows = parquetDefaultRows
		}
		return m.fetchParquetPreview(key)
	case looksLikePDF(key):
		m.showPreview = true
		m.previewLoading = true
		m.previewErr = nil
		return m.fetchPDFPreview(key)
	case looksLikeTar(key), looksLikeZip(key):
		m.showArchive = true
		m.resetArchiveFilter()
		m.parents = nil
		m.memberID++
		m.memberBusy = false
		m.archiveKey = key
		m.archiveLoading = true
		m.archiveRows = nil
		m.archivePhase = "Downloading archive…"
		m.archiveErr = nil
		m.archiveData = nil
		m.archiveMembers = nil
		return m.fetchArchive(key)
	case looksLikeGzip(key):
		m.routePreviewView(innerName(key))
		m.previewLoading = true
		m.previewErr = nil
		return m.fetchGzipPreview(key)
	default:
		m.routePreviewView(key)
		return m.fetchObjectPreview(key)
	}
}

// routePreviewView selects the CSV table or the text overlay for a logical
// filename (the inner name for compressed objects).
func (m *Model) routePreviewView(name string) {
	if looksLikeCSV(name) {
		m.showCSV = true
		m.showPreview = false
	} else {
		m.showPreview = true
		m.showCSV = false
	}
}

// fetchGzipPreview downloads and decompresses a plain .gz object for preview.
func (m *Model) fetchGzipPreview(key string) tea.Cmd {
	limit := m.limits().pdf
	inputCap, outputCap := int64(gzCompressedCap), int64(gzDecompressedCap)
	if looksLikePDF(innerName(key)) {
		inputCap, outputCap = limit, limit
	}
	m.previewLoading = true
	m.previewErr = nil
	m.previewContent = ""
	bucket := m.bucket
	client := m.client
	return func() tea.Msg {
		data, partial, err := client.GetObjectRange(bucket, key, inputCap)
		if err != nil {
			return objectPreviewMsg{key: key, err: err}
		}
		if len(data) == 0 {
			// Zero-byte object: nothing to decompress. Show the empty notice
			// rather than letting gunzip fail on the empty stream.
			return objectPreviewMsg{key: key, content: ""}
		}
		out, truncated, err := gunzip(data, outputCap)
		truncated = truncated || partial
		if err != nil {
			return objectPreviewMsg{key: key, err: err}
		}
		// A compressed PDF ("report.pdf.gz") is still a PDF: extract its
		// text rather than letting the NUL-byte check in decompressedPreview
		// write it off as unreadable binary.
		if looksLikePDF(innerName(key)) || looksLikePDFContent(out) {
			return pdfMessage(key, out, truncated, limit)
		}
		return objectPreviewMsg{key: key, content: decompressedPreview(out, truncated, looksDelimited(innerName(key), string(out)))}
	}
}

type archiveBytes struct {
	id        int
	key       string
	data      []byte
	truncated bool
	limit     int64
	err       error
}

func (m *Model) fetchArchive(key string) tea.Cmd {
	bucket, client, id, limit := m.bucket, m.client, m.memberID, m.limits().archive
	return func() tea.Msg {
		data, partial, err := client.GetObjectRange(bucket, key, limit)
		return archiveBytes{id, key, data, partial, limit, err}
	}
}

func (r archiveBytes) index() archiveLoadedMsg {
	key, data, truncated, limit := r.key, r.data, r.truncated, r.limit
	gzipped, isZip := isGzipCompressed(key), looksLikeZip(key)
	if r.err != nil {
		return archiveLoadedMsg{key: key, err: r.err}
	}
	if len(data) == 0 {
		// Zero-byte object: no archive to read. Report an empty member list
		// instead of failing decompression/tar parsing on an empty stream.
		return archiveLoadedMsg{key: key, members: nil, truncated: false}
	}
	if isZip {
		// A zip is read from its central directory, which sits at the end
		// of the file — so a prefix of a large zip is not a partial
		// archive, it is an unreadable one. Say that, rather than letting
		// the reader fail with "not a valid zip file" on a file that is
		// perfectly valid and merely bigger than the preview window.
		if truncated {
			if limit == tarCompressedCap {
				return archiveLoadedMsg{key: key, err: errZipTooLarge}
			}
			return archiveLoadedMsg{key: key, err: fmt.Errorf("ZIP exceeds %s · Esc then D downloads the archive", formatSize(limit))}
		}
		members, merr := zipMembers(data)
		if merr != nil {
			return archiveLoadedMsg{key: key, err: merr}
		}
		return archiveLoadedMsg{key: key, data: data, members: members}
	}
	raw := data
	if gzipped {
		out, tr, gerr := gunzip(data, tarDecompressedCap)
		if gerr != nil {
			return archiveLoadedMsg{key: key, err: gerr}
		}
		raw = out
		truncated = truncated || tr
	}
	members, merr := tarMembers(raw)
	if merr != nil {
		return archiveLoadedMsg{key: key, err: merr}
	}
	return archiveLoadedMsg{key: key, data: raw, members: members, truncated: truncated}
}

// fetchPDFPreview downloads a PDF and extracts its text off the UI thread.
//
// The whole object is needed: a PDF is read from the xref table at the end of
// the file, so a prefix of a large one is unreadable rather than partial — the
// same shape of problem a zip has, and reported the same way instead of as a
// parse error on a perfectly valid file.
func (m *Model) fetchPDFPreview(key string) tea.Cmd {
	limit := m.limits().pdf
	bucket := m.bucket
	client := m.client
	return func() tea.Msg {
		data, truncated, err := client.GetObjectRange(bucket, key, limit)
		if err != nil {
			return objectPreviewMsg{key: key, err: err}
		}
		if len(data) == 0 {
			return objectPreviewMsg{key: key, content: "Empty object."}
		}
		return pdfMessage(key, data, truncated, limit)
	}
}

// decompressedPreview turns decompressed bytes into preview text, flagging
// binary content. A truncation note is appended only for non-CSV content — for
// a CSV it would corrupt the last row, and the table reports its own row window.
func decompressedPreview(out []byte, truncated, isCSV bool) string {
	for _, b := range out {
		if b == 0 {
			return "Binary content (decompressed). Download to inspect."
		}
	}
	text := string(out)
	if truncated && !isCSV {
		text += "\n\n… preview truncated …"
	}
	return text
}

// buildPreviewDisplay turns fetched object bytes into the text shown in the
// preview pane: control bytes are stripped (so progress output and coloured
// logs can't draw outside the overlay), XML is pretty-printed (so a minified
// single-line document is readable), and long lines are hard-wrapped to the
// pane width. The truncation note is appended *after* formatting and wrapping
// so it always lands on its own trailing line — never absorbed into the last
// (now unclosed) XML element when the preview window cut the document
// mid-element.
func buildPreviewDisplay(content, key string, truncated bool, width int) string {
	display := ansi.Hardwrap(formatPreviewText(content, key), width, false) // ANSI-aware so highlight survives
	if truncated {
		display += "\n\n… preview truncated …"
	}
	return display
}

// formatPreviewText sanitizes and syntax-highlights fetched content without
// wrapping it — the per-logical-line formatted source that the "&" grep filter
// selects from before the wrap (see rebuildPreviewLines).
func formatPreviewText(content, key string) string {
	display := sanitizeForDisplay(content)
	if looksLikeXMLContent(display) {
		if formatted, ok := formatXML(display); ok {
			return ui.HighlightLang(formatted, "xml")
		}
		return display
	}
	// A JSON document is pretty-printed and coloured whatever the key is
	// called — content-detected, like the XML path above — so a minified
	// dump, an extension-less object, or a .json.gz reads indented (#225).
	if formatted, ok := formatJSONContent(display); ok {
		return ui.HighlightLang(formatted, "json")
	}
	// Syntax-highlight recognised source/data files (by extension). Plain
	// text and logs have no lexer match and stay uncoloured.
	return ui.HighlightByExt(display, key)
}

// previewPanelSize returns the object-preview overlay's outer panel dimensions.
// The text/XML/log preview deliberately fills almost the whole terminal — only a
// small margin all round — so long lines (minified XML, log lines) get as much
// width as possible before they have to wrap, and tall terminals show more rows.
// Both initPreviewViewport (which hard-wraps content to the inner width) and
// previewView (which renders the panel) size from this one helper so the wrap
// width and the rendered panel width stay in lockstep. The bounds match the
// centring region in View (m.width-4 × m.height-8) less a couple of cells/rows so
// the bordered panel never collides with the feather rail or the status bar.
func (m *Model) previewPanelSize() (panelW, panelH int) {
	panelW = max(40, m.width-6)
	if m.previewFromArchive && m.width >= 125 {
		panelW -= 28
	}
	// The panel renders panelH+2 rows tall. m.height-9 fills the screen down to
	// the one blank row pinStatusBar keeps above the status bar, so no row of
	// the frame goes unused.
	panelH = max(10, m.height-9)
	return panelW, panelH
}

// previewHintText is the key hint at the foot of the text preview.
const previewHintText = "[↑/↓/PgUp/PgDn] Move line  [g/G] Top/bottom  [/] Search  [&] Filter  [t] Table  [L] Fixed-width  [Esc] Close"

// previewHintWidth is the text width inside the preview panel: the panel's
// width less its border (2) and horizontal padding (4).
func (m *Model) previewHintWidth() int {
	panelW, _ := m.previewPanelSize()
	return max(10, panelW-6)
}

// previewHintLines is how many rows the key hint takes once wrapped to the
// panel — one on a wide terminal, more on a narrow one. The viewport is sized
// around it (measured, not assumed — §9), so the panel has no blank rows left
// over at the bottom.
func (m *Model) previewHintLines() int {
	return lipgloss.Height(lipgloss.NewStyle().Width(m.previewHintWidth()).Render(previewHintText))
}

// initPreviewViewport builds the scrollable text viewport for a (non-CSV)
// preview from the fetched content.
func (m *Model) initPreviewViewport(content string, err error) {
	m.previewNotTabular = false
	// A fresh preview starts with the search and grep filter fully reset,
	// like the log viewer's open().
	m.previewSearching = false
	m.previewSearchInput.SetValue("")
	m.previewSearchInput.Blur()
	m.previewSearchTerm = ""
	m.previewMatches = nil
	m.previewMatchIdx = 0
	m.previewGrepActive = false
	m.previewGrepInput.SetValue("")
	m.previewGrepInput.Blur()
	m.previewGrepRe = nil
	m.previewGrepPat = ""
	m.previewGrepErr = ""
	m.previewGrepTotal = 0
	m.previewGrepKept = 0
	m.previewLines = nil
	m.previewPlain = nil
	m.previewSrc = nil
	m.previewSrcPlain = nil
	m.previewCursor = 0
	vpW, vpH := m.previewViewportSize()
	m.previewViewport = verticalViewport(vpW, vpH)
	if err == nil && content != "" {
		// Keep the formatted logical lines and their ANSI-stripped forms: the
		// "&" grep filters plain text, and the "/" search matches on the
		// plain forms of the wrapped lines rebuildPreviewLines derives.
		formatted := formatPreviewText(content, m.previewKey)
		m.previewSrc = strings.Split(formatted, "\n")
		m.previewSrcPlain = make([]string, len(m.previewSrc))
		for i, line := range m.previewSrc {
			m.previewSrcPlain[i] = ansi.Strip(line)
		}
		m.rebuildPreviewLines()
	}
}

// previewViewportSize returns the inner viewport dimensions for the current
// panel size: the width less border, padding and the scrollbar gutter; the
// height is what is left of the panel's inner rows (panelH+2 less border and
// vertical padding) after the title, Find line, two blank separators and the
// wrapped key hint — and one more line while the grep bar is visible (see previewGrepVisible), like
// the log viewer's viewerBodyHeight. Content wraps a further two columns
// short of the width so the reserved "▸" match gutter can never push a
// full-width line past the panel edge (see renderPreviewContent).
func (m *Model) previewViewportSize() (w, h int) {
	panelW, panelH := m.previewPanelSize()
	w = max(10, panelW-8)
	h = panelH - 2 - 4 - m.previewHintLines()
	if m.previewGrepVisible() {
		h--
	}
	return w, max(2, h)
}

// accessDeniedCodes are the error codes S3/STS return when the caller lacks a
// required privilege. Kept in one place so the denied-vs-empty distinction is
// applied consistently.
var accessDeniedCodes = []string{"AccessDenied", "AccessDeniedException", "UnauthorizedOperation", "AuthorizationError"}

// listBucketsErrorStatus turns a failed s3:ListBuckets into a user-facing status
// line. A denial names the exact missing privilege so it can't be mistaken for
// "zero buckets" (CLAUDE.md §6a/§8: denied ≠ empty).
func listBucketsErrorStatus(err error) string {
	if hasAPIErrorCode(err, accessDeniedCodes...) {
		return "Could not list buckets: missing s3:ListAllMyBuckets permission (access denied)"
	}
	return "Could not list buckets: " + summarizeS3Error(err)
}

func (m *Model) loadBuckets() tea.Cmd {
	id := m.beginListing()
	m.refreshing = len(m.bucketTable.Rows()) > 0
	m.statusMsg = ""

	// s3:ListBuckets is a global call that returns every bucket the account
	// owns, each tagged with its region — so a single request replaces the old
	// per-region scan. A denial is carried through as an error (see
	// listBucketsErrorStatus) rather than swallowed into an empty list, so the
	// user can tell "no buckets" from "missing s3:ListAllMyBuckets" (§6a/§8).
	client := m.client
	return func() tea.Msg {
		slog.Info("Listing S3 buckets")
		buckets, err := client.ListBuckets()
		if err != nil {
			slog.Warn("ListBuckets failed", "err", err)
		} else {
			slog.Info("Listed S3 buckets", "count", len(buckets))
		}
		return listingResult{id, bucketsScannedMsg{buckets: buckets, err: err}}
	}
}

// regionPending marks a bucket whose region is not yet known — shown in the
// Region column until the async per-bucket lookup fills it in. With modern S3
// listings the region arrives up front, so this is only seen for non-AWS
// S3-compatible endpoints that omit it.
const regionPending = "…"

// bucketRow turns a listing entry into the (name, region, created) triple shown
// in the bucket table. The region comes straight from the listing when S3
// provides it (s3:ListBuckets now reports BucketRegion), falling back to
// regionPending so the per-bucket lookup can fill it in later.
func bucketRow(b s3types.Bucket) (name, region, created string) {
	name = aws.ToString(b.Name)
	region = aws.ToString(b.BucketRegion)
	if region == "" {
		region = regionPending
	}
	if b.CreationDate != nil {
		created = formatLocalTime(b.CreationDate)
	}
	return name, region, created
}

func (m *Model) fetchBucketRegions() tea.Cmd {
	rows := m.bucketTable.Rows()
	if len(rows) == 0 {
		return nil
	}

	sem := make(chan struct{}, 20)

	// Apply any already-cached regions immediately so a reload doesn't
	// leave the region column stuck at "…" for buckets we've seen before.
	cacheApplied := false
	for i, row := range rows {
		if row[2] != regionPending {
			continue
		}
		if region, ok := m.bucketRegionCache[row[1]]; ok {
			rows[i][2] = region
			if i < len(m.allBucketRows) {
				m.allBucketRows[i][2] = region
			}
			cacheApplied = true
		}
	}
	if cacheApplied {
		m.bucketTable.SetRows(seqRows(rows))
	}

	cmds := make([]tea.Cmd, 0, len(rows))
	for i, row := range rows {
		name := row[1]
		if row[2] != regionPending {
			continue
		}
		idx := i
		bucketName := name
		cmds = append(cmds, func() tea.Msg {
			sem <- struct{}{}
			defer func() { <-sem }()
			region := m.client.GetBucketRegion(bucketName, m.region)
			return bucketRegionMsg{idx: idx, name: bucketName, region: region}
		})
	}
	return tea.Batch(cmds...)
}

func (m *Model) loadObjects() tea.Cmd {
	id := m.beginListing()
	flat := m.flatMode
	prefix := m.prefix
	bucket := m.bucket
	client := m.client
	return func() tea.Msg {
		slog.Info("Listing S3 objects", "bucket", bucket, "prefix", prefix, "flat", flat)
		return listingResult{id, fetchObjectWindow(client, bucket, prefix, flat, nil, false)}
	}
}

// loadMoreObjects continues a truncated listing from the saved token and
// appends the next window to the current view.
func (m *Model) loadMoreObjects() tea.Cmd {
	if m.objectsNextToken == nil {
		return nil
	}
	id := m.beginListing()
	m.appending = true
	token := m.objectsNextToken
	flat := m.flatMode
	prefix := m.prefix
	bucket := m.bucket
	client := m.client
	return func() tea.Msg {
		return listingResult{id, fetchObjectWindow(client, bucket, prefix, flat, token, true)}
	}
}

// fetchObjectWindow lists one page window and converts it to row maps.
func fetchObjectWindow(client *S3Client, bucket, prefix string, flat bool, token *string, appended bool) tea.Msg {
	var res *ListObjectsResult
	var err error
	if flat {
		res, err = client.ListObjectsFlat(bucket, prefix, token)
	} else {
		res, err = client.ListObjects(bucket, prefix, token)
	}
	if err != nil {
		return errMsg{fmt.Errorf("access denied or region mismatch for bucket '%s': %w", bucket, err)}
	}
	// The ".." up-dir entry belongs only to the first window of a
	// hierarchical listing; continuation batches are appended after it.
	includeUp := prefix != "" && !flat && !appended
	maps, count, size := buildObjectMaps(res, prefix, flat, includeUp)
	return objectsLoadedMsg{maps: maps, count: count, size: size, nextToken: res.NextToken, appended: appended}
}

// buildObjectMaps converts a listing window into the row maps the object
// table renders, returning the file count and cumulative size alongside.
func buildObjectMaps(res *ListObjectsResult, prefix string, flat, includeUp bool) ([]map[string]string, int, int64) {
	var maps []map[string]string
	var count int
	var totalSize int64

	if includeUp {
		maps = append(maps, map[string]string{"name": "..", "type": "DIR", "size": "-", "last_modified": "-", "storage_class": "DIR", "etag": "-"})
	}

	if !flat {
		for _, p := range res.Prefixes {
			name := aws.ToString(p.Prefix)
			if prefix != "" && strings.HasPrefix(name, prefix) {
				name = strings.TrimPrefix(name, prefix)
			}
			maps = append(maps, map[string]string{"name": name, "type": "DIR", "size": "-", "last_modified": "-", "storage_class": "DIR", "etag": "-"})
		}
	}

	for _, o := range res.Objects {
		key := aws.ToString(o.Key)
		name := key
		if prefix != "" && strings.HasPrefix(name, prefix) {
			name = strings.TrimPrefix(name, prefix)
		}
		if name == "" {
			// The key equals the prefix. A "/"-terminated key is the folder
			// placeholder of the folder being listed — skip it. A real object
			// (a flat-mode prefix naming the exact key) stays visible, shown
			// by its final path segment.
			if strings.HasSuffix(key, "/") {
				continue
			}
			name = key[strings.LastIndex(key, "/")+1:]
		}
		count++
		sizeBytes := aws.ToInt64(o.Size)
		totalSize += sizeBytes
		date := formatLocalTime(o.LastModified)
		class := string(o.StorageClass)
		if class == "" {
			class = "STANDARD"
		}
		etag := strings.Trim(aws.ToString(o.ETag), "\"")
		maps = append(maps, map[string]string{
			"name":          name,
			"type":          "FILE",
			"size":          formatSize(sizeBytes),
			"last_modified": date,
			// The same instant, unambiguous: what the CSV carries and what the
			// M filter compares against, so neither has to re-parse the
			// display string.
			"last_modified_iso": formatLocalISO(o.LastModified),
			"storage_class":     class,
			"etag":              etag,
		})
	}

	return maps, count, totalSize
}

// exportObjectsCSV writes the current object listing (current sort order,
// full values) to a timestamped CSV and returns its path.
func (m *Model) exportObjectsCSV() (string, error) {
	fields := m.objectColFields()
	header := make([]string, 0, len(fields))
	for _, f := range fields {
		header = append(header, f.Title)
	}
	rows := make([][]string, 0, len(m.objectMaps))
	for _, r := range m.objectMaps {
		if r["name"] == ".." {
			continue
		}
		row := make([]string, 0, len(fields))
		for _, f := range fields {
			v := r[f.Key]
			if f.Key == "last_modified" && r["last_modified_iso"] != "" {
				// Machine output gets the offset-qualified form: a spreadsheet
				// or script reading this shouldn't have to know which zone the
				// person who exported it was in.
				v = r["last_modified_iso"]
			}
			row = append(row, v)
		}
		rows = append(rows, row)
	}
	dir, err := csvexport.DefaultDir()
	if err != nil {
		return "", err
	}
	name := "s3-" + m.bucket
	if m.prefix != "" {
		name += "-" + strings.TrimSuffix(m.prefix, "/")
	}
	return csvexport.Write(dir, name, header, rows)
}

// buildObjectRows converts objectMaps to display rows using current column config.
func (m *Model) buildObjectRows() []table.Row {
	fields := m.objectColFields()
	rows := make([]table.Row, len(m.objectMaps))
	for i, r := range m.objectMaps {
		rows[i] = display.Row(fields, r)
	}
	return seqRows(rows)
}

func (m *Model) generatePresignCmd(key string) tea.Cmd {
	bucket := m.bucket
	return func() tea.Msg {
		url, err := m.client.PresignGetObject(bucket, key, time.Hour)
		return presignedURLMsg{key: key, url: url, err: err}
	}
}

// resolveDownloadDir determines where downloaded objects are written: the
// shared downloads directory (app.downloadDir override, default
// ~/.aws_explorer/downloads). The current working directory is only a
// last resort when even the home directory can't be resolved.
func resolveDownloadDir(cfg *config.Config) string {
	if cfg != nil && strings.TrimSpace(cfg.App.DownloadDir) != "" {
		dir := strings.TrimSpace(cfg.App.DownloadDir)
		if dir == "~" || strings.HasPrefix(dir, "~/") {
			if home, err := os.UserHomeDir(); err == nil {
				dir = filepath.Join(home, strings.TrimPrefix(dir, "~"))
			}
		}
		return dir
	}
	dir, err := downloads.Dir()
	if err != nil {
		return "."
	}
	return dir
}

func (m *Model) downloadObjectCmd(job transfer) tea.Cmd {
	bucket, key, client := job.bucket, job.key, job.client
	dir, ds := m.downloadDir, m.downloadState
	return func() tea.Msg {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return downloadDoneMsg{key: key, dir: dir, err: fmt.Errorf("create directory %q: %w", dir, err)}
		}
		localPath := uniquePath(dir, filepath.Base(key))
		err := client.DownloadObject(bucket, key, localPath, ds)
		return downloadDoneMsg{key: key, path: localPath, dir: dir, err: err}
	}
}

// uniquePath returns dir/base, or a "name (N).ext" variant when a file with
// that name already exists, so a download never silently overwrites a file.
func uniquePath(dir, base string) string {
	path := filepath.Join(dir, base)
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return path
	}
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	for i := 1; ; i++ {
		path = filepath.Join(dir, fmt.Sprintf("%s (%d)%s", stem, i, ext))
		if _, err := os.Stat(path); os.IsNotExist(err) {
			return path
		}
	}
}

// downloadTickCmd schedules the next progress-bar refresh.
func downloadTickCmd(progress *DownloadProgress) tea.Cmd {
	return tea.Tick(100*time.Millisecond, func(time.Time) tea.Msg {
		return downloadTickMsg{progress}
	})
}

func (m *Model) deleteObjectCmd(key string) tea.Cmd {
	bucket := m.bucket
	return func() tea.Msg {
		err := m.client.DeleteObject(bucket, key)
		return deleteObjectDoneMsg{key: key, err: err}
	}
}

// ---------------------------------------------------------------------------
// Init / spinner helpers
// ---------------------------------------------------------------------------

func (m *Model) Init() tea.Cmd {
	if m.state == stateBucketList {
		return tea.Batch(m.loadBuckets(), m.startSpinner(), m.shimmer.Start(m.reduced()))
	}
	return tea.Batch(m.loadObjects(), m.startSpinner(), m.shimmer.Start(m.reduced()))
}

func (m *Model) isWaiting() bool {
	return m.loading || m.detailsLoading || m.previewLoading || m.archiveLoading || m.memberBusy || m.visual.busy
}

func (m *Model) startSpinner() tea.Cmd {
	spin := m.spinner
	return func() tea.Msg { return spin.Tick() }
}

func (m *Model) loadingLine(message string) string {
	if m.reduced() {
		return "… " + message
	}
	return lipgloss.JoinHorizontal(lipgloss.Center, m.spinner.View(), " ", message)
}

func (m *Model) selectedObjectKey() (string, bool) {
	idx := m.objectTable.Cursor()
	if idx < 0 || idx >= len(m.objectMaps) {
		return "", false
	}
	r := m.objectMaps[idx]
	if r["type"] == "DIR" {
		return "", false
	}
	return m.prefix + r["name"], true
}

// syncSelectionDetails points lastSelectedKey/selectedDetails at the row under
// the cursor, serving any already-fetched metadata from the cache. Call it
// whenever the selection or the row ordering changes (cursor move, sort, load)
// so the details panel and the "d" fetch always track the visible row — never a
// stale one. Without this, sorting reorders the list under a stationary cursor,
// leaving the panel (and the on-demand fetch's result-matching) pointing at the
// object that *used* to be there.
func (m *Model) syncSelectionDetails() {
	m.metaPage = 0
	// A pending error belongs to the row that was selected when it happened.
	m.detailsErr = nil
	key, ok := m.selectedObjectKey()
	if !ok {
		m.lastSelectedKey = ""
		m.selectedDetails = nil
		return
	}
	m.lastSelectedKey = key
	m.selectedDetails = m.objectDetailsCache[key]
}

// findNames returns the row names for the active list, parallel to the active
// table's cursor index: bucket name for the bucket list, object/folder name for
// the object list. Returns nil when no list is focused.
func (m *Model) findNames() []string {
	switch {
	case m.state == stateBucketList:
		rows := m.bucketTable.Rows()
		names := make([]string, len(rows))
		for i, r := range rows {
			if len(r) > 1 {
				names[i] = r[1] // col 0 is the sequence number, col 1 the name
			}
		}
		return names
	case m.state == stateObjectList:
		names := make([]string, len(m.objectMaps))
		for i, r := range m.objectMaps {
			names[i] = r["name"]
		}
		return names
	}
	return nil
}

// applyObjectFilter re-derives the visible listing from everything loaded:
// the modified-since cutoff, then the active sort, then the table rows. Every
// path that changes either the loaded rows or the filter goes through here, so
// the two can't drift apart.
func (m *Model) applyObjectFilter() {
	m.objectMaps = filterObjectMaps(m.objectMapsAll, m.modSince)
	m.sortObjects(m.objectMaps)
	m.updateObjectColumns()
	m.objectTable.SetRows(m.buildObjectRows())
	if m.objectTable.Cursor() >= len(m.objectMaps) {
		m.objectTable.SetCursor(max(0, len(m.objectMaps)-1))
	}
}

// startModSince opens the "modified since" prompt ("M"), seeded with the
// active filter so re-pressing it edits rather than retypes.
func (m *Model) startModSince() {
	m.modSinceActive = true
	m.modSinceErr = ""
	m.modSinceInput.SetValue(m.modSinceLabel)
	m.modSinceInput.CursorEnd()
	m.modSinceInput.Focus()
}

// closeModSince dismisses the prompt, leaving the filter as it was.
func (m *Model) closeModSince() {
	m.modSinceActive = false
	m.modSinceErr = ""
	m.modSinceInput.Blur()
}

// commitModSince applies the typed cutoff. A malformed value keeps the prompt
// open with the reason rather than silently filtering by nothing.
func (m *Model) commitModSince() {
	cutoff, label, err := parseModSince(m.modSinceInput.Value(), time.Now())
	if err != nil {
		m.modSinceErr = err.Error()
		return
	}
	m.modSince, m.modSinceLabel = cutoff, label
	m.closeModSince()
	m.applyObjectFilter()
	switch {
	case cutoff.IsZero():
		m.statusMsg = "Modified-since filter cleared"
	default:
		m.statusMsg = fmt.Sprintf("Showing %d of %d loaded objects modified since %s",
			countObjectRows(m.objectMaps), countObjectRows(m.objectMapsAll), label)
	}
}

// startFind opens the type-ahead jump prompt for the current list.
func (m *Model) startFind() {
	m.searchOrigin = m.activeTableForFind().Cursor()
	m.finding = true
	m.focus = focusFind
	m.findMatches = 0
	m.findInput.SetValue("")
	m.findInput.Focus()
}

// closeFind dismisses the jump prompt, leaving the cursor where it landed.
func (m *Model) closeFind() {
	m.finding = false
	m.findInput.Blur()
	if t := m.activeTableForFind(); t != nil {
		t.UpdateViewport()
	}
	if m.state == stateBucketList {
		m.focus = focusBuckets
	} else {
		m.focus = focusObjects
	}
}

// jumpToMatch moves the active table's cursor to a row whose name contains
// query (case-insensitive). dir is +1 to search forward from start, -1 to
// search backward; the scan wraps around. It also records how many rows match
// so the prompt can show a count. A blank query is a no-op.
func (m *Model) jumpToMatch(query string, start, dir int) {
	names := m.findNames()
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" || len(names) == 0 {
		m.findMatches = 0
		if t := m.activeTableForFind(); t != nil {
			t.UpdateViewport()
		}
		return
	}
	matches := 0
	for _, n := range names {
		if strings.Contains(strings.ToLower(n), q) {
			matches++
		}
	}
	m.findMatches = matches
	if matches == 0 {
		if t := m.activeTableForFind(); t != nil {
			t.UpdateViewport()
		}
		return
	}

	tbl := m.activeTableForFind()
	if tbl == nil {
		return
	}
	n := len(names)
	if dir == 0 {
		dir = 1
	}
	for i := 0; i < n; i++ {
		idx := ((start+dir*i)%n + n) % n
		if strings.Contains(strings.ToLower(names[idx]), q) {
			tbl.SetCursor(idx)
			m.syncListSelection()
			return
		}
	}
}

// activeTableForFind returns the table the jump prompt drives. Unlike
// activeTable it ignores focus, since focus is on the find input while jumping.
func (m *Model) activeTableForFind() *table.Model {
	switch m.state {
	case stateBucketList:
		return &m.bucketTable
	case stateObjectList:
		return &m.objectTable
	}
	return nil
}

// ---------------------------------------------------------------------------
// Update
// ---------------------------------------------------------------------------

func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch v := msg.(type) {
	case clearChanged:
		if int(v) == m.listingID {
			m.changed = nil
			m.objectTable.UpdateViewport()
		}
		return m, nil
	case archiveBytes:
		if !m.showArchive || v.id != m.memberID {
			return m, nil
		}
		m.archivePhase = "Indexing " + formatSize(int64(len(v.data))) + "…"
		return m, func() tea.Msg { r := v.index(); r.id = v.id; return r }
	case memberResult:
		m.applyMember(v)
		return m, nil
	case renderedPage:
		m.applyPage(v)
		return m, nil
	case savedMember:
		return m, m.saved(v)
	case clearNotice:
		if m.notice == string(v) {
			m.notice = ""
		}
		return m, nil
	case listingResult:
		if v.generation != m.listingID {
			return m, nil
		}
		msg = v.result
	case ui.MotionTick:
		return m, m.motion.Advance(v)
	case ui.ShimmerTick:
		if !m.needsShimmer() {
			m.shimmer.Stop()
			return m, nil
		}
		return m, m.shimmer.Advance(v)
	case ui.TableRevealTick:
		return m, m.tableReveal.Advance(v)
	case ui.AnimationChangedMsg:
		if m.needsShimmer() {
			return m, m.shimmer.Start(m.reduced())
		}
		return m, m.previewAnimationStyle()
	case dismissToast:
		if int(v) == m.toastID {
			m.toast = ""
		}
		return m, nil
	}
	if _, isKey := msg.(tea.KeyPressMsg); isKey {
		m.pendingRevealTag = ""
		m.pendingRevealFrom = 0
		if m.tableReveal.Active() {
			m.tableReveal.Stop()
		}
	}
	before, selected, oldState := m.here(), m.currentName(), m.state
	line := m.objectTable.CursorLine()
	oldID, oldStatus := m.listingID, m.statusMsg
	wasLoading := m.loading
	model, cmd := m.update(msg)
	if oldState == stateObjectList && (before != m.here() || m.state == stateBucketList) && !wasLoading {
		m.remember(before, position{selected, line})
		if m.state == stateBucketList {
			m.returnBucket = before.bucket
		}
	}
	if oldID != m.listingID && m.state == stateObjectList {
		if oldState == stateBucketList {
			m.detailsLoading = false
			m.objectDetailsCache = make(map[string]*ObjectDetails)
		}
		if oldStatus == m.statusMsg {
			m.statusMsg = ""
		}
		if !m.refreshing && !m.appending {
			m.objectMaps = nil
			m.objectMapsAll = nil
			m.objectsNextToken = nil
			m.objectTable.SetRows(nil)
			m.objCount = 0
			m.totalSize = 0
			m.syncSelectionDetails()
		}
	}
	if wasLoading && !m.loading && m.err == nil && m.statusMsg == "" {
		cmd = tea.Batch(cmd, m.motion.Start(m.reduced()))
	}
	if m.confirmation != "" {
		cmd = tea.Batch(cmd, m.notify(m.confirmation))
		m.confirmation = ""
	}
	if !m.loading {
		m.refreshing = false
		m.appending = false
	}

	if !m.shortScreen() || m.state != stateObjectList {
		m.compactDetails = false
	}
	// Refit the tables to the screen after every message: a resize, the
	// modified-since filter or the "more objects" note can each change how
	// many rows they may use.
	m.layoutTables()
	switch m.state {
	case stateObjectList:
		if m.restoreLine != nil {
			m.objectTable.RestoreCursorLine(*m.restoreLine)
			m.restoreLine = nil
		} else {
			m.objectTable.EnsureCursorVisible()
		}
	case stateBucketList:
		m.bucketTable.EnsureCursorVisible()
	}
	if revealCmd := m.flushTableReveal(); revealCmd != nil {
		cmd = tea.Batch(cmd, revealCmd)
	}
	if m.needsShimmer() {
		if shimmerCmd := m.shimmer.Start(m.reduced()); shimmerCmd != nil {
			cmd = tea.Batch(cmd, shimmerCmd)
		}
	} else if m.shimmer.Active {
		m.shimmer.Stop()
	}
	return model, cmd
}

func (m *Model) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmd tea.Cmd
	var cmds []tea.Cmd
	spinnerTickScheduled := false

	if m.palette != nil {
		switch k := msg.(type) {
		case tea.KeyPressMsg:
			if k.String() == "ctrl+c" {
				return m, tea.Quit
			}
			return m.handleCommand(msg)
		case tea.PasteMsg:
			return m.handleCommand(msg)
		}
	}
	if m.showArchive && m.searchingArchive && !m.debug.Visible() {
		switch msg.(type) {
		case tea.PasteMsg, tea.KeyPressMsg:
			return m, m.archiveInput(msg)
		}
	}
	// Route all events to the shared settings panel while it is open.
	if m.showSettings && settingsInput(msg) {
		switch msg := msg.(type) {
		case tea.KeyPressMsg:
			if msg.String() == "esc" && !m.settings.EditMode() {
				m.showSettings = false
				return m, nil
			}
		case ui.SettingsSavedMsg:
			m.showSettings = false
			m.confirmation = "Theme saved: " + msg.Theme
			m.restyleForTheme()
			return m, nil
		case ui.SettingsErrMsg:
			m.showSettings = false
			m.statusMsg = "Save failed: " + msg.Err.Error()
			return m, nil
		}
		var scmd tea.Cmd
		m.settings, scmd = m.settings.Update(msg)
		return m, scmd
	}

	// While the debug overlay is open, it consumes key/mouse input; every other
	// message falls through so loads keep streaming underneath.
	if m.debug.Visible() {
		if m.debug.HandleInput(msg) {
			return m, nil
		}
	}

	switch msg := msg.(type) {
	case spinner.TickMsg:
		m.debug.Refresh()
		if m.isWaiting() {
			m.spinner, cmd = m.spinner.Update(msg)
			if cmd != nil {
				cmds = append(cmds, cmd)
				spinnerTickScheduled = true
			}
		}

	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.metaPage = 0
		if m.showSettings {
			m.settings, cmd = m.settings.Update(msg)
			cmds = append(cmds, cmd)
		}

		if m.showCSV {
			m.layoutCSVTable()
			if m.csvRecordActive {
				m.openCSVRecord() // re-wrap the record to the new width
			}
		}
		if m.showPreview && !m.previewLoading {
			w, h := m.previewViewportSize()
			m.previewViewport.SetWidth(w)
			m.previewViewport.SetHeight(h)
			m.rebuildPreviewLines()
			m.clampPan()
		}
		if m.showArchive || m.previewFromArchive {
			m.archiveQuery.SetWidth(max(12, min(60, m.width-20)))
			m.layoutArchiveTable()
		}

		// Fixed columns (4+16+22) plus 2 cells of padding per column; the
		// name column stretches to fill the rest of the panel exactly.
		m.bucketTable.SetColumns([]table.Column{
			{Title: "#", Width: 4},
			{Title: "Name", Width: max(20, m.tableViewWidth()-42-8-2)},
			{Title: "Region", Width: 16},
			{Title: "Creation Date", Width: 22},
		})

		m.updateObjectColumns()

		// Constrain both tables to the visible width: columns that do not fit
		// scroll horizontally (< / >) instead of overflowing the panel.
		m.bucketTable.SetWidth(m.tableViewWidth())
		m.objectTable.SetWidth(m.objectWidth())
		m.bucketSearch.SetWidth(max(5, min(40, m.width/3)))
		m.findInput.SetWidth(max(5, min(40, m.width/3)))
		m.prefixInput.SetWidth(max(5, m.width-16))

	case tea.PasteMsg:
		// Bracketed paste is its own message, not a run of key presses, so it
		// has to be routed to the focused input explicitly (paste.go).
		m.handlePaste(msg, &cmds)
		return m, tea.Batch(cmds...)

	case tea.KeyPressMsg:
		// Handle modals / overlays first
		if m.compactDetails {
			switch msg.String() {
			case "esc", "enter", "q":
				m.compactDetails = false
				return m, nil
			case "d", "ctrl+c", "[", "]":
				// Allow metadata retries and the global interrupt.
			default:
				return m, nil
			}
		}
		if m.confirmingDelete {
			switch msg.String() {
			case "esc":
				m.confirmingDelete = false
				m.deleteKey = ""
				m.deleteConfirm.SetValue("")
				m.deleteConfirm.Blur()
				return m, nil
			case "enter":
				if m.deleteConfirm.Value() == "delete" {
					key := m.deleteKey
					m.confirmingDelete = false
					m.deleteKey = ""
					m.deleteConfirmErrMsg = ""
					m.deleteConfirm.SetValue("")
					m.deleteConfirm.Blur()
					cmds = append(cmds, m.deleteObjectCmd(key))
					return m, tea.Batch(cmds...)
				}
				m.deleteConfirmErrMsg = "Type exactly 'delete' (lowercase) to confirm"
			default:
				m.deleteConfirmErrMsg = ""
				m.deleteConfirm, cmd = m.deleteConfirm.Update(msg)
				cmds = append(cmds, cmd)
				return m, tea.Batch(cmds...)
			}
			return m, nil
		}

		if m.showPresigned {
			if msg.String() == "esc" {
				m.showPresigned = false
				return m, nil
			}
			return m, nil
		}

		if m.copyMenuActive {
			if msg.String() == "esc" || msg.String() == "y" {
				m.copyMenuActive = false
				return m, nil
			}
			return m, nil
		}

		// Local layout-file prompt for the fixed-width preview. It overlays
		// whichever preview (text or table) is behind it, so it is handled
		// before those views and before the global keys (a path may contain
		// any character).
		if m.enteringLayout {
			switch msg.String() {
			case "enter":
				m.applyLayoutPrompt()
			case "esc":
				m.enteringLayout = false
				m.layoutErr = ""
			default:
				m.layoutInput, cmd = m.layoutInput.Update(msg)
				cmds = append(cmds, cmd)
			}
			return m, tea.Batch(cmds...)
		}

		// Object-preview Find input ("/" in the text preview), mirroring the
		// log viewer's search handling: Enter accepts the term and jumps to
		// the first match from the current position; Esc clears the search;
		// typing highlights matches live without scrolling. It captures every
		// key while active (a term may contain "q", "?", "t", …), so it is
		// handled before the global keys and the preview's own keys.
		if m.showPreview && m.previewSearching {
			switch msg.String() {
			case "enter":
				m.acceptPreviewSearch()
			case "esc":
				m.cancelPreviewSearch()
			default:
				m.previewSearchInput, cmd = m.previewSearchInput.Update(msg)
				cmds = append(cmds, cmd)
				m.setPreviewSearchTerm(m.previewSearchInput.Value())
			}
			return m, tea.Batch(cmds...)
		}

		// Object-preview grep input ("&" in the text preview), mirroring the
		// log viewer's grep handling: the pattern live-applies while typed
		// (an invalid regex keeps the last valid filter), Enter keeps the
		// filter, Esc clears it. Captures every key while active.
		if m.showPreview && m.previewGrepActive {
			switch msg.String() {
			case "enter":
				m.acceptPreviewGrep()
			case "esc":
				m.cancelPreviewGrep()
			default:
				m.previewGrepInput, cmd = m.previewGrepInput.Update(msg)
				cmds = append(cmds, cmd)
				m.setPreviewGrep(m.previewGrepInput.Value())
			}
			return m, tea.Batch(cmds...)
		}

		// These two full-screen workspaces own their keys. A hidden help or
		// settings overlay must never capture input behind them.
		if m.showArchive || m.visual.active {
			switch msg.String() {
			case "ctrl+c":
				return m, tea.Quit
			case "q", "esc":
				if m.visual.active {
					m.visual.reset()
				} else {
					m.archiveBack()
				}
				return m, nil
			case "?", "i", "S":
				return m, nil
			}
		}
		// Global keys — skipped while typing into an input so that bucket
		// names / prefixes / jump queries containing these characters work as
		// expected.
		if !m.inBucketSearch && !m.finding && m.focus != focusPrefixInput {
			switch msg.String() {
			case "q", "ctrl+c":
				return m, tea.Quit
			case ui.KeyHelp:
				m.showHelp = !m.showHelp
				return m, nil
			case ui.KeyAbout:
				m.showAbout = !m.showAbout
				return m, nil
			case ui.KeySettings:
				m.settings = ui.NewSettingsModel(m.width, m.height, m.configPath, m.cfg)
				m.showSettings = true
				return m, nil
			case ui.KeyDebug:
				m.debug.Open(m.width, m.height)
				return m, nil
			}
		}

		if m.showHelp {
			if msg.String() == "esc" || msg.String() == "?" {
				m.showHelp = false
			}
			return m, nil
		}
		if m.showAbout {
			if msg.String() == "esc" || msg.String() == ui.KeyAbout {
				m.showAbout = false
			}
			return m, nil
		}
		if m.showCSV {
			if m.previewFromArchive && !m.csvRecordActive && m.csvPrompt == csvPromptNone && msg.String() == "D" {
				return m, m.saveMember()
			}
			if msg.String() == "ctrl+c" {
				return m, tea.Quit
			}
			// The single-row record view captures keys while open.
			if m.csvRecordActive {
				switch msg.String() {
				case "esc", "q", "enter", "backspace", "left", "h":
					m.csvRecordActive = false
				default:
					var vpCmd tea.Cmd
					m.csvRecordViewport, vpCmd = m.csvRecordViewport.Update(msg)
					cmds = append(cmds, vpCmd)
				}
				return m, tea.Batch(cmds...)
			}
			// The typed prompt (delimiter or header row) captures keys while open.
			if m.csvPrompt != csvPromptNone {
				switch msg.String() {
				case "enter":
					if cmd := m.applyCSVPrompt(); cmd != nil {
						return m, cmd
					}
				case "esc":
					m.csvPrompt = csvPromptNone
					m.csvPromptErr = ""
				default:
					m.csvInput, _ = m.csvInput.Update(msg)
				}
				return m, nil
			}
			if m.handleCSVKey(msg.String()) {
				return m, nil
			}
			// Everything else (↑/↓, PgUp/PgDn, g/G…) drives the table viewport.
			m.csvTable, _ = m.csvTable.Update(msg)
			return m, nil
		}
		if m.showArchive {
			if msg.String() == "ctrl+c" {
				return m, tea.Quit
			}
			if m.memberBusy || m.archiveLoading || m.archiveErr != nil {
				return m, nil
			}
			switch msg.String() {
			case "D":
				return m, m.saveMember()
			case "enter", "p", "right", "l":
				return m, m.startMember()
			}
			if m.handleArchiveKey(msg.String()) {
				return m, nil
			}
			m.archiveTable, _ = m.archiveTable.Update(msg)
			m.archiveTable.EnsureCursorVisible()
			return m, nil
		}
		if m.showPreview {
			if handled, c := m.documentKey(msg.String()); handled {
				return m, c
			}
			if msg.String() == "esc" {
				m.pdfData = nil
				m.visual.reset()
				m.notice = ""

				// A member opened from an archive returns to the member list.
				if m.previewFromArchive {
					m.previewFromArchive = false
					m.showPreview = false
					m.showArchive = true
					return m, nil
				}
				m.showPreview = false
				m.previewLoading = false
				return m, nil
			}
			// "/" searches within the previewed text; "&" grep-filters its
			// lines; n/N step through the matching lines while a term is
			// active (as in the log viewer).
			if msg.String() == "/" && !m.previewLoading && m.previewErr == nil && m.previewContent != "" {
				m.startPreviewSearch()
				return m, nil
			}
			if msg.String() == "&" && !m.previewLoading && m.previewErr == nil && m.previewContent != "" {
				m.startPreviewGrep()
				return m, nil
			}
			if m.previewSearchTerm != "" {
				switch msg.String() {
				case "n":
					m.stepPreviewMatch(1)
					return m, nil
				case "N":
					m.stepPreviewMatch(-1)
					return m, nil
				}
			}
			// "t" tries to render the current text as a delimited table (works for
			// any file — .txt, .log, .json…), mirroring the table view's "t" → raw.
			if msg.String() == "t" && !m.previewLoading && m.previewErr == nil {
				if m.initCSV(m.previewContent) {
					m.showPreview = false
					m.showCSV = true
					m.previewNotTabular = false
				} else {
					m.previewNotTabular = true
				}
				return m, nil
			}
			// "L" parses the object as fixed-width columns using a local layout
			// file the user names (name,start,length per line) — for flat files
			// with no delimiter.
			if msg.String() == "L" && !m.previewLoading && m.previewErr == nil {
				m.startLayoutPrompt()
				return m, nil
			}
			// Navigation moves the line cursor, which drags the window
			// with it (previewcursor.go) — the same keys the viewport
			// bound, now with something to follow.
			if m.handlePreviewCursorKey(msg.String()) {
				return m, tea.Batch(cmds...)
			}
			// Forward anything else to the viewport, then pull the cursor
			// back into view in case that key scrolled.
			var vpCmd tea.Cmd
			m.previewViewport, vpCmd = m.previewViewport.Update(msg)
			m.syncPreviewCursorToView()
			if vpCmd != nil {
				cmds = append(cmds, vpCmd)
			}
			return m, tea.Batch(cmds...)
		}

		// Modified-since prompt ("M"): Enter applies the cutoff, Esc backs out
		// leaving the current filter alone.
		if m.modSinceActive {
			switch msg.String() {
			case "esc":
				m.closeModSince()
			case "enter":
				m.commitModSince()
			default:
				m.modSinceInput, cmd = m.modSinceInput.Update(msg)
				cmds = append(cmds, cmd)
				m.modSinceErr = ""
			}
			return m, tea.Batch(cmds...)
		}

		// Type-ahead jump prompt (":"). Typing moves the cursor to the first
		// matching row; ↑/↓ step through matches; Enter accepts (keeps the
		// cursor); Esc cancels. The listing is never filtered.
		if m.finding {
			switch msg.String() {
			case "esc", "enter":
				if msg.String() == "esc" {
					m.activeTableForFind().SetCursor(m.searchOrigin)
					m.syncListSelection()
				}
				m.closeFind()
				return m, nil
			case "down", "ctrl+n":
				tbl := m.activeTableForFind()
				if tbl != nil {
					m.jumpToMatch(m.findInput.Value(), tbl.Cursor()+1, 1)
				}
				return m, nil
			case "up", "ctrl+p":
				tbl := m.activeTableForFind()
				if tbl != nil {
					m.jumpToMatch(m.findInput.Value(), tbl.Cursor()-1, -1)
				}
				return m, nil
			default:
				m.findInput, cmd = m.findInput.Update(msg)
				cmds = append(cmds, cmd)
				// Re-scan from the top so the highlight tracks the query live.
				m.jumpToMatch(m.findInput.Value(), 0, 1)
				return m, tea.Batch(cmds...)
			}
		}

		// Bucket search overlay
		if m.inBucketSearch {
			switch msg.String() {
			case "esc":
				m.inBucketSearch = false
				m.bucketSearch.Blur()
				m.bucketSearch.SetValue("")
				m.focus = focusBuckets
				// Restore full bucket list
				if len(m.allBucketRows) > 0 {
					m.bucketTable.SetRows(seqRows(m.allBucketRows))
					m.bucketTable.SetCursor(m.searchOrigin)
					m.syncListSelection()
				}
				return m, nil
			case "enter":
				// Select the first visible row
				rows := m.bucketTable.Rows()
				if len(rows) > 0 {
					name := rows[0][1]
					m.inBucketSearch = false
					m.bucketTable.SetRows(seqRows(m.allBucketRows))
					m.bucketSearch.Blur()
					m.bucketSearch.SetValue("")
					m.bucket = name
					m.region = rows[0][2]
					// Start fresh at the bucket root — clear any prefix left
					// over from a previously browsed bucket.
					m.prefix = ""
					m.prefixInput.SetValue("")
					// Region may still be loading; fall back to the cache.
					if m.region == regionPending {
						if cached, ok := m.bucketRegionCache[m.bucket]; ok {
							m.region = cached
						}
					}
					// Re-initialize client for the correct bucket region. If that
					// fails, surface it rather than silently keeping the
					// wrong-region client (whose calls would then fail/mislead).
					newClient, err := NewS3Client(m.client.ctx, m.awsCfg, m.region, m.endpointURL)
					if err != nil {
						slog.Warn("Could not create S3 client for bucket region", "region", m.region, "error", err.Error())
						m.statusMsg = fmt.Sprintf("Could not switch to region %s: %v", m.region, err)
					} else {
						m.client = newClient
					}
					m.state = stateObjectList
					m.focus = focusObjects
					cmds = append(cmds, m.loadObjects())
					return m, tea.Batch(cmds...)
				}
				// Keep an empty filter editable until the user cancels.
				return m, nil
			default:
				m.bucketSearch, cmd = m.bucketSearch.Update(msg)
				cmds = append(cmds, cmd)
				m.filterBucketRows()
				return m, tea.Batch(cmds...)
			}
		}

		// Bucket detail view
		if m.state == stateBucketDetail {
			// The JSON viewer (bucket policy / CORS) captures keys while open.
			if m.showBucketJSON {
				switch msg.String() {
				case "esc", "q":
					m.showBucketJSON = false
				case "y":
					m.copyBucketJSON()
				default:
					m.bucketJSONNote = ""
					m.bucketJSONViewport, cmd = m.bucketJSONViewport.Update(msg)
					cmds = append(cmds, cmd)
				}
				return m, tea.Batch(cmds...)
			}
			switch msg.String() {
			case "esc":
				m.state = stateBucketList
				m.focus = focusBuckets
				return m, nil
			case "tab":
				m.detailTabIdx = (m.detailTabIdx + 1) % 5
				return m, nil
			case "shift+tab":
				m.detailTabIdx = (m.detailTabIdx + 4) % 5
				return m, nil
			case "r":
				// Force-refetch this bucket's details, bypassing the cache.
				delete(m.bucketDetailsCache, m.detailBucket)
				m.selectedBucketDetails = nil
				return m, m.fetchBucketDetails(m.detailBucket)
			case "p":
				// View the full bucket policy as pretty-printed JSON.
				m.openBucketPolicyJSON()
				return m, nil
			case "c":
				// View the full CORS configuration as pretty-printed JSON.
				m.openBucketCORSJSON()
				return m, nil
			}
			return m, nil
		}

		// Prefix input handling
		if m.focus == focusPrefixInput {
			switch msg.String() {
			case "esc":
				m.focus = focusObjects
				m.prefixInput.Blur()
				return m, nil
			case "enter":
				m.focus = focusObjects
				m.prefixInput.Blur()
				m.prefix = m.prefixInput.Value()
				m.objectPathFallback = ""
				m.objectJumpTarget = ""
				if m.prefix != "" && !strings.HasSuffix(m.prefix, "/") && !m.flatMode {
					// Optimistically treat the path as a folder. If that
					// listing comes back empty it is retried as a full object
					// key — the parent folder is listed and the object
					// selected (see the objectsLoadedMsg handler). Flat mode
					// needs neither: its prefix is a free-form key filter.
					m.objectPathFallback = m.prefix
					m.prefix += "/"
					m.prefixInput.SetValue(m.prefix)
				}
				cmds = append(cmds, m.loadObjects())
				return m, tea.Batch(cmds...)
			default:
				m.prefixInput, cmd = m.prefixInput.Update(msg)
				cmds = append(cmds, cmd)
				return m, tea.Batch(cmds...)
			}
		}

		// Prevent actions against a stale selection while changing location.
		if (m.loading || m.err != nil) && msg.String() != "esc" && !(m.err != nil && msg.String() == "r") {
			return m, nil
		}
		// State-specific keys
		switch msg.String() {
		case "[", "]":
			if m.state == stateObjectList && m.selectedDetails != nil && (!m.shortScreen() || m.compactDetails) {
				if msg.String() == "[" {
					m.metaPage = max(0, m.metaPage-1)
				} else {
					m.metaPage = min(m.metaPage+1, m.metadataPageCount()-1)
				}
			}
			return m, nil
		case "ctrl+k":
			m.openCommands()
			return m, m.motion.Start(m.reduced())
		case "ctrl+l":
			m.cycleLayout()
			return m, nil
		case "*":
			if m.state == stateObjectList {
				m.toggleStar()
			}
			return m, nil
		case ">", ".":
			if t := m.activeTable(); t != nil {
				t.ScrollRight()
				return m, nil
			}

		case "<", ",":
			if t := m.activeTable(); t != nil {
				t.ScrollLeft()
				return m, nil
			}

		case "esc":
			if m.downloadError != "" && !m.downloading && !m.loading && m.err == nil {
				m.downloadError = ""
				return m, nil
			}
			m.objectPathFallback, m.objectJumpTarget = "", ""
			m.err = nil
			if m.state == stateObjectList {
				if m.prefix != "" {
					// Step up one folder (to the object's parent) rather than all
					// the way back to the bucket list, so siblings stay browsable.
					m.prefix = parentPrefix(m.prefix)
					m.prefixInput.SetValue(m.prefix)
					cmds = append(cmds, m.loadObjects())
				} else {
					m.state = stateBucketList
					m.focus = focusBuckets
					m.bucket = ""
					m.prefix = ""
					cmds = append(cmds, m.loadBuckets())
				}
			}

		case ":":
			// Type-ahead jump: open the prompt on either list. Typing moves the
			// highlight to the first row whose name contains the text.
			if (m.state == stateBucketList && m.focus == focusBuckets) ||
				(m.state == stateObjectList && m.focus == focusObjects) {
				m.startFind()
				return m, nil
			}

		case "/":
			if m.state == stateBucketList {
				m.searchOrigin = m.bucketTable.Cursor()
				m.inBucketSearch = true
				m.focus = focusBucketSearch
				// Save all rows for restore
				m.allBucketRows = m.bucketTable.Rows()
				m.bucketSearch.Focus()
				m.bucketSearch.CursorEnd()
				return m, nil
			} else if m.state == stateObjectList {
				m.focus = focusPrefixInput
				// Show the current path and put the cursor at its end so it's
				// ready to extend/edit rather than starting at column 0.
				m.prefixInput.SetValue(m.prefix)
				m.prefixInput.Focus()
				m.prefixInput.CursorEnd()
				return m, nil
			}

		case "d":
			if m.state == stateBucketList {
				row := m.bucketTable.SelectedRow()
				if len(row) > 0 {
					m.detailBucket = row[1]
					m.detailTabIdx = 0
					m.showBucketJSON = false
					m.state = stateBucketDetail
					// Trigger fetch if needed
					if m.selectedBucketDetails == nil || m.bucket != row[1] {
						m.bucket = row[1]
						if cmd := m.ensureBucketDetails(row[1]); cmd != nil {
							cmds = append(cmds, cmd)
						}
					}
					return m, tea.Batch(cmds...)
				}
			} else if m.state == stateObjectList && m.focus == focusObjects {
				m.compactDetails = m.shortScreen() && len(m.objectMaps) > 0
				// On-demand object metadata: fetch the selected file's extended
				// details (content-type, encryption, tags, ACL…) only when asked.
				// Gate on the cache for the *current* key (not m.selectedDetails,
				// which can lag the cursor after a sort) so "d" always fetches an
				// uncached object. Return so "d" isn't also forwarded to the table
				// (its keymap binds d to half-page-down).
				if key, ok := m.selectedObjectKey(); ok && (m.objectDetailsCache[key] == nil || m.objectDetailsCache[key].LoadError != "") && !m.detailsLoading {
					m.detailsErr = nil // clear any prior failure before retrying
					cmds = append(cmds, m.fetchObjectDetails(key))
				}
				return m, tea.Batch(cmds...)
			}

		case "f":
			if m.state == stateObjectList {
				m.flatMode = !m.flatMode
				if m.flatMode {
					m.statusMsg = "Flat mode: ON (showing all objects recursively)"
				} else {
					m.statusMsg = "Flat mode: OFF (hierarchical view)"
				}
				cmds = append(cmds, m.loadObjects())
			}

		case "v":
			if m.state == stateObjectList {
				m.showVersions = !m.showVersions
				if m.showVersions {
					m.statusMsg = "Versions badge: ON (display only — object version listing is not yet implemented)"
				} else {
					m.statusMsg = "Versions badge: OFF"
				}
			}

		case "R":
			if m.state == stateObjectList {
				m.sortAsc = !m.sortAsc
				m.sortObjects(m.objectMaps)
				m.updateObjectColumns()
				m.objectTable.SetRows(m.buildObjectRows())
				// The cursor stays put but the row under it changed; re-point the
				// details panel at whatever is now selected.
				m.syncSelectionDetails()
				return m, nil
			}

		case "s":
			if m.state == stateObjectList {
				m.sortCol = (m.sortCol + 1) % len(m.objectColFields())
				m.sortObjects(m.objectMaps)
				m.updateObjectColumns()
				m.objectTable.SetRows(m.buildObjectRows())
				// The cursor stays put but the row under it changed; re-point the
				// details panel at whatever is now selected.
				m.syncSelectionDetails()
				return m, nil
			}

		case "r":
			// Refresh current view
			if m.state == stateBucketList {
				// A refresh means "show me live state": drop the cached
				// bucket details along with the list.
				m.bucketDetailsCache = make(map[string]*BucketDetails)
				m.selectedBucketDetails = nil
				cmds = append(cmds, m.loadBuckets())
			} else if m.state == stateObjectList {
				cmds = append(cmds, m.loadObjects())
				m.refreshing = len(m.objectMaps) > 0
			}

		case "M":
			// Filter the loaded listing by last-modified. Client-side by
			// necessity: ListObjectsV2 has no date parameter and returns keys
			// in name order, so there is no server-side "recent objects".
			if m.state == stateObjectList {
				m.startModSince()
			}

		case "L":
			// Continue a listing the page window cut off.
			if m.state == stateObjectList && m.objectsNextToken != nil && !m.loading {
				cmds = append(cmds, m.loadMoreObjects(), m.startSpinner())
			}

		case "C":
			if m.state == stateObjectList && len(m.objectMaps) > 0 {
				if path, err := m.exportObjectsCSV(); err != nil {
					m.statusMsg = "CSV export failed: " + err.Error()
				} else {
					m.confirmation = "Exported " + path
				}
			}

		case "p":
			if m.state == stateObjectList && m.focus == focusObjects {
				if key, ok := m.selectedObjectKey(); ok {
					cmds = append(cmds, m.openPreview(key))
				}
			}

		case "o":
			// Console URL for the selection: object, or bucket (with the
			// current prefix) on the bucket list. Copy, and open in a
			// browser when the session is local.
			var url string
			switch {
			case m.state == stateObjectList && m.focus == focusObjects:
				if key, ok := m.selectedObjectKey(); ok {
					url = consolelink.S3ObjectURL(m.bucket, key, m.region)
				} else {
					url = consolelink.S3BucketURL(m.bucket, m.prefix, m.region)
				}
			case m.state == stateObjectList:
				url = consolelink.S3BucketURL(m.bucket, m.prefix, m.region)
			case m.state == stateBucketList || m.state == stateBucketDetail:
				if row := m.bucketTable.SelectedRow(); len(row) > 1 && row[1] != "" {
					url = consolelink.S3BucketURL(row[1], "", m.region)
				}
			}
			if url != "" {
				_ = clipboard.WriteAll(url)
				if consolelink.CanOpenBrowser() && consolelink.Open(url) == nil {
					m.confirmation = "Opened in browser · copied console URL"
				} else {
					m.confirmation = "Copied console URL"
				}
				return m, nil
			}

		case "y":
			if m.state == stateObjectList && m.focus == focusObjects {
				if key, ok := m.selectedObjectKey(); ok {
					uri := fmt.Sprintf("s3://%s/%s", m.bucket, key)
					arn := fmt.Sprintf("arn:aws:s3:::%s/%s", m.bucket, key)
					m.copyContent = uri + "\n" + arn
					if err := clipboard.WriteAll(uri); err != nil {
						m.statusMsg = ""
						m.copyMenuActive = true
					} else {
						m.confirmation = "Copied S3 URI"
					}
					return m, nil
				}
			}

		case "g":
			if m.state == stateObjectList && m.focus == focusObjects {
				if key, ok := m.selectedObjectKey(); ok {
					cmds = append(cmds, m.generatePresignCmd(key))
				}
			}

		case "D":
			if m.state == stateObjectList && m.focus == focusObjects {
				if key, ok := m.selectedObjectKey(); ok {
					return m, m.queueDownload(transfer{m.bucket, key, m.client})
				}
			}
		case "x":
			if m.state == stateObjectList && m.focus == focusObjects && m.allowDelete {
				if key, ok := m.selectedObjectKey(); ok {
					m.deleteKey = key
					m.confirmingDelete = true
					m.deleteConfirm.SetValue("")
					m.deleteConfirm.Focus()
					return m, nil
				}
			}

		case "enter":
			if m.state == stateBucketList {
				row := m.bucketTable.SelectedRow()
				if len(row) > 0 {
					m.bucket = row[1]
					m.region = row[2]
					// Start fresh at the bucket root — clear any prefix left
					// over from a previously browsed bucket.
					m.prefix = ""
					m.prefixInput.SetValue("")
					// Region may still be loading; fall back to the cache.
					if m.region == regionPending {
						if cached, ok := m.bucketRegionCache[m.bucket]; ok {
							m.region = cached
						}
					}

					// Re-initialize client for the correct bucket region. If that
					// fails, surface it rather than silently keeping the
					// wrong-region client (whose calls would then fail/mislead).
					newClient, err := NewS3Client(m.client.ctx, m.awsCfg, m.region, m.endpointURL)
					if err != nil {
						slog.Warn("Could not create S3 client for bucket region", "region", m.region, "error", err.Error())
						m.statusMsg = fmt.Sprintf("Could not switch to region %s: %v", m.region, err)
					} else {
						m.client = newClient
					}

					m.state = stateObjectList
					m.focus = focusObjects
					cmds = append(cmds, m.loadObjects())
				}
			} else if m.state == stateObjectList && m.focus == focusObjects {
				idx := m.objectTable.Cursor()
				if idx >= 0 && idx < len(m.objectMaps) {
					r := m.objectMaps[idx]
					name := r["name"]
					if r["type"] == "DIR" {
						if name == ".." {
							m.prefix = parentPrefix(m.prefix)
						} else {
							m.prefix += name
						}
						m.prefixInput.SetValue(m.prefix)
						cmds = append(cmds, m.loadObjects())
					} else if key, ok := m.selectedObjectKey(); ok {
						cmds = append(cmds, m.openPreview(key))
					}
				}
			}
		}

	// --- Message handlers ---

	case bucketsScannedMsg:
		m.loading = false
		if msg.err != nil {
			m.statusMsg = listBucketsErrorStatus(msg.err)
			break
		}
		target := m.returnBucket
		if target == "" {
			target = m.bucket
		}
		m.returnBucket = ""
		m.allBucketRows = nil
		pending := false
		for _, b := range msg.buckets {
			name, region, dateStr := bucketRow(b)
			// S3 reports each bucket's region in the listing itself, so the region
			// column is filled in immediately and correctly. Only buckets with no
			// region in the listing (a non-AWS S3-compatible endpoint) fall back to
			// the async per-bucket lookup.
			if region != regionPending {
				m.bucketRegionCache[name] = region
			} else {
				pending = true
			}
			m.allBucketRows = append(m.allBucketRows, table.Row{"", name, region, dateStr})
		}
		m.bucketTable.SetRows(seqRows(m.allBucketRows))
		if count := len(m.allBucketRows); count == 0 {
			m.statusMsg = "No accessible buckets found. Check IAM permissions."
		} else {
			for i, row := range m.allBucketRows {
				if row[1] == target {
					m.bucketTable.SetCursor(i)
					break
				}
			}
			m.syncListSelection()
			if !m.refreshing {
				m.queueTableReveal("buckets", 0)
			}

			if pending {
				cmds = append(cmds, m.fetchBucketRegions())
			}
		}

	case bucketRegionMsg:
		m.bucketRegionCache[msg.name] = msg.region
		rows := m.bucketTable.Rows()
		if msg.idx < len(rows) && rows[msg.idx][1] == msg.name {
			rows[msg.idx][2] = msg.region
			m.bucketTable.SetRows(seqRows(rows))
		}
		// Also update allBucketRows
		if msg.idx < len(m.allBucketRows) && m.allBucketRows[msg.idx][1] == msg.name {
			m.allBucketRows[msg.idx][2] = msg.region
		}

	case objectsLoadedMsg:
		m.loading = false
		m.err = nil
		m.objectsNextToken = msg.nextToken
		restore := m.positions[m.here()]
		if msg.appended || m.refreshing {
			restore = position{m.currentName(), m.objectTable.CursorLine()}
		}
		if msg.appended {
			// "Load more": extend the current view, keep the selection.
			prevRows := len(m.objectTable.Rows())
			m.objCount += msg.count
			m.totalSize += msg.size
			m.objectMapsAll = append(m.objectMapsAll, msg.maps...)
			m.applyObjectFilter()
			m.restoreSelection(restore)
			if len(m.objectTable.Rows()) > prevRows {
				m.queueTableReveal("objects", prevRows)
			}
			break
		}
		if m.refreshing {
			cmds = append(cmds, m.markChanges(msg.maps))
		}
		m.objCount = msg.count
		m.totalSize = msg.size
		m.objectMapsAll = msg.maps
		m.applyObjectFilter()
		m.restoreSelection(restore)
		if !m.refreshing && len(m.objectTable.Rows()) > 0 {
			m.queueTableReveal("objects", 0)
		}

		// A "/"-jump path without a trailing slash was loaded as a folder. An
		// empty result means it wasn't one — retry it as a full object key:
		// list the parent folder and select the entry there.
		if fallback := m.objectPathFallback; fallback != "" {
			m.objectPathFallback = ""
			if emptyObjectListing(m.objectMaps) {
				parent, target := "", fallback
				if i := strings.LastIndex(fallback, "/"); i >= 0 {
					parent, target = fallback[:i+1], fallback[i+1:]
				}
				m.prefix = parent
				m.prefixInput.SetValue(parent)
				m.objectJumpTarget = target
				return m, tea.Batch(append(cmds, m.loadObjects())...)
			}
		}
		if target := m.objectJumpTarget; target != "" {
			m.objectJumpTarget = ""
			if idx := objectRowIndex(m.objectMaps, target); idx >= 0 {
				m.restoreLine = nil
				m.objectTable.SetCursor(idx)
				m.confirmation = "Jumped to " + target
			} else {
				m.statusMsg = fmt.Sprintf("No object or folder named %q in %s", target, displayPrefix(m.prefix))
			}
		}

		// Point the details panel at whatever row the cursor lands on, serving
		// cached metadata if present. On-demand: nothing is fetched on load.
		m.syncSelectionDetails()

	case objectDetailsMsg:
		if msg.bucket != "" && msg.bucket != m.bucket {
			return m, nil
		}
		m.detailsLoading = false
		if msg.err == nil && msg.details != nil {
			m.objectDetailsCache[msg.key] = msg.details // serve revisits from cache
		}
		// Show the result only if the user is still on that object. Compare against
		// the live selection (re-derived from the cursor) rather than a stored key
		// so a sort or scroll between request and response doesn't drop the result.
		if cur, ok := m.selectedObjectKey(); ok && cur == msg.key {
			if msg.err != nil {
				// Surface the failure instead of silently reverting to the "press d"
				// prompt — otherwise a denied/timed-out HeadObject looks like "d did
				// nothing". The error isn't cached, so "d" retries it.
				m.detailsErr = msg.err
			} else {
				m.detailsErr = nil
				m.selectedDetails = msg.details
			}
		}

	case bucketDetailsMsg:
		if msg.err == nil && msg.details != nil {
			m.bucketDetailsCache[msg.bucket] = msg.details
		}
		if msg.bucket == m.bucket || msg.bucket == m.detailBucket {
			m.detailsLoading = false
			if msg.err == nil {
				m.selectedBucketDetails = msg.details
			}
		}

	case objectPreviewMsg:
		if msg.key == m.previewKey && (m.showPreview || m.showCSV) {
			m.pdfData = msg.pdf
			m.previewLoading = false
			m.previewErr = msg.err
			m.previewContent = msg.content
			m.previewTruncated = msg.truncated
			// The view was routed by name before the bytes arrived; content
			// that turns out to be unit-separated is a table whatever the key
			// is called.
			if msg.err == nil && !m.showCSV && looksUnitSeparated(msg.content) {
				m.showCSV = true
				m.showPreview = false
			}
			switch {
			case m.showCSV && msg.err == nil && m.initCSV(msg.content):
				// CSV parsed: the full-screen table is ready.
				m.queueTableReveal("csv", 0)
			case m.showCSV:
				// A .csv that doesn't parse as a table — fall back to raw text.
				m.showCSV = false
				m.showPreview = true
				m.initPreviewViewport(msg.content, msg.err)
			default:
				m.initPreviewViewport(msg.content, msg.err)
			}
		}

	case parquetPreviewMsg:
		if msg.key == m.previewKey {
			m.previewLoading = false
			m.previewErr = msg.err
			if msg.err == nil {
				m.initParquet(msg.header, msg.rows, msg.total)
				m.queueTableReveal("csv", 0)
			}
		}

	case archiveLoadedMsg:
		if msg.key == m.archiveKey && m.showArchive && msg.id == m.memberID {
			m.applyArchiveLoaded(msg)
		}

	case presignedURLMsg:
		if msg.err != nil {
			m.statusMsg = fmt.Sprintf("Presign error: %s", summarizeS3Error(msg.err))
		} else {
			m.presignedURL = msg.url
			m.showPresigned = true
		}

	case downloadTickMsg:
		if m.downloading && msg.progress == m.downloadState {
			cmds = append(cmds, downloadTickCmd(msg.progress))
		}
	case downloadDoneMsg:
		m.downloading = false
		m.downloadState = nil
		if msg.err != nil {
			m.downloadError = fmt.Sprintf("Download failed · %s · %s", filepath.Base(msg.key), summarizeS3Error(msg.err))
		} else {
			m.confirmation = "Downloaded " + msg.path
		}
		if len(m.downloadQueue) > 0 {
			next := m.downloadQueue[0]
			m.downloadQueue = m.downloadQueue[1:]
			cmds = append(cmds, m.startDownload(next))
		}
	case deleteObjectDoneMsg:
		if msg.err != nil {
			m.statusMsg = fmt.Sprintf("Delete error: %s", summarizeS3Error(msg.err))
		} else {
			m.confirmation = fmt.Sprintf("Deleted: %s", msg.key)
			cmds = append(cmds, m.loadObjects())
		}

	case errMsg:
		m.loading = false
		m.detailsLoading = false
		m.previewLoading = false
		// A failed load must not leave a "/"-jump fallback armed for a later,
		// unrelated listing.
		m.objectPathFallback = ""
		m.objectJumpTarget = ""
		if m.refreshing || m.appending {
			m.statusMsg = "Listing failed: " + summarizeS3Error(msg.err)
		} else {
			m.err = msg.err
		}
	}

	// Route table updates
	if m.finding {
		// Keep the jump prompt's cursor blinking; key messages were already
		// handled (and returned) by the find block above.
		m.findInput, cmd = m.findInput.Update(msg)
		cmds = append(cmds, cmd)
	} else if m.focus == focusPrefixInput {
		m.prefixInput, cmd = m.prefixInput.Update(msg)
		cmds = append(cmds, cmd)
	} else if m.inBucketSearch {
		m.bucketSearch, cmd = m.bucketSearch.Update(msg)
		cmds = append(cmds, cmd)
	} else if m.state == stateBucketList || m.state == stateBucketDetail {
		m.bucketTable, cmd = m.bucketTable.Update(msg)
		cmds = append(cmds, cmd)

		if m.state == stateBucketList {
			row := m.bucketTable.SelectedRow()
			if len(row) > 0 && m.bucket != row[1] {
				m.bucket = row[1]
				// On-demand: don't fetch the (~19-call) bucket summary while
				// scrolling. Serve it from the session cache if already fetched;
				// otherwise it loads when the user opens the detail view with "d".
				m.selectedBucketDetails = m.bucketDetailsCache[row[1]]
			}
		}
	} else if m.state == stateObjectList {
		prevRow := m.objectTable.Cursor()
		m.objectTable, cmd = m.objectTable.Update(msg)
		cmds = append(cmds, cmd)

		if m.focus == focusObjects && prevRow != m.objectTable.Cursor() {
			// On-demand: don't fetch metadata while scrolling. Serve it from the
			// cache if this key was fetched before; otherwise leave it for the user
			// to request with "d".
			m.syncSelectionDetails()
		}
	}

	if m.isWaiting() && !spinnerTickScheduled {
		cmds = append(cmds, m.startSpinner())
	}

	return m, tea.Batch(cmds...)
}

// PageTitle names the current screen for the terminal window/tab title, so
// every page has a unique, shareable name (see ui.WithWindowTitle).
func (m *Model) PageTitle() string {
	switch m.state {
	case stateObjectList:
		title := "S3 Browser › " + m.bucket
		if m.prefix != "" {
			title += "/" + m.prefix
		}
		return title
	case stateBucketDetail:
		return "S3 Browser › " + m.detailBucket + " › Bucket detail"
	default:
		return "S3 Browser › Buckets"
	}
}

// ---------------------------------------------------------------------------
// View
// ---------------------------------------------------------------------------

func (m *Model) viewString() string {
	if m.width == 0 {
		return "Initializing…"
	}
	if m.visual.active && m.showPreview {
		return m.debug.Overlay(m.visualView(), m.width, m.height)
	}

	// Bucket detail full-screen view (with the JSON viewer overlaid when open).
	if m.state == stateBucketDetail {
		view := m.bucketDetailView()
		if m.showBucketJSON {
			view = m.bucketJSONView()
		}
		out := m.pinStatusBar(view, m.renderStatusBar())
		return m.debug.Overlay(out, m.width, m.height)
	}

	// Full-screen CSV table view: a CSV can be very wide and very tall, so it
	// gets the whole window rather than a narrow overlay.
	if m.showCSV {
		out := ui.AppStyle().Render(m.csvView())
		if m.previewFromArchive && m.notice != "" {
			out = ui.Overlay(out, ansi.Truncate(m.notice, max(1, m.width-4), "…"), 2, 0)
		}
		return m.debug.Overlay(out, m.width, m.height)
	}

	// Full-screen archive member browser.
	if m.showArchive {
		out := ui.ClipToSize(ui.AppStyle().Render(m.archiveView()), m.width, m.height)
		return m.debug.Overlay(out, m.width, m.height)
	}

	var content string
	header := m.headerView()

	if m.err != nil {
		maxErrW := m.width - 20
		if maxErrW < 40 {
			maxErrW = 40
		}
		errBox := lipgloss.NewStyle().
			BorderStyle(lipgloss.RoundedBorder()).
			BorderForeground(lipgloss.Color(ui.ColorError())).
			Foreground(lipgloss.Color(ui.ColorText())).
			Padding(1, 2).
			Width(maxErrW + 2).
			Align(lipgloss.Center).
			Render(fmt.Sprintf("Failed to access bucket: %s\n\n%s\n\nPress [r] to retry or [Esc] to go back.", m.bucket, ui.ErrorStyle().Render(m.err.Error())))

		content = lipgloss.Place(m.width-4, m.height-10, lipgloss.Center, lipgloss.Center, errBox)
	} else {
		if m.state == stateBucketList {
			content = m.bucketListView()
		} else {
			content = m.objectListView()
		}
	}

	// Overlays. (The settings console is composited over the final frame
	// below, so the live app stays visible around it.)
	if m.showHelp {
		content = lipgloss.Place(m.width-4, max(8, m.height-8), lipgloss.Center, lipgloss.Center, m.helpView())
	} else if m.showAbout {
		about := ui.AboutView("About — S3 Browser", s3AboutText, ui.AboutWidth(m.width))
		content = lipgloss.Place(m.width-4, max(8, m.height-8), lipgloss.Center, lipgloss.Center, about)
	} else if m.showPreview {
		panel := m.previewView()
		if m.previewFromArchive && m.width >= 125 {
			panel = lipgloss.JoinHorizontal(lipgloss.Top, m.memberRail(max(5, m.height-9)), panel)
		}
		content = lipgloss.Place(m.width-4, max(8, m.height-8), lipgloss.Center, lipgloss.Center, panel)
	} else if m.copyMenuActive {
		content = lipgloss.Place(m.width-4, max(8, m.height-8), lipgloss.Center, lipgloss.Center, m.copyMenuView())
	} else if m.showPresigned {
		content = lipgloss.Place(m.width-4, max(8, m.height-8), lipgloss.Center, lipgloss.Center, m.presignedURLView())
	} else if m.confirmingDelete {
		content = lipgloss.Place(m.width-4, max(8, m.height-8), lipgloss.Center, lipgloss.Center, m.deleteConfirmView())
	}

	body := content
	if m.layout != "focus" {
		body = lipgloss.JoinVertical(lipgloss.Left, header, m.rail(), "", content)
	}
	out := m.pinStatusBar(body, m.renderStatusBar())
	if m.showSettings {
		// HUD-style: float the fixed-size console over the live app.
		out = ui.OverlayCenter(out, m.settings.View(), m.width, m.height)
		if m.width > 0 && m.height > 0 {
			out = ui.ClipToSize(out, m.width, m.height)
		}
	}
	if m.debug.Visible() {
		// Float the debug pane over the live app, above any other overlay.
		out = m.debug.Overlay(out, m.width, m.height)
		if m.width > 0 && m.height > 0 {
			out = ui.ClipToSize(out, m.width, m.height)
		}
	}
	return m.decorate(out)
}

// ---------------------------------------------------------------------------
// Sub-views
// ---------------------------------------------------------------------------

// headerView renders the S3 title line with its region badge.
func (m *Model) headerView() string {
	headerText := "S3 TUI " + Version
	if info := authDisplayInfo(m.awsCfg); info != "" {
		headerText += "   " + info
	}
	if m.region == "" && m.state == stateBucketList {
		headerText += "   Regions: all"
	}
	if m.flatMode {
		headerText += "   [FLAT]"
	}
	if m.showVersions {
		headerText += "   [VERSIONS:ON]"
	}
	header := ui.HeaderStyle().Render(headerText)
	// A pinned region gets a distinctive badge (joined after the styled header
	// so its colors don't bleed into the rest of the title).
	if badge := ui.RegionBadge([]string{m.region}, false); badge != "" {
		header = lipgloss.JoinHorizontal(lipgloss.Top, header, " ", badge)
	}
	return header
}

// s3DetailsHeight is the inner height of the fixed details panels under the
// bucket and object tables; each panel is two rows taller with its border.
const s3DetailsHeight = 10

// bodyHeight is the number of rows the current screen's content can use:
// the terminal height minus the top margin, the header and rail (with the
// blank row under them), and the blank row plus status bar pinned at the
// bottom (see pinStatusBar). Measured from the rendered header, not assumed.
func (m *Model) bodyHeight() int {
	const topMargin, rail, blank, gap, status = 1, 1, 1, 1, 1
	if m.layout == "focus" {
		return m.height - topMargin - gap - status
	}
	return m.height - topMargin - lipgloss.Height(m.headerView()) - rail - blank - gap - status
}

// Reserve room for the list before allocating twelve rows to details.
func (m *Model) shortScreen() bool {
	return m.layout == "focus" || m.layout == "compact" || (m.height > 0 && m.height < 30)
}

// layoutTables sizes the bucket and object tables so their screens fill the
// terminal exactly, with the status bar on the last row. It re-measures the
// optional lines (the modified-since filter, the "more objects" note) so
// toggling them never pushes the details panels off screen, and only resizes
// a table when its height actually changes.
func (m *Model) layoutTables() {
	if m.height <= 0 {
		return
	}
	avail := m.bodyHeight()
	const panelBorder = 2 // a table panel's top and bottom border rows
	detailsPanel := s3DetailsHeight + panelBorder
	if m.shortScreen() {
		detailsPanel = 0
	}

	// Bucket list: the table panel, then the details panel.
	if h := max(3, avail-panelBorder-detailsPanel); h != m.bucketTableH {
		m.bucketTableH = h
		m.bucketTable.SetHeight(h)
	}

	// A single location row doubles as the path editor.
	chrome := 2 + panelBorder
	if detailsPanel > 0 && !m.wide() {
		chrome += 1 + detailsPanel
	}
	if m.modSinceLine() != "" {
		chrome++
	}
	if m.objectsNextToken != nil {
		chrome++
	}
	if h := max(3, avail-chrome); h != m.objectTableH {
		m.objectTableH = h
		m.objectTable.SetHeight(h)
	}
}

// pinStatusBar lays out a full screen: body at the top and the status bar on
// the terminal's last row, with the blank rows in between, so a short screen
// never leaves unused rows under the status bar. Heights are measured, not
// assumed; a body too tall for the screen loses its bottom rows rather than
// pushing the status bar off. The result is clipped to the terminal size.
func (m *Model) pinStatusBar(body, status string) string {
	// The app margin: one row on top and two columns each side. No bottom
	// margin, so the status bar sits on the last row.
	app := ui.AppStyle().MarginBottom(0)
	innerH := m.height - app.GetMarginTop()
	statusH := lipgloss.Height(status)
	if m.height > 0 {
		if maxBody := innerH - statusH - 1; maxBody > 0 && lipgloss.Height(body) > maxBody {
			body = strings.Join(strings.Split(body, "\n")[:maxBody], "\n")
		}
	}
	gap := 1 // one blank row between the body and the status bar, at least
	if m.height > 0 {
		gap = max(gap, innerH-lipgloss.Height(body)-statusH)
	}
	out := app.Render(body + strings.Repeat("\n", gap+1) + status)
	if m.width > 0 && m.height > 0 {
		out = ui.ClipToSize(out, m.width, m.height)
	}
	return out
}

func (m *Model) renderStatusBar() string {
	barWidth := max(12, m.width-4)

	var left string

	switch m.state {
	case stateBucketDetail:
		tabNames := []string{"Overview", "Access & Security", "Data Protection", "Operational", "Tags"}
		left = fmt.Sprintf("Bucket: %s  |  %s", m.detailBucket, tabNames[m.detailTabIdx])
	case stateBucketList:
		switch {
		case m.statusMsg != "":
			left = m.statusMsg
		default:
			left = fmt.Sprintf("Buckets: %d", len(m.allBucketRows))
		}
	case stateObjectList:
		if m.statusMsg != "" {
			left = m.statusMsg
		} else {
			left = fmt.Sprintf("%d/%d", min(len(m.objectMaps), m.objectTable.Cursor()+1), len(m.objectMaps))
		}
	default:
		left = m.statusMsg
	}

	if s := m.listStatus(); s != "" {
		left = s
	} else if m.downloading {
		left = m.transferStatus(barWidth*2/3 - 4)
	} else if m.downloadError != "" {
		left = ui.ErrorStyle().Render("Esc dismiss · " + m.downloadError)
	}
	return ui.StatusBar(barWidth, left, m.statusHints())
}

// statusHints returns only the shortcuts that are usable right now, given the
// open overlay, current state and focus. Hints are ordered most-important
// first; the bar elides from the tail when the terminal is narrow, always
// keeping the final hint visible.
func (m *Model) statusHints() []ui.KeyHint {
	// Overlays and inputs capture the keyboard, so only their keys are shown.
	switch {
	case m.palette != nil:
		return []ui.KeyHint{ui.H("↑/↓", "select"), ui.H("Enter", "run"), ui.H("Esc", "close")}
	case m.err != nil && !m.showHelp && !m.showAbout:
		return []ui.KeyHint{ui.H("r", "retry"), ui.H("Esc", "back"), ui.H("?", "help")}
	case m.loading && !m.showHelp && !m.showAbout:
		return []ui.KeyHint{ui.H("Esc", "back"), ui.H("q", "quit")}
	case m.compactDetails:
		return []ui.KeyHint{ui.H("d", "details"), ui.H("Esc", "back")}
	case m.showBucketJSON:
		return []ui.KeyHint{ui.H("↑/↓", "scroll"), ui.H("PgUp/PgDn", "page"), ui.H("y", "copy"), ui.H("Esc", "back")}
	case m.confirmingDelete:
		return []ui.KeyHint{ui.H("type 'delete'", ""), ui.H("Enter", "confirm"), ui.H("Esc", "cancel")}
	case m.showPresigned:
		return []ui.KeyHint{ui.H("Esc", "close")}
	case m.copyMenuActive:
		return []ui.KeyHint{ui.H("y/Esc", "close")}
	case m.showHelp:
		return []ui.KeyHint{ui.H("?/Esc", "close help")}
	case m.showAbout:
		return []ui.KeyHint{ui.H("i/Esc", "close about")}
	case m.showPreview && (m.previewSearching || m.previewGrepActive):
		return []ui.KeyHint{ui.H("Enter", "apply"), ui.H("Esc", "cancel")}
	case m.showPreview && len(m.pdfData) > 0:
		return []ui.KeyHint{ui.H("v", "visual"), ui.H("o", "open PDF"), ui.H("D", "save"), ui.H("Esc", "back")}
	case m.showPreview && m.previewFromArchive:
		return []ui.KeyHint{ui.H("[ ]", "files"), ui.H("D", "save"), ui.H("Esc", "back")}
	case m.showPreview:
		return []ui.KeyHint{ui.H("↑/↓", "scroll"), ui.H("PgUp/PgDn", "page"), ui.H("Esc", "close")}
	case m.finding:
		return []ui.KeyHint{ui.H("type", "to jump"), ui.H("↑/↓", "next/prev"), ui.H("Enter", "keep"), ui.H("Esc", "cancel")}
	case m.inBucketSearch:
		return []ui.KeyHint{ui.H("type", "to filter"), ui.H("Enter", "open first match"), ui.H("Esc", "cancel")}
	case m.focus == focusPrefixInput:
		return []ui.KeyHint{ui.H("Enter", "go to prefix"), ui.H("Esc", "cancel")}
	}

	switch m.state {
	case stateBucketDetail:
		return []ui.KeyHint{
			ui.H("Tab/Shift+Tab", "switch tab"),
			ui.H("p", "policy JSON"),
			ui.H("c", "CORS JSON"),
			ui.H("r", "refresh"),
			ui.H("Esc", "back"),
			ui.H("q", "quit"),
		}
	case stateBucketList:
		hints := []ui.KeyHint{
			ui.H("↑/↓", "navigate"), ui.H("^K", "commands"),
			ui.H("Enter", "open bucket"),
			ui.H("d", "details"),
			ui.H("o", "console"),
			ui.H("/", "search"),
			ui.H(":", "jump"),
		}
		hints = append(hints, colScrollHints(&m.bucketTable)...)
		return append(hints, ui.H("r", "refresh"), ui.H("S", "theme"), ui.H("~", "debug"), ui.H("i", "about"), ui.H("q", "quit"), ui.H("?", "help"))
	case stateObjectList:
		hints := []ui.KeyHint{
			ui.H("↑/↓", "navigate"), ui.H("^K", "commands"),
			ui.H("Enter", "open"),
			ui.H("p", "preview"),
			ui.H("d", "details"),
		}
		hints = append(hints, colScrollHints(&m.objectTable)...)
		hints = append(hints,
			ui.H("/", "prefix"),
			ui.H(":", "jump"),
			ui.H("D", "download"),
		)
		if m.allowDelete {
			hints = append(hints, ui.H("x", "delete"))
		}
		modHint := "modified since"
		if !m.modSince.IsZero() {
			modHint = "since " + m.modSinceLabel
		}
		hints = append(hints, ui.H("M", modHint))
		if m.objectsNextToken != nil {
			hints = append(hints, ui.H("L", "load more"))
		}
		hints = append(hints,
			ui.H("y", "copy URI"),
			ui.H("o", "console"),
			ui.H("g", "presign"),
			ui.H("s", "sort"),
			ui.H("C", "csv"),
			ui.H("f", "flat"),
			ui.H("r", "refresh"),
			ui.H("Esc", "back"),
		)
		return append(hints, ui.H("~", "debug"), ui.H("i", "about"), ui.H("?", "help"))
	}
	return []ui.KeyHint{ui.H("q", "quit")}
}

// colScrollHints advertises horizontal column scrolling only when the table
// actually has columns hidden off-screen.
func colScrollHints(t *table.Model) []ui.KeyHint {
	if l, r := t.ColScrollInfo(); l+r > 0 {
		return []ui.KeyHint{ui.H("</>", fmt.Sprintf("cols (%d more)", l+r))}
	}
	return nil
}

func (m *Model) bucketListView() string {
	tableTitle := ui.Icon("s3") + fmt.Sprintf("Buckets (%d)", len(m.bucketTable.Rows()))
	tableSection := m.renderTablePanel("buckets", &m.bucketTable, m.focus == focusBuckets, tableTitle)
	if len(m.bucketTable.Rows()) == 0 {
		if m.loading {
			panelW := min(max(8, m.width-4), m.tableViewWidth()+4)
			bodyH := max(3, lipgloss.Height(m.bucketTable.View()))
			tableSection = m.loadingTablePanel(ui.Icon("s3")+"Buckets", "Listing buckets…", panelW, bodyH, m.focus == focusBuckets, []int{3, 28, 14, 18})
		} else {
			body := ui.MutedStyle().Render("No buckets found · r refresh")
			if m.inBucketSearch {
				body = ui.MutedStyle().Render("No matching buckets · edit filter or Esc to clear")
			}
			tableSection = ui.TablePanelStyle(m.focus == focusBuckets).Render(body)
		}
	}

	if m.shortScreen() || len(m.bucketTable.Rows()) == 0 {
		return tableSection
	}
	const detailsHeight = s3DetailsHeight
	detailsWidth := max(20, m.width-6)

	title := "BUCKET DETAILS"
	metaText := ui.MutedStyle().Render("Select a bucket to view details.")
	if len(m.bucketTable.SelectedRow()) > 0 {
		row := m.bucketTable.SelectedRow()
		name := row[1]
		region := row[2]
		date := row[3]
		title = fmt.Sprintf("BUCKET DETAILS: %s  [d] Full detail view", name)

		metaText = ui.MutedStyle().Render("Press d for full details (versioning, encryption, lifecycle, policy…)")
		if m.detailsLoading {
			metaText = m.loadingLine("Loading bucket details…")
		}
		if !m.detailsLoading && m.selectedBucketDetails != nil {
			tagStr := ""
			if len(m.selectedBucketDetails.Tags) > 0 {
				for k, v := range m.selectedBucketDetails.Tags {
					tagStr += fmt.Sprintf("[%s: %s] ", k, v)
				}
			} else {
				tagStr = "None"
			}

			metaText = lipgloss.JoinHorizontal(lipgloss.Top,
				lipgloss.JoinVertical(lipgloss.Left,
					fmt.Sprintf("Region:      %s", region),
					fmt.Sprintf("Created:     %s", date),
					fmt.Sprintf("Versioning:  %s", m.selectedBucketDetails.Versioning),
					fmt.Sprintf("Encryption:  %s", m.selectedBucketDetails.Encryption),
					fmt.Sprintf("Replication: %s", m.selectedBucketDetails.Replication),
					fmt.Sprintf("Logging:     %s", m.selectedBucketDetails.Logging),
				),
				"    ",
				lipgloss.JoinVertical(lipgloss.Left,
					fmt.Sprintf("Policy:      %s", m.selectedBucketDetails.Policy),
					fmt.Sprintf("Lifecycle:   %d rules", m.selectedBucketDetails.LifecycleRules),
					fmt.Sprintf("PAB:         %s", m.selectedBucketDetails.PublicAccessBlock),
					fmt.Sprintf("CORS:        %s", m.selectedBucketDetails.CORS),
					fmt.Sprintf("Website:     %s", m.selectedBucketDetails.Website),
					fmt.Sprintf("Tags:        %s", tagStr),
				),
				"    ",
				lipgloss.JoinVertical(lipgloss.Left,
					fmt.Sprintf("Acceleration: %s", m.selectedBucketDetails.Acceleration),
					fmt.Sprintf("ObjectLock:   %s", m.selectedBucketDetails.ObjectLock),
					fmt.Sprintf("ACL:          %s", m.selectedBucketDetails.ACLSummary),
					fmt.Sprintf("Ownership:    %s", m.selectedBucketDetails.OwnershipControls),
				),
			)
		}
	}

	detailsPanel := ui.FixedPanelStyle(detailsWidth, detailsHeight).
		Render(lipgloss.JoinVertical(lipgloss.Left,
			ui.PanelTitleStyle().Render(title),
			"",
			metaText,
		))

	return lipgloss.JoinVertical(lipgloss.Left,
		tableSection,
		detailsPanel,
	)
}

// modSinceLine renders the modified-since prompt or the active filter. The
// active form always reports what it filtered (the loaded rows) rather than a
// bare count, so a narrow result never reads as "this is all the bucket has".
func (m *Model) modSinceLine() string {
	accent := lipgloss.NewStyle().Foreground(lipgloss.Color(ui.ColorAccent())).Bold(true)

	if m.modSinceActive {
		line := accent.Render("Modified since: ") + m.modSinceInput.View()
		if m.modSinceErr != "" {
			line += "  " + lipgloss.NewStyle().Foreground(lipgloss.Color(ui.ColorWarning())).Render(m.modSinceErr)
		}
		return line
	}
	if m.modSince.IsZero() {
		return ""
	}
	return accent.Render("Modified since: ") +
		lipgloss.NewStyle().Foreground(lipgloss.Color(ui.ColorAccent())).Render(m.modSinceLabel) +
		ui.MutedStyle().Render(fmt.Sprintf("  (%d of %d loaded · M edits · client-side, of what L has loaded)",
			countObjectRows(m.objectMaps), countObjectRows(m.objectMapsAll)))
}

func (m *Model) objectListView() string {
	sizeStr := formatSize(m.totalSize)

	headerRight := ui.MutedStyle().Render(
		fmt.Sprintf("%d files · %s", m.objCount, sizeStr))

	if m.objectsNextToken != nil {
		headerRight = ui.MutedStyle().Render(fmt.Sprintf("%d files loaded · %s", m.objCount, sizeStr))
	}
	if m.loading && !m.appending && !m.refreshing {
		headerRight = ""
	}
	// Breadcrumb of the current location: bucket plus prefix components,
	// left-truncated so the trailing components stay visible.
	crumbW := max(16, m.tableViewWidth()-lipgloss.Width(headerRight)-7)
	bucketHeader := lipgloss.JoinHorizontal(lipgloss.Top,
		ui.BadgeStyle().Render(breadcrumb(m.bucket, m.prefix, crumbW)),
		"   ",
		headerRight,
	)

	if m.isStarred() {
		bucketHeader = ui.BadgeStyle().Render("★") + bucketHeader
	}
	if m.focus == focusPrefixInput {
		bucketHeader = ui.BoldStyle().Render("Path  ") + m.prefixInput.View()
	}
	if line := m.modSinceLine(); line != "" {
		bucketHeader += "\n" + ansi.Truncate(line, max(10, m.width-4), "…")
	}
	tableSection := m.renderTablePanel("objects", &m.objectTable, m.focus == focusObjects, ui.Icon("folder")+"Objects")
	if len(m.objectMaps) == 0 {
		if m.loading {
			panelW := min(max(8, m.width-4), m.objectWidth()+4)
			bodyH := max(3, lipgloss.Height(m.objectTable.View()))
			tableSection = m.loadingTablePanel(ui.Icon("folder")+"Objects", "Listing objects…", panelW, bodyH, m.focus == focusObjects, []int{3, 28, 10, 18, 10})
		} else {
			body := ui.MutedStyle().Render("Empty prefix · / edit path · Esc go back")
			if !m.modSince.IsZero() {
				body = ui.MutedStyle().Render("No matching files loaded · M edit filter")
			}
			tableSection = ui.TablePanelStyle(m.focus == focusObjects).Render(body)
		}
	}
	if m.objectsNextToken != nil {
		note := "More objects available · press L"
		if !m.modSince.IsZero() {
			// The filter only sees what has been listed, and S3 lists by key
			// name, not by date — so unlisted pages can hold newer objects
			// than anything on screen. Say it here rather than let the filter
			// imply the bucket has nothing newer.
			note = "More objects available · press L — unlisted pages may hold newer objects"
		}
		tableSection = lipgloss.JoinVertical(lipgloss.Left,
			tableSection,
			ui.MutedStyle().Render(note),
		)
	}

	listing := lipgloss.JoinVertical(lipgloss.Left, bucketHeader, "", tableSection)
	if len(m.objectMaps) == 0 || (m.shortScreen() && !m.compactDetails) {
		return listing
	}

	const detailsHeight = s3DetailsHeight
	boxWidth := m.detailWidth()

	detailsContent := ui.MutedStyle().Render("Select an object to view details.")
	metaTitle := "TAGS & METADATA"
	metaText := ""
	idx := m.objectTable.Cursor()
	if idx >= 0 && idx < len(m.objectMaps) {
		r := m.objectMaps[idx]
		name := r["name"]
		size := r["size"]
		date := r["last_modified"] + relativeAge(r["last_modified_iso"], time.Now())
		class := r["storage_class"]
		etag := r["etag"]

		isDir := r["type"] == "DIR"

		detailsContent = fmt.Sprintf("Key: %s%s\nSize: %s\nLast Modified: %s\nStorage Class: %s\nETag: %s",
			m.prefix, name, size, date, class, etag)

		if isDir {
			detailsContent = "Folder  " + m.prefix + name + "\n\nEnter  Open folder    Esc  Parent"
			metaText = "Select a file to inspect its tags and metadata."
		} else {
			if m.detailsLoading {
				metaText = m.loadingLine("Loading object metadata…")
			} else if m.detailsErr != nil {
				metaText = ui.ErrorStyle().Render("Metadata unavailable: "+m.detailsErr.Error()) +
					"\n" + ui.MutedStyle().Render("Press d to retry.")
			} else if m.selectedDetails == nil {
				metaText = ui.MutedStyle().Render("Press d to load metadata (content-type, encryption, tags, ACL…)")
			} else {
				metaTitle, metaText = m.metadataPage(boxWidth - 2)
			}
		}
	}

	detailsBox := ui.FixedPanelStyle(boxWidth, detailsHeight).
		Render(lipgloss.JoinVertical(lipgloss.Left,
			ui.PanelTitleStyle().Render(m.selectionTitle()),
			"",
			detailsContent,
		))

	metadataBox := ui.FixedPanelStyle(boxWidth, detailsHeight).
		Render(lipgloss.JoinVertical(lipgloss.Left,
			ui.PanelTitleStyle().Render(metaTitle),
			"",
			metaText,
		))

	if m.wide() {
		inspector := lipgloss.JoinVertical(lipgloss.Left, detailsBox, metadataBox)
		return lipgloss.JoinVertical(lipgloss.Left, bucketHeader, "", lipgloss.JoinHorizontal(lipgloss.Top, tableSection, "  ", inspector))
	}
	detailsPanel := lipgloss.JoinHorizontal(lipgloss.Top, detailsBox, "  ", metadataBox)

	if m.compactDetails {
		return lipgloss.JoinVertical(lipgloss.Left, bucketHeader, "", detailsPanel)
	}
	return lipgloss.JoinVertical(lipgloss.Left, listing, "", detailsPanel)
}

// bucketDetailView renders the full-screen bucket detail view (viewString
// pins the status bar under it).
func (m *Model) bucketDetailView() string {
	bucket := m.detailBucket

	// Tab bar
	tabNames := []string{"Overview", "Access & Security", "Data Protection", "Operational", "Tags"}
	var tabs []string
	for i, name := range tabNames {
		if i == m.detailTabIdx {
			tabs = append(tabs, ui.BoldStyle().Underline(true).Render(fmt.Sprintf("[ %s ]", name)))
		} else {
			tabs = append(tabs, ui.MutedStyle().Render(fmt.Sprintf("  %s  ", name)))
		}
	}
	tabBar := lipgloss.JoinHorizontal(lipgloss.Top, tabs...)

	title := ui.PanelTitleStyle().Render(fmt.Sprintf("BUCKET DETAIL: %s", bucket))

	var body string
	if m.detailsLoading || m.selectedBucketDetails == nil {
		body = m.loadingLine("Loading bucket details…")
	} else {
		d := m.selectedBucketDetails
		orDash := func(s string) string {
			if s == "" {
				return "—"
			}
			return s
		}
		switch m.detailTabIdx {
		case 0: // Overview
			body = lipgloss.JoinVertical(lipgloss.Left,
				ui.BoldStyle().Render("Name:        ")+orDash(bucket),
				ui.BoldStyle().Render("ARN:         ")+"arn:aws:s3:::"+bucket,
				ui.BoldStyle().Render("Region:      ")+orDash(m.region),
				ui.BoldStyle().Render("Versioning:  ")+orDash(d.Versioning),
				ui.BoldStyle().Render("Encryption:  ")+orDash(d.Encryption),
				ui.BoldStyle().Render("Lifecycle:   ")+fmt.Sprintf("%d rules", d.LifecycleRules),
			)
		case 1: // Access & Security
			policyTrunc := d.Policy
			if len(policyTrunc) > 80 {
				policyTrunc = policyTrunc[:80] + "…"
			}
			body = lipgloss.JoinVertical(lipgloss.Left,
				ui.BoldStyle().Render("Public Access Block: ")+orDash(d.PublicAccessBlock),
				ui.BoldStyle().Render("ACL:                 ")+orDash(d.ACLSummary),
				ui.BoldStyle().Render("Ownership Controls:  ")+orDash(d.OwnershipControls),
				ui.BoldStyle().Render("Policy:              ")+orDash(policyTrunc),
				ui.BoldStyle().Render("Policy Status:       ")+orDash(d.PolicyStatus),
				"",
				ui.MutedStyle().Render("[p] view full bucket policy as JSON"),
			)
		case 2: // Data Protection
			body = lipgloss.JoinVertical(lipgloss.Left,
				ui.BoldStyle().Render("Versioning:   ")+orDash(d.Versioning),
				ui.BoldStyle().Render("Encryption:   ")+orDash(d.Encryption),
				ui.BoldStyle().Render("Object Lock:  ")+orDash(d.ObjectLock),
				ui.BoldStyle().Render("Replication:  ")+orDash(d.Replication),
			)
		case 3: // Operational
			body = lipgloss.JoinVertical(lipgloss.Left,
				ui.BoldStyle().Render("Logging:              ")+orDash(d.Logging),
				ui.BoldStyle().Render("CORS:                 ")+orDash(d.CORS),
				ui.BoldStyle().Render("Website:              ")+orDash(d.Website),
				ui.BoldStyle().Render("Notifications:        ")+orDash(d.Notifications),
				ui.BoldStyle().Render("Request Payment:      ")+orDash(d.RequestPayment),
				ui.BoldStyle().Render("Transfer Accel.:      ")+orDash(d.Acceleration),
				ui.BoldStyle().Render("Intelligent Tiering:  ")+orDash(d.IntelligentTiering),
				ui.BoldStyle().Render("Multipart Uploads:    ")+fmt.Sprintf("%d in-progress", d.MultipartUploads),
				"",
				ui.MutedStyle().Render("[c] view full CORS configuration as JSON"),
			)
		case 4: // Tags
			if len(d.Tags) == 0 {
				body = "None"
			} else {
				var lines []string
				for k, v := range d.Tags {
					lines = append(lines, fmt.Sprintf("  %s = %s", k, v))
				}
				sort.Strings(lines)
				body = strings.Join(lines, "\n")
			}
		}
	}

	width, height := m.bucketDetailPanelSize()

	// Flag a partial load so the defaults below aren't mistaken for fact.
	parts := []string{title, "", tabBar, strings.Repeat("─", min(width-6, 60)), ""}
	if d := m.selectedBucketDetails; d != nil && d.LoadError != "" {
		parts = append(parts,
			ui.ErrorStyle().Render("⚠ Some settings could not be read: "+d.LoadError+" — press r to retry"),
			"")
	}
	parts = append(parts, body)

	return lipgloss.JoinVertical(lipgloss.Left,
		ui.HeaderStyle().Render("S3 TUI"),
		ui.FeatherRail(max(12, m.width-4)),
		"",
		lipgloss.NewStyle().
			Width(width).
			Height(height+2).
			MaxWidth(width+2).
			MaxHeight(height+2).
			BorderStyle(lipgloss.RoundedBorder()).
			BorderForeground(lipgloss.Color(ui.ColorBorder())).
			Foreground(lipgloss.Color(ui.ColorText())).
			Padding(1, 2).
			Render(lipgloss.JoinVertical(lipgloss.Left, parts...)),
	)
}

func (m *Model) copyMenuView() string {
	width := min(80, max(40, m.width-12))
	content := lipgloss.JoinVertical(lipgloss.Left,
		ui.BoldStyle().Render("Clipboard unavailable · select text to copy"),
		"",
		m.copyContent,
		"",
		ui.MutedStyle().Render("[Esc] Close"),
	)
	return ui.ModalStyle(width, 8).Render(content)
}

func (m *Model) presignedURLView() string {
	width := min(100, max(40, m.width-12))
	content := lipgloss.JoinVertical(lipgloss.Left,
		ui.BoldStyle().Render("PRESIGNED URL (1 hour)"),
		"",
		m.presignedURL,
		"",
		ui.MutedStyle().Render("[Esc] Close"),
	)
	return ui.ModalStyle(width, 8).Render(content)
}

func (m *Model) deleteConfirmView() string {
	width := min(70, max(40, m.width-12))
	// Spell out exactly what will be removed — bucket, region and key — so a
	// destructive action can't be misread (CLAUDE.md §14). Region matters because
	// buckets in the listing can live in a different region than the active one.
	regionLabel := m.region
	if regionLabel == "" || regionLabel == regionPending {
		regionLabel = "(unknown)"
	}
	rows := []string{
		ui.BoldStyle().Render("DELETE OBJECT"),
		"",
		ui.MutedStyle().Render("Bucket:  ") + m.bucket,
		ui.MutedStyle().Render("Region:  ") + regionLabel,
		ui.MutedStyle().Render("Key:     ") + m.deleteKey,
		"",
		lipgloss.NewStyle().Foreground(lipgloss.Color(ui.ColorError())).Render("This action is PERMANENT and cannot be undone."),
		"",
		m.deleteConfirm.View(),
	}
	if m.deleteConfirmErrMsg != "" {
		rows = append(rows, ui.ErrorStyle().Render("  ✗ "+m.deleteConfirmErrMsg))
	}
	rows = append(rows, "", ui.MutedStyle().Render("Type 'delete' and press Enter to confirm."), "",
		ui.ConfirmButtons("Enter  Delete", "Esc  Cancel", true))
	content := lipgloss.JoinVertical(lipgloss.Left, rows...)
	// Size the modal to the rendered content so added context lines can't clip
	// the confirmation input off the bottom (CLAUDE.md §9).
	return ui.ModalStyle(width, lipgloss.Height(content)).Render(content)
}

// s3AboutText explains what the S3 browser is for, shown in the About overlay
// ("i").
const s3AboutText = "This is the dedicated S3 browser. The first screen lists your buckets " +
	"(with details on d); Enter opens a bucket and you navigate its prefixes like " +
	"folders, drilling into objects.\n\n" +
	"On an object you can preview its contents (p) — a CSV/TSV/.dat opens in a " +
	"full-screen, scrollable table with auto-detected delimiter (press s/S to change " +
	"it, h to set which row holds the column names — 0 for none, w to adjust how many " +
	"rows are shown, Enter to read the highlighted row vertically as numbered Col : value pairs, " +
	"t for raw text). In any text preview, press t to view it as a " +
	"table (handy for .txt/.log exports). A .gz is decompressed " +
	"and shown by its inner type, and a .tar/.tar.gz/.tgz opens a browser of its " +
	"members so you can open any file inside. You can also copy its S3 URI (y), open it " +
	"in the AWS console (o), generate a 1-hour presigned URL (g) and download it " +
	"(D). Use / to jump to a prefix or a full object path, f to flatten the " +
	"listing, s to sort, and L to load more when a listing is truncated.\n\n" +
	"Press ? for the full, context-aware list of keyboard shortcuts."

// helpView renders the help overlay. It is context-aware: only the sections
// that apply to the current screen are shown, so the bucket list never
// advertises object shortcuts and vice versa.
func (m *Model) helpView() string {
	sections := []string{
		"Navigation",
		"  Ctrl+K             Search commands and recent folders",
		"  Ctrl+L             Cycle layouts",
		"  *                  Toggle favourite folder (current session)",
		"  ↑/↓, PgUp/PgDn     Move selection",
		"  </>                Scroll table columns (when more columns than fit)",
		"  Enter              Open bucket, prefix, or object preview",
		"  Esc                Back, close preview/help, or clear prefix input",
	}

	title := "S3 Explorer Help"
	switch {
	case m.showPreview:
		// Help opened over the text preview documents the preview's own keys
		// (the state sections behind it don't apply while it is up).
		title = "S3 Explorer Help — Object Preview"
		sections = []string{
			"Reading",
			"  ↑/↓, k/j           Move the line cursor (the window follows it)",
			"  PgUp/PgDn, b/f     Move a page; u/d move half a page",
			"  g / G              First / last line",
			"",
			"Search & filter (work like the CloudWatch log page)",
			"  /                  Find in the previewed text (highlights live as you type)",
			"  &                  Grep filter: show only lines matching a regex (smart case; live; Esc in & clears)",
			"  Enter              Accept the term/pattern; Find jumps to the first match from the current position",
			"  n / N              Next / previous matching line (wraps; current line marked ▸)",
			"  Esc                In the Find or Grep input: clear that search/filter",
			"",
			"Views",
			"  t                  Render the text as a delimited table",
			"  L                  Apply a local fixed-width layout file (name,start,length per line)",
			"",
			"Close",
			"  Esc                Close the preview (back to the object list or archive)",
		}
	case m.state == stateBucketList, m.state == stateBucketDetail:
		title = "S3 Explorer Help — Buckets"
		sections = append(sections,
			"",
			"Buckets",
			"  /                  Search/filter buckets",
			"  :                  Jump to first bucket whose name contains the typed text",
			"  d                  Full bucket detail view",
			"  Tab / Shift+Tab    Switch tabs (in detail view)",
			"  r                  Refresh bucket list",
		)
	case m.state == stateObjectList:
		title = "S3 Explorer Help — Objects"
		deleteSection := ""
		if m.allowDelete {
			deleteSection = "\n  x                  Delete selected object (requires confirmation)"
		}
		sections = append(sections,
			"",
			"Objects",
			"  /                  Jump to a prefix or full object path",
			"  :                  Jump to first file/folder whose name contains the typed text",
			"  p                  Preview object (CSV/Parquet→table, .gz→decompress, .tar→browse members)",
			"  d                  Load extended metadata for the selected object (on demand)",
			"  y                  Copy S3 URI to clipboard",
			"  o                  Open bucket/object in the AWS console (copies the URL)",
			"  g                  Generate presigned URL (1 hour)",
			"  D                  Download object (to app.downloadDir, default current dir)",
			"  f                  Toggle flat mode (show all objects)",
			"  v                  Toggle versions badge (display only; version listing not implemented)",
			"  s                  Cycle sort column",
			"  R                  Reverse sort direction",
			"  L                  Load more objects (when the listing is truncated)",
			"  C                  Export current listing to CSV (~/.aws_explorer/exports)",
			"  r                  Refresh object list"+deleteSection,
		)
	}

	sections = append(sections,
		"",
		"Utility",
		"  S / Ctrl+T         Appearance (theme, icons, background)",
		"  ~                  Debug: live view of what the tool is doing",
		"  i                  About this page (what it does)",
		"  ?                  Toggle this help",
		"  q, Ctrl+C          Quit",
	)
	// Flatten any multi-line entries (the optional delete row rides on the
	// refresh line) so each shortcut is its own line, then order shortcuts
	// within each section by key while keeping the section grouping.
	lines := strings.Split(strings.Join(sections, "\n"), "\n")
	lines = ui.SortHelpSections(lines)
	body := lipgloss.JoinVertical(lipgloss.Left, lines...)
	return ui.HelpView(title, body, min(88, max(32, m.width-12)))
}

func (m *Model) previewView() string {
	var body string
	if m.previewErr != nil {
		body = "Preview failed: " + summarizeS3Error(m.previewErr)
	} else if m.previewLoading {
		body = m.loadingLine("Loading preview…")
	} else if m.previewContent == "" {
		body = "Object is empty."
	} else {
		bar := ui.VScrollbar(
			m.previewViewport.Height(),
			m.previewViewport.TotalLineCount(),
			m.previewViewport.VisibleLineCount(),
			m.previewViewport.YOffset(),
		)
		body = lipgloss.JoinHorizontal(lipgloss.Top, m.previewViewport.View(), " ", bar)
	}

	width, height := m.previewPanelSize()
	title := ui.PanelTitleStyle().Render(ansi.TruncateLeft("OBJECT PREVIEW: "+m.previewKey, max(0, ansi.StringWidth("OBJECT PREVIEW: "+m.previewKey)-width+9), "…"))
	if m.notice != "" {
		title = ui.InfoStyle().Render(ansi.Truncate(m.notice, width-6, "…"))
	}
	hint := previewHintText
	if len(m.pdfData) > 0 {
		hint = "v visual   o open local PDF   / search   & filter   D save   Esc back"
	}
	if m.previewFromArchive {
		hint = "[ ] files   " + hint
	}
	if m.enteringLayout {
		hint = layoutPromptLine(m.layoutInput.View(), m.layoutErr)
	} else if m.previewNotTabular {
		hint += "   " + ui.ErrorStyle().Render("not delimited — staying in text")
	} else if m.previewRepaired {
		hint = ui.ErrorStyle().Render("archive index is wrong — member found by scanning") + "   " + hint
	}
	// The viewport is sized around the plain hint's wrapped height. A longer
	// variant (the layout prompt, the not-delimited note) is held to that many
	// rows rather than pushing the panel past its height.
	hintRows := strings.Split(lipgloss.NewStyle().Width(m.previewHintWidth()).Render(ui.MutedStyle().Render(hint)), "\n")
	if n := m.previewHintLines(); len(hintRows) > n {
		hintRows = hintRows[:n]
	}
	// The Find line is always present (like the log viewer's search line), so
	// opening the search never reflows the preview body; the grep bar appears
	// only while typed or applied, with the viewport ceding it the line (see
	// previewViewportSize).
	rows := []string{title, m.previewFindLine()}
	if grep := m.previewGrepLine(); grep != "" {
		rows = append(rows, grep)
	}
	rows = append(rows, "", body, "")
	rows = append(rows, hintRows...)
	return lipgloss.NewStyle().
		Width(width).
		Height(height+2).
		MaxWidth(width+2).
		MaxHeight(height+2).
		BorderStyle(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color(ui.ColorBorderFocus())).
		Foreground(lipgloss.Color(ui.ColorText())).
		Padding(1, 2).
		Render(lipgloss.JoinVertical(lipgloss.Left, rows...))
}

// View renders the frame for Bubble Tea v2. The terminal modes (alt screen,
// mouse, window title) are declared by the application shell that wraps every
// TUI (ui.WithWindowTitle); tests read the frame via View().Content.
func (m *Model) View() tea.View { return tea.NewView(m.viewString()) }

// verticalViewport is a viewport for the S3 previews, which receive the
// screen's keys: Bubbles v2 viewports scroll sideways on ←/→ and h/l by
// default (v1 did not), and the previews wrap their text to fit, so those
// keys are switched off to keep them meaning what they always have here.
func verticalViewport(w, h int) viewport.Model {
	vp := viewport.New(viewport.WithWidth(w), viewport.WithHeight(h))
	disableHorizontalKeys(&vp)
	return vp
}

func disableHorizontalKeys(vp *viewport.Model) {
	vp.KeyMap.Left.SetEnabled(false)
	vp.KeyMap.Right.SetEnabled(false)
}
