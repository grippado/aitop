package cards

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"

	"github.com/grippado/aitop/internal/domain"
	"github.com/grippado/aitop/internal/ui/theme"
	"github.com/grippado/aitop/internal/ui/widgets"
)

const gutterWidth = 11

// midLines is the height of the card's middle zone — the gutter and the
// last-action body are both laid out to exactly this many lines. Last action
// gets all 6 to itself now that neither the context reading (moved to the
// footer) nor the state badge (moved into the gutter) shares the block: room
// enough to actually read a wrapped tool call or thinking snippet, not just
// its first couple of words. The gutter's tallest variant is built to fit in
// the same 6 (see renderGutter), so this stays a constant and CardHeight
// keeps its meaning.
const midLines = 6

// CardHeight is the line count of a card with NO delegated activity — the
// fixed frame every card starts from (title 1 + rule 1 + mid 6 (actionLines)
// + rule 1 + pills 1 + context 1 + expanded 1 = 12 content lines, + 2 for the
// rounded border; Padding(0, 1) is horizontal-only, so it adds no vertical
// lines). Confirmed empirically, not just derived: a dedicated test renders a
// real card and counts newlines.
//
// RFC 0004 made cards variable-height in LIST layout: a session that
// delegates to subagents/workflows grows one line per activity sub-row below
// the footer. Reserving those lines on every card instead was rejected —
// most sessions delegate nothing, and a fixed taller card would spend the
// terminal's scarcest resource (vertical room) on blank space. So this
// constant is no longer the whole story: the exact height of a rendered card
// is CardHeightOf(c, selected), and model.go's scroll math sums those rather
// than multiplying by this. CardHeight remains exact for GRID (which renders
// every card compact, activity collapsed into a count badge) and for any card
// with no activity at all.
const CardHeight = 14

// CardHeightOf is the exact line count RenderCard produces for this card in
// LIST layout — CardHeight plus one line per delegated-activity sub-row.
// selected must be the same value RenderCard is given, because a selected
// card expands its workflows' agents into sub-rows. Derived from the very
// same activityRows() the renderer consumes, so the two can't drift.
func CardHeightOf(c Card, selected bool) int {
	return CardHeight + len(activityRows(c, selected))
}

// RenderList stacks cards full-width, one per row — the guaranteed layout
// (v1's default). selected is an index into cs. Every card renders its
// usage detail expanded — there is no collapsed mode. frame is the caller's
// animation counter (see RenderCard); it only affects cards whose border is
// animating.
func RenderList(th theme.Theme, cs []Card, selected int, width, frame int) string {
	var blocks []string
	for i, c := range cs {
		pad := c.Depth * indentPerDepth
		block := RenderCard(th, c, width-pad, i == selected, frame)
		if pad > 0 {
			block = indentBlock(th, block, pad)
		}
		blocks = append(blocks, block)
	}
	return lipgloss.JoinVertical(lipgloss.Left, blocks...)
}

// indentPerDepth is the left gutter, in columns, a spawned child is inset
// per nesting level in LIST layout — enough to read as "under" its parent
// without stealing card width.
const indentPerDepth = 3

// indentBlock left-pads every line of a rendered card by pad columns, with
// a dim vertical guide in the first column so a nested (spawned) child reads
// as belonging to the card above it. It adds no LINES — height stays
// CardHeight — so model.go's scroll math (row * CardHeight) is untouched;
// the card itself was already rendered pad columns narrower to keep the
// total width constant.
func indentBlock(th theme.Theme, block string, pad int) string {
	if pad < 1 {
		return block
	}
	guide := lipgloss.NewStyle().Foreground(th.Border).Render("│")
	prefix := guide + strings.Repeat(" ", pad-1)
	lines := strings.Split(block, "\n")
	for i, ln := range lines {
		lines[i] = prefix + ln
	}
	return strings.Join(lines, "\n")
}

// RenderGrid packs cards two-per-row, half width each — best-effort layout
// toggled via 'v'. Falls back gracefully to a ragged last row when the
// count is odd.
func RenderGrid(th theme.Theme, cs []Card, selected int, width, frame int) string {
	if GridFallsBackToList(width) {
		// Not enough room for two columns — list mode is the honest
		// answer here rather than a mangled grid.
		return RenderList(th, cs, selected, width, frame)
	}
	colWidth := width/2 - 1

	var rows []string
	for i := 0; i < len(cs); i += 2 {
		left := renderCard(th, cs[i], colWidth, i == selected, true, frame)
		if i+1 < len(cs) {
			right := renderCard(th, cs[i+1], colWidth, i+1 == selected, true, frame)
			rows = append(rows, lipgloss.JoinHorizontal(lipgloss.Top, left, " ", right))
		} else {
			rows = append(rows, left)
		}
	}
	return lipgloss.JoinVertical(lipgloss.Left, rows...)
}

// GridFallsBackToList reports whether RenderGrid at this width would give up
// on two columns and defer to RenderList. Exported because model.go's scroll
// math has to know which layout it is actually measuring: GRID rows are a
// uniform CardHeight, LIST rows are not (see CardHeightOf).
func GridFallsBackToList(width int) bool { return width/2-1 < 24 }

// RenderCard draws one card in three vertically stacked zones, each
// directly abutting the next full-width rule with no blank-line padding
// (tried once with breathing room around the rules, but tighter reads
// cleaner): a header (always a title — the real one, or a computed
// fallback, see renderTitle), a body (a narrow gutter — tokens, then the
// state badge below them, as its own small chip rather than sharing a
// line with the action text — a vertical divider, and last-action text
// using the entire remaining height), and a footer (the tool/model/cwd
// pill, the context-window reading, and the 5h/7d usage detail) — there
// is no collapsed mode, every card always shows all three.
//
// lipgloss width arithmetic (verified empirically, not assumed): the final
// rendered block's total width = Style.Width(n) + 2 (the rounded border,
// one column each side). Padding is spent OUT OF n, not added on top. So
// to make the final card exactly `width` columns wide: the value handed
// to .Width() is `width - 2` (styleWidth), and the actual text budget
// available to content lines is `styleWidth - 2` for Padding(0, 1), i.e.
// `width - 4` (textWidth).
//
// frame is the caller's monotonically increasing animation counter (one step
// per UI tick). It is a PARAMETER, never a clock read in here: the render has
// to stay a pure function of (theme, card, width, selection, frame) so a test
// can pin a frame and get the same bytes every time.
func RenderCard(th theme.Theme, c Card, width int, selected bool, frame int) string {
	return renderCard(th, c, width, selected, false, frame)
}

