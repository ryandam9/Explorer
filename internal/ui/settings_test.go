package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"go.yaml.in/yaml/v3"

	"github.com/ryandam9/aws_explorer/internal/config"
)

func key(s string) tea.KeyPressMsg {
	switch s {
	case "enter":
		return tea.KeyPressMsg{Code: tea.KeyEnter}
	case "esc":
		return tea.KeyPressMsg{Code: tea.KeyEsc}
	case "up":
		return tea.KeyPressMsg{Code: tea.KeyUp}
	case "down":
		return tea.KeyPressMsg{Code: tea.KeyDown}
	case "left":
		return tea.KeyPressMsg{Code: tea.KeyLeft}
	case "right":
		return tea.KeyPressMsg{Code: tea.KeyRight}
	case "tab":
		return tea.KeyPressMsg{Code: tea.KeyTab}
	case "backspace":
		return tea.KeyPressMsg{Code: tea.KeyBackspace}
	}
	return tea.KeyPressMsg{Code: []rune(s)[0], Text: s}
}

// withRoleRestore snapshots a role's value and restores it after the test, so
// tests that commit through the tuner don't leak into the global Themes slice.
func withRoleRestore(t *testing.T, themeIdx, fieldIdx int) {
	t.Helper()
	orig := *Roles[fieldIdx].Ptr(&Themes[themeIdx].Colors)
	t.Cleanup(func() { setColorForField(themeIdx, fieldIdx, orig) })
}

func TestRoleGroupsCoverEveryRole(t *testing.T) {
	seen := make(map[int]bool)
	for _, g := range settingsGroups {
		if len(g.roles) == 0 {
			t.Errorf("group %q has no roles", g.name)
		}
		for _, ri := range g.roles {
			if seen[ri] {
				t.Errorf("role %q appears in more than one group", Roles[ri].Name)
			}
			seen[ri] = true
		}
	}
	if len(seen) != len(Roles) {
		t.Errorf("groups cover %d roles, want %d", len(seen), len(Roles))
	}
}

