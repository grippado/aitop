// Package ui holds the root Bubble Tea model. aitop's product is agent
// context, not system resources: the main area is a stack (or grid) of
// per-agent cards, and whole-machine CPU/MEM/NET is a condensed footer,
// not the headline.
package ui

import (
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/grippado/aitop/internal/domain"
	"github.com/grippado/aitop/internal/ui/panes/cards"
	"github.com/grippado/aitop/internal/ui/panes/system"
	"github.com/grippado/aitop/internal/ui/theme"
)

// PullFunc fetches the latest snapshot; supplied by main (the demo
// generator or the real collector).
type PullFunc func() domain.Snapshot

// Model is aitop's root Bubble Tea model.
type Model struct {
	theme    theme.Theme
	pull     PullFunc
	refresh  time.Duration
	snapshot domain.Snapshot

	toolFilter string
	sortCol    cards.SortColumn
	selected   int
	grid       bool // list (default) vs grid layout, toggled by 'v'
	paused     bool
	showHelp   bool
	quitting   bool

	// frame is the animation clock for anything on screen that moves (today:
	// the live-workflow card border). It advances one step per tick and is
	// handed to the renderers, which never read a clock themselves — that is
	// what keeps View() a pure function of Model and lets tests pin a frame.
	//
	// It deliberately does NOT advance while paused: pausing freezes the
	// snapshot, so the "there is live work here" border is frozen data too,
	// and animating it would keep asserting liveness the app stopped
	// verifying.
	frame int

	// cardScroll is how many lines the view is scrolled PAST the top of the
	// selected card. It exists because the selected card stopped being
	// guaranteed to fit: RFC 0005 expands a selected workflow card to every
	// one of its agents, and a nine-agent workflow makes a card taller than a
	// 40-line terminal. scrollOffset pins the selected card's first line to
	// the top of the window, so without this the card's tail was not merely
	// off-screen, it was UNREACHABLE — no key in the app could bring it into
	// view, since j/k move the selection rather than the window.
	//
	// It is reset to 0 by anything that changes which card is selected or how
	// tall cards are (j/k/f/o/v), so it can never survive as a stale offset
	// into a card it was not measured against. It is clamped against the real
	// overflow (maxCardScroll) both where it is set and where it is used, so a
	// terminal resize between the two cannot leave it out of range.
	cardScroll int

	width, height int
}

// cardScrollStep is how far one J/K (or PgDn/PgUp) press moves inside an
// oversized selected card. Lines, not pages: a card overflows the window by a
// handful of agent rows, so a full-page jump would skip the very rows the
// scroll exists to reach.
const cardScrollStep = 5

// New builds a Model driven by pull, polled every refresh interval.
func New(pull PullFunc, refresh time.Duration) Model {
	return Model{
		theme:   theme.Default(),
		pull:    pull,
		refresh: refresh,
		sortCol: cards.SortContext,
	}
}

type snapshotMsg domain.Snapshot
type tickMsg time.Time

func (m Model) Init() tea.Cmd {
	return tea.Batch(m.pullCmd(), tickCmd(m.refresh))
}

func (m Model) pullCmd() tea.Cmd {
	pull := m.pull
	return func() tea.Msg { return snapshotMsg(pull()) }
}

func tickCmd(d time.Duration) tea.Cmd {
	return tea.Tick(d, func(t time.Time) tea.Msg { return tickMsg(t) })
}

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		return m, nil
	case tickMsg:
		if m.paused {
			return m, tickCmd(m.refresh)
		}
		m.frame++
		return m, tea.Batch(m.pullCmd(), tickCmd(m.refresh))
	case snapshotMsg:
		m.snapshot = domain.Snapshot(msg)
		return m, nil
	case tea.KeyMsg:
		return m.handleKey(msg)
	}
	return m, nil
}