// renderCard is RenderCard with the layout knob LIST and GRID disagree on.
// compact = GRID: there is no horizontal room for activity sub-rows at half
// width, so delegated activity collapses into the header count badge
// ("◇3 ⧉1") and the card keeps its uniform CardHeight. compact = false =
// LIST: full sub-rows below the footer, variable height.
func renderCard(th theme.Theme, c Card, width int, selected, compact bool, frame int) string {
	borderColor := th.ToolColor(c.Tool)
	if selected {
		borderColor = th.Accent
	}

	styleWidth := width - 2
	if styleWidth < 4 {
		styleWidth = 4
	}
	textWidth := styleWidth - 2
	if textWidth < 20 {
		textWidth = 20
	}
	bodyWidth := textWidth - gutterWidth - 2 // divider "│" + 1 space
	if bodyWidth < 10 {
		bodyWidth = 10
	}

	gutter := renderGutter(th, c)
	body := renderBody(c, bodyWidth, midLines)

	// Clamped, not just padded: the gutter's tallest variant (tree aggregate,
	// see renderGutter) fills midLines exactly, and a gutter one line taller
	// than the body would index past bodyLines below. The clamp keeps that a
	// visual truncation instead of a panic.
	gutterLines := padLines(gutter, midLines)[:midLines]
	bodyLines := padLines(body, midLines)[:midLines]

	var mid []string
	divider := lipgloss.NewStyle().Foreground(th.Border).Render("│")
	for i := range gutterLines {
		mid = append(mid, lipgloss.NewStyle().Width(gutterWidth).Render(gutterLines[i])+divider+" "+bodyLines[i])
	}

	rule := lipgloss.NewStyle().Foreground(th.Border).Render(strings.Repeat("─", textWidth))

	var lines []string
	lines = append(lines, renderTitle(th, c, textWidth, compact, selected))
	lines = append(lines, rule)
	lines = append(lines, mid...)
	lines = append(lines, rule)
	lines = append(lines, renderPills(c, textWidth))
	lines = append(lines, renderContextOrFallback(th, c, textWidth))
	lines = append(lines, renderExpanded(th, c))
	if !compact {
		lines = append(lines, renderActivity(th, c, textWidth, selected)...)
	}

	content := lipgloss.JoinVertical(lipgloss.Left, lines...)

	if ramp := animatedBorderRamp(th, c); ramp != nil {
		// Same padding and same Width as the solid path below — only the
		// border itself is drawn by hand, so the block's geometry is
		// identical either way (pinned by
		// TestGradientBorder_MatchesTheSolidBorderGeometry).
		inner := lipgloss.NewStyle().Padding(0, 1).Width(styleWidth).Render(content)
		return gradientBorder(inner, ramp, frame)
	}

	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(borderColor).
		Padding(0, 1).
		Width(styleWidth).
		Render(content)
}

// ---------------------------------------------------------------------------
// Animated border (RFC 0004 follow-up): meaning first, decoration second.
// ---------------------------------------------------------------------------

// animatedBorderRamp decides whether this card's border animates, and returns
// the color ramp to animate it with — nil meaning "draw the ordinary solid
// border".
//
// The rule is the house rule, and it is the whole justification for the
// effect existing: the gradient is not chrome, it is a READING. It lights up
// only while the card has at least one workflow agent the workflow's own
// journal.jsonl reports as started-and-not-yet-finished. A workflow that
// finished, or one with no journal to speak for it (state ""), gets the plain
// tool color — the border says "there is live work under this card right
// now", so it must never glow off a stale mtime, a guess, or the mere
// existence of a workflow directory.
//
// Liveness now outranks selection, reversing this function's first cut. The
// original reasoning (selection is unique on the board, so it should own the
// border) was sound in the abstract and wrong in practice: the selected card
// is the one card the user is deliberately looking at, so making it the one
// card that can never animate hid the effect exactly where it was wanted —
// observed live, on a board whose only running workflow sat under the cursor.
// Selection did not lose its channel, it moved to a better one: renderTitle
// draws an Accent selection marker on the selected card's header, which is
// legible under any border and, unlike a border color, does not have to
// compete with a reading. A selected card with live work therefore animates
// AND shows the marker; a selected card without live work keeps the solid
// Accent border it always had.
func animatedBorderRamp(th theme.Theme, c Card) []lipgloss.Color {
	if !hasRunningWorkflowAgent(c) {
		return nil
	}
	ramp := th.ActivityGradient()
	if len(ramp) == 0 {
		return nil
	}
	return ramp
}

// hasRunningWorkflowAgent reports whether any workflow agent on this card is
// in the RUNNING state — which the adapter sets only from a journal entry
// that started without a matching result. domain.SubagentRunning is the only
// value that counts: "" is "nothing on disk said either way" and must not
// light the border.
func hasRunningWorkflowAgent(c Card) bool {
	for _, w := range c.Workflows {
		for _, a := range w.Agents {
			if a.State == domain.SubagentRunning {
				return true
			}
		}
	}
	return false
}

// gradientBorder wraps an already-padded, already-Width()-ed inner block in a
// rounded border whose color walks the ramp around the perimeter, offset by
// frame.
//
// It exists because lipgloss's own border takes exactly one BorderForeground
// for the whole box, which cannot express a gradient. The glyphs are taken
// from lipgloss.RoundedBorder() rather than typed out here, so the animated
// border is character-for-character the same box as the solid one; the block
// it returns is inner's width + 2 columns and inner's height + 2 lines, which
// is precisely what Border() would have produced — the grid layout and the
// scroll math in model.go depend on that and a test enforces it.
func gradientBorder(inner string, ramp []lipgloss.Color, frame int) string {
	if len(ramp) == 0 {
		// No ramp, nothing to paint with. renderCard never gets here (it
		// checks first), but the helper stays total rather than trusting it.
		return inner
	}
	b := lipgloss.RoundedBorder()
	lines := strings.Split(inner, "\n")
	innerW := lipgloss.Width(inner)
	fullW := innerW + 2
	fullH := len(lines) + 2

	// Perimeter walked clockwise from the top-left corner: the top row, the
	// right column, the bottom row right-to-left, then the left column
	// bottom-to-top. One full trip around the card is one full trip through
	// the ramp, so the fade reads as continuous rather than repeating.
	perim := 2*fullW + 2*fullH - 4
	if perim <= 0 {
		return inner
	}
	colorAt := func(p int) int { return rampIndex(p, perim, len(ramp), frame) }

	// One style per ramp entry, built once per card — not once per border
	// cell. A card's perimeter is on the order of 200 cells and this runs for
	// every visible card on every tick, so per-cell styling would be the
	// expensive way to do a decoration.
	styles := make([]lipgloss.Style, len(ramp))
	for i, col := range ramp {
		styles[i] = lipgloss.NewStyle().Foreground(col)
	}

	top := make([]string, 0, fullW)
	top = append(top, b.TopLeft)
	for i := 0; i < innerW; i++ {
		top = append(top, b.Top)
	}
	top = append(top, b.TopRight)

	bottom := make([]string, 0, fullW)
	bottom = append(bottom, b.BottomLeft)
	for i := 0; i < innerW; i++ {
		bottom = append(bottom, b.Bottom)
	}
	bottom = append(bottom, b.BottomRight)

	bottomStart := fullW + (fullH - 2)
	leftStart := 2*fullW + fullH - 2

	out := make([]string, 0, fullH)
	out = append(out, paintCells(top, styles, func(i int) int { return colorAt(i) }))
	for r, ln := range lines {
		left := styles[colorAt(leftStart+(fullH-2-(r+1)))].Render(b.Left)
		right := styles[colorAt(fullW+r)].Render(b.Right)
		out = append(out, left+ln+right)
	}
	out = append(out, paintCells(bottom, styles, func(i int) int {
		return colorAt(bottomStart + (fullW - 1 - i))
	}))
	return strings.Join(out, "\n")
}

