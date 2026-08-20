// Package theme centralizes every color aitop's UI uses in a single struct.
// v1 ships exactly one theme (BtopClassic) — no cycling, no persistence,
// no --theme flag. That's a deliberate v1/v2 cut, not an oversight: keeping
// every color behind this one struct is what makes it a single-file change
// to add a new theme later. Community theme PRs are welcome — see
// CONTRIBUTING.md.
package theme

import (
	"strconv"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
)

// Theme groups every semantic color aitop's panes draw with.
type Theme struct {
	Name string

	Background  lipgloss.Color
	Border      lipgloss.Color
	BorderFocus lipgloss.Color
	Text        lipgloss.Color
	Muted       lipgloss.Color

	Good   lipgloss.Color // low load / healthy / running
	Warn   lipgloss.Color // medium load
	Bad    lipgloss.Color // high load / error / stale
	Accent lipgloss.Color // headline highlights, selection

	// TokenIn/TokenOut color the session token arrows on each agent card.
	TokenIn  lipgloss.Color // "IN ↑" arrow
	TokenOut lipgloss.Color // "OUT ↓" arrow

	// Per-tool identity colors — this is what lets a card's border say
	// "this one's Codex" at a glance across a board of many cards. Keys
	// are the Source.Name() strings used throughout the backend
	// (claude-code, codex, cursor, cursor-agent, opencode); anything else
	// (fallback/unknown process-name matches) gets ToolUnknown.
	ToolClaude      lipgloss.Color
	ToolCodex       lipgloss.Color
	ToolCursor      lipgloss.Color
	ToolCursorAgent lipgloss.Color
	ToolOpencode    lipgloss.Color
	ToolUnknown     lipgloss.Color

	// ActivityRampTrue / ActivityRampANSI are the two forms of the animated
	// border gradient a card lights up with while it has live delegated work
	// (see ActivityGradient for which one is used when, and the cards pane
	// for what "live" is allowed to mean). Both are CYCLIC: walking off the
	// end wraps back to the start with no visible seam, which is what lets
	// an animation offset them forever.
	//
	// Two lists rather than one because a 24-bit ramp is not something a
	// 256-color terminal can approximate on its own terms: lipgloss would
	// quantize every hex stop to the nearest xterm index and a 24-step
	// purple fade would collapse into a near-constant run of the same two
	// indices — motion the user can't see. The ANSI form is therefore hand
	// picked to be a few *visibly distinct* tones instead.
	ActivityRampTrue []lipgloss.Color
	ActivityRampANSI []lipgloss.Color
}

// BtopClassic mirrors real btop's default palette (green/yellow/red gauge
// gradient on black) for gauges/thresholds, with distinct per-tool identity
// colors for the card borders that are now aitop's primary visual language.
var BtopClassic = Theme{
	Name:        "btop-classic",
	Background:  lipgloss.Color("0"),
	Border:      lipgloss.Color("8"),
	BorderFocus: lipgloss.Color("2"),
	Text:        lipgloss.Color("15"),
	Muted:       lipgloss.Color("245"),
	Good:        lipgloss.Color("2"),
	Warn:        lipgloss.Color("3"),
	Bad:         lipgloss.Color("1"),
	Accent:      lipgloss.Color("6"),

	TokenIn:  lipgloss.Color("2"), // green
	TokenOut: lipgloss.Color("1"), // red

	ToolClaude:      lipgloss.Color("209"), // coral
	ToolCodex:       lipgloss.Color("36"),  // teal
	ToolCursor:      lipgloss.Color("141"), // light purple
	ToolCursorAgent: lipgloss.Color("213"), // pink — distinct from Cursor's light purple
	ToolOpencode:    lipgloss.Color("220"), // gold
	ToolUnknown:     lipgloss.Color("245"), // same as Muted

	ActivityRampTrue: rampFromAnchors([]string{"#7c5cff", "#a855f7", "#e879f9", "#c084fc"}, 24),
	// The 256-color stand-in: four xterm purples that read as distinct
	// cells at a glance, walked out and back (a ping-pong) so the cycle
	// closes smoothly instead of snapping from the lightest tone to the
	// darkest one every lap.
	ActivityRampANSI: []lipgloss.Color{
		lipgloss.Color("135"), lipgloss.Color("141"), lipgloss.Color("177"),
		lipgloss.Color("183"), lipgloss.Color("177"), lipgloss.Color("141"),
	},
}

