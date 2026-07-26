package ui

import (
	"strconv"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/grippado/aitop/internal/domain"
	"github.com/grippado/aitop/internal/ui/panes/cards"
)

// fakeCardsBlock builds n synthetic "cards" of cards.CardHeight lines each,
// numbered so assertions can pinpoint exactly which lines survived
// clipping without depending on RenderCard's real output.
func fakeCardsBlock(n int) string {
	var lines []string
	for i := 0; i < n; i++ {
		for l := 0; l < cards.CardHeight; l++ {
			lines = append(lines, "card"+strconv.Itoa(i)+"-line"+strconv.Itoa(l))
		}
	}
	return strings.Join(lines, "\n")
}

func TestClipCardsVertically_FitsNoClipping(t *testing.T) {
	block := fakeCardsBlock(2)
	total := 2 * cards.CardHeight
	got, note := clipCardsVertically(block, 0, 0, 2, total)
	if got != block {
		t.Fatalf("expected unclipped block when it already fits")
	}
	if note != "" {
		t.Fatalf("expected no scroll note when unclipped, got %q", note)
	}
}

func TestClipCardsVertically_ScrollsToSelectedTop_List(t *testing.T) {
	block := fakeCardsBlock(5)
	availH := cards.CardHeight + 2 // room for ~1 card plus a sliver, list mode (1 card/row)

	got, note := clipCardsVertically(block, scrollOffset(uniformCards(5), 2, false, 200), 2, 5, availH)
	if note == "" {
		t.Fatalf("expected a scroll note once content is clipped")
	}
	lines := strings.Split(got, "\n")
	if lines[0] != "card2-line0" {
		t.Fatalf("expected the selected card's row to be the topmost visible line, got %q", lines[0])
	}
}

func TestClipCardsVertically_PinsToBottomNearEnd(t *testing.T) {
	block := fakeCardsBlock(5)
	total := 5 * cards.CardHeight
	availH := cards.CardHeight + 2

	// Selecting the last card would scroll past the end if not clamped.
	got, _ := clipCardsVertically(block, scrollOffset(uniformCards(5), 4, false, 200), 4, 5, availH)
	lines := strings.Split(got, "\n")
	wantLastLine := "card4-line" + strconv.Itoa(cards.CardHeight-1)
	if lines[len(lines)-1] != wantLastLine {
		t.Fatalf("expected clipping to pin to the bottom, last line = %q, want %q", lines[len(lines)-1], wantLastLine)
	}
	if len(lines) != availH-1 { // -1: one line reserved for the scroll note
		t.Fatalf("expected exactly availH-1 lines, got %d", len(lines))
	}
	_ = total
}

// fakeGridBlock builds rows of cards.CardHeight lines each, the shape
// cards.RenderGrid actually produces: two cards packed side by side per
// row, so row r's lines represent BOTH card 2r and card 2r+1 at once —
// unlike fakeCardsBlock, which is list-shaped (one row per card).
func fakeGridBlock(rows int) string {
	var lines []string
	for r := 0; r < rows; r++ {
		for l := 0; l < cards.CardHeight; l++ {
			lines = append(lines, "row"+strconv.Itoa(r)+"-line"+strconv.Itoa(l))
		}
	}
	return strings.Join(lines, "\n")
}

func TestClipCardsVertically_GridModeTwoPerRow(t *testing.T) {
	block := fakeGridBlock(2) // card indices 0,1 -> row 0; card index 2 -> row 1
	availH := cards.CardHeight + 1

	// Selecting card index 2 (row 1 in grid mode, since row = selected/2)
	// should scroll to row 1, not to a line offset as if it were list
	// mode's row 2.
	got, _ := clipCardsVertically(block, scrollOffset(uniformCards(3), 2, true, 200), 2, 3, availH)
	lines := strings.Split(got, "\n")
	if lines[0] != "row1-line0" {
		t.Fatalf("expected grid-mode scroll to land on row 1, got %q", lines[0])
	}
}