// paintCells renders a horizontal border line, coalescing neighbouring cells
// that resolved to the same ramp entry into a single styled write. The ramp
// has ~24 entries and a card is ~100 columns wide, so this is a couple dozen
// Render calls per line instead of one per column.
func paintCells(cells []string, styles []lipgloss.Style, idx func(i int) int) string {
	var sb strings.Builder
	run := 0
	for i := 1; i <= len(cells); i++ {
		if i < len(cells) && idx(i) == idx(run) {
			continue
		}
		sb.WriteString(styles[idx(run)].Render(strings.Join(cells[run:i], "")))
		run = i
	}
	return sb.String()
}

// rampIndex maps a position p along a perimeter of perim cells to an entry of
// a rampLen-long color ramp, rotated by frame. Spread over the whole
// perimeter it is exactly one pass through the ramp; advancing frame by one
// rotates that pass by one ramp entry, which is the animation. Pulled out of
// gradientBorder as a named function purely so the motion is testable without
// having to read ANSI escapes back out of a rendered card.
func rampIndex(p, perim, rampLen, frame int) int {
	if rampLen <= 0 || perim <= 0 {
		return 0
	}
	return posMod(p*rampLen/perim+frame, rampLen)
}

// posMod is Go's % with a non-negative result, so a caller passing a negative
// frame (a counter that wrapped, a test probing backwards) indexes the ramp
// instead of panicking.
func posMod(a, m int) int {
	if m <= 0 {
		return 0
	}
	return ((a % m) + m) % m
}

// renderGutter draws the narrow left column: the token counts, then a
// blank line, then the state badge as its own small chip — moved down
// here (out of the body, where it used to share a line with the last-
// action text) so the badge stays a glanceable, fixed-position "is this
// thing alive" signal regardless of how much action text a card has.
//
// The third variant is the parked-bg case RFC 0004 exists for: that card's own
// transcript is genuinely empty (confirmed on disk — a few metadata lines, not
// one assistant turn), so "Tokens: —" is the truth about ITS transcript and
// stays. But all the real work is in the delegated tree hanging under it, and
// leaving the whole column at a dash hid it. So the dash keeps its place and
// the tree's aggregate is added BELOW it, under its own "Σ" label, in the
// muted color rather than the TokenIn/TokenOut identity colors — three
// separate signals that this is not the session's own reading.
//
// The figure is the tree's BURN (summed input/output tokens across its
// agents), which is the only aggregate of a tree that means anything: see
// treeBurn, which documents why summing per-agent TokensIn/TokensOut instead
// would produce a number labelled as a quantity it is not.
//
// ATTRIBUTION IS PART OF THE NUMBER, and it is rendered HERE rather than only
// on the sub-row, because GRID draws no sub-rows (renderCard skips
// renderActivity when compact). A borrowed reading therefore names its owning
// session right in the label — "Σ 82787379…" instead of "Σ tree" — since the
// alternative was a card whose token column showed six figures of someone
// else's work with nothing on screen to say so. The header's "▸ spawned by
// <parent>" does NOT cover this: it says who started this session, not whose
// tokens these are. The label fits gutterWidth exactly by construction.
//
// Height contract: the tallest branch here is exactly midLines lines, so the
// gutter never outgrows the body block beside it.
func renderGutter(th theme.Theme, c Card) []string {
	label := lipgloss.NewStyle().Foreground(th.Muted).Render("Tokens:")
	badge, badgeColor := stateBadge(c)
	badgeStyled := lipgloss.NewStyle().Foreground(badgeColor).Render(badge)

	var lines []string
	switch {
	case c.HasTokens:
		inStyle := lipgloss.NewStyle().Foreground(th.TokenIn)
		outStyle := lipgloss.NewStyle().Foreground(th.TokenOut)
		lines = []string{
			label,
			" " + inStyle.Render("IN ↑"+formatTokens(c.TokensIn)),
			" " + outStyle.Render("OUT↓"+formatTokens(c.TokensOut)),
		}
	case c.HasTreeBurn:
		muted := lipgloss.NewStyle().Foreground(th.Muted)
		treeLabel := "Σ tree:"
		if c.TreeSource == TreeLinked {
			// A shorter prefix than the sub-row's: this column is
			// gutterWidth wide and the id has to sit inside it with the
			// divider still legible. It is a real prefix of the real id,
			// truncated, never rewritten.
			treeLabel = "Σ " + truncSessionID(c.TreeSessionID, 6)
		}
		// Arrows only, matching treeSummaryRow — see the reasoning there.
		// The two figure lines collapse into one arrow line, which gives the
		// gutter back a row it never had to spare.
		lines = []string{
			label,
			" " + widgets.Dash,
			muted.Render(treeLabel),
			muted.Render(" ↑ ↓"),
		}
	default:
		lines = []string{label, " " + widgets.Dash}
	}
	// A blank spacer above the badge whenever there is room for one; the
	// tallest variant spends that line on data instead.
	if len(lines) < midLines-1 {
		lines = append(lines, "")
	}
	return append(lines, badgeStyled)
}

// renderBody draws the last session action, read from the session's own
// transcript when the adapter supports it — word-wrapped across the
// body's full actionLines height (no longer sharing a line with the state
// badge, which moved into the gutter — see renderGutter), never a
// fabricated activity string. "—" when the adapter has no such source
// (Codex, Cursor without a live composer match).
func renderBody(c Card, width int, actionLines int) []string {
	var lines []string
	if c.LastAction != "" {
		lines = widgets.Wrap(c.LastAction, width, actionLines)
	}
	if len(lines) == 0 {
		lines = []string{widgets.Dash}
	}
	for len(lines) < actionLines {
		lines = append(lines, "")
	}
	return lines
}

