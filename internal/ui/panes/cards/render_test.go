package cards

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"

	"github.com/grippado/aitop/internal/domain"
	"github.com/grippado/aitop/internal/ui/theme"
	"github.com/grippado/aitop/internal/ui/widgets"
)

func TestRenderContextLine_OmitsFabricatedRatioWithoutRealTokens(t *testing.T) {
	th := theme.Default()

	// Cursor's ContextPct comes from its own independent reading, with no
	// guaranteed TokensIn to match — showing "0/0" here would be a
	// fabricated ratio, not a real one (the actual bug reported).
	c := Card{ContextPct: 35, HasTokens: false}
	got := renderContextLine(th, c, 80)
	if strings.Contains(got, "0/0") {
		t.Fatalf("renderContextLine() = %q, must not fabricate a 0/0 ratio", got)
	}
	if !strings.Contains(got, "35%") {
		t.Fatalf("renderContextLine() = %q, want it to still show the real percentage", got)
	}
}

func TestRenderContextLine_ShowsRealRatioWhenTokensAreKnown(t *testing.T) {
	th := theme.Default()

	c := Card{ContextPct: 50, HasTokens: true, TokensIn: 500}
	got := renderContextLine(th, c, 80)
	if !strings.Contains(got, "500/1k") {
		t.Fatalf("renderContextLine() = %q, want the real USED/TOTAL ratio 500/1k (500 tokens is 50%% of a 1k window)", got)
	}
}

// --- RFC 0004: delegated activity sub-rows ---------------------------------

func cardLines(s string) []string { return strings.Split(s, "\n") }

// TestRenderCard_NoActivityIsExactlyCardHeight is the empirical pin the
// CardHeight comment claims: a card with nothing delegated is still the
// original fixed frame, so the constant keeps meaning what GRID and the
// no-activity list case rely on.
func TestRenderCard_NoActivityIsExactlyCardHeight(t *testing.T) {
	th := theme.Default()
	c := Card{Tool: "claude-code", Title: "hello", CWD: "/tmp/x", Status: "busy"}

	got := len(cardLines(RenderCard(th, c, 100, false, 0)))
	if got != CardHeight {
		t.Fatalf("RenderCard() rendered %d lines, want CardHeight = %d", got, CardHeight)
	}
	if h := CardHeightOf(c, false); h != CardHeight {
		t.Fatalf("CardHeightOf() = %d, want %d", h, CardHeight)
	}
}

// TestRenderCard_HeightMatchesCardHeightOf is the contract model.go's scroll
// math stands on: whatever the renderer emits, CardHeightOf predicted it —
// for every combination of activity and selection.
func TestRenderCard_HeightMatchesCardHeightOf(t *testing.T) {
	th := theme.Default()
	big := Card{Tool: "claude-code", Title: "fan out"}
	for i := 0; i < 9; i++ {
		big.Subagents = append(big.Subagents, domain.SubagentInfo{ID: "a", Type: "Explore", Model: "opus-5"})
	}
	big.Workflows = []domain.WorkflowInfo{
		{ID: "wf_7", Name: "impl", Agents: []domain.SubagentInfo{
			{ID: "1", State: domain.SubagentRunning}, {ID: "2"}, {ID: "3"}, {ID: "4"}, {ID: "5"}, {ID: "6"},
		}},
		{ID: "wf_8", Name: "docs"},
		{ID: "wf_9", Name: "test"},
	}

	cases := []struct {
		name     string
		c        Card
		selected bool
	}{
		{"subagents only", Card{Subagents: big.Subagents[:2]}, false},
		{"fan out collapsed", big, false},
		{"fan out selected", big, true},
		{"workflow only, selected", Card{Workflows: big.Workflows[:1]}, true},
		// The RFC 0005 tree-aggregate row is one more variable-height line,
		// and the tall gutter that comes with it must not add a line of its own.
		{"linked tree, no activity of its own", linkedTreeCard(), false},
		{"own tree with activity", func() Card {
			c := big
			c.HasTreeBurn, c.TreeBurnIn, c.TreeBurnOut = true, 4_800, 12_000
			c.TreeAgents, c.TreeSource, c.TreeSessionID = 15, TreeOwn, "s1"
			return c
		}(), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := len(cardLines(RenderCard(th, tc.c, 100, tc.selected, 0)))
			if want := CardHeightOf(tc.c, tc.selected); got != want {
				t.Fatalf("RenderCard() rendered %d lines, CardHeightOf() predicted %d — model.go's scroll math would drift", got, want)
			}
		})
	}
}

// TestRenderCard_UnknownSubagentStateClaimsNeither is the invariant: "" is
// "no source said either way", and must render neither badge — not a
// defaulted "done", not an optimistic "running".
func TestRenderCard_UnknownSubagentStateClaimsNeither(t *testing.T) {
	th := theme.Default()
	c := Card{Subagents: []domain.SubagentInfo{{ID: "a", Type: "code-reviewer", Model: "sonnet-5", TokensIn: 1200}}}

	got := RenderCard(th, c, 100, false, 0)
	if strings.Contains(got, "running") || strings.Contains(got, "done") {
		t.Fatalf("RenderCard() = %q, a subagent with no state on disk must claim neither running nor done", got)
	}
	if !strings.Contains(got, "code-reviewer") {
		t.Fatalf("RenderCard() dropped the static subagent row entirely; want it rendered without a state")
	}
}

func TestRenderCard_KnownSubagentStatesRenderTheirBadge(t *testing.T) {
	th := theme.Default()
	c := Card{Subagents: []domain.SubagentInfo{
		{ID: "a", Type: "Explore", State: domain.SubagentRunning},
		{ID: "b", Type: "Plan", State: domain.SubagentDone},
	}}

	got := RenderCard(th, c, 100, false, 0)
	if !strings.Contains(got, "running") || !strings.Contains(got, "done") {
		t.Fatalf("RenderCard() = %q, want both real states surfaced", got)
	}
}

// TestRenderCard_MissingSubagentFieldsRenderDash: an absent type/model/token
// reading is "—", never a placeholder like "0" or "subagent".
func TestRenderCard_MissingSubagentFieldsRenderDash(t *testing.T) {
	th := theme.Default()
	c := Card{Subagents: []domain.SubagentInfo{{ID: "a"}}}

	row := subagentRow(c.Subagents[0], 0)
	if strings.Contains(row.text, "0") {
		t.Fatalf("subagentRow() = %q, an unreported token count must be %q, not a zero", row.text, widgets.Dash)
	}
	if n := strings.Count(row.text, widgets.Dash); n != 4 {
		t.Fatalf("subagentRow() = %q, want type/model/tokens/duration all rendered as %q", row.text, widgets.Dash)
	}
	if !strings.Contains(RenderCard(th, c, 100, false, 0), widgets.Dash) {
		t.Fatalf("RenderCard() should carry the dashes through")
	}
}