func (m Model) handleKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "q", "ctrl+c":
		m.quitting = true
		return m, tea.Quit
	case "j", "down":
		// Clamped HERE, not only in View. View's clamp runs on a value copy
		// and is thrown away with the frame, so an unclamped m.selected kept
		// climbing past the last card: on a 3-card board, ten "j" presses left
		// it at 10 and the next eight "k" presses moved nothing on screen. That
		// was survivable while every card fit; it is not now that "leave this
		// oversized card" is the gesture the layout depends on.
		if n := len(m.orderedCards()); m.selected < n-1 {
			m.selected++
		}
		m.cardScroll = 0
	case "k", "up":
		if m.selected > 0 {
			m.selected--
		}
		m.cardScroll = 0
	case "J", "pgdown":
		m.cardScroll = m.clampedCardScroll(m.cardScroll + cardScrollStep)
	case "K", "pgup":
		m.cardScroll = m.clampedCardScroll(m.cardScroll - cardScrollStep)
	case "f":
		m.toolFilter = nextFilter(m.toolFilter, m.snapshot)
		m.selected = 0
		m.cardScroll = 0
	case "o":
		m.sortCol = (m.sortCol + 1) % 4
		m.cardScroll = 0
	case "v":
		m.grid = !m.grid
		m.cardScroll = 0
	case "space":
		m.paused = !m.paused
	case "r":
		return m, m.pullCmd()
	case "?":
		m.showHelp = !m.showHelp
	}
	return m, nil
}

// nextFilter cycles through the distinct tool names present in the
// snapshot, plus "" (= all) as the last step of the cycle.
func nextFilter(cur string, snap domain.Snapshot) string {
	var names []string
	seen := map[string]bool{}
	for _, t := range snap.Tools {
		if !seen[t.Tool] {
			seen[t.Tool] = true
			names = append(names, t.Tool)
		}
	}
	names = append(names, "")
	for i, n := range names {
		if n == cur {
			return names[(i+1)%len(names)]
		}
	}
	if len(names) > 0 {
		return names[0]
	}
	return ""
}

func (m Model) View() string {
	if m.quitting {
		return ""
	}
	if m.showHelp {
		return m.helpView()
	}

	w := m.width
	if w == 0 {
		w = 100
	}

	var top []string
	if banner := degradedBanner(m.theme, m.snapshot); banner != "" {
		top = append(top, banner)
	}

	cs := m.orderedCards()
	m.selected = clampSelected(m.selected, len(cs))

	var cardsBlock string
	if len(cs) == 0 {
		cardsBlock = "no agent sessions detected yet"
	} else if m.grid {
		cardsBlock = cards.RenderGrid(m.theme, cs, m.selected, w, m.frame)
	} else {
		cardsBlock = cards.RenderList(m.theme, cs, m.selected, w, m.frame)
	}

	bottom := []string{system.RenderFooter(m.theme, m.snapshot, w), m.footerLine()}

	// tea.WithAltScreen() draws View()'s output verbatim, with no height
	// clamp of its own — confirmed in practice: on a terminal shorter than
	// the full card stack, the tail of the content simply fell off the
	// bottom of the alt-screen, unreachable no matter how the user
	// scrolled. cardsBlock is clipped to whatever vertical room survives
	// the fixed top/bottom sections, auto-scrolled to keep the selected
	// card on screen — every card stays reachable via j/k regardless of
	// terminal height, not just the ones that happen to fit.
	overhead := blockLines(top) + blockLines(bottom)
	var scrollNote string
	if m.height > 0 && len(cs) > 0 {
		availH := m.height - overhead
		// Re-clamped here and not merely where it is set: the window can be
		// resized after the keypress that set it, and a stale offset must
		// degrade to "top of the card", never to a window past its end.
		scroll := scrollOffset(cs, m.selected, m.grid, w) +
			min(m.cardScroll, maxCardScroll(cs, m.selected, m.grid, w, availH))
		cardsBlock, scrollNote = clipCardsVertically(cardsBlock, scroll, m.selected, len(cs), availH)
	}

	var sections []string
	sections = append(sections, top...)
	sections = append(sections, cardsBlock)
	if scrollNote != "" {
		sections = append(sections, scrollNote)
	}
	sections = append(sections, bottom...)

	return lipgloss.JoinVertical(lipgloss.Left, sections...)
}

