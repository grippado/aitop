package widgets

import (
	"reflect"
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
)

func TestWrap(t *testing.T) {
	cases := []struct {
		name         string
		text         string
		width, maxLn int
		want         []string
	}{
		{"empty", "", 10, 2, nil},
		{"fits one line", "hello world", 20, 2, []string{"hello world"}},
		{
			"wraps across exactly maxLines with no leftover",
			"one two three four", 8, 2,
			[]string{"one two", "three…"},
		},
		{
			"fewer than maxLines when short",
			"short text", 20, 4,
			[]string{"short text"},
		},
		{
			"truncates with ellipsis when text exceeds maxLines*width",
			"aaaa bbbb cccc dddd eeee ffff", 9, 2,
			[]string{"aaaa bbbb", "cccc ddd…"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Wrap(c.text, c.width, c.maxLn)
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("Wrap(%q, %d, %d) = %#v, want %#v", c.text, c.width, c.maxLn, got, c.want)
			}
		})
	}
}

// truncCorpus is the input matrix both truncation tests run over. Its whole
// point is the double-width runes: the ASCII cases pass under a rune-counting
// implementation too, which is exactly why the bug survived a green suite.
var truncCorpus = []string{
	"",
	"a",
	"short",
	"/Users/x/www/personal/vozes.social",
	"Mapeia o repo e desenha o contrato do F2.5 (papéis/root, moderação, cor da voz, i18n…)",
	"fases: Mapa · Design · Plano",
	"🚀🚀🚀🚀🚀🚀🚀🚀🚀🚀🚀🚀🚀🚀🚀🚀🚀🚀🚀🚀",
	"日本語のテキストはとても幅が広い",
	"mixed 日本語 and 🚀 and ascii tail",
}

// TestTruncateRight_NeverExceedsItsColumnBudget is the property the card
// geometry rests on. Every caller renders the result into a fixed .Width()
// box, so a return one column too wide does not look wrong — it WRAPS, the
// card grows a line CardHeightOf never counted, and scrollOffset/maxCardScroll
// silently start measuring a card that isn't there.
//
// The old implementation measured in columns and cut by rune index; with
// double-width runes it returned MORE than max, and in the degenerate branch
// ("keep" past the rune count) it returned "…" plus the entire input — wider
// than what it was asked to shorten.
func TestTruncateRight_NeverExceedsItsColumnBudget(t *testing.T) {
	for _, s := range truncCorpus {
		for max := 0; max <= 40; max++ {
			got := TruncateRight(s, max)
			if w := lipgloss.Width(got); w > max {
				t.Fatalf("TruncateRight(%q, %d) = %q, %d columns wide — over budget", s, max, got, w)
			}
			if lipgloss.Width(s) <= max && got != s {
				t.Fatalf("TruncateRight(%q, %d) = %q, a string that fits must come back untouched", s, max, got)
			}
		}
	}
}

// TestTruncate_KeepsTheHeadWithinBudget: the mirror function, same budget
// property, plus the reason it exists — the label at the left end survives.
func TestTruncate_KeepsTheHeadWithinBudget(t *testing.T) {
	for _, s := range truncCorpus {
		for max := 0; max <= 40; max++ {
			got := Truncate(s, max)
			if w := lipgloss.Width(got); w > max {
				t.Fatalf("Truncate(%q, %d) = %q, %d columns wide — over budget", s, max, got, w)
			}
		}
	}
	if got := Truncate("fases: Mapa · Design · Plano", 14); !strings.HasPrefix(got, "fases: ") {
		t.Fatalf("Truncate() = %q, the label a row leads with is the one thing it must not lose", got)
	}
	if got := TruncateRight("fases: Mapa · Design · Plano", 14); strings.HasPrefix(got, "fases: ") {
		t.Fatalf("TruncateRight() = %q, this one keeps the TAIL — the two must not be the same function", got)
	}
}