// TestActivityRows_CapsFanOutWithASummaryLine answers RFC 0004's density
// question: a card never grows one row per subagent without bound.
func TestActivityRows_CapsFanOutWithASummaryLine(t *testing.T) {
	var c Card
	for i := 0; i < 12; i++ {
		c.Subagents = append(c.Subagents, domain.SubagentInfo{ID: "a", Type: "Explore"})
	}

	rows := activityRows(c, false)
	if len(rows) != maxInlineSubagents+1 {
		t.Fatalf("activityRows() = %d rows, want %d inline + 1 summary", len(rows), maxInlineSubagents)
	}
	last := rows[len(rows)-1].text
	if !strings.Contains(last, "+9 more subagents") {
		t.Fatalf("summary row = %q, want it to account for the 9 hidden subagents", last)
	}
}

// TestActivityRows_UnselectedWorkflowShowsAgentsUpToTheCap replaces the older
// "agents only expand when selected" rule, which was reversed by product
// decision: an unselected workflow card now lists agents too, up to a generous
// cap, so a board can be read without walking it.
func TestActivityRows_UnselectedWorkflowShowsAgentsUpToTheCap(t *testing.T) {
	w := domain.WorkflowInfo{ID: "wf_7", Name: "impl", AgentsRead: true}
	for i := 0; i < maxInlineWorkflowAgents+3; i++ {
		w.Agents = append(w.Agents, domain.SubagentInfo{ID: strconv.Itoa(i), Type: genericAgentType})
	}
	c := Card{Workflows: []domain.WorkflowInfo{w}}

	rows := activityRows(c, false)
	// 1 workflow line + the capped agents + 1 "+N more agents".
	if want := 1 + maxInlineWorkflowAgents + 1; len(rows) != want {
		t.Fatalf("unselected workflow rendered %d rows, want %d", len(rows), want)
	}
	if last := rows[len(rows)-1].text; !strings.Contains(last, "+3 more agents") {
		t.Fatalf("overflow row = %q, want it to account for the 3 hidden agents", last)
	}
}

// TestActivityRows_SelectedWorkflowExpandsEveryAgent pins the deliberate
// consequence of entering a card: no cap at all, no "+N more", however tall
// that makes it. The height that follows is model.go's problem (maxCardScroll),
// not a reason to hide agents from the one card the user asked to see.
func TestActivityRows_SelectedWorkflowExpandsEveryAgent(t *testing.T) {
	w := domain.WorkflowInfo{ID: "wf_7", Name: "impl", AgentsRead: true}
	for i := 0; i < 40; i++ {
		w.Agents = append(w.Agents, domain.SubagentInfo{ID: strconv.Itoa(i), Type: genericAgentType})
	}
	c := Card{Workflows: []domain.WorkflowInfo{w}}

	rows := activityRows(c, true)
	if want := 1 + 40; len(rows) != want {
		t.Fatalf("selected workflow rendered %d rows, want %d (the ⧉ line + every agent)", len(rows), want)
	}
	for _, r := range rows {
		if strings.Contains(r.text, "more agents") {
			t.Fatalf("selected card must not hide agents behind %q", r.text)
		}
	}
}

// TestActivityRows_DescriptionAndPhasesShowOnEveryWorkflowCard: the two extra
// lines are not a selected-card luxury.
func TestActivityRows_DescriptionAndPhasesShowOnEveryWorkflowCard(t *testing.T) {
	c := Card{Workflows: []domain.WorkflowInfo{{
		ID: "wf_7", Name: "vozes-f25-design", AgentsRead: true,
		Description: "Mapeia o repo e desenha o contrato do F2.5",
		Phases:      []string{"Mapa", "Design", "Plano"},
	}}}

	for _, selected := range []bool{false, true} {
		rows := activityRows(c, selected)
		if len(rows) != 3 {
			t.Fatalf("selected=%v: %d rows, want ⧉ + description + phases", selected, len(rows))
		}
		if rows[1].text != c.Workflows[0].Description {
			t.Fatalf("selected=%v: description row = %q", selected, rows[1].text)
		}
		if want := "fases: Mapa · Design · Plano"; rows[2].text != want {
			t.Fatalf("selected=%v: phases row = %q, want %q", selected, rows[2].text, want)
		}
	}
}

// TestActivityRows_UnreadDescriptionAndPhasesGrowNoLine: a workflow whose
// script could not be parsed has no description and no phases, and must not
// pay a blank line for either — the card's geometry (and CardHeightOf) follows
// what was actually read.
func TestActivityRows_UnreadDescriptionAndPhasesGrowNoLine(t *testing.T) {
	c := Card{Workflows: []domain.WorkflowInfo{{ID: "wf_7", Name: "impl", AgentsRead: true}}}
	for _, selected := range []bool{false, true} {
		if rows := activityRows(c, selected); len(rows) != 1 {
			t.Fatalf("selected=%v: %d rows, want only the ⧉ line", selected, len(rows))
		}
	}
}

// TestActivityRows_LongDescriptionNeverBreaksTheCardGeometry: the description
// is arbitrary text out of someone else's script, so the card's width has to
// survive it. It goes through the same TruncateRight every other sub-row uses.
func TestActivityRows_LongDescriptionNeverBreaksTheCardGeometry(t *testing.T) {
	th := theme.Default()
	c := Card{Workflows: []domain.WorkflowInfo{{
		ID: "wf_7", Name: "impl", AgentsRead: true,
		Description: strings.Repeat("uma descrição muito longa que não cabe ", 20),
		Phases:      []string{strings.Repeat("fase-comprida ", 30)},
	}}}

	const width = 80
	got := RenderCard(th, c, width, true, 0)
	for _, ln := range strings.Split(got, "\n") {
		if w := lipgloss.Width(ln); w != width {
			t.Fatalf("line %q is %d columns wide, want exactly %d", ln, w, width)
		}
	}
	if h := strings.Count(got, "\n") + 1; h != CardHeightOf(c, true) {
		t.Fatalf("a long description changed the card height: %d lines", h)
	}
}