// renderContextOrFallback draws the card's footer context-window reading
// — "Context: [bar] USED/TOTAL (PCT%)" — below the tool/cwd pill. Falls
// back to branch/dirty (whatever the ~{PWD} pill doesn't already cover)
// when context isn't available, then a bare dash. Branch/dirty is
// unpopulated by any adapter today, so in practice this line is context
// or nothing right now — but the fallback chain is what keeps that a
// "today" fact, not a hardcoded assumption.
func renderContextOrFallback(th theme.Theme, c Card, width int) string {
	switch {
	case c.HasContext:
		return renderContextLine(th, c, width)
	case c.Branch != "":
		dirty := ""
		if c.Dirty {
			dirty = "*"
		}
		return c.Branch + dirty
	default:
		return widgets.Dash
	}
}

// renderContextLine draws "Context: [bar] USED/TOTAL (PCT%)" when the
// card has a real token count backing that ratio, or just "Context: [bar]
// (PCT%)" when it doesn't. TOTAL isn't stored on Card directly — when
// shown, it's derived from TokensIn/ContextPct (TokensIn = TOTAL *
// ContextPct/100), which keeps this UI-layer function ignorant of any
// specific model's window size instead of hardcoding one. That derivation
// only holds when ContextPct was itself computed from TokensIn in the
// first place (true for Claude/Codex/opencode) — Cursor's ContextPct
// comes from its own independent reading (Cursor's own
// contextUsagePercent field) with no guaranteed TokensIn to match, so
// showing "0/0" there would be a fabricated ratio, not a real one; c.
// HasTokens is what distinguishes the two cases.
func renderContextLine(th theme.Theme, c Card, width int) string {
	label := "Context: "
	var suffix string
	if c.HasTokens {
		total := int64(float64(c.TokensIn) * 100 / c.ContextPct)
		suffix = fmt.Sprintf(" %s/%s (%s)", formatTokens(c.TokensIn), formatTokens(total), widgets.PctLabel(c.ContextPct))
	} else {
		suffix = fmt.Sprintf(" (%s)", widgets.PctLabel(c.ContextPct))
	}

	barWidth := width - lipgloss.Width(label) - lipgloss.Width(suffix) - 2 // Bar()'s own "[" "]"
	if barWidth < 6 {
		barWidth = 6
	}
	return label + widgets.Bar(c.ContextPct, barWidth, th.GaugeColor) + suffix
}

func stateBadge(c Card) (string, lipgloss.Color) {
	switch c.Status {
	case "busy":
		return "● running", lipgloss.Color("2")
	case "idle":
		return "◌ idle", lipgloss.Color("245")
	default:
		// "◍ thinking" is reserved for a future, more granular session
		// state no current adapter distinguishes from plain "busy" —
		// not fabricated here.
		return "◌ unknown", lipgloss.Color("245")
	}
}

// renderTitle draws the card's header line — a short descriptive label
// for what the session is working on (e.g. Claude Code's own
// auto-generated session title), the analog of mutirao's per-mão task
// title. Every card gets a header line, always: a blank gap up top read
// as a rendering bug in practice (confirmed against real feedback: a live
// Claude Code session with no ai-title yet just looked broken, not
// "honestly missing data" the way a "—" elsewhere in the card does).
// Real titles render bold/accented; a computed fallbackTitle renders
// plain/muted instead, so it's visually obvious which one a card has —
// still true information (derived from the session's own CWD), never a
// fabricated summary standing in for the real thing.
func renderTitle(th theme.Theme, c Card, width int, compact, selected bool) string {
	// The RFC 0003 lineage segment (kind badge + provenance) rides on the
	// right of the header line rather than a line of its own — a new header
	// line would cost every card a row, activity or not. The title keeps the
	// left, truncated to whatever the lineage doesn't claim (at least
	// minTitle columns). In compact (GRID) mode the RFC 0004 activity count
	// badge rides along there too.
	// The selection marker is a channel of its own, deliberately not the
	// border: animatedBorderRamp gives the border to liveness, so the cursor
	// needs a mark that survives a gradient. It is spent out of the header's
	// width like any other content, so the line stays exactly `width` columns
	// and CardHeight is untouched.
	marker := ""
	if selected {
		marker = lipgloss.NewStyle().Foreground(th.Accent).Render("▌") + " "
		width -= lipgloss.Width(marker)
	}

	const minTitle = 10
	lineage := renderLineage(th, c, width-minTitle-1, compact)

	titleBudget := width
	if lineage != "" {
		titleBudget = width - lipgloss.Width(lineage) - 1 // 1-col gap
	}
	var title string
	if c.Title != "" {
		title = lipgloss.NewStyle().Bold(true).Foreground(th.Accent).Render(widgets.TruncateRight(c.Title, titleBudget))
	} else {
		title = lipgloss.NewStyle().Foreground(th.Muted).Render(widgets.TruncateRight(fallbackTitle(c), titleBudget))
	}
	if lineage == "" {
		return marker + title
	}
	gap := width - lipgloss.Width(title) - lipgloss.Width(lineage)
	if gap < 1 {
		gap = 1
	}
	return marker + title + strings.Repeat(" ", gap) + lineage
}

// renderLineage builds the dim header suffix that surfaces RFC 0003 session
// lineage: a kind badge ("[bg]" / "[interactive]") when the tool reports a
// kind, and a provenance note for a spawned child. Honest by construction —
// the badge shows only when Kind is non-empty, and "▸ spawned by <parent>"
// only when the parent actually resolved to a card on the board; otherwise
// "▸ spawned (parent not on board)", never a fabricated parent name. Returns
// "" when there's nothing to say (no kind, no parent) so the title keeps the
// whole width and no blank badge appears. Head-truncates (keeping the badge)
// when it can't fit max columns, since the LIST indent already carries the
// nesting signal.
func renderLineage(th theme.Theme, c Card, max int, compact bool) string {
	if max < 3 {
		return ""
	}
	var parts []string
	if compact {
		// GRID has no room for activity sub-rows (RFC 0004's own suggestion):
		// a count badge instead. Counts only — never a state, a name or a
		// token number, none of which fit here honestly.
		if badge := activityBadge(c); badge != "" {
			parts = append(parts, badge)
		}
	}
	if c.Kind != "" {
		parts = append(parts, "["+c.Kind+"]")
	}
	if c.ParentPID != 0 {
		if c.ParentLabel != "" {
			parts = append(parts, "▸ spawned by "+c.ParentLabel)
		} else {
			parts = append(parts, "▸ spawned (parent not on board)")
		}
	}
	if len(parts) == 0 {
		return ""
	}
	s := strings.Join(parts, " ")
	if r := []rune(s); lipgloss.Width(s) > max {
		s = string(r[:max-1]) + "…"
	}
	return lipgloss.NewStyle().Foreground(th.Muted).Render(s)
}

