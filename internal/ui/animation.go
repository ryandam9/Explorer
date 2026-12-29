package ui

import (
	"fmt"
	"math"
	"strings"
	"sync/atomic"

	"charm.land/lipgloss/v2"
)

// AnimationStyle selects the visual style used for table loading states and
// staggered data reveals across the TUIs.
type AnimationStyle string

const (
	// AnimAurora renders a calm centered true-color braille aurora wave while
	// loading and fades rows in smoothly from canvas to text color.
	AnimAurora AnimationStyle = "aurora"
	// AnimBeam renders a minimalist Gaussian true-color light beam gliding
	// along a hairline rule while loading, then fades rows softly into focus.
	AnimBeam AnimationStyle = "beam"
	// AnimSlide renders sleek thin true-color gradient skeleton bars while
	// loading and glides rows in with a subtle horizontal ease-out + fade.
	AnimSlide AnimationStyle = "slide"
	// AnimSubtle shows a calm spinner while loading and a brisk true-color
	// fade-in when data lands.
	AnimSubtle AnimationStyle = "subtle"
	// AnimOff disables loading waves and reveal transitions completely.
	AnimOff AnimationStyle = "off"
)

// AnimationStyleSpec describes one selectable animation style for CLI flags,
// config validation, and the Appearance settings panel.
type AnimationStyleSpec struct {
	Style AnimationStyle
	Label string
	Desc  string
}

// AnimationStyles is the canonical ordered list of supported animation styles.
var AnimationStyles = []AnimationStyleSpec{
	{AnimAurora, "aurora", "Calm true-color braille aurora wave + silk fade-in"},
	{AnimBeam, "beam", "Minimalist glowing light beam + frosted fade-in"},
	{AnimSlide, "slide", "Sleek true-color skeleton bars + smooth slide & fade"},
	{AnimSubtle, "subtle", "Quiet spinner + brisk fade-in when data arrives"},
	{AnimOff, "off", "No loading wave or reveal transition (instant)"},
}

// AnimationChangedMsg notifies the inner TUI when the shell cycles the live
// animation style via KeyAnimation (ctrl+g) so the visible table can preview
// the newly selected style right away.
type AnimationChangedMsg struct {
	Style AnimationStyle
}

// AnimationStyleDesc returns the human description for style.
func AnimationStyleDesc(style AnimationStyle) string {
	for _, spec := range AnimationStyles {
		if spec.Style == style {
			return spec.Desc
		}
	}
	return AnimationStyles[0].Desc
}

// AnimationStyleNames returns the accepted values for ui.animation.
func AnimationStyleNames() []string {
	out := make([]string, len(AnimationStyles))
	for i, s := range AnimationStyles {
		out[i] = string(s.Style)
	}
	return out
}

// activeAnimIdx stores the index into AnimationStyles atomically so any TUI
// can read it lock-free during rendering while the Appearance panel switches
// it live. Defaults to 0 (AnimAurora).
var activeAnimIdx atomic.Int32

// reducedMotionFlag mirrors ui.reducedMotion globally so every TUI and shared
// helper honors reduced motion without extra constructor plumbing.
var reducedMotionFlag atomic.Bool

// SetReducedMotion enables or disables reduced-motion mode globally.
func SetReducedMotion(on bool) { reducedMotionFlag.Store(on) }

// ReducedMotionEnabled reports whether reduced-motion mode is active.
func ReducedMotionEnabled() bool { return reducedMotionFlag.Load() }

// SetAnimationStyle selects the active animation style by name (case-
// insensitive). Empty or unknown values fall back to AnimAurora.
func SetAnimationStyle(name string) {
	n := strings.ToLower(strings.TrimSpace(name))
	for i, spec := range AnimationStyles {
		if string(spec.Style) == n {
			activeAnimIdx.Store(int32(i))
			return
		}
	}
	activeAnimIdx.Store(0)
}

// ActiveAnimationStyle returns the currently selected animation style.
func ActiveAnimationStyle() AnimationStyle {
	i := int(activeAnimIdx.Load())
	if i < 0 || i >= len(AnimationStyles) {
		return AnimAurora
	}
	return AnimationStyles[i].Style
}

// AnimationStyleName returns the canonical string name of the active style.
func AnimationStyleName() string {
	return string(ActiveAnimationStyle())
}