// clipCardsVertically slices cardsBlock down to availH lines when it
// doesn't already fit, scrolled so the selected card's row is the topmost
// visible line — pinned to the bottom instead once scrolling further would
// leave blank space past the last row. No scroll state is stored on Model:
// since the visible window is a pure function of m.selected (which Update
// already persists via j/k), recomputing it fresh every View() call is
// simpler than tracking a separate offset and can't drift out of sync
// with the selection.
// scrollOffset returns the line index at which the selected card's row
// starts inside the rendered cards block.
//
// Cards stopped being uniformly tall with RFC 0004: in LIST layout a session
// that delegates to subagents/workflows grows one line per activity sub-row,
// so the old `row * cards.CardHeight` was no longer the offset of anything —
// it would have scrolled to a line in the middle of some earlier card and
// silently drifted further with every card that had activity. The offset is
// now the actual sum of the heights of the cards above the selection, taken
// from the same cards.CardHeightOf the renderer's own row count is derived
// from. Only the SELECTED card expands its workflow agents, and every card
// above the selection is by definition not selected — hence the constant
// false.
//
// GRID stays uniform: RenderGrid renders every card compact (activity shown
// as a count badge, no sub-rows), and packs two per row — unless it is too
// narrow for two columns, in which case it defers to RenderList and so must
// be measured as a list.
func scrollOffset(cs []cards.Card, selected int, grid bool, width int) int {
	if grid && !cards.GridFallsBackToList(width) {
		return (selected / 2) * cards.CardHeight
	}
	n := 0
	for i := 0; i < selected && i < len(cs); i++ {
		n += cards.CardHeightOf(cs[i], false)
	}
	return n
}

// orderedCards builds the card list in exactly the order View renders it —
// the single place that pipeline lives, so the key handler can measure the
// same board the renderer will draw instead of a lookalike of it.
func (m Model) orderedCards() []cards.Card {
	cs := cards.BuildCards(m.snapshot, m.toolFilter)
	cards.Sort(cs, m.sortCol)
	if !m.grid {
		// LIST layout nests spawned children under their parent (RFC 0003);
		// GRID stays flat (badge + provenance still show on each card). Done
		// before the selection clamp so m.selected indexes the final order
		// and the scroll math lines up.
		cs = cards.NestByParent(cs)
	}
	return cs
}

func clampSelected(selected, n int) int {
	if selected >= n {
		selected = n - 1
	}
	if selected < 0 {
		return 0
	}
	return selected
}

// viewWidth is View's width, including its fallback for a terminal that has
// not reported a size yet.
func (m Model) viewWidth() int {
	if m.width == 0 {
		return 100
	}
	return m.width
}

// cardsAvailH is the vertical room View gives the cards block: the terminal
// height minus the fixed sections above and below it. Recomputed from the
// same functions View renders, rather than approximated, because it is the
// divisor of the intra-card scroll clamp — an approximation here would let
// the offset run past the end of a card and blank the bottom of the screen.
func (m Model) cardsAvailH() int {
	overhead := 0
	if b := degradedBanner(m.theme, m.snapshot); b != "" {
		overhead += linesOf(b)
	}
	overhead += linesOf(system.RenderFooter(m.theme, m.snapshot, m.viewWidth()))
	overhead += linesOf(m.footerLine())
	return m.height - overhead
}

// clampedCardScroll bounds a proposed intra-card scroll to [0, overflow] for
// the card that is selected right now.
func (m Model) clampedCardScroll(v int) int {
	if v <= 0 {
		return 0
	}
	cs := m.orderedCards()
	selected := clampSelected(m.selected, len(cs))
	return min(v, maxCardScroll(cs, selected, m.grid, m.viewWidth(), m.cardsAvailH()))
}