// fallbackTitle computes a placeholder header for a session whose adapter
// has no real title (Codex before its first genuine user message, Cursor
// IDE with no transcript source at all today). Prefers the project
// directory name — the most useful "what is this session actually on"
// signal short of a real title — falling back further to a bare
// "<tool> session" when even CWD is unavailable, so this never returns "".
func fallbackTitle(c Card) string {
	if proj := lastPathSegment(c.CWD); proj != "" {
		return proj
	}
	return friendlyTool(c.Tool) + " session"
}

// lastPathSegment returns the final component of a filesystem path, e.g.
// "/Users/demo/www/isaac/backoffice" -> "backoffice". "" for an empty
// path or one that's only slashes.
func lastPathSegment(path string) string {
	path = strings.TrimRight(path, "/")
	if path == "" {
		return ""
	}
	i := strings.LastIndexByte(path, '/')
	if i < 0 {
		return path
	}
	return path[i+1:]
}

// renderPills builds the card's footer line — left pill for tool identity,
// right pill for ~{PWD} — truncated so the combined line never exceeds
// width and wraps onto a second line inside the card.
func renderPills(c Card, width int) string {
	left := friendlyTool(c.Tool)
	if c.Model != "" {
		left += " (" + c.Model + ")"
	}
	leftPill := " " + left + " "

	right := shortenHome(c.CWD)
	if right == "" {
		right = widgets.Dash
	}

	minGap := 1
	budget := width - lipgloss.Width(leftPill) - minGap
	if budget < 4 {
		// Not enough room for any meaningful path — drop the right pill
		// entirely rather than corrupt the line.
		return widgets.TruncateRight(leftPill, width)
	}
	rightPill := " " + widgets.TruncateRight(right, budget-2) + " " // -2 for the pill's own spaces

	gap := width - lipgloss.Width(leftPill) - lipgloss.Width(rightPill)
	if gap < minGap {
		gap = minGap
	}
	return leftPill + strings.Repeat(" ", gap) + rightPill
}

// renderExpanded draws the card's always-visible usage detail line (5h/7d
// limits + process summary). Cost (today/month $) was dropped from here: on this
// adapter's actual data source, the cost-day file mechanism is dead (no
// file has been written in weeks — see claude/usage.go), so it always
// rendered "$0.00 · $0.00" — dead weight, not a real reading, not worth
// the line space. c.CostTodayUSD/CostMonthUSD stay on Card in case a
// future source makes cost real again; this function just stops
// displaying them until there's something to show.
func renderExpanded(th theme.Theme, c Card) string {
	muted := lipgloss.NewStyle().Foreground(th.Muted)
	if !c.HasCost {
		return muted.Render("usage: " + widgets.Dash)
	}
	limit5, limit7 := widgets.Dash, widgets.Dash
	if c.LimitFiveHour != nil {
		limit5 = fmt.Sprintf("%.0f%%", *c.LimitFiveHour)
	}
	if c.LimitWeekly != nil {
		limit7 = fmt.Sprintf("%.0f%%", *c.LimitWeekly)
	}
	procs := widgets.Dash
	if c.ProcCount > 0 {
		procs = fmt.Sprintf("%d procs, %.0f%% CPU summed", c.ProcCount, c.ProcCPUSum)
	}
	return muted.Render(fmt.Sprintf("5h %s · 7d %s · %s", limit5, limit7, procs))
}

// ---------------------------------------------------------------------------
// Delegated activity (RFC 0004): subagent and workflow sub-rows.
// ---------------------------------------------------------------------------

const (
	subagentGlyph = "◇"
	workflowGlyph = "⧉"
)

// Density caps (RFC 0004's open question: "a session can fan out to 8+").
// An UNSELECTED card must never grow without bound, so its overflow collapses
// into a single "+N more" line.
//
// The SELECTED card has no cap at all any more, by explicit product decision:
// entering a card is the gesture that means "show me this one", so it expands
// every workflow and every agent, however tall that makes it. That is
// deliberate, not a layout accident — and it is why model.go gained an
// intra-card scroll (see maxCardScroll there): a selected card can now be
// taller than the whole viewport, and its tail has to stay reachable.
//
// maxInlineWorkflowAgents went 4 -> 8 in the same round. 8 is the same budget
// a standalone-subagent fan-out already gets on the selected card, it covers
// the real workflows observed on disk (9 agents -> 8 rows + "+1 more agents",
// so the "+N" line stays a footnote instead of the headline), and it holds an
// unselected workflow card to 14 + 3 + 8 = 25 lines, which still leaves a
// second card partly visible on an ordinary 40-line terminal.
const (
	maxInlineSubagents         = 3
	maxInlineSubagentsSelected = 8
	maxInlineWorkflows         = 2
	maxInlineWorkflowAgents    = 8
)

// genericAgentType is the agentType Claude Code writes into a workflow agent's
// .meta.json when the workflow spawned it without naming a dedicated agent.
// Verified on disk across several runs (including one still in flight): every
// such file says {"agentType":"workflow-subagent","spawnDepth":1}. Repeated
// down nine sub-rows it is pure noise — it distinguishes no agent from any
// other — so the row drops the segment entirely. A SPECIFIC agentType
// ("pr-reviewer-backend", "Explore", ...) is real information and stays.
//
// Dropping it is not the same as claiming the type is unknown: an agent whose
// type was never read still renders "—". This constant is only ever compared
// against, never printed.
const genericAgentType = "workflow-subagent"

// activityRow is one pre-formatted sub-row, kept unstyled and untruncated so
// that counting rows (CardHeightOf) and drawing them (renderActivity) share
// exactly one source of truth. state is the domain state verbatim: "" means
// no source on disk said either way, and renders NEITHER running NOR done.
type activityRow struct {
	text   string
	state  string
	indent int
	dim    bool
	// keepHead flips the row's truncation from tail-preserving to
	// head-preserving. The default (false) is right for every row whose most
	// specific part is its END — a glyph-led agent row, a path, the tree
	// summary whose "≥" qualifier trails its figure. It is exactly wrong for
	// a row that LEADS with a label: "fases: Mapa · Design · Plano"
	// tail-truncated becomes "…Design · Plano", a list of proper nouns with
	// no statement of what they are.
	keepHead bool
}