// uniformCards builds n cards with no delegated activity — every one exactly
// cards.CardHeight tall, matching the synthetic blocks above.
func uniformCards(n int) []cards.Card {
	return make([]cards.Card, n)
}

// TestScrollOffset_UniformCardsMatchTheOldMultiplication pins the pre-RFC-0004
// behaviour as the special case it now is: with no activity anywhere, summing
// heights is still row * CardHeight.
func TestScrollOffset_UniformCardsMatchTheOldMultiplication(t *testing.T) {
	cs := uniformCards(5)
	if got, want := scrollOffset(cs, 3, false, 200), 3*cards.CardHeight; got != want {
		t.Fatalf("scrollOffset() = %d, want %d", got, want)
	}
}

// TestScrollOffset_AccountsForVariableCardHeights is the regression this
// change exists to prevent: a card that grew activity sub-rows pushes every
// card below it further down, and scrolling must follow it exactly rather
// than land mid-card.
func TestScrollOffset_AccountsForVariableCardHeights(t *testing.T) {
	cs := uniformCards(3)
	cs[0].Subagents = []domain.SubagentInfo{{ID: "a"}, {ID: "b"}}
	cs[1].Workflows = []domain.WorkflowInfo{{ID: "wf_1"}}

	want := cards.CardHeightOf(cs[0], false) + cards.CardHeightOf(cs[1], false)
	if want <= 2*cards.CardHeight {
		t.Fatalf("test setup: expected the activity cards to be taller than the base height")
	}
	if got := scrollOffset(cs, 2, false, 200); got != want {
		t.Fatalf("scrollOffset() = %d, want %d (the real summed heights of the cards above)", got, want)
	}
}

// TestScrollOffset_GridIgnoresActivityHeight: GRID renders every card compact
// (count badge, no sub-rows), so its rows stay uniform even when the cards
// have activity — measuring them as a variable-height list would scroll wrong.
func TestScrollOffset_GridIgnoresActivityHeight(t *testing.T) {
	cs := uniformCards(4)
	cs[0].Subagents = []domain.SubagentInfo{{ID: "a"}, {ID: "b"}, {ID: "c"}}

	if got, want := scrollOffset(cs, 2, true, 200), 1*cards.CardHeight; got != want {
		t.Fatalf("scrollOffset() = %d, want %d", got, want)
	}
}

// TestScrollOffset_NarrowGridIsMeasuredAsAList: RenderGrid gives up on two
// columns below a width threshold and defers to RenderList — variable heights
// and one card per row. The scroll math has to follow that fallback.
func TestScrollOffset_NarrowGridIsMeasuredAsAList(t *testing.T) {
	cs := uniformCards(4)
	cs[0].Subagents = []domain.SubagentInfo{{ID: "a"}}

	const narrow = 40 // 40/2-1 = 19 < 24, so RenderGrid falls back to RenderList
	if !cards.GridFallsBackToList(narrow) {
		t.Fatalf("test setup: expected width %d to fall back to list", narrow)
	}
	want := cards.CardHeightOf(cs[0], false) + cards.CardHeight
	if got := scrollOffset(cs, 2, true, narrow); got != want {
		t.Fatalf("scrollOffset() = %d, want %d (list math, since grid fell back)", got, want)
	}
}

// --- RFC 0005: a selected card can now be taller than the whole window -----

// workflowCards builds n cards, the one at index `fat` carrying a workflow
// with `agents` agents — the shape that makes a SELECTED card outgrow the
// viewport, since a selected workflow card expands every agent it has.
func workflowCards(n, fat, agents int) []cards.Card {
	cs := make([]cards.Card, n)
	w := domain.WorkflowInfo{ID: "wf_7", Name: "impl", AgentsRead: true}
	for i := 0; i < agents; i++ {
		w.Agents = append(w.Agents, domain.SubagentInfo{ID: strconv.Itoa(i)})
	}
	cs[fat].Workflows = []domain.WorkflowInfo{w}
	return cs
}