// maxCardScroll is how many lines the SELECTED card overflows the visible
// window by — the exact range the intra-card scroll is allowed to cover, and 0
// whenever the card already fits (the ordinary case, where J/K do nothing at
// all rather than scrolling a card that has nothing hidden).
//
// It is derived from cards.CardHeightOf, the same predictor the renderer's own
// row count comes from, with selected=true for the selected card because that
// is what RenderList will be told about it. GRID is excluded on purpose: it
// renders every card compact and uniformly CardHeight tall, so no grid card
// can overflow a window that fits one row — unless it is too narrow for two
// columns, in which case it IS a list and is measured as one.
//
// The -1 mirrors clipCardsVertically: once the block is clipped at all, one of
// the available lines is spent on the scroll indicator.
func maxCardScroll(cs []cards.Card, selected int, grid bool, width, availH int) int {
	if selected < 0 || selected >= len(cs) || availH < 1 {
		return 0
	}
	if grid && !cards.GridFallsBackToList(width) {
		return 0
	}
	total := 0
	for i, c := range cs {
		total += cards.CardHeightOf(c, i == selected)
	}
	if total <= availH {
		return 0 // nothing is clipped; there is nothing to scroll
	}
	avail := availH - 1
	if avail < 1 {
		avail = 1
	}
	if h := cards.CardHeightOf(cs[selected], true); h > avail {
		return h - avail
	}
	return 0
}

func clipCardsVertically(cardsBlock string, scroll, selected, cardCount, availH int) (block, note string) {
	if availH < 1 {
		availH = 1
	}
	lines := strings.Split(cardsBlock, "\n")
	if len(lines) <= availH {
		return cardsBlock, ""
	}

	// One line reserved for the scroll indicator itself.
	availH--
	if availH < 1 {
		availH = 1
	}

	if maxScroll := len(lines) - availH; scroll > maxScroll {
		scroll = maxScroll
	}
	if scroll < 0 {
		scroll = 0
	}
	end := scroll + availH
	if end > len(lines) {
		end = len(lines)
	}

	// Both keys, because they do different things and this note appears at
	// exactly the moment the difference matters. It used to say "j/k to
	// scroll", which is the key that moves the SELECTION: a reader following
	// it inside a card taller than the window would jump the whole card
	// instead of scrolling within it — the one thing they were trying to do.
	note = fmt.Sprintf("[%d/%d sessions — j/k card · J/K inside]", selected+1, cardCount)
	return strings.Join(lines[scroll:end], "\n"), note
}

func linesOf(s string) int {
	if s == "" {
		return 0
	}
	return strings.Count(s, "\n") + 1
}

func blockLines(blocks []string) int {
	n := 0
	for _, b := range blocks {
		n += linesOf(b)
	}
	return n
}

func (m Model) footerLine() string {
	layout := "list"
	if m.grid {
		layout = "grid"
	}
	line := fmt.Sprintf("q quit · j/k move · J/K scroll card · f filter · o sort(%s) · v layout(%s) · space pause · r refresh · ? help", m.sortCol, layout)
	if m.toolFilter != "" {
		line = "[filter: " + m.toolFilter + "] " + line
	}
	if m.paused {
		line = "[PAUSED] " + line
	}
	return line
}

// degradedBanner surfaces any tool whose adapter reported a degraded-but-
// alive state (e.g. Cursor's log format changed) — the honesty rule that
// used to live in the process-table pane's per-tool notes.
func degradedBanner(th theme.Theme, snap domain.Snapshot) string {
	var notes []string
	for _, t := range snap.Tools {
		if t.Note != "" {
			notes = append(notes, "⚠ "+t.Tool+": "+t.Note)
		}
	}
	if len(notes) == 0 {
		return ""
	}
	style := lipgloss.NewStyle().Foreground(th.Warn)
	out := ""
	for i, n := range notes {
		if i > 0 {
			out += "\n"
		}
		out += style.Render(n)
	}
	return out
}

func (m Model) helpView() string {
	return `aitop — keybindings

  q / ctrl+c    quit
  j/k, arrows   move selection
  J/K, pgdn/up  scroll inside the selected card (when it is taller
                than the window — a selected workflow card expands
                every one of its agents)
  f             filter by tool
  o             cycle sort column (context / tokens / age / tool)
  v             toggle list/grid layout
  space         pause/resume refresh
  r             force refresh
  ?             toggle this help

Press ? again to return.
`
}