// TestSubagentRow_GenericAgentTypeLeavesTheLine: "workflow-subagent" is what
// every unnamed workflow agent's .meta.json says, so printing it once per row
// distinguishes nothing. A named agent type still shows.
func TestSubagentRow_GenericAgentTypeLeavesTheLine(t *testing.T) {
	generic := subagentRow(domain.SubagentInfo{ID: "1", Type: genericAgentType, Model: "opus 5"}, 1).text
	if strings.Contains(generic, genericAgentType) {
		t.Fatalf("subagentRow() = %q, the generic agent type must not be printed", generic)
	}
	if strings.Contains(generic, widgets.Dash+" · opus 5") {
		t.Fatalf("subagentRow() = %q, dropping the generic type must not leave a dash behind", generic)
	}
	named := subagentRow(domain.SubagentInfo{ID: "1", Type: "pr-reviewer-backend", Model: "opus 5"}, 1).text
	if !strings.Contains(named, "pr-reviewer-backend") {
		t.Fatalf("subagentRow() = %q, a specific agent type informs and must stay", named)
	}
}

// TestSpanLabel_HonoursTheDomainContract walks every case of the
// (StartedAt, LastActiveAt, DurationRead) triple.
func TestSpanLabel_HonoursTheDomainContract(t *testing.T) {
	start := time.Date(2026, 7, 25, 16, 23, 32, 0, time.UTC)
	cases := []struct {
		name        string
		start, last time.Time
		read        bool
		want        string
	}{
		{"nothing read at all", time.Time{}, time.Time{}, false, widgets.Dash},
		{"no end read", start, time.Time{}, false, widgets.Dash},
		{"closed span", start, start.Add(3*time.Minute + 8*time.Second), true, "3m08s"},
		{"floor when the head was skipped", start, start.Add(3 * time.Minute), false, "≥3m00s"},
		{"a zero span is a real reading, not a dash", start, start, true, "0s"},
		{"sub-minute", start, start.Add(45 * time.Second), true, "45s"},
		{"past an hour drops the seconds", start, start.Add(time.Hour + 2*time.Minute + 41*time.Second), true, "1h02m"},
		{"an inverted span is refused, never negated", start, start.Add(-time.Minute), true, widgets.Dash},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := spanLabel(tc.start, tc.last, tc.read); got != tc.want {
				t.Fatalf("spanLabel() = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestSubagentRow_RunningDurationIsNeverPrintedWithoutTheRunningBadge is the
// honesty guard for rule 6: a running agent's span is elapsed-so-far, not a
// total, and the only thing saying so on the approved layout is the badge
// rendered right after it on the same line.
func TestSubagentRow_RunningDurationIsNeverPrintedWithoutTheRunningBadge(t *testing.T) {
	th := theme.Default()
	start := time.Date(2026, 7, 25, 16, 23, 32, 0, time.UTC)
	s := domain.SubagentInfo{
		ID: "1", Type: genericAgentType, Model: "opus 5", State: domain.SubagentRunning,
		StartedAt: start, LastActiveAt: start.Add(2*time.Minute + 43*time.Second), DurationRead: true,
	}
	line := renderActivityRow(th, subagentRow(s, 1), 120)
	if !strings.Contains(line, "2m43s") {
		t.Fatalf("row = %q, want the elapsed span", line)
	}
	if !strings.Contains(line, "running") {
		t.Fatalf("row = %q, a running agent's span must be qualified by the running badge on the same line", line)
	}
	if i, j := strings.Index(line, "2m43s"), strings.Index(line, "running"); i > j {
		t.Fatalf("row = %q, the badge must follow the figure it qualifies", line)
	}
}

// TestWorkflowRow_ElapsedFollowsTheSameDashDiscipline: the workflow's own span
// is a reading like the two counts beside it, and an unread one is "—".
func TestWorkflowRow_ElapsedFollowsTheSameDashDiscipline(t *testing.T) {
	start := time.Date(2026, 7, 25, 16, 20, 0, 0, time.UTC)
	timed := workflowRow(domain.WorkflowInfo{
		ID: "wf_7", Name: "impl", AgentsRead: true,
		StartedAt: start, LastActiveAt: start.Add(10*time.Minute + 41*time.Second), DurationRead: true,
	}).text
	if !strings.Contains(timed, "10m41s") {
		t.Fatalf("workflowRow() = %q, want the aggregated elapsed", timed)
	}
	untimed := workflowRow(domain.WorkflowInfo{ID: "wf_7", Name: "impl", AgentsRead: true}).text
	if !strings.HasSuffix(untimed, widgets.Dash) {
		t.Fatalf("workflowRow() = %q, an unread elapsed must be %q", untimed, widgets.Dash)
	}
	floor := workflowRow(domain.WorkflowInfo{
		ID: "wf_7", Name: "impl", AgentsRead: true,
		StartedAt: start, LastActiveAt: start.Add(10 * time.Minute),
	}).text
	if !strings.Contains(floor, "≥10m00s") {
		t.Fatalf("workflowRow() = %q, a floor elapsed must be marked", floor)
	}
}

// TestWorkflowRow_RunningCountIsDashWithoutAJournal: with no journal on disk
// no agent carries a state, and "0 running" would be a fabricated claim that
// the workflow is idle.
func TestWorkflowRow_RunningCountIsDashWithoutAJournal(t *testing.T) {
	w := domain.WorkflowInfo{ID: "wf_7", Name: "impl", AgentsRead: true,
		Agents: []domain.SubagentInfo{{ID: "1"}, {ID: "2"}}}

	got := workflowRow(w).text
	if strings.Contains(got, "0 running") {
		t.Fatalf("workflowRow() = %q, must not claim 0 running when no journal reported any state", got)
	}
	if !strings.Contains(got, widgets.Dash+" running") {
		t.Fatalf("workflowRow() = %q, want an honest %q running", got, widgets.Dash)
	}
	if !strings.Contains(got, "2 agents") {
		t.Fatalf("workflowRow() = %q, want the real agent count (a directory reading)", got)
	}
}

// TestWorkflowRow_UncountedAgentsAreDashNotZero: AgentsRead=false means the
// workflow's own dir could not be listed. "0 agents" would then be an
// assertion about something nobody read — the exact shape of fabrication this
// project is defined against.
func TestWorkflowRow_UncountedAgentsAreDashNotZero(t *testing.T) {
	got := workflowRow(domain.WorkflowInfo{ID: "wf_7", Name: "impl"}).text
	if strings.Contains(got, "0 agents") {
		t.Fatalf("workflowRow() = %q, an unlistable workflow dir must not report 0 agents", got)
	}
	if !strings.Contains(got, widgets.Dash+" agents") {
		t.Fatalf("workflowRow() = %q, want %q agents", got, widgets.Dash)
	}
}

func TestWorkflowRow_RunningCountIsRealWhenTheJournalSpoke(t *testing.T) {
	w := domain.WorkflowInfo{ID: "wf_7", Name: "impl", AgentsRead: true, Agents: []domain.SubagentInfo{
		{ID: "1", State: domain.SubagentRunning, TokensIn: 1000, TokensOut: 500},
		{ID: "2", State: domain.SubagentDone, TokensIn: 2000, TokensOut: 500},
	}}

	got := workflowRow(w).text
	if !strings.Contains(got, "1 running") {
		t.Fatalf("workflowRow() = %q, want 1 running", got)
	}
	// Per-agent TokensIn is a CONTEXT size, so summing agents sums the same
	// cached context N times. The row must not print that sum as a burn.
	if strings.Contains(got, "↑3k") || strings.Contains(got, "↑") {
		t.Fatalf("workflowRow() = %q, must not present summed per-agent context as a token figure", got)
	}
}

func TestWorkflowRow_UnnamedWorkflowIsDashNotGuessed(t *testing.T) {
	got := workflowRow(domain.WorkflowInfo{ID: "wf_7"}).text
	if !strings.Contains(got, workflowGlyph+" "+widgets.Dash) {
		t.Fatalf("workflowRow() = %q, an unparseable workflow script must leave the name %q", got, widgets.Dash)
	}
}

// TestRenderGrid_UsesACountBadgeAndKeepsCardHeight: GRID has no room for
// sub-rows, so activity collapses to "◇N ⧉M" and rows stay uniform — which
// is exactly what scrollOffset assumes for that layout.
func TestRenderGrid_UsesACountBadgeAndKeepsCardHeight(t *testing.T) {
	th := theme.Default()
	c := Card{Tool: "claude-code", Title: "fan out",
		Subagents: []domain.SubagentInfo{{ID: "a", Type: "Explore"}, {ID: "b", Type: "Plan"}, {ID: "c", Type: "Task"}},
		Workflows: []domain.WorkflowInfo{{ID: "wf_7", Name: "impl"}},
	}

	got := RenderGrid(th, []Card{c, c}, 0, 160, 0)
	if !strings.Contains(got, "◇3 ⧉1") {
		t.Fatalf("RenderGrid() = %q, want the compact activity count badge", got)
	}
	if strings.Contains(got, "Explore") {
		t.Fatalf("RenderGrid() rendered a full sub-row; grid has no room for them")
	}
	if n := len(cardLines(got)); n != CardHeight {
		t.Fatalf("grid row is %d lines, want a uniform CardHeight = %d", n, CardHeight)
	}
}

// --- RFC 0005 gap 1: the delegated tree's aggregate on screen ---------------

// linkedTreeCard is the parked-bg card as BuildCards produces it: its own
// transcript reported nothing (HasTokens false), and everything it knows about
// its burn comes from the tree of the interactive session that parked it.
func linkedTreeCard() Card {
	return Card{
		Tool: "claude-code", Title: "parked job", Status: "busy", Kind: "bg",
		HasTreeBurn: true, TreeBurnIn: 4_800, TreeBurnOut: 12_000,
		TreeAgents: 4, TreeSource: TreeLinked, TreeSessionID: "82787379-ee57-4203-84c7-16bef962c5fa",
	}
}

// The gap this closes: a bg card whose tree is alive used to render "Tokens: —"
// and nothing else, hiding all the work hanging under it. The dash is still
// correct about its OWN transcript and must stay — the tree is added beside it,
// never in place of it and never merged into it.
func TestRenderGutter_TreeAggregateFillsTheEmptyBgColumn(t *testing.T) {
	th := theme.Default()
	got := strings.Join(renderGutter(th, linkedTreeCard()), "\n")

	if !strings.Contains(got, "Tokens:") || !strings.Contains(got, widgets.Dash) {
		t.Fatalf("gutter = %q, want the own-transcript reading to still be an honest dash", got)
	}
	// Arrows, not figures: the aggregate's ↑ half is dominated by prompt
	// caching and its ↓ half needs a sub-row's width to read, so the gutter
	// marks that burn WAS read and leaves the numbers to the sub-rows.
	if !strings.Contains(got, "↑ ↓") {
		t.Fatalf("gutter = %q, want it to carry the tree burn arrows", got)
	}
	for _, unwanted := range []string{"5k", "12k"} {
		if strings.Contains(got, unwanted) {
			t.Fatalf("gutter = %q, want no aggregate figure %q", got, unwanted)
		}
	}
	// It must never borrow the own-tokens shape, which is what a reader scans
	// for "this session's reading".
	if strings.Contains(got, "IN ↑") || strings.Contains(got, "OUT↓") {
		t.Fatalf("gutter = %q, tree totals must not borrow the own-tokens shape", got)
	}
	// GRID draws no sub-rows, so this column is the ONLY place a borrowed
	// reading can say whose it is. Without the id it is six figures of another
	// session's work sitting in this card's token column, unattributed.
	if !strings.Contains(got, "827873") {
		t.Fatalf("gutter = %q, a borrowed tree must name the session it belongs to", got)
	}
	if strings.Contains(got, "Σ tree:") {
		t.Fatalf("gutter = %q, %q is the OWN-tree label and must not be used for a borrowed one", got, "Σ tree:")
	}
}

// GRID is the layout the attribution above exists for: renderCard skips the
// activity sub-rows entirely when compact, so anything the gutter doesn't say
// is not said at all.
func TestRenderCard_CompactStillAttributesABorrowedTree(t *testing.T) {
	th := theme.Default()
	got := renderCard(th, linkedTreeCard(), 60, false, true, 0)

	if strings.Contains(got, "Σ tree of") {
		t.Fatal("compact card rendered an activity sub-row; the gutter is supposed to be carrying this alone")
	}
	if !strings.Contains(got, "827873") {
		t.Fatalf("compact card = %q, want the borrowed tree attributed to its owning session", got)
	}
}

// The gutter is bounded by the middle zone's height: one line taller and it
// would outgrow the body block it is laid out against.
func TestRenderGutter_NeverOutgrowsTheMiddleZone(t *testing.T) {
	th := theme.Default()
	cases := map[string]Card{
		"own tokens": {HasTokens: true, TokensIn: 1, TokensOut: 2},
		"nothing":    {},
		"tree only":  linkedTreeCard(),
		"both":       {HasTokens: true, TokensIn: 1, TokensOut: 2, HasTreeBurn: true, TreeAgents: 2, TreeSource: TreeOwn},
		"linked tree, long session id": {HasTreeBurn: true, TreeBurnIn: 1, TreeBurnOut: 2, TreeAgents: 1,
			TreeSource: TreeLinked, TreeSessionID: "82787379-ee57-4203-84c7-16bef962c5fa"},
	}
	for name, c := range cases {
		if n := len(renderGutter(th, c)); n > midLines {
			t.Fatalf("%s: gutter is %d lines, must fit midLines = %d", name, n, midLines)
		}
	}
}

// The whole point of the aggregate: the reader is told what the figure is
// (summed burn, the one additive quantity a tree has) and whose tree it is.
func TestRenderCard_TreeAggregateIsLabelledAsBurnAndAttributed(t *testing.T) {
	th := theme.Default()
	got := RenderCard(th, linkedTreeCard(), 120, false, 0)

	for _, want := range []string{"4 agents", "Σ burn", "tree of 82787379"} {
		if !strings.Contains(got, want) {
			t.Fatalf("RenderCard() = %q, want it to say %q", got, want)
		}
	}
}

// The aggregate carries arrows, never figures — so there is nothing on the
// line for a floor marker to qualify, and a partial read must not smuggle one
// back in. The per-agent sub-rows are where a figure (and its floor) belongs.
func TestTreeSummaryRow_CarriesArrowsAndNeverFigures(t *testing.T) {
	c := linkedTreeCard()
	c.TreeBurnPartial = true
	r, ok := treeSummaryRow(c)
	if !ok {
		t.Fatal("treeSummaryRow() declined a card that has a tree")
	}
	if !strings.Contains(r.text, "↑ ↓ (Σ burn)") {
		t.Fatalf("row = %q, want the bare burn arrows", r.text)
	}
	for _, unwanted := range []string{"≥", "partial reads", "5k", "12k"} {
		if strings.Contains(r.text, unwanted) {
			t.Fatalf("row = %q, want no figure or figure-qualifier %q", r.text, unwanted)
		}
	}
}

// An own tree says "Σ tree" flatly: there is no other session to point at, and
// inventing one would be a fabricated relationship.
func TestTreeSummaryRow_OwnTreeNamesNoOtherSession(t *testing.T) {
	r, ok := treeSummaryRow(Card{TreeSource: TreeOwn, TreeSessionID: "s1", TreeAgents: 2, HasTreeBurn: true, TreeBurnIn: 10, TreeBurnOut: 3})
	if !ok {
		t.Fatal("treeSummaryRow() declined a card that has a tree")
	}
	if strings.Contains(r.text, "tree of") {
		t.Fatalf("row = %q, an own tree must not be attributed to another session", r.text)
	}
}

// Agents that were read but reported no usage: the count is real, the burn was
// never read — so a dash, not "↑0 ↓0".
func TestTreeSummaryRow_CountsAgentsWithoutClaimingTokens(t *testing.T) {
	r, ok := treeSummaryRow(Card{TreeSource: TreeOwn, TreeAgents: 3, HasTreeBurn: false})
	if !ok {
		t.Fatal("treeSummaryRow() declined a card that has a tree")
	}
	if !strings.Contains(r.text, "3 agents") || !strings.Contains(r.text, widgets.Dash) {
		t.Fatalf("row = %q, want the agent count plus a dash for the unread burn", r.text)
	}
	if strings.Contains(r.text, "↑0") || strings.Contains(r.text, "↓0") {
		t.Fatalf("row = %q, must not claim a zero reading", r.text)
	}
}

// A card with no tree grows no row at all — the aggregate is opt-in on real
// delegated activity, not a permanent line every card pays for.
func TestTreeSummaryRow_SilentWithoutATree(t *testing.T) {
	if _, ok := treeSummaryRow(Card{}); ok {
		t.Fatal("treeSummaryRow() produced a row for a card with no delegated tree")
	}
}

func TestActivityBadge_SilentWhenNothingWasRead(t *testing.T) {
	if got := activityBadge(Card{}); got != "" {
		t.Fatalf("activityBadge() = %q, want no badge when the adapter read no activity", got)
	}
}

// --- Animated border: the gradient must MEAN something, and must not move
// --- the layout by a single column.

// liveWorkflowCard is a card whose workflow journal reported an agent that
// started and has not finished — the one and only condition the animated
// border is allowed to light up for.
func liveWorkflowCard() Card {
	return Card{Tool: "claude-code", Title: "wf", Workflows: []domain.WorkflowInfo{
		{ID: "wf_7", Name: "impl", Agents: []domain.SubagentInfo{
			{ID: "1", Type: "workflow-subagent", State: domain.SubagentRunning},
			{ID: "2", Type: "workflow-subagent", State: domain.SubagentDone},
		}},
	}}
}

// TestAnimatedBorderRamp_OnlyLightsUpForRealLiveWork is the honesty gate on
// the effect: it is a reading, not decoration. Anything short of "the journal
// says an agent is running right now" must fall back to the solid tool color.
func TestAnimatedBorderRamp_OnlyLightsUpForRealLiveWork(t *testing.T) {
	th := theme.Default()

	stateless := liveWorkflowCard()
	stateless.Workflows[0].Agents = []domain.SubagentInfo{{ID: "1"}, {ID: "2"}}
	finished := liveWorkflowCard()
	finished.Workflows[0].Agents = []domain.SubagentInfo{{ID: "1", State: domain.SubagentDone}}

	cases := []struct {
		name string
		c    Card
		want bool // want an animated border
	}{
		{"no activity at all", Card{Tool: "claude-code"}, false},
		{"workflow with no journal (state unknown)", stateless, false},
		{"workflow whose agents all finished", finished, false},
		{"workflow with a running agent", liveWorkflowCard(), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := animatedBorderRamp(th, tc.c) != nil
			if got != tc.want {
				t.Fatalf("animatedBorderRamp() animated = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestGradientBorder_MatchesTheSolidBorderGeometry: the hand-drawn border has
// to be the exact same box lipgloss's own Border() draws — same glyphs, same
// line count, same width per line. If it isn't, every card below it in LIST
// scrolls to the wrong line and GRID columns stop lining up.
func TestGradientBorder_MatchesTheSolidBorderGeometry(t *testing.T) {
	th := theme.Default()
	const styleWidth = 40
	content := "alpha\nbeta\ngamma"

	base := lipgloss.NewStyle().Padding(0, 1).Width(styleWidth)
	inner := base.Render(content)
	solid := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).BorderForeground(th.ToolClaude).
		Padding(0, 1).Width(styleWidth).Render(content)
	grad := gradientBorder(inner, th.ActivityGradient(), 5)

	solidLines, gradLines := cardLines(solid), cardLines(grad)
	if len(solidLines) != len(gradLines) {
		t.Fatalf("gradient border produced %d lines, solid border %d", len(gradLines), len(solidLines))
	}
	for i := range solidLines {
		sw, gw := lipgloss.Width(solidLines[i]), lipgloss.Width(gradLines[i])
		if sw != gw {
			t.Fatalf("line %d: gradient width %d, solid width %d", i, gw, sw)
		}
		if gw != styleWidth+2 {
			t.Fatalf("line %d: width %d, want Style.Width(n)+2 = %d", i, gw, styleWidth+2)
		}
	}
	b := lipgloss.RoundedBorder()
	if !strings.Contains(gradLines[0], b.TopLeft) || !strings.Contains(gradLines[0], b.TopRight) {
		t.Fatalf("top line %q lost its rounded corners", gradLines[0])
	}
	last := gradLines[len(gradLines)-1]
	if !strings.Contains(last, b.BottomLeft) || !strings.Contains(last, b.BottomRight) {
		t.Fatalf("bottom line %q lost its rounded corners", last)
	}
}

// TestRenderCard_AnimatedBorderDoesNotResizeTheCard is the same guarantee one
// level up, on a whole real card: lighting the border up must not cost or add
// a single line or column, at any frame.
func TestRenderCard_AnimatedBorderDoesNotResizeTheCard(t *testing.T) {
	th := theme.Default()
	live := liveWorkflowCard()
	still := liveWorkflowCard()
	still.Workflows[0].Agents = []domain.SubagentInfo{
		{ID: "1", Type: "workflow-subagent", State: domain.SubagentDone},
		{ID: "2", Type: "workflow-subagent", State: domain.SubagentDone},
	}

	if animatedBorderRamp(th, live) == nil {
		t.Fatalf("test setup: the live card should be taking the gradient path")
	}
	if animatedBorderRamp(th, still) != nil {
		t.Fatalf("test setup: the finished card should be taking the solid path")
	}

	want := cardLines(RenderCard(th, still, 100, false, 0))
	for _, frame := range []int{0, 1, 7, 23, 24, 1000} {
		got := cardLines(RenderCard(th, live, 100, false, frame))
		if len(got) != len(want) {
			t.Fatalf("frame %d: animated card is %d lines, solid card is %d", frame, len(got), len(want))
		}
		if h := CardHeightOf(live, false); len(got) != h {
			t.Fatalf("frame %d: animated card is %d lines, CardHeightOf() predicted %d", frame, len(got), h)
		}
		for i := range want {
			if w, g := lipgloss.Width(want[i]), lipgloss.Width(got[i]); w != g {
				t.Fatalf("frame %d, line %d: animated width %d, solid width %d", frame, i, g, w)
			}
		}
	}
}

// TestRampIndex_WalksTheRampOncePerLapAndShiftsPerFrame pins the motion
// itself: one trip around the perimeter is one trip through the ramp, and
// bumping the frame rotates it by exactly one entry (that rotation IS the
// animation). Tested here, on the pure index math, rather than by digging
// ANSI escapes out of a rendered card — under a test's Ascii color profile
// there are no escapes to dig.
func TestRampIndex_WalksTheRampOncePerLapAndShiftsPerFrame(t *testing.T) {
	const perim, rampLen = 240, 24

	seen := map[int]bool{}
	for p := 0; p < perim; p++ {
		seen[rampIndex(p, perim, rampLen, 0)] = true
	}
	if len(seen) != rampLen {
		t.Fatalf("a lap of the perimeter touched %d of %d ramp entries, want the whole ramp", len(seen), rampLen)
	}

	for p := 0; p < perim; p++ {
		at0 := rampIndex(p, perim, rampLen, 0)
		if got, want := rampIndex(p, perim, rampLen, 1), (at0+1)%rampLen; got != want {
			t.Fatalf("p=%d: frame 1 gave ramp entry %d, want %d (one step on from %d)", p, got, want, at0)
		}
		// A full lap of frames returns to where it started — the ramp is
		// cyclic, so the animation never snaps.
		if got := rampIndex(p, perim, rampLen, rampLen); got != at0 {
			t.Fatalf("p=%d: frame %d gave %d, want the cycle to close back on %d", p, rampLen, got, at0)
		}
		// A negative frame indexes instead of panicking.
		if got, want := rampIndex(p, perim, rampLen, -1), posMod(at0-1, rampLen); got != want {
			t.Fatalf("p=%d: frame -1 gave %d, want %d", p, got, want)
		}
	}
}

// TestGradientBorder_DegeneratePerimeterDoesNotPanic: renderCard clamps
// widths, but the border helper should still be total on nonsense input
// rather than dividing by zero.
func TestGradientBorder_DegeneratePerimeterDoesNotPanic(t *testing.T) {
	if got := gradientBorder("", nil, 3); got != "" {
		t.Fatalf("gradientBorder(empty, no ramp) = %q, want the input back untouched", got)
	}
}

// Two cards of the same board must not spell the same quantity two ways. Seen
// live before the fix: one card read "196k/1000k" while its neighbour read
// "116k/1.0M" — the k branch rounds to whole thousands, so everything from
// 999_500 up carried into a four-digit "k".
func TestFormatTokens_NeverPrintsAFourDigitK(t *testing.T) {
	cases := []struct {
		n    int64
		want string
	}{
		{999, "999"},
		{1_000, "1k"},
		{999_499, "999k"},
		{999_500, "1.0M"}, // the carry point, not the literal million
		{1_000_000, "1.0M"},
		{1_400_000, "1.4M"},
	}
	for _, tc := range cases {
		if got := formatTokens(tc.n); got != tc.want {
			t.Errorf("formatTokens(%d) = %q, want %q", tc.n, got, tc.want)
		}
	}
}

// Liveness owns the border, so selection needs a channel that survives it.
// The regression this pins: the selected card is the one the user is looking
// at, and it used to be the one card that could never animate.
func TestRenderCard_SelectedLiveCardAnimatesAndStillMarksTheCursor(t *testing.T) {
	th := theme.Default()
	live := liveWorkflowCard()

	if animatedBorderRamp(th, live) == nil {
		t.Fatal("test setup: the live card should be taking the gradient path")
	}

	selected := RenderCard(th, live, 100, true, 0)
	unselected := RenderCard(th, live, 100, false, 0)

	if !strings.Contains(selected, "▌") {
		t.Errorf("selected card = %q, want the cursor marker", firstLine(selected))
	}
	if strings.Contains(unselected, "▌") {
		t.Errorf("unselected card = %q, want no cursor marker", firstLine(unselected))
	}
	// The marker is spent out of the header's own width, so selection must not
	// change the block's geometry — model.go's scroll math depends on it.
	if got, want := lipgloss.Width(selected), lipgloss.Width(unselected); got != want {
		t.Errorf("selected width = %d, unselected = %d; selection must not resize the card", got, want)
	}
	// Height legitimately differs — a selected card expands its workflow
	// agents into sub-rows — but it must be exactly what CardHeightOf claims,
	// or model.go's scroll math drifts.
	if got, want := len(cardLines(selected)), CardHeightOf(live, true); got != want {
		t.Errorf("selected height = %d, CardHeightOf says %d", got, want)
	}
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// --- The structural gap the refutation round found ------------------------
//
// CardHeightOf is consumed as TRUTH by three separate places (scrollOffset,
// maxCardScroll, clipCardsVertically). Until now nothing compared it against
// the renderer: model_test's own board is BUILT from CardHeightOf, so it can
// never disagree with it, and every render_test that measured a card used
// ASCII. A card whose sub-row text carried a double-width rune wrapped inside
// its own .Width() box and grew lines nobody counted — which put the tail of
// an oversized selected card back out of reach, the exact failure RFC 0005's
// card scroll exists to fix.
//
// This is the missing assertion, run over the matrix that found it.

func heightMatrixCard(desc string, phases, agents int) Card {
	w := domain.WorkflowInfo{ID: "wf_7c31", Name: "vozes-f25-design", AgentsRead: true, Description: desc}
	for i := 0; i < phases; i++ {
		w.Phases = append(w.Phases, "日本語のフェーズ 🚀 "+strconv.Itoa(i))
	}
	for i := 0; i < agents; i++ {
		w.Agents = append(w.Agents, domain.SubagentInfo{
			ID: strconv.Itoa(i), Type: "🚀 pr-reviewer-日本語", Model: "opus 5",
			State: domain.SubagentDone, TokensIn: 49000, BurnOut: 13000, BurnRead: true,
		})
	}
	return Card{
		Title:      "🚀 vozes.social 日本語 F2.5",
		CWD:        "/Users/x/www/personal/vozes.social/日本語",
		LastAction: "🔧 Task: 日本語のアクション 🚀",
		Workflows:  []domain.WorkflowInfo{w},
		Subagents: []domain.SubagentInfo{
			{ID: "s1", Type: "Explore 🚀", Model: "sonnet 4.5", TokensIn: 12000},
		},
	}
}

// TestCardHeightOf_MatchesTheRenderedCard asserts the prediction against the
// real renderer, over emoji/CJK text at every width the layout supports.
func TestCardHeightOf_MatchesTheRenderedCard(t *testing.T) {
	th := theme.Default()
	descs := map[string]string{
		"empty":  "",
		"ascii":  "Maps the repo and drafts the F2.5 contract",
		"accent": "Mapeia o repo e desenha o contrato do F2.5 (papéis/root, moderação, cor da voz, i18n…)",
		"emoji":  strings.Repeat("🚀", 40),
		"cjk":    strings.Repeat("日本語", 20),
		"long":   strings.Repeat("uma descrição muito longa que não cabe 🚀 ", 20),
	}
	for _, width := range []int{40, 60, 80, 100, 120} {
		for name, desc := range descs {
			for _, phases := range []int{0, 3, 10} {
				for _, agents := range []int{0, 3, 9, 40} {
					for _, selected := range []bool{false, true} {
						c := heightMatrixCard(desc, phases, agents)
						got := RenderCard(th, c, width, selected, 0)
						lines := strings.Split(got, "\n")
						if want := CardHeightOf(c, selected); len(lines) != want {
							t.Fatalf("w=%d desc=%s phases=%d agents=%d selected=%v: rendered %d lines, CardHeightOf says %d",
								width, name, phases, agents, selected, len(lines), want)
						}
						for _, ln := range lines {
							if w := lipgloss.Width(ln); w != width {
								t.Fatalf("w=%d desc=%s phases=%d agents=%d selected=%v: line %q is %d columns",
									width, name, phases, agents, selected, ln, w)
							}
						}
					}
				}
			}
		}
	}
}

// TestActivityRows_LabelledRowsKeepTheirLabel: description and phases lead
// with their meaning, so they truncate from the tail. Head-truncated, "fases:
// Mapa · Design · Plano" became "…Design · Plano" — a bare list of proper
// nouns indistinguishable from a description. Agent rows keep the opposite
// behaviour on purpose: their qualifier trails the figure it qualifies.
func TestActivityRows_LabelledRowsKeepTheirLabel(t *testing.T) {
	th := theme.Default()
	c := Card{Workflows: []domain.WorkflowInfo{{
		ID: "wf_7", Name: "impl", AgentsRead: true,
		Description: "Mapeia o repo e desenha o contrato do F2.5 e mais um monte de coisas",
		Phases:      []string{"Mapa do repositório", "Design do contrato", "Plano de implementação", "Revisão cruzada", "Rollout"},
	}}}
	rows := activityRows(c, false)
	var desc, phases string
	for _, r := range rows {
		if strings.HasPrefix(r.text, "fases: ") {
			phases = renderActivityRow(th, r, 48)
		} else if strings.HasPrefix(r.text, "Mapeia") {
			desc = renderActivityRow(th, r, 48)
		}
	}
	if !strings.Contains(phases, "fases: Mapa") {
		t.Fatalf("phases row = %q, the label and the first phase must survive truncation", phases)
	}
	if !strings.Contains(desc, "Mapeia o repo") {
		t.Fatalf("description row = %q, a description truncated from its head loses its subject", desc)
	}
	if !strings.HasSuffix(strings.TrimRight(phases, " "), "…") {
		t.Fatalf("phases row = %q, a tail-truncated row must say it was cut", phases)
	}
}

// TestSubagentRow_UnstatedAgentNeverPrintsAClosedTotal is the honesty guard
// for the path that had none. Every plain Task subagent (RFC 0004,
// subagents.go) comes out of the adapter with State == "" — there is no
// journal to read one from and the adapter refuses to guess — so it gets no
// state badge. The badge is what qualifies a RUNNING agent's figure as
// elapsed-so-far; with no badge the bare "3m08s" was byte-for-byte the format
// a finished agent's total prints in. It is a floor, and it must say so.
func TestSubagentRow_UnstatedAgentNeverPrintsAClosedTotal(t *testing.T) {
	th := theme.Default()
	start := time.Date(2026, 7, 25, 16, 23, 32, 0, time.UTC)
	base := domain.SubagentInfo{
		ID: "1", Type: "Explore", Model: "opus 5", TokensIn: 49000, BurnOut: 13000, BurnRead: true,
		StartedAt: start, LastActiveAt: start.Add(3*time.Minute + 8*time.Second), DurationRead: true,
	}

	unstated := renderActivityRow(th, subagentRow(base, 0), 120)
	if !strings.Contains(unstated, "≥3m08s") {
		t.Fatalf("row = %q, an agent with no state read has no badge to qualify its span — it must be marked a floor", unstated)
	}

	done := base
	done.State = domain.SubagentDone
	if line := renderActivityRow(th, subagentRow(done, 0), 120); !strings.Contains(line, "· 3m08s") || strings.Contains(line, "≥3m08s") {
		t.Fatalf("row = %q, a finished agent's span IS a closed total and must print plain", line)
	}

	// The approved layout, verbatim: a running agent keeps the plain figure,
	// because the badge on the same line is what qualifies it.
	running := base
	running.State = domain.SubagentRunning
	line := renderActivityRow(th, subagentRow(running, 0), 120)
	if strings.Contains(line, "≥3m08s") {
		t.Fatalf("row = %q, the running badge already qualifies the figure; the approved layout prints it plain", line)
	}
}

// TestSpanLabel_AnAbsurdSpanIsNoReading: time.Time.Sub SATURATES on overflow
// instead of going negative, so a stamp far enough away sails past the "d < 0"
// guard and renders as a clean total ("2562047h47m"). A clock that wrong is
// not a long agent, and the honest answer is the same one an unstamped
// transcript gets.
func TestSpanLabel_AnAbsurdSpanIsNoReading(t *testing.T) {
	start := time.Date(2026, 7, 25, 16, 23, 32, 0, time.UTC)
	for _, last := range []time.Time{
		time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC),
		start.Add(2 * maxRenderableSpan),
	} {
		if got := spanLabel(start, last, true); got != widgets.Dash {
			t.Fatalf("spanLabel(%v) = %q, want %q — no clock produced that span", last, got, widgets.Dash)
		}
	}
	// The bound is generous, not tight: a genuinely long-lived reading below
	// it still renders.
	if got := spanLabel(start, start.Add(30*24*time.Hour), true); got == widgets.Dash {
		t.Fatalf("spanLabel() refused a month-long span; the bound is meant to catch corrupt clocks, not long work")
	}
}

// settledWorkflowCard is a finished batch: every agent terminal, nothing to
// act on any more. The shape the collapse exists for.
func settledWorkflowCard() Card {
	agents := make([]domain.SubagentInfo, 0, 12)
	for i := 0; i < 12; i++ {
		agents = append(agents, domain.SubagentInfo{
			ID: strconv.Itoa(i), Type: "workflow-subagent", Model: "opus 5",
			State: domain.SubagentDone,
		})
	}
	return Card{
		Tool: "claude-code", Title: "done batch", Status: "idle",
		Workflows: []domain.WorkflowInfo{{
			ID: "wf_1", Name: "vozes-f25-design", Description: "Mapeia o repo",
			Phases: []string{"Mapa", "Design"}, Agents: agents, AgentsRead: true,
		}},
	}
}

// A card at rest should not spend a dozen lines on identical "✓ done" rows —
// but selecting it is the user asking for everything, and that promise does
// not lapse because the batch finished.
func TestActivityRows_SettledWorkflowFoldsAtRestAndOpensOnSelection(t *testing.T) {
	c := settledWorkflowCard()

	atRest := activityRows(c, false)
	if got := len(atRest); got != 2 {
		t.Fatalf("at rest rows = %d, want 2 (headline + description): %+v", got, atRest)
	}
	if !strings.Contains(atRest[0].text, "✓ done") {
		t.Errorf("headline = %q, want it to say done instead of counting to zero", atRest[0].text)
	}
	if strings.Contains(atRest[0].text, "running") {
		t.Errorf("headline = %q, want no running count on a settled workflow", atRest[0].text)
	}
	for _, r := range atRest {
		if strings.Contains(r.text, "fases:") {
			t.Errorf("at rest = %+v, want the phases line folded away", atRest)
		}
	}

	opened := activityRows(c, true)
	if len(opened) <= len(atRest) {
		t.Fatalf("selected rows = %d, at rest = %d; selection must expand", len(opened), len(atRest))
	}
	agentRows := 0
	for _, r := range opened {
		if strings.Contains(r.text, "opus 5") {
			agentRows++
		}
	}
	if agentRows != 12 {
		t.Errorf("selected agent rows = %d, want all 12 (no cap when selected)", agentRows)
	}
	// The renderer and the scroll math must not disagree about any of this.
	for _, selected := range []bool{false, true} {
		want := CardHeightOf(c, selected)
		if got := len(cardLines(RenderCard(theme.Default(), c, 100, selected, 0))); got != want {
			t.Errorf("selected=%v: rendered %d lines, CardHeightOf says %d", selected, got, want)
		}
	}
}

// An interruption is the one thing in a finished batch a reader must not miss.
// Folding the rows away must not fold it away with them.
func TestWorkflowRow_SettledWorkflowPromotesAnInterruption(t *testing.T) {
	c := settledWorkflowCard()
	c.Workflows[0].Agents[3].State = domain.SubagentInterrupted

	row := workflowRow(c.Workflows[0])
	if !strings.Contains(row.text, "✓ done, 1 interrupted") {
		t.Fatalf("row = %q, want the interruption promoted onto the headline", row.text)
	}
}

// "settled" is stricter than "running == 0": an agent the adapter could not
// settle either way means the workflow was observed incompletely, not that it
// finished. Declaring it done would be the fabrication the project forbids.
func TestWorkflowSettled_UnknownStateOrUnreadAgentsIsNeverDone(t *testing.T) {
	unknown := settledWorkflowCard()
	unknown.Workflows[0].Agents[5].State = "" // nothing on disk said either way
	if settled, _ := workflowSettled(unknown.Workflows[0]); settled {
		t.Error("a workflow holding an unsettled agent must not read as done")
	}
	if rows := activityRows(unknown, false); len(rows) <= 2 {
		t.Errorf("rows = %d, want the workflow still expanded when not settled", len(rows))
	}

	unread := settledWorkflowCard()
	unread.Workflows[0].AgentsRead = false
	unread.Workflows[0].Agents = nil
	if settled, _ := workflowSettled(unread.Workflows[0]); settled {
		t.Error("a workflow whose agents were never listed must not read as done")
	}
}