func TestRoleLabel(t *testing.T) {
	tests := map[string]string{
		"heading":           "Heading",
		"tableSelectedBg":   "Table selected background",
		"statusBarText":     "Status bar text",
		"borderFocus":       "Border focus",
		"highlightText":     "Highlight text",
		"tableHeaderLine":   "Table header line",
		"tableSelectedText": "Table selected text",
	}
	for in, want := range tests {
		if got := roleLabel(in); got != want {
			t.Errorf("roleLabel(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSubsystemTabNavigation(t *testing.T) {
	s := NewSettingsModel(100, 40, "", nil)
	if s.groupIdx != 0 || s.fieldIdx != settingsGroups[0].roles[0] {
		t.Fatalf("fresh model should start on the first role of GENERAL")
	}
	s, _ = s.Update(key("tab"))
	if s.groupIdx != 1 {
		t.Fatalf("tab should advance to TABLES, got group %d", s.groupIdx)
	}
	if s.fieldIdx != settingsGroups[1].roles[0] {
		t.Errorf("switching groups should select the group's first role")
	}
	s, _ = s.Update(key("4"))
	if s.groupIdx != 3 {
		t.Errorf("'4' should jump to ALERTS, got group %d", s.groupIdx)
	}
	s, _ = s.Update(key("down"))
	if s.fieldIdx != settingsGroups[3].roles[1] {
		t.Errorf("down should move within the active group")
	}
}

func TestTunerAdjustAndApply(t *testing.T) {
	s := NewSettingsModel(100, 40, "", nil)
	withRoleRestore(t, s.themeIdx, s.fieldIdx)

	setColorForField(s.themeIdx, s.fieldIdx, "#ff0000") // hue 0, sat 100, lum 50
	s, _ = s.Update(key("enter"))                       // open tuner
	if !s.EditMode() {
		t.Fatal("enter should open the tuner (EditMode)")
	}
	s, _ = s.Update(key("right")) // hue 0 → 5
	s, _ = s.Update(key("enter")) // apply
	if s.EditMode() {
		t.Fatal("enter should close the tuner")
	}
	got := s.colorForField(s.themeIdx, s.fieldIdx)
	if got != hslToHex(5, 100, 50) {
		t.Errorf("after one hue step, role = %q, want %q", got, hslToHex(5, 100, 50))
	}
}

func TestTunerCancelKeepsOldValue(t *testing.T) {
	s := NewSettingsModel(100, 40, "", nil)
	withRoleRestore(t, s.themeIdx, s.fieldIdx)

	setColorForField(s.themeIdx, s.fieldIdx, "#00ff00")
	s, _ = s.Update(key("enter"))
	s, _ = s.Update(key("right"))
	s, _ = s.Update(key("esc"))
	if s.EditMode() {
		t.Fatal("esc should close the tuner")
	}
	if got := s.colorForField(s.themeIdx, s.fieldIdx); got != "#00ff00" {
		t.Errorf("cancel must not change the role, got %q", got)
	}
}

func TestTunerHexEntry(t *testing.T) {
	s := NewSettingsModel(100, 40, "", nil)
	withRoleRestore(t, s.themeIdx, s.fieldIdx)

	s, _ = s.Update(key("enter"))
	// Move to the HEX channel (hue → sat → lum → hex).
	s, _ = s.Update(key("down"))
	s, _ = s.Update(key("down"))
	s, _ = s.Update(key("down"))
	if s.tuneChan != chanHex {
		t.Fatalf("expected hex channel, got %d", s.tuneChan)
	}
	// Clear the seeded buffer, then type a color. 'a' must act as a hex
	// digit here, not as the auto toggle.
	for range 8 {
		s, _ = s.Update(key("backspace"))
	}
	for _, r := range "#34e0a1" {
		s, _ = s.Update(key(string(r)))
	}
	s, _ = s.Update(key("enter"))
	if got := s.colorForField(s.themeIdx, s.fieldIdx); got != "#34e0a1" {
		t.Errorf("typed hex not applied, got %q", got)
	}
	if s.tuneAuto {
		t.Error("typing a hex value should clear the staged auto flag")
	}
}

func TestTunerAutoClearsRole(t *testing.T) {
	s := NewSettingsModel(100, 40, "", nil)
	withRoleRestore(t, s.themeIdx, s.fieldIdx)

	setColorForField(s.themeIdx, s.fieldIdx, "#123456")
	s, _ = s.Update(key("enter"))
	s, _ = s.Update(key("a")) // toggle auto (not on the hex channel)
	s, _ = s.Update(key("enter"))
	if got := s.colorForField(s.themeIdx, s.fieldIdx); got != "" {
		t.Errorf("auto + apply should clear the role, got %q", got)
	}
}

func TestQuickAutoInNavMode(t *testing.T) {
	s := NewSettingsModel(100, 40, "", nil)
	withRoleRestore(t, s.themeIdx, s.fieldIdx)

	setColorForField(s.themeIdx, s.fieldIdx, "#123456")
	s, _ = s.Update(key("a"))
	if got := s.colorForField(s.themeIdx, s.fieldIdx); got != "" {
		t.Errorf("'a' in nav mode should reset the role to auto, got %q", got)
	}
}

// The panel must render in both modes without panicking, contain the
// signature sections, and never exceed the requested width.
func TestConsoleViewRenders(t *testing.T) {
	s := NewSettingsModel(100, 40, "", nil)
	for _, mode := range []string{"nav", "tune"} {
		if mode == "tune" {
			withRoleRestore(t, s.themeIdx, s.fieldIdx)
			s, _ = s.Update(key("enter"))
		}
		view := s.View()
		for _, want := range []string{"Appearance", "Theme", "Section", "Preview"} {
			if !strings.Contains(view, want) {
				t.Errorf("%s view missing %q", mode, want)
			}
		}
		if mode == "tune" {
			for _, want := range []string{"Hue", "Sat", "Lum", "Hex", "apply"} {
				if !strings.Contains(view, want) {
					t.Errorf("tune view missing %q", want)
				}
			}
		}
	}
}

func TestThemeRowLiveApply(t *testing.T) {
	origActive := getActiveTheme()
	t.Cleanup(func() { SetActiveTheme(origActive) })

	s := NewSettingsModel(100, 40, "", nil)
	// Up from the first role climbs the top rows: Animation, Background, Icons, Theme.
	s, _ = s.Update(key("up"))
	if !s.onTheme || s.topRow != topAnimation {
		t.Fatalf("up from the first role should land on the animation row (onTheme=%v row=%d)", s.onTheme, s.topRow)
	}
	s, _ = s.Update(key("up"))
	s, _ = s.Update(key("up"))
	s, _ = s.Update(key("up"))
	if s.topRow != topTheme {
		t.Fatalf("three more ups should reach the theme row, got row %d", s.topRow)
	}
	start := s.themeIdx
	dir, want := "right", start+1
	if start == len(Themes)-1 {
		dir, want = "left", start-1
	}
	s, _ = s.Update(key(dir))
	if s.themeIdx != want {
		t.Fatalf("theme row ←/→ should switch themes, got %d want %d", s.themeIdx, want)
	}
	if getActiveTheme() != want {
		t.Error("switching themes should apply live (SetActiveTheme)")
	}
	for i := 0; i < numTopRows; i++ {
		s, _ = s.Update(key("down"))
	}
	if s.onTheme {
		t.Error("down past the last top row should reach the roles")
	}
}

// The animation, background and icon rows flip/cycle live (←/→, Space or
// Enter), and a save writes all of them into the UI config.
func TestDisplaySwitches(t *testing.T) {
	origNerd, origPaint, origAnim := NerdFontEnabled(), PaintBackgroundEnabled(), AnimationStyleName()
	t.Cleanup(func() {
		SetNerdFont(origNerd)
		SetPaintBackground(origPaint)
		SetAnimationStyle(origAnim)
	})
	SetNerdFont(false)
	SetPaintBackground(false)
	SetAnimationStyle("aurora")

	s := NewSettingsModel(100, 40, "", nil)
	s, _ = s.Update(key("up")) // animation row
	s, _ = s.Update(key("right"))
	if ActiveAnimationStyle() != AnimBeam {
		t.Fatalf("→ on animation row should step aurora → beam, got %q", ActiveAnimationStyle())
	}
	if !strings.Contains(s.View(), "beam") {
		t.Error("the animation row should read 'beam' once selected")
	}
	s, _ = s.Update(key("up")) // background row
	s, _ = s.Update(key("right"))
	if !PaintBackgroundEnabled() {
		t.Error("→ on the background row should turn painting on")
	}
	if !strings.Contains(s.View(), "painted") {
		t.Error("the background row should read 'painted' once on")
	}
	s, _ = s.Update(key("up")) // icons row
	s, _ = s.Update(key("enter"))
	if !NerdFontEnabled() {
		t.Error("Enter on the icons row should switch to Nerd Font glyphs")
	}
	if !s.onTheme || s.topRow != topIcons {
		t.Error("flipping a switch must not move the cursor")
	}
	s, _ = s.Update(key(" "))
	if NerdFontEnabled() {
		t.Error("Space should flip the icons back to plain")
	}
}

func TestQuickSwatchCycleAppliesInstantly(t *testing.T) {
	s := NewSettingsModel(100, 40, "", nil)
	withRoleRestore(t, s.themeIdx, s.fieldIdx)

	pal := quickPalette(s.themeIdx)
	if len(pal) < 3 {
		t.Fatal("quick palette unexpectedly small")
	}
	setColorForField(s.themeIdx, s.fieldIdx, pal[1])
	s, _ = s.Update(key("right"))
	if got := s.colorForField(s.themeIdx, s.fieldIdx); got != pal[2] {
		t.Errorf("right should step to the next swatch instantly, got %q want %q", got, pal[2])
	}
	s, _ = s.Update(key("left"))
	s, _ = s.Update(key("left"))
	if got := s.colorForField(s.themeIdx, s.fieldIdx); got != pal[0] {
		t.Errorf("left twice should step back, got %q want %q", got, pal[0])
	}
}

func TestQuickSwatchSnapsToNearest(t *testing.T) {
	s := NewSettingsModel(100, 40, "", nil)
	withRoleRestore(t, s.themeIdx, s.fieldIdx)

	setColorForField(s.themeIdx, s.fieldIdx, "#fec900") // ≈ spotted-pardalote heading, not in palette
	s, _ = s.Update(key("right"))
	got := s.colorForField(s.themeIdx, s.fieldIdx)
	pal := s.palette
	found := false
	for _, p := range pal {
		if p == got {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("off-palette color should snap onto the palette, got %q", got)
	}
}

// The console must keep identical dimensions across tabs and modes — it
// never resizes.
func TestConsoleFixedSize(t *testing.T) {
	s := NewSettingsModel(100, 40, "", nil)
	withRoleRestore(t, s.themeIdx, s.fieldIdx)

	w0 := lipgloss.Width(s.View())
	h0 := lipgloss.Height(s.View())

	check := func(label string, m SettingsModel) {
		v := m.View()
		if w, h := lipgloss.Width(v), lipgloss.Height(v); w != w0 || h != h0 {
			t.Errorf("%s: console resized to %dx%d, want %dx%d", label, w, h, w0, h0)
		}
	}

	for i := 1; i < len(settingsGroups); i++ {
		s2, _ := s.Update(key("tab"))
		s = s2
		check(settingsGroups[s.groupIdx].name+" tab", s)
	}
	s, _ = s.Update(key("1"))
	tuned, _ := s.Update(key("enter"))
	check("tune mode", tuned)
	themed, _ := s.Update(key("up"))
	check("theme row", themed)

	// And it must ignore the terminal size entirely.
	tiny := NewSettingsModel(20, 10, "", nil)
	check("tiny terminal", tiny)
}

// Ctrl+S writes the display switches into ui alongside the theme.
func TestSaveWritesDisplaySwitches(t *testing.T) {
	origNerd, origPaint, origAnim, origTheme := NerdFontEnabled(), PaintBackgroundEnabled(), AnimationStyleName(), getActiveTheme()
	t.Cleanup(func() {
		SetNerdFont(origNerd)
		SetPaintBackground(origPaint)
		SetAnimationStyle(origAnim)
		SetActiveTheme(origTheme)
	})
	SetNerdFont(true)
	SetPaintBackground(true)
	SetAnimationStyle("beam")

	path := filepath.Join(t.TempDir(), "config.yaml")
	s := NewSettingsModel(100, 40, path, &config.Config{})
	if msg := s.saveCmd()(); msg != (SettingsSavedMsg{Theme: Themes[s.themeIdx].Name}) {
		t.Fatalf("save returned %#v", msg)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		UI map[string]any `yaml:"ui"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.UI["paintbackground"] != true || doc.UI["nerdfont"] != true || doc.UI["animation"] != "beam" {
		t.Errorf("saved ui section = %v", doc.UI)
	}
}