// variableCardsBlock renders the synthetic stand-in for RenderList's output:
// CardHeightOf lines per card, numbered, with the selected card measured as
// selected — exactly what the real renderer emits, line for line.
func variableCardsBlock(cs []cards.Card, selected int) string {
	var lines []string
	for i, c := range cs {
		h := cards.CardHeightOf(c, i == selected)
		for l := 0; l < h; l++ {
			lines = append(lines, "card"+strconv.Itoa(i)+"-line"+strconv.Itoa(l))
		}
	}
	return strings.Join(lines, "\n")
}

// TestMaxCardScroll_IsZeroWhenTheSelectedCardFits: J/K must be inert on an
// ordinary board, not scroll a card that has nothing hidden.
func TestMaxCardScroll_IsZeroWhenTheSelectedCardFits(t *testing.T) {
	cs := uniformCards(5)
	if got := maxCardScroll(cs, 2, false, 200, 3*cards.CardHeight); got != 0 {
		t.Fatalf("maxCardScroll() = %d, want 0 — the selected card already fits", got)
	}
	// Nothing clipped at all: the whole board fits, so there is no window to
	// move even though a single card is bigger than one third of it.
	if got := maxCardScroll(cs, 2, false, 200, 5*cards.CardHeight); got != 0 {
		t.Fatalf("maxCardScroll() = %d, want 0 when the whole block fits", got)
	}
}

func TestMaxCardScroll_GridNeverScrollsInsideACard(t *testing.T) {
	cs := workflowCards(4, 1, 40)
	if got := maxCardScroll(cs, 1, true, 200, 20); got != 0 {
		t.Fatalf("maxCardScroll() = %d, want 0 — GRID renders every card compact and uniform", got)
	}
	// Too narrow for two columns: RenderGrid defers to RenderList, so the
	// measurement has to follow it there.
	if got := maxCardScroll(cs, 1, true, 30, 20); got == 0 {
		t.Fatalf("maxCardScroll() = 0, but a narrow grid IS a list and its selected card overflows")
	}
}

// TestCardScroll_ReachesTheTailOfAnOversizedSelectedCard is the regression
// this round is really about. A selected workflow card with 40 agents is
// taller than the window; scrollOffset pins its FIRST line to the top, so
// before the intra-card scroll existed its last rows could not be brought on
// screen by any key in the app.
func TestCardScroll_ReachesTheTailOfAnOversizedSelectedCard(t *testing.T) {
	const selected, agents, availH = 1, 40, 30
	cs := workflowCards(3, selected, agents)
	block := variableCardsBlock(cs, selected)
	h := cards.CardHeightOf(cs[selected], true)
	if h <= availH {
		t.Fatalf("test is not exercising the case: card is %d lines, window %d", h, availH)
	}
	lastLine := "card" + strconv.Itoa(selected) + "-line" + strconv.Itoa(h-1)

	base := scrollOffset(cs, selected, false, 200)
	got, _ := clipCardsVertically(block, base, selected, len(cs), availH)
	if strings.Contains(got, lastLine) {
		t.Fatalf("precondition failed: the card's last line was already visible")
	}

	max := maxCardScroll(cs, selected, false, 200, availH)
	if max <= 0 {
		t.Fatalf("maxCardScroll() = %d, want the card's overflow", max)
	}
	got, _ = clipCardsVertically(block, base+max, selected, len(cs), availH)
	if !strings.Contains(got, lastLine) {
		t.Fatalf("scrolled by maxCardScroll()=%d and the card's last line %q is still unreachable:\n%s", max, lastLine, got)
	}
	// And scrolling by the maximum must not run PAST the card either — the
	// window is still inside the selection, never blank space beyond it.
	first := strings.Split(got, "\n")[0]
	if !strings.HasPrefix(first, "card"+strconv.Itoa(selected)+"-") {
		t.Fatalf("scrolling to the maximum left the selected card entirely: top line %q", first)
	}
}