// CycleAnimationStyle steps the active animation style by dir (+1 / -1),
// wrapping around AnimationStyles.
func CycleAnimationStyle(dir int) AnimationStyle {
	n := len(AnimationStyles)
	cur := int(activeAnimIdx.Load())
	next := (cur + dir) % n
	if next < 0 {
		next += n
	}
	activeAnimIdx.Store(int32(next))
	return AnimationStyles[next].Style
}

// ValidateAnimationStyle checks whether name is empty (default) or a known
// animation style.
func ValidateAnimationStyle(name string) error {
	if strings.TrimSpace(name) == "" {
		return nil
	}
	n := strings.ToLower(strings.TrimSpace(name))
	for _, spec := range AnimationStyles {
		if string(spec.Style) == n {
			return nil
		}
	}
	return fmt.Errorf("invalid --animation %q (valid: %s)", name, strings.Join(AnimationStyleNames(), ", "))
}

// ── True-color math ──────────────────────────────────────────────────────────

// BlendHex linearly interpolates two "#rrggbb" hex colors by t in [0, 1].
func BlendHex(fromHex, toHex string, t float64) string {
	r1, g1, b1, ok1 := parseHexColor(fromHex)
	r2, g2, b2, ok2 := parseHexColor(toHex)
	if !ok1 || !ok2 {
		if t < 0.5 && ok1 {
			return fromHex
		}
		if ok2 {
			return toHex
		}
		return fromHex
	}
	t = clampF(t, 0, 1)
	r := int(float64(r1) + (float64(r2)-float64(r1))*t + 0.5)
	g := int(float64(g1) + (float64(g2)-float64(g1))*t + 0.5)
	bl := int(float64(b1) + (float64(b2)-float64(b1))*t + 0.5)
	return fmt.Sprintf("#%02x%02x%02x", r, g, bl)
}

// FadeBaseColor returns the background-matched starting color for opacity
// fade-in transitions. Using the theme's canvas color makes fade-in work
// naturally on both dark and light themes.
func FadeBaseColor() string {
	if c := ColorCanvas(); c != "" {
		if _, _, _, ok := parseHexColor(c); ok {
			return c
		}
	}
	if b := ColorBorder(); b != "" {
		if _, _, _, ok := parseHexColor(b); ok {
			return BlendHex("#0c0e14", b, 0.35)
		}
	}
	return "#1a1b26"
}

// FadeColor blends smoothly from the theme's canvas base into targetHex by
// eased progress p in [0, 1].
func FadeColor(targetHex string, p float64) string {
	return BlendHex(FadeBaseColor(), targetHex, EaseOutCubic(p))
}

// EaseOutCubic starts brisk and settles gently into 1.0.
func EaseOutCubic(t float64) float64 {
	if t <= 0 {
		return 0
	}
	if t >= 1 {
		return 1
	}
	u := 1 - t
	return 1 - u*u*u
}

// ── Beautiful true-color loading renderers ───────────────────────────────────

// brailleBit maps (dx in 0..1, dy in 0..3) within a 2×4 braille cell to its
// Unicode dot bit (U+2800 offset).
var brailleBit = [2][4]rune{
	{0x01, 0x02, 0x04, 0x40},
	{0x08, 0x10, 0x20, 0x80},
}

// AuroraWave renders a liquid, sub-pixel 2-line braille ribbon undulating with
// a smooth true-color gradient across the active theme's Border → Accent →
// Heading colors. Each returned line is exactly w terminal columns wide.
func AuroraWave(w, step int) []string {
	if w <= 0 {
		return nil
	}
	const rows = 2
	totalY := rows * 4 // 8 vertical sub-pixels
	phase := float64(step) * 0.24

	border := ColorBorder()
	accent := ColorAccent()
	heading := ColorHeading()

	out := make([]string, rows)
	for row := 0; row < rows; row++ {
		var b strings.Builder
		for cx := 0; cx < w; cx++ {
			var mask rune
			for dx := 0; dx < 2; dx++ {
				sx := float64(cx*2 + dx)
				// Two gentle interfering sine waves form a flowing silk ribbon.
				y1 := float64(totalY-1)/2 + 2.45*math.Sin(sx*0.16-phase)
				y2 := float64(totalY-1)/2 + 1.85*math.Sin(sx*0.10+phase*0.65+1.3)
				lo := int(math.Round(min(y1, y2)))
				hi := int(math.Round(max(y1, y2)))
				// Keep the ribbon crisp (at least 1 dot, at most 3 dots thick).
				if hi-lo > 2 {
					mid := (lo + hi) / 2
					lo, hi = mid-1, mid+1
				}
				for py := lo; py <= hi; py++ {
					if py >= row*4 && py < (row+1)*4 {
						mask |= brailleBit[dx][py-row*4]
					}
				}
			}
			ch := rune(0x2800) + mask
			// Soft edge taper + flowing true-color crest across the ribbon.
			edge := math.Sin(math.Pi * float64(cx+1) / float64(w+1))
			wave := 0.5 + 0.5*math.Sin(float64(cx)*0.20-phase*1.15)
			intensity := clampF(edge*(0.30+0.70*wave), 0, 1)
			var hex string
			if intensity < 0.55 {
				hex = BlendHex(border, accent, intensity/0.55)
			} else {
				hex = BlendHex(accent, heading, (intensity-0.55)/0.45)
			}
			b.WriteString(lipgloss.NewStyle().Foreground(lipgloss.Color(hex)).Render(string(ch)))
		}
		out[row] = b.String()
	}
	return out
}

