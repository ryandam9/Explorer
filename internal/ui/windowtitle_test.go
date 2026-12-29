package ui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/ryandam9/aws_explorer/internal/config"
)

type fakeTitled struct{ title string }

func (f fakeTitled) Init() tea.Cmd { return nil }
func (f fakeTitled) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if s, ok := msg.(string); ok {
		f.title = s
	}
	return f, nil
}
func (f fakeTitled) View() tea.View    { return tea.NewView("") }
func (f fakeTitled) PageTitle() string { return f.title }

type untitled struct{}

func (u untitled) Init() tea.Cmd                       { return nil }
func (u untitled) Update(tea.Msg) (tea.Model, tea.Cmd) { return u, nil }
func (u untitled) View() tea.View                      { return tea.NewView("frame") }

// Bubble Tea v2 takes the window title and terminal modes from the View: the
// shell declares the page title, the alternate screen, and mouse reporting
// only for programs that asked for it.
func TestShellDeclaresTitleAndModes(t *testing.T) {
	m := WithWindowTitle(fakeTitled{title: "App › Home"})
	v := m.View()
	if v.WindowTitle != "App › Home" || !v.AltScreen || v.MouseMode != tea.MouseModeNone {
		t.Fatalf("view = title %q alt %v mouse %v", v.WindowTitle, v.AltScreen, v.MouseMode)
	}
	mm, _ := m.Update("App › Detail")
	if got := mm.View().WindowTitle; got != "App › Detail" {
		t.Fatalf("title should follow the page, got %q", got)
	}

	if v := WithWindowTitle(untitled{}, WithMouse()).View(); v.MouseMode != tea.MouseModeCellMotion {
		t.Error("WithMouse should turn on cell-motion mouse reporting")
	}
}

// An untitled model gets no window title — and, with painting off, its frame
// is exactly what it rendered.
func TestWithWindowTitleUntitled(t *testing.T) {
	SetPaintBackground(false)
	got := WithWindowTitle(untitled{}).View()
	if got.Content != "frame" || got.WindowTitle != "" {
		t.Errorf("untitled view = %+v", got)
	}
}

// recorder counts the messages that reach the TUI under the shell.
type recorder struct {
	keys, other int
}

func (r *recorder) Init() tea.Cmd { return nil }
func (r *recorder) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if _, ok := msg.(tea.KeyPressMsg); ok {
		r.keys++
	} else {
		r.other++
	}
	return r, nil
}
func (r *recorder) View() tea.View { return tea.NewView("screen") }

func ctrlT() tea.KeyPressMsg { return tea.KeyPressMsg{Code: 't', Mod: tea.ModCtrl} }

// ctrl+t opens the Appearance panel over any TUI once configured. While it is
// open it owns the keyboard, but every other message still reaches the TUI
// (so scans keep streaming); Esc closes it.
func TestShellAppearancePanel(t *testing.T) {
	ConfigureSettings("", nil)
	r := &recorder{}
	sh := WithWindowTitle(r).(*shellModel)
	sh.Update(tea.WindowSizeMsg{Width: 120, Height: 40})

	sh.Update(ctrlT())
	if sh.settingsOpen || r.keys != 1 {
		t.Fatal("unconfigured, ctrl+t must pass through to the TUI")
	}

	ConfigureSettings("", &config.Config{})
	defer ConfigureSettings("", nil)
	sh.Update(ctrlT())
	if !sh.settingsOpen {
		t.Fatal("ctrl+t should open the Appearance panel")
	}
	if !strings.Contains(sh.View().Content, "Appearance") {
		t.Error("the panel should float over the screen")
	}
	keys, other := r.keys, r.other
	sh.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	sh.Update(struct{}{})
	if r.keys != keys {
		t.Error("keys must go to the panel while it is open")
	}
	if r.other != other+1 {
		t.Error("non-key messages must still reach the TUI while the panel is open")
	}
	sh.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if sh.settingsOpen {
		t.Error("Esc should close the panel")
	}
}

// Every status bar advertises ^G and ^T once the panel is configured, before
// the final (always-kept) hint.
func TestStatusBarAdvertisesAppearance(t *testing.T) {
	hints := []KeyHint{H("↑/↓", "rows"), H("q", "quit")}
	ConfigureSettings("", nil)
	if strings.Contains(StatusBar(120, "", hints), "^T") {
		t.Error("no ^T hint until the panel is configured")
	}
	ConfigureSettings("", &config.Config{})
	defer ConfigureSettings("", nil)
	got := withAppHints(hints)
	if len(got) != 4 || got[1].Key != "^G" || got[2].Key != "^T" || got[3].Key != "q" {
		t.Errorf("hints = %v", got)
	}
}

// ctrl+g cycles the active animation style, notifies the inner TUI so it can
// preview immediately, and surfaces a toast naming the new style.
func TestShellAnimationShortcut(t *testing.T) {
	orig := AnimationStyleName()
	t.Cleanup(func() { SetAnimationStyle(orig) })
	SetAnimationStyle("aurora")

	r := &recorder{}
	sh := WithWindowTitle(r).(*shellModel)
	sh.Update(tea.WindowSizeMsg{Width: 120, Height: 40})

	sh.Update(tea.KeyPressMsg{Code: 'g', Mod: tea.ModCtrl})
	if ActiveAnimationStyle() != AnimBeam {
		t.Fatalf("ctrl+g should cycle aurora → beam, got %q", ActiveAnimationStyle())
	}
	if r.other < 1 {
		t.Error("ctrl+g should forward AnimationChangedMsg to the inner TUI")
	}
	if !strings.Contains(sh.toast, "beam") {
		t.Errorf("shell toast should name the selected style, got %q", sh.toast)
	}
	// Stale toast timer must not clear a newer toast; matching timer clears it.
	firstID := sh.toastID
	sh.Update(tea.KeyPressMsg{Code: 'g', Mod: tea.ModCtrl})
	sh.Update(shellToastDoneMsg{id: firstID})
	if sh.toast == "" {
		t.Error("stale toast timer cleared newer toast")
	}
	// Toast overlays the top-right without wiping left-side content on row 0.
	if !strings.Contains(sh.View().Content, "screen") {
		t.Error("toast overwrote row 0 content instead of overlaying")
	}
	sh.Update(shellToastDoneMsg{id: sh.toastID})
	if sh.toast != "" {
		t.Error("matching toast timer did not clear toast")
	}
}