// TestHandleKey_CardScrollIsBoundedAndResetBySelection: the offset can never
// be negative, never exceed the overflow, and never survive a move to another
// card (where it would be an offset into a card it was not measured against).
func TestHandleKey_CardScrollIsBoundedAndResetBySelection(t *testing.T) {
	m := New(func() domain.Snapshot { return domain.Snapshot{} }, time.Second)
	m.width, m.height = 200, 30
	w := domain.WorkflowInfo{ID: "wf_7", Name: "impl", AgentsRead: true}
	for i := 0; i < 40; i++ {
		w.Agents = append(w.Agents, domain.SubagentInfo{ID: strconv.Itoa(i)})
	}
	m.snapshot = domain.Snapshot{Sessions: []domain.SessionInfo{
		{Tool: "claude-code", ID: "s1", PID: 1, Alive: true, Status: "busy", Workflows: []domain.WorkflowInfo{w}},
		{Tool: "claude-code", ID: "s2", PID: 2, Alive: true, Status: "busy"},
	}}

	press := func(mm Model, key string) Model {
		next, _ := mm.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(key)})
		return next.(Model)
	}

	m = press(m, "K")
	if m.cardScroll != 0 {
		t.Fatalf("cardScroll = %d after scrolling up from the top, want 0", m.cardScroll)
	}
	for i := 0; i < 50; i++ {
		m = press(m, "J")
	}
	max := maxCardScroll(m.orderedCards(), m.selected, m.grid, m.viewWidth(), m.cardsAvailH())
	if max <= 0 {
		t.Fatalf("the fixture's selected card does not overflow (max=%d); the test proves nothing", max)
	}
	if m.cardScroll != max {
		t.Fatalf("cardScroll = %d after 50 presses, want it clamped to the overflow %d", m.cardScroll, max)
	}
	if m = press(m, "j"); m.cardScroll != 0 {
		t.Fatalf("cardScroll = %d after moving to another card, want it reset", m.cardScroll)
	}
}

// TestView_OversizedSelectedCardStillRendersItsHead: the default (unscrolled)
// view of a card that does not fit shows its TOP — the header that says which
// session it is — not an arbitrary middle.
func TestView_OversizedSelectedCardStillRendersItsHead(t *testing.T) {
	const selected, availH = 0, 24
	cs := workflowCards(2, selected, 40)
	block := variableCardsBlock(cs, selected)

	got, note := clipCardsVertically(block, scrollOffset(cs, selected, false, 200), selected, len(cs), availH)
	if note == "" {
		t.Fatalf("expected a scroll note once the block is clipped")
	}
	if first := strings.Split(got, "\n")[0]; first != "card0-line0" {
		t.Fatalf("top visible line = %q, want the selected card's first line", first)
	}
}

// TestHandleKey_SelectionNeverClimbsPastTheLastCard: View's clamp runs on a
// value copy and is discarded with the frame, so an unbounded m.selected++
// left the model's selection at 10 on a 3-card board — and the next eight "k"
// presses moved nothing. Harmless while every card fit; not harmless now that
// "get out of this oversized card" is the gesture the layout leans on.
func TestHandleKey_SelectionNeverClimbsPastTheLastCard(t *testing.T) {
	m := New(func() domain.Snapshot { return domain.Snapshot{} }, time.Second)
	m.width, m.height = 200, 60
	m.snapshot = domain.Snapshot{Sessions: []domain.SessionInfo{
		{Tool: "claude-code", ID: "s1", PID: 1, Alive: true, Status: "busy"},
		{Tool: "claude-code", ID: "s2", PID: 2, Alive: true, Status: "busy"},
		{Tool: "claude-code", ID: "s3", PID: 3, Alive: true, Status: "busy"},
	}}
	if n := len(m.orderedCards()); n != 3 {
		t.Fatalf("fixture built %d cards, want 3", n)
	}
	for i := 0; i < 10; i++ {
		next, _ := m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}})
		m = next.(Model)
	}
	if m.selected != 2 {
		t.Fatalf("selected = %d after ten j presses on a 3-card board, want 2", m.selected)
	}
	next, _ := m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'k'}})
	if m = next.(Model); m.selected != 1 {
		t.Fatalf("selected = %d after one k, want 1 — the cursor must move on the FIRST press back", m.selected)
	}
}