// GlowingBeam draws a razor-thin horizontal rule of exact width w with a
// continuous Gaussian true-color light beam gliding smoothly across it.
func GlowingBeam(w, step int) string {
	if w <= 0 {
		return ""
	}
	border := ColorBorder()
	accent := ColorAccent()
	heading := ColorHeading()

	// Smooth cosine ping-pong keeps turnaround velocity soft (zero hard bounce).
	center := (0.5 - 0.5*math.Cos(float64(step)*0.11)) * float64(max(1, w-1))
	sigma := max(2.2, float64(w)/9.0)

	var b strings.Builder
	for i := 0; i < w; i++ {
		d := float64(i) - center
		glow := math.Exp(-(d * d) / (2 * sigma * sigma))
		var hex string
		glyph := "─"
		switch {
		case glow < 0.08:
			hex = border
		case glow < 0.55:
			glyph = "━"
			hex = BlendHex(border, accent, (glow-0.08)/0.47)
		default:
			glyph = "━"
			hex = BlendHex(accent, heading, (glow-0.55)/0.45)
		}
		b.WriteString(lipgloss.NewStyle().Foreground(lipgloss.Color(hex)).Render(glyph))
	}
	return b.String()
}

// SilkSkeletonRow draws one sleek thin-line skeleton row ("━") with a smooth
// diagonal Gaussian true-color sheen sweeping across every cell.
func SilkSkeletonRow(row, maxW int, colWidths []int, step int) string {
	border := ColorBorder()
	muted := ColorMuted()
	accent := ColorAccent()
	heading := ColorHeading()

	// Diagonal wave travels gently across the table width and loops cleanly.
	period := float64(max(24, maxW+18))
	wavePos := math.Mod(float64(step)*1.8-float64(row)*3.2, period)
	if wavePos < 0 {
		wavePos += period
	}
	const sigma = 4.2

	var b strings.Builder
	used := 0
	for c, cw := range colWidths {
		if used >= maxW {
			break
		}
		gap := 2
		if c == 0 {
			gap = 0
		}
		if used+gap >= maxW {
			break
		}
		if gap > 0 {
			b.WriteString(strings.Repeat(" ", gap))
			used += gap
		}
		avail := min(cw, maxW-used)
		if avail <= 0 {
			break
		}
		fill := avail
		if c > 0 && avail > 4 {
			fill = max(4, avail-((row*5+c*3)%(avail/2+1)))
		}
		for k := 0; k < fill; k++ {
			x := float64(used + k)
			d := x - wavePos
			// Wrap distance for seamless loop.
			if d > period/2 {
				d -= period
			} else if d < -period/2 {
				d += period
			}
			glow := math.Exp(-(d * d) / (2 * sigma * sigma))
			var hex string
			switch {
			case glow < 0.15:
				hex = BlendHex(border, muted, 0.35)
			case glow < 0.65:
				hex = BlendHex(muted, accent, (glow-0.15)/0.50)
			default:
				hex = BlendHex(accent, heading, (glow-0.65)/0.35)
			}
			b.WriteString(lipgloss.NewStyle().Foreground(lipgloss.Color(hex)).Render("━"))
		}
		if pad := avail - fill; pad > 0 {
			b.WriteString(strings.Repeat(" ", pad))
		}
		used += avail
	}
	return b.String()
}
