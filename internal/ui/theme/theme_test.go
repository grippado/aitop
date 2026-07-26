package theme

import (
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
)

// TestActivityGradient_FollowsTheDetectedColorProfile: which ramp to use is a
// READING of the terminal (lipgloss already detected the profile), never a
// guess from $TERM. A 256-color terminal must get the discrete xterm ramp —
// handing it the 24-bit one would quantize a 24-step fade into a near-constant
// run and the animation would simply not be visible.
func TestActivityGradient_FollowsTheDetectedColorProfile(t *testing.T) {
	th := Default()
	restore := lipgloss.ColorProfile()
	t.Cleanup(func() { lipgloss.SetColorProfile(restore) })

	lipgloss.SetColorProfile(termenv.TrueColor)
	if got := th.ActivityGradient(); len(got) != len(th.ActivityRampTrue) || got[0] != th.ActivityRampTrue[0] {
		t.Fatalf("truecolor terminal got the fallback ramp, want the 24-bit one")
	}

	for _, p := range []termenv.Profile{termenv.ANSI256, termenv.ANSI, termenv.Ascii} {
		lipgloss.SetColorProfile(p)
		got := th.ActivityGradient()
		if len(got) != len(th.ActivityRampANSI) || got[0] != th.ActivityRampANSI[0] {
			t.Fatalf("profile %v got the truecolor ramp, want the xterm fallback", p)
		}
	}
}

// TestActivityRamps_AreUsableAndCyclic: both ramps must have enough distinct
// steps to read as motion, and must close on themselves — the animation walks
// them forever, so a hard jump between the last and first entry would show up
// as a visible seam once per lap.
func TestActivityRamps_AreUsableAndCyclic(t *testing.T) {
	th := Default()

	for name, ramp := range map[string][]lipgloss.Color{
		"truecolor": th.ActivityRampTrue,
		"ansi":      th.ActivityRampANSI,
	} {
		distinct := map[lipgloss.Color]bool{}
		for _, c := range ramp {
			distinct[c] = true
		}
		if len(distinct) < 4 {
			t.Fatalf("%s ramp has %d distinct colors, too few to read as movement", name, len(distinct))
		}
	}

	ramp := th.ActivityRampTrue
	if len(ramp) < 8 {
		t.Fatalf("truecolor ramp has only %d steps, want a smooth fade", len(ramp))
	}
	for i, c := range ramp {
		if !strings.HasPrefix(string(c), "#") || len(string(c)) != 7 {
			t.Fatalf("truecolor ramp[%d] = %q, want a #rrggbb literal", i, c)
		}
	}
	// Cyclic: the step from the last entry back to the first must be no
	// bigger than the biggest step inside the ramp.
	var maxStep int
	for i := 1; i < len(ramp); i++ {
		if d := colorDistance(ramp[i-1], ramp[i]); d > maxStep {
			maxStep = d
		}
	}
	// (+3 of slack: the interpolation rounds each of the three channels
	// independently, so an identically-sized step can land one unit off per
	// channel. The point of the assertion is that the wrap is a NORMAL step,
	// not a jump back across the whole ramp.)
	if wrap := colorDistance(ramp[len(ramp)-1], ramp[0]); wrap > maxStep+3 {
		t.Fatalf("wrap-around step is %d vs a max in-ramp step of %d — the animation would show a seam", wrap, maxStep)
	}
}

func TestRampFromAnchors_DegradesInsteadOfPanicking(t *testing.T) {
	if got := rampFromAnchors(nil, 8); got != nil {
		t.Fatalf("rampFromAnchors(no anchors) = %v, want nil", got)
	}
	if got := rampFromAnchors([]string{"#ffffff"}, 0); got != nil {
		t.Fatalf("rampFromAnchors(0 steps) = %v, want nil", got)
	}
	// A malformed anchor dims the effect; it does not take the dashboard down.
	if got := rampFromAnchors([]string{"nope", "#ffffff"}, 4); len(got) != 4 {
		t.Fatalf("rampFromAnchors(bad anchor) = %v, want 4 steps anyway", got)
	}
}

func colorDistance(a, b lipgloss.Color) int {
	r1, g1, b1 := parseHex(string(a))
	r2, g2, b2 := parseHex(string(b))
	return abs(r1-r2) + abs(g1-g2) + abs(b1-b2)
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