// activityRows builds the delegated-activity sub-rows for a card, in render
// order: the tree aggregate first (when there is a tree at all), then
// standalone subagents, then workflows (each optionally followed
// by its own agents when the card is selected), each group capped with a
// "+N more" line. Returns nil when the adapter read no activity — a card with
// nothing delegated grows no rows at all.
func activityRows(c Card, selected bool) []activityRow {
	var rows []activityRow

	if r, ok := treeSummaryRow(c); ok {
		rows = append(rows, r)
	}

	if n := len(c.Subagents); n > 0 {
		limit := maxInlineSubagents
		if selected {
			limit = maxInlineSubagentsSelected
		}
		shown := min(n, limit)
		for _, s := range c.Subagents[:shown] {
			rows = append(rows, subagentRow(s, 0))
		}
		if n > shown {
			rows = append(rows, moreRow(subagentGlyph, n-shown, "subagents", 0))
		}
	}

	if n := len(c.Workflows); n > 0 {
		shown := n
		if !selected {
			shown = min(n, maxInlineWorkflows)
		}
		for _, w := range c.Workflows[:shown] {
			rows = append(rows, workflowRow(w))
			// Description and phases ride on EVERY card that has a workflow,
			// selected or not: they are what the ⧉ line's name can only hint
			// at, they cost at most two lines, and a board where only the
			// card under the cursor says what its workflow is doing is a board
			// you have to walk to read. Each row appears only when the field
			// was actually read — a workflow whose script could not be parsed
			// grows no blank line.
			if w.Description != "" {
				rows = append(rows, activityRow{text: w.Description, indent: 1, keepHead: true})
			}
			// A settled workflow folds to its headline and its description on
			// a card at rest: a dozen identical "✓ done" lines describe work
			// nobody can act on any more, and they crowd out the cards that
			// still have something happening. Selection still opens it fully —
			// entering a card is the user asking for everything it has, and
			// that promise does not stop applying because the batch finished.
			if settled, _ := workflowSettled(w); settled && !selected {
				continue
			}
			if len(w.Phases) > 0 {
				rows = append(rows, activityRow{
					text:   "fases: " + strings.Join(w.Phases, " · "),
					indent: 1, dim: true, keepHead: true,
				})
			}
			an := len(w.Agents)
			ashown := an
			if !selected {
				ashown = min(an, maxInlineWorkflowAgents)
			}
			for _, a := range w.Agents[:ashown] {
				rows = append(rows, subagentRow(a, 1))
			}
			if an > ashown {
				rows = append(rows, moreRow("↳", an-ashown, "agents", 1))
			}
		}
		if n > shown {
			rows = append(rows, moreRow(workflowGlyph, n-shown, "workflows", 0))
		}
	}
	return rows
}

// treeSummaryRow is the full-width line that spells out what the gutter's
// cramped "Σ" column can only gesture at: how many agents were summed, what
// the figure is, and — for a borrowed reading — whose tree it is.
//
// "burn" is said out loud because that is the one aggregate of a tree that is
// real: summed input/output tokens, each produced once by one agent (treeBurn
// documents what was rejected and why). A tree whose agents reported no usage
// at all shows the agent count and a dash — the agents demonstrably exist,
// their burn was never read. "≥" marks a floor: some agent's transcript was
// only read from the middle, so tokens were certainly missed.
//
// The qualifier sits immediately after the figure it qualifies, never once at
// the end of the line, because widgets.TruncateRight head-truncates (the same
// behaviour renderLineage relies on) — so a too-narrow card loses the leading
// attribution, not the qualifier. Losing the attribution here is survivable
// only because the gutter carries it too, in the layout that has no sub-rows
// at all.
//
// TreeLinked names the owning session, and the wording is exact: it is that
// session's whole delegated tree, not "this job's share" of it (see
// resolveTrees — nothing on disk splits it by job). Returns ok=false when the
// card has no tree, so a card that delegates nothing grows no row.
func treeSummaryRow(c Card) (activityRow, bool) {
	if c.TreeSource == "" || c.TreeAgents == 0 {
		return activityRow{}, false
	}
	label := "Σ tree"
	if c.TreeSource == TreeLinked {
		label = "Σ tree of " + shortSessionID(c.TreeSessionID)
	}
	tokens := widgets.Dash
	if c.HasTreeBurn {
		// Arrows without figures, by explicit product decision. The summed
		// burn IS real and additive, but the ↑ half is dominated by prompt
		// caching (uncached input_tokens), so it lands in the hundreds while
		// ↓ lands in the hundreds of thousands — a real number that carries
		// no signal. Rather than show one half or caveat the other, the
		// aggregate keeps the arrows as a marker that burn was read at all,
		// and the per-agent sub-rows keep the figures that are worth reading.
		// The "≥ / partial reads" qualifier goes with them: with no figure on
		// the line there is nothing left for it to qualify.
		tokens = "↑ ↓ (Σ burn)"
	}
	text := fmt.Sprintf("%s · %d agents · %s", label, c.TreeAgents, tokens)
	return activityRow{text: text, dim: true}, true
}

// shortSessionID trims a session id to its leading segment for display — long
// enough to identify a card on the board, short enough to fit a sub-row. It
// truncates, it never rewrites: the prefix is the real id's real prefix.
func shortSessionID(id string) string { return truncSessionID(id, 8) }

func truncSessionID(id string, keep int) string {
	r := []rune(id)
	if len(r) <= keep {
		return id
	}
	return string(r[:keep]) + "…"
}

// subagentRow renders "◇ [<type> · ]<model> · <tokens> · <duration>" (RFC
// 0004 + 0005), with the state carried separately so an unknown state can be
// omitted rather than guessed. Every absent field is "—"; none is defaulted to
// a plausible value. The type segment is the one field that can be dropped
// instead of dashed, and only for the one value that says nothing — see
// genericAgentType.
//
// The duration is the transcript's own first-to-last-timestamp span, which is
// a CLOSED TOTAL only for an agent that is known to have stopped. Two
// different facts can make it a floor instead, and the row must mark both:
//
//   - the transcript was not read whole (DurationRead == false), and
//   - the agent has not been read as finished (see spanIsClosed).
//
// The second one is the case that was quietly wrong. A RUNNING agent is
// covered by the approved layout: the "● running" badge sits immediately
// after the figure, same line, appended by renderActivityRow, and that
// adjacency is the caveat. But an agent with NO state — which is every plain
// Task subagent outside a workflow, because subagents.go has no journal to
// derive a state from and refuses to guess one — gets no badge at all, so the
// bare figure was being printed in the exact format of a finished agent's
// total. It is now marked "≥", the same floor marker agentTokens already uses
// for a burn that could not be read whole, which is honest for both the
// still-running and the finished-but-unconfirmed reading of "".
//
// Sub-rows are the only place this matters, and subagentStateBadge is the
// authority on which states show a badge — spanSelfQualifying is written
// against it, not against a second list of "terminal" states, so the two
// cannot drift into a row that qualifies neither way.
func subagentRow(s domain.SubagentInfo, indent int) activityRow {
	glyph := subagentGlyph
	if indent > 0 {
		glyph = "↳ " + subagentGlyph
	}
	head := glyph
	if s.Type != genericAgentType {
		head += " " + dashIfEmpty(s.Type) + " ·"
	}
	text := fmt.Sprintf("%s %s · %s · %s",
		head, dashIfEmpty(s.Model), agentTokens(s),
		spanLabel(s.StartedAt, s.LastActiveAt, s.DurationRead && spanSelfQualifying(s.State)))
	return activityRow{text: text, state: s.State, indent: indent, dim: indent > 0}
}