// ActivityGradient returns the ramp to animate a card's border with, chosen
// from the color profile lipgloss actually detected for this terminal — never
// guessed from $TERM by hand. Truecolor terminals get the smooth 24-bit fade;
// everything below that (ANSI256, ANSI16, and the Ascii profile tests run
// under) gets the discrete xterm ramp, whose steps survive quantization.
//
// The returned slice is the theme's own backing array — callers read it, they
// must not write to it.
func (t Theme) ActivityGradient() []lipgloss.Color {
	if lipgloss.ColorProfile() == termenv.TrueColor && len(t.ActivityRampTrue) > 0 {
		return t.ActivityRampTrue
	}
	return t.ActivityRampANSI
}

// rampFromAnchors expands anchor stops (hex, "#rrggbb") into steps evenly
// spaced 24-bit colors by linear RGB interpolation, treating the anchor list
// as a closed loop: the segment after the last anchor runs back into the
// first. That cyclic property is the point — an animated offset walks the
// result indefinitely and the wrap is invisible.
//
// Called once, at package init, so the per-frame renderer only ever indexes
// into a finished slice.
func rampFromAnchors(anchors []string, steps int) []lipgloss.Color {
	if len(anchors) == 0 || steps <= 0 {
		return nil
	}
	out := make([]lipgloss.Color, 0, steps)
	for i := 0; i < steps; i++ {
		// Position along the closed loop, in "anchor units".
		pos := float64(i) * float64(len(anchors)) / float64(steps)
		a := int(pos)
		frac := pos - float64(a)
		r1, g1, b1 := parseHex(anchors[a%len(anchors)])
		r2, g2, b2 := parseHex(anchors[(a+1)%len(anchors)])
		out = append(out, lipgloss.Color(hex(
			lerp(r1, r2, frac), lerp(g1, g2, frac), lerp(b1, b2, frac))))
	}
	return out
}

func lerp(a, b int, f float64) int { return a + int(f*float64(b-a)+0.5) }

// parseHex reads "#rrggbb". A malformed anchor yields black rather than a
// panic — a theme typo should dim the effect, not take the dashboard down.
func parseHex(s string) (r, g, b int) {
	s = strings.TrimPrefix(s, "#")
	if len(s) != 6 {
		return 0, 0, 0
	}
	v, err := strconv.ParseUint(s, 16, 32)
	if err != nil {
		return 0, 0, 0
	}
	return int(v>>16) & 0xff, int(v>>8) & 0xff, int(v) & 0xff
}

func hex(r, g, b int) string {
	return "#" + twoHex(r) + twoHex(g) + twoHex(b)
}

func twoHex(v int) string {
	if v < 0 {
		v = 0
	}
	if v > 255 {
		v = 255
	}
	s := strconv.FormatInt(int64(v), 16)
	if len(s) == 1 {
		return "0" + s
	}
	return s
}

// Default returns aitop's default (and, in v1, only) theme.
func Default() Theme { return BtopClassic }

// GaugeColor picks Good/Warn/Bad for a 0-100 percentage, matching btop's
// threshold convention (<50 good, <80 warn, else bad).
func (t Theme) GaugeColor(pct float64) lipgloss.Color {
	switch {
	case pct >= 80:
		return t.Bad
	case pct >= 50:
		return t.Warn
	default:
		return t.Good
	}
}

// ToolColor maps a Source.Name() (or a "unknown:<name>" fallback tag) to
// its identity color. Prefix-matches "unknown:" so every fallback-adapter
// process (aider, windsurf, opencode, ...) shares one neutral color until
// each gets a dedicated adapter and its own slot here.
func (t Theme) ToolColor(tool string) lipgloss.Color {
	switch {
	case tool == "claude-code":
		return t.ToolClaude
	case tool == "codex":
		return t.ToolCodex
	case tool == "cursor":
		return t.ToolCursor
	case tool == "cursor-agent":
		return t.ToolCursorAgent
	case tool == "opencode":
		return t.ToolOpencode
	default:
		return t.ToolUnknown
	}
}

// Box returns a lipgloss style for a bordered pane box, highlighted when
// focused.
func (t Theme) Box(title string, focused bool, width, height int) lipgloss.Style {
	border := t.Border
	if focused {
		border = t.BorderFocus
	}
	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(border).
		Foreground(t.Text).
		Width(width).
		Height(height).
		Padding(0, 1)
}
