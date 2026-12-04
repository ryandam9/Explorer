package uitest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Every TUI that has a text input must route tea.PasteMsg into it.
//
// Bubble Tea v2 delivers a paste as its own message rather than key presses,
// so a model that only forwards tea.KeyPressMsg to its inputs drops pasted
// text — silently, which is the worst way to drop it. The bug was fixed one
// page at a time (cw, then s3, then the rest); this guard is what stops the
// next page from being written with it, the way §2's collector test stops a
// Register from being dropped.
//
// It reads source rather than driving each model because the point is coverage
// across packages: the per-package tests prove the routing works, and this
// proves none was forgotten.
func TestEveryTUIWithAnInputRoutesPaste(t *testing.T) {
	dirs, err := filepath.Glob("../*tui")
	if err != nil {
		t.Fatal(err)
	}
	dirs = append(dirs, "../tui")

	checked := 0
	for _, dir := range dirs {
		hasInput, hasPaste, err := scanPackage(dir)
		if err != nil {
			t.Errorf("%s: %v", dir, err)
			continue
		}
		if !hasInput {
			continue
		}
		checked++
		if !hasPaste {
			t.Errorf("%s declares a textinput.Model but never handles tea.PasteMsg — "+
				"a paste into its input would be silently dropped", filepath.Base(dir))
		}
	}
	// A glob that matched nothing would make this test vacuously green.
	if checked < 10 {
		t.Fatalf("only found %d TUI packages with inputs; the glob is probably wrong", checked)
	}
}

// scanPackage reports whether a package's non-test Go files declare a text
// input and whether they handle a paste message.
func scanPackage(dir string) (hasInput, hasPaste bool, err error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false, false, err
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		b, rerr := os.ReadFile(filepath.Join(dir, name))
		if rerr != nil {
			return false, false, rerr
		}
		src := string(b)
		if strings.Contains(src, "textinput.Model") {
			hasInput = true
		}
		if strings.Contains(src, "tea.PasteMsg") {
			hasPaste = true
		}
	}
	return hasInput, hasPaste, nil
}

// scanPackage is what the guard above rests on, so it is tested directly:
// a package with an input and no paste handling must come back flagged, or
// the guard would pass whatever the tree looked like.
func TestScanPackageDetectsBothConditions(t *testing.T) {
	cases := []struct {
		name         string
		files        map[string]string
		input, paste bool
	}{
		{
			name:  "input but no paste — the bug this guards against",
			files: map[string]string{"model.go": "var in textinput.Model\n"},
			input: true, paste: false,
		},
		{
			name: "input and paste in separate files",
			files: map[string]string{
				"model.go": "var in textinput.Model\n",
				"paste.go": "func h(msg tea.PasteMsg) {}\n",
			},
			input: true, paste: true,
		},
		{
			name:  "no input at all — not this guard's business",
			files: map[string]string{"model.go": "package x\n"},
			input: false, paste: false,
		},
		{
			name: "a _test.go file does not count",
			files: map[string]string{
				"model.go":      "var in textinput.Model\n",
				"paste_test.go": "func TestX(t *testing.T) { _ = tea.PasteMsg{} }\n",
			},
			input: true, paste: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, body := range tc.files {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			input, paste, err := scanPackage(dir)
			if err != nil {
				t.Fatal(err)
			}
			if input != tc.input || paste != tc.paste {
				t.Errorf("scanPackage = (input %v, paste %v), want (%v, %v)",
					input, paste, tc.input, tc.paste)
			}
		})
	}
}