// spanSelfQualifying reports whether the row will carry a state badge that
// says what the duration figure beside it means. When it does, the figure may
// be printed plain and the badge does the qualifying — which is the approved
// layout, verbatim, for "2m43s · ● running" and "3m08s · ✓ done".
//
// When it does not — the empty state, the one subagentStateBadge deliberately
// draws nothing for — the figure is on its own, and a bare "3m08s" beside a
// possibly-still-running agent reads as a total nobody measured. Those rows
// get "≥".
func spanSelfQualifying(state string) bool {
	badge, _ := subagentStateBadge(theme.Theme{}, state)
	return badge != ""
}

// spanLabel renders one first-to-last span as a duration, following the domain
// contract for the (StartedAt, LastActiveAt, DurationRead) triple exactly:
//
//   - no instant read at all -> "—". Never "0s": a real single-line transcript
//     genuinely spans zero measurable time, so "0s" is a READING and may not
//     double as the empty value (this is why the domain carries two instants
//     instead of a duration in seconds).
//   - both instants + DurationRead -> the closed span.
//   - both instants + !DurationRead -> a FLOOR, marked "≥", exactly like
//     agentTokens marks a burn the adapter could not read whole.
//
// Neither a negative nor an absurd span can reach here (the adapter refuses
// both rather than swap the ends or publish a saturated figure), but both are
// re-checked anyway: this function also renders spans that came off the wire
// from a future external plugin, and "—" is the right answer for a figure no
// clock could have produced. maxRenderableSpan matches the adapter's own
// bound; time.Time.Sub saturates on overflow rather than going negative, so
// the "d < 0" guard alone would let "2562047h47m" through as a clean total.
func spanLabel(start, last time.Time, read bool) string {
	if start.IsZero() || last.IsZero() {
		return widgets.Dash
	}
	d := last.Sub(start)
	if d < 0 || d > maxRenderableSpan {
		return widgets.Dash
	}
	if !read {
		return "≥" + formatDuration(d)
	}
	return formatDuration(d)
}

// maxRenderableSpan is the UI's own copy of the adapter's plausibility bound
// (claude.maxPlausibleSpan). Duplicated rather than imported: internal/ui may
// not depend on a source package, and the point of a second belt is that it
// holds for readings the ui did not get from that adapter.
const maxRenderableSpan = 365 * 24 * time.Hour

// formatDuration renders a span the way the harness's own workflow board does
// — "3m08s", "10m41s", "45s" — so a reading taken from the same transcripts
// can be compared against it at a glance without mental arithmetic. Past an
// hour the seconds are dropped ("1h02m"): at that scale they are noise, and
// the column has to stay narrow enough to survive a truncated sub-row.
func formatDuration(d time.Duration) string {
	switch {
	case d >= time.Hour:
		return fmt.Sprintf("%dh%02dm", int(d.Hours()), int(d.Minutes())%60)
	case d >= time.Minute:
		return fmt.Sprintf("%dm%02ds", int(d.Minutes()), int(d.Seconds())%60)
	default:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
}

// workflowRow renders "⧉ <name> · N agents · M running".
//
// The agent count is a number only when the adapter actually listed the
// workflow's dir (AgentsRead); a workflow whose dir couldn't be read renders
// "— agents", because "0 agents" for something nobody counted is a claim, not
// a reading.
//
// The running count is a number only when EVERY listed agent carried a state.
// "M running" is a statement about the whole workflow, so one agent nobody
// could place makes it unsayable: with a partial journal, "0 running" would
// assert that agents nobody read are idle. The earlier rule ("at least one
// agent has a state") was written when a journal was the only source of a
// state and so held for all agents or none; it stopped holding the moment an
// agent's own transcript could report `interrupted` on its own.
//
// There is deliberately NO summed token figure here. Each agent's TokensIn is
// its own CONTEXT size (input + cache in/out of its latest turn), so adding N
// agents together adds N context windows — mostly the same cached bytes
// counted N times — and the result would correspond to no real quantity:
// "↑160k" for four 40k-context agents claims a burn nobody paid. The per-agent
// rows (expanded on the selected card) carry the real, meaningful numbers.
func workflowRow(w domain.WorkflowInfo) activityRow {
	running, stateKnown := 0, len(w.Agents) > 0
	for _, a := range w.Agents {
		if a.State == "" {
			stateKnown = false
		}
		if a.State == domain.SubagentRunning {
			running++
		}
	}
	agentLabel := widgets.Dash
	if w.AgentsRead {
		agentLabel = strconv.Itoa(len(w.Agents))
	}
	runLabel := widgets.Dash
	if stateKnown {
		runLabel = strconv.Itoa(running)
	}
	// A settled workflow says so instead of counting to zero. "0 running" is
	// true but reads as a live measurement of nothing; "✓ done" is the same
	// reading stated as the fact it is, and it is what lets activityRows drop
	// the agent lines underneath (see workflowSettled for why "settled" is
	// stricter than "running == 0"). An interruption is promoted onto this
	// line rather than collapsed away with the rows: it is the one thing in a
	// finished batch a reader must not miss, and hiding it inside a fold
	// would turn the collapse into a way to lose bad news.
	if settled, interrupted := workflowSettled(w); settled {
		runLabel = "✓ done"
		if interrupted > 0 {
			runLabel = fmt.Sprintf("✓ done, %d interrupted", interrupted)
		}
		return activityRow{text: fmt.Sprintf("%s %s · %s agents · %s · %s",
			workflowGlyph, dashIfEmpty(w.Name), agentLabel, runLabel,
			spanLabel(w.StartedAt, w.LastActiveAt, w.DurationRead))}
	}
	// The workflow's elapsed is the min/max of its agents' spans, aggregated by
	// the adapter (never a sum — agents overlap). It sits in the same "—"
	// discipline as the two counts beside it: unread is a dash on this line,
	// not a missing segment, because the reader is comparing three readings of
	// the same workflow and a silently absent one reads as "there is no such
	// thing" rather than "nobody could read it".
	text := fmt.Sprintf("%s %s · %s agents · %s running · %s",
		workflowGlyph, dashIfEmpty(w.Name), agentLabel, runLabel,
		spanLabel(w.StartedAt, w.LastActiveAt, w.DurationRead))
	return activityRow{text: text}
}

// workflowSettled reports whether every agent of this workflow reached a
// terminal state, and how many of them were interrupted.
//
// It is deliberately stricter than "running == 0". An agent whose State is ""
// is the adapter saying "nothing on disk settled this either way" — a workflow
// holding one of those has not been observed to finish, it has been observed
// incompletely, and declaring it done would be exactly the fabrication the
// project is defined against. AgentsRead guards the same thing one level up: a
// workflow whose agent directory could not be listed has no agents to judge,
// so an empty Agents slice must never read as "all finished".
func workflowSettled(w domain.WorkflowInfo) (settled bool, interrupted int) {
	if !w.AgentsRead || len(w.Agents) == 0 {
		return false, 0
	}
	for _, a := range w.Agents {
		switch a.State {
		case domain.SubagentDone:
		case domain.SubagentInterrupted:
			interrupted++
		default:
			return false, 0
		}
	}
	return true, interrupted
}

func moreRow(glyph string, n int, noun string, indent int) activityRow {
	return activityRow{text: fmt.Sprintf("%s +%d more %s", glyph, n, noun), indent: indent, dim: true}
}

// activityBadge is the GRID-layout stand-in for the sub-rows: bare counts of
// what the adapter read ("◇3 ⧉1"), "" when it read nothing.
func activityBadge(c Card) string {
	var parts []string
	if n := len(c.Subagents); n > 0 {
		parts = append(parts, subagentGlyph+strconv.Itoa(n))
	}
	if n := len(c.Workflows); n > 0 {
		parts = append(parts, workflowGlyph+strconv.Itoa(n))
	}
	return strings.Join(parts, " ")
}

func renderActivity(th theme.Theme, c Card, width int, selected bool) []string {
	rows := activityRows(c, selected)
	if len(rows) == 0 {
		return nil
	}
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, renderActivityRow(th, r, width))
	}
	return out
}

func renderActivityRow(th theme.Theme, r activityRow, width int) string {
	badge, badgeColor := subagentStateBadge(th, r.state)
	pad := strings.Repeat(" ", r.indent*2)

	color := th.Muted
	if r.dim {
		color = th.Border
	}

	budget := width - lipgloss.Width(pad) - lipgloss.Width(badge)
	if budget < 4 {
		budget = 4
	}
	cut := widgets.TruncateRight
	if r.keepHead {
		cut = widgets.Truncate
	}
	line := pad + lipgloss.NewStyle().Foreground(color).Render(cut(r.text, budget))
	if badge != "" {
		line += lipgloss.NewStyle().Foreground(badgeColor).Render(badge)
	}
	return line
}

// subagentStateBadge maps a domain subagent state to its chip. The empty
// state — "nothing on disk said either way", the case of a subagent outside
// any workflow, which has no journal to derive from — returns no chip at all.
// That is the invariant, not a detail: the row still renders, statically,
// claiming neither running nor done.
//
// interrupted gets a chip of its OWN, and that is the whole reason the state
// exists rather than being folded into "". The adapter really did read how
// this agent ended (the harness's own interruption turn at the end of its
// transcript); rendering that as the same blank silence as "nobody knows"
// would have thrown the reading away at the last step and made the extra state
// pointless. th.Warn, not th.Good: it is finished-without-a-result, and
// nothing here may read as live work (the animated border keys off
// SubagentRunning alone, so it stays dark by construction).
func subagentStateBadge(th theme.Theme, state string) (string, lipgloss.Color) {
	switch state {
	case domain.SubagentRunning:
		return " · ● running", th.Good
	case domain.SubagentDone:
		return " · ✓ done", th.Muted
	case domain.SubagentInterrupted:
		return " · ⊘ interrupted", th.Warn
	default:
		return "", th.Muted
	}
}

// agentTokens renders one subagent's two token figures, LABELLED, because they
// are two different kinds of number and the bare "↑x ↓y" pair this used to
// print implied they were one:
//
//	ctx↑   the agent's context window this turn (input + cache), a size
//	burn↓  its cumulative output tokens, a total
//
// burn↓ comes from BurnOut, not TokensOut: TokensOut is only the LAST turn's
// output (measured on a real agent: 1719 against a true total of 20766), so
// printing it beside a "burn" label would be a wrong number under a right
// word. When the adapter says the burn was not fully read (BurnRead=false)
// this shows "≥", never a short total presented as the total.
//
// Nothing read at all is "—", not "↑0 ↓0".
func agentTokens(s domain.SubagentInfo) string {
	ctx, burn := widgets.Dash, widgets.Dash
	if s.TokensIn > 0 {
		ctx = "ctx↑" + formatTokens(s.TokensIn)
	}
	switch {
	case s.BurnRead && s.BurnOut > 0:
		burn = "burn↓" + formatTokens(s.BurnOut)
	case !s.BurnRead && s.BurnOut > 0:
		burn = "burn↓≥" + formatTokens(s.BurnOut)
	}
	if ctx == widgets.Dash && burn == widgets.Dash {
		return widgets.Dash
	}
	return ctx + " " + burn
}

func dashIfEmpty(s string) string {
	if s == "" {
		return widgets.Dash
	}
	return s
}

func friendlyTool(tool string) string {
	switch tool {
	case "claude-code":
		return "claude code"
	case "codex":
		return "codex"
	case "cursor":
		return "cursor"
	case "cursor-agent":
		return "cursor agent"
	case "opencode":
		return "opencode"
	default:
		return strings.TrimPrefix(tool, "unknown:")
	}
}

func formatTokens(n int64) string {
	switch {
	// 999_500 rather than 1_000_000: the k branch below rounds to whole
	// thousands, so anything from 999_500 up would print as "1000k" — the
	// same quantity spelled two ways on two cards of the same board (seen
	// live: "196k/1000k" next to "116k/1.0M"). Promote to M at the point
	// where rounding would carry, not at the literal million.
	case n >= 999_500:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 1000:
		return fmt.Sprintf("%.0fk", float64(n)/1000)
	default:
		return fmt.Sprintf("%d", n)
	}
}

func shortenHome(path string) string {
	if path == "" {
		return ""
	}
	home, err := os.UserHomeDir()
	if err == nil && strings.HasPrefix(path, home) {
		return "~" + strings.TrimPrefix(path, home)
	}
	return path
}

func padLines(lines []string, n int) []string {
	for len(lines) < n {
		lines = append(lines, "")
	}
	return lines
}

// AgeString renders AgeSec as a human duration, matching the old process
// table's format (used by SortAge's UI label / any future detail view).
func AgeString(sec float64) string {
	if sec <= 0 {
		return widgets.Dash
	}
	d := time.Duration(sec) * time.Second
	h := int(d.Hours())
	m := int(d.Minutes()) % 60
	if h > 0 {
		return fmt.Sprintf("%dh%02dm", h, m)
	}
	return fmt.Sprintf("%dm", m)
}
