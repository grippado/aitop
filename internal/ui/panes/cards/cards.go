// Package cards builds and renders aitop's primary surface: one card per
// live/recent agent session. This is a pure presentation join over
// domain.Snapshot — it does not talk to any Source, it only reshapes data
// the backend already produced.
//
// Known honesty gaps, inherited from what adapters currently populate (not
// this package's decision to make, and not fixed here since the backend
// is out of scope for this refactor): SessionInfo.Branch/Dirty are not set
// by any adapter yet, so the card's footer context-line falls back to "—"
// on real data today (Model, unlike those two, IS populated by most
// adapters now). Tokens and context% come straight from each session
// (SessionInfo.TokensIn/TokensOut/ContextUsedPct) when the adapter has a
// per-session source. Cost/rate-limits have no per-session source and
// stay tool-wide (every session's card shows the same cost/limit reading
// for that tool) — process-count/CPU-sum is attributed to one
// "representative" session per tool (the alive one with the most recent
// activity) so it isn't double-counted across cards.
//
// One cross-tool concern lives here too: a cursor-agent CLI run and its
// mirror inside Cursor IDE's own composer store share the same session ID
// (confirmed — see internal/source/cursor's enrichWithComposer), so
// BuildCards drops the "cursor" (IDE) card for any session ID a
// cursor-agent session already claims, rather than showing the identical
// real task twice.
package cards

import (
	"sort"
	"time"

	"github.com/grippado/aitop/internal/domain"
)

// SortColumn selects card ordering, cycled via 'o'.
type SortColumn int

const (
	SortContext SortColumn = iota
	SortTokens
	SortAge
	SortTool
)

func (c SortColumn) String() string {
	switch c {
	case SortTokens:
		return "tokens"
	case SortAge:
		return "age"
	case SortTool:
		return "tool"
	default:
		return "ctx"
	}
}

// Title provenance (Card.TitleSource). A card with no title at all keeps
// "", and the UI falls back to its own computed placeholder (the project
// directory name) — see fallbackTitle in render.go.
const (
	// TitleFromTranscript: the tool's own auto-generated conversation title
	// (Claude Code's ai-title). The real thing.
	TitleFromTranscript = "transcript"
	// TitleFromSessionName: the harness-assigned session name from the
	// session file. Real, on-disk, and the ONLY label a freshly parked bg
	// session has (its transcript is still empty) — but weaker than a
	// transcript title, and weaker still when NameSource == "derived",
	// which means the harness derived it rather than anyone choosing it.
	TitleFromSessionName = "session-name"
)

// Parent provenance (Card.ParentSource): how this card's ParentPID was
// established. Empty when ParentPID is 0.
const (
	// ParentFromPPID: RFC 0003's process-tree walk (first tracked ancestor
	// of the PPID chain). Real, but a heuristic over live processes.
	ParentFromPPID = "ppid"
	// ParentFromJobLink: the tool's own file-backed jobId/parkedJobId pair
	// (RFC 0004). Explicit, written by the harness itself, and therefore
	// authoritative — it OVERRIDES ParentFromPPID when the two disagree.
	ParentFromJobLink = "job-link"
)

// Tree-burn provenance (Card.TreeSource): where TreeBurnIn/Out came from.
const (
	// TreeOwn: aggregated from the subagents/workflows hanging under THIS
	// session's own subtree.
	TreeOwn = "own"
	// TreeLinked: this session has no tree of its own, and the numbers are
	// aggregated from the tree of the session it is job-linked to (the
	// interactive session that parked this bg job). TreeSessionID names
	// that session — the UI must say whose tree it is showing.
	TreeLinked = "linked"
)

// Card is one agent/session, denormalized for rendering.
//
// The JSON tags are a PUBLIC CONTRACT: internal/webserver serves this exact
// struct to the browser view, so the web UI paints the very cards the TUI
// renders instead of re-joining the snapshot itself (that duplicate join is
// what let the two surfaces drift). Two rules govern them, and they are the
// honesty invariant (#2) expressed in JSON:
//
//   - A field whose zero value means "no reading" carries omitempty: an
//     absent key is the "—" the renderer must show. AgeSec, PID, TreeSource,
//     every string, StartedAt (omitzero, as in domain) are of this kind.
//   - A field whose zero value is a REAL reading does NOT carry omitempty,
//     because dropping it would be indistinguishable from "unread". ProcCount
//     and ProcCPUSum are of this kind (a session really can own zero extra
//     processes and zero summed CPU), as is Depth (0 is "root", not "unknown").
//     So are the gates themselves — HasTokens, HasCost, HasContext,
//     HasTreeBurn: for the values they guard it is the GATE, not the value,
//     that a renderer must branch on, and a gated value with its gate off
//     means nothing at all and must never be painted.
type Card struct {
	Tool      string `json:"tool"`
	SessionID string `json:"session_id"`
	PID       int    `json:"pid,omitempty"`
	Status    string `json:"status"` // "busy" | "idle" | "unknown" (raw session status)
	Alive     bool   `json:"alive"`
	CWD       string `json:"cwd,omitempty"`
	Branch    string `json:"branch,omitempty"`
	Dirty     bool   `json:"dirty,omitempty"`
	Model     string `json:"model,omitempty"`
	// Title is the card's header label and TitleSource says where it came
	// from. Precedence: the transcript's own title wins; a session whose
	// transcript is empty (the just-parked bg case, which used to render a
	// mute card) falls back to the session file's Name; with neither, both
	// stay "" and render.go computes its own placeholder from the CWD.
	// Name/NameSource are also exposed raw below, so nothing is lost.
	Title       string `json:"title,omitempty"`
	TitleSource string `json:"title_source,omitempty"`
	LastAction  string `json:"last_action,omitempty"` // e.g. "🔧 Bash: go test ./..." — "" when unavailable
	// AgeSec is seconds since last activity, and it is absent (not 0) when
	// the session reported no UpdatedAt at all — the same distinction
	// AgeString makes when it renders sec <= 0 as a dash.
	AgeSec float64 `json:"age_sec,omitempty"`

	// Session-file identity, verbatim from the adapter (RFC 0004 Layer 0).
	// Every one of these is either a key the tool actually wrote or the
	// zero value meaning "not reported" — none is derived here.
	Name        string    `json:"name,omitempty"`
	NameSource  string    `json:"name_source,omitempty"`   // e.g. "derived" — a harness label, not a chosen title
	JobID       string    `json:"job_id,omitempty"`        // the background job this session IS
	ParkedJobID string    `json:"parked_job_id,omitempty"` // the background job this session PARKED
	AgentType   string    `json:"agent_type,omitempty"`
	Entrypoint  string    `json:"entrypoint,omitempty"`
	Version     string    `json:"version,omitempty"`
	StartedAt   time.Time `json:"started_at,omitzero"`

	// Delegated activity (RFC 0004): the Task subagents and multi-agent
	// workflows running under this session, exactly as the adapter read
	// them off disk. Empty means "nothing on disk said otherwise".
	Subagents []domain.SubagentInfo `json:"subagents,omitempty"`
	Workflows []domain.WorkflowInfo `json:"workflows,omitempty"`

	// Aggregated BURN of the delegated tree above: the sum of the tree's
	// per-agent BurnIn/BurnOut, which are the only per-agent figures that may
	// be added up at all (SubagentInfo documents why — TokensIn is a context
	// window, and N agents do not burn N windows).
	//
	// Deliberately kept in SEPARATE fields from TokensIn/TokensOut: those are
	// and stay this session's OWN transcript reading, and the two are never
	// summed — a reader must always be able to tell which number is which.
	// TreeSource says whose tree it is (TreeOwn / TreeLinked), TreeSessionID
	// which session it hangs under, TreeAgents how many agents were summed,
	// and TreeBurnPartial that at least one of them contributed a floor
	// rather than a total (the UI then shows "≥").
	//
	// TreeSource is the gate: "" means there is no tree to speak of and every
	// number below is meaningless. TreeBurnIn/TreeBurnOut/TreeAgents are
	// therefore serialized even at zero — with the gate on, a zero is a real
	// reading (an agent that produced no output yet), which omitempty would
	// turn into a phantom "unread".
	HasTreeBurn     bool   `json:"has_tree_burn"`
	TreeBurnIn      int64  `json:"tree_burn_in"`
	TreeBurnOut     int64  `json:"tree_burn_out"`
	TreeBurnPartial bool   `json:"tree_burn_partial"`
	TreeAgents      int    `json:"tree_agents"`
	TreeSource      string `json:"tree_source,omitempty"`
	TreeSessionID   string `json:"tree_session_id,omitempty"`

	// Session lineage (RFC 0003 + RFC 0004). Kind is the tool's own session
	// kind ("bg" | "interactive"), empty when the tool has no such concept —
	// the UI shows no badge then. ParentPID is the PID of another CARDED
	// session that spawned this one (0 = a root); ParentSource says how that
	// link was established (ParentFromPPID / ParentFromJobLink);
	// ParentLabel is that parent's display label, resolved from the board —
	// "" when ParentPID doesn't land on a card (the UI says "parent not on
	// board", never invents a name). Depth is the LIST-layout nesting indent
	// (0 = root), set by NestByParent; GRID leaves it 0 and stays flat.
	//
	// There is exactly ONE hierarchy here, not two: the job link and the
	// PPID walk both write this same ParentPID, with the job link winning
	// (see applyJobLineage).
	Kind         string `json:"kind,omitempty"`
	ParentPID    int    `json:"parent_pid,omitempty"`
	ParentSource string `json:"parent_source,omitempty"`
	ParentLabel  string `json:"parent_label,omitempty"`
	// Depth 0 is a real reading ("this card is a root"), so it is always
	// serialized. A flat renderer (the GRID layout's equivalent) may ignore
	// it; it must not read an absent key as anything.
	Depth int `json:"depth"`

	HasContext bool    `json:"has_context"`
	ContextPct float64 `json:"context_pct"`

	// HasTokens is the gate; TokensIn/TokensOut are serialized at zero
	// because with the gate on one of them legitimately IS zero (a session
	// that has read input but emitted no output yet).
	HasTokens bool  `json:"has_tokens"`
	TokensIn  int64 `json:"tokens_in"`
	TokensOut int64 `json:"tokens_out"`

	// HasCost is the gate, and here zero is the most common REAL reading of
	// all: a tool whose cost-day file simply records no spend today. Dropping
	// it would render "—" over a confirmed $0.00.
	HasCost      bool    `json:"has_cost"`
	CostTodayUSD float64 `json:"cost_today_usd"`
	CostMonthUSD float64 `json:"cost_month_usd"`

	// Pointers: nil (absent) means the tool reported no limit at all, while a
	// present 0 means a real, fully-consumed-or-untouched reading. omitempty
	// on a pointer drops only the nil, which is exactly the wanted split.
	LimitFiveHour *float64 `json:"limit_five_hour,omitempty"`
	LimitWeekly   *float64 `json:"limit_weekly,omitempty"`

	// ProcCount 0 means no process was attributed to this card, and it gates
	// ProcCPUSum — which stays unconditional because a counted process
	// sitting at 0% CPU is a real reading, not a missing one.
	ProcCount  int     `json:"proc_count"`
	ProcCPUSum float64 `json:"proc_cpu_sum"`
}

// BuildCards joins Sessions/Processes/Usage into cards, applying an
// optional tool filter ("" = all).
func BuildCards(snap domain.Snapshot, toolFilter string) []Card {
	usageByTool := map[string]domain.UsageInfo{}
	for _, u := range snap.Usage {
		usageByTool[u.Tool] = u
	}

	procByPID := map[int]domain.ProcessInfo{}
	for _, p := range snap.Processes {
		procByPID[p.PID] = p
	}

	// One representative session per tool absorbs processes that can't be
	// tied to a specific session PID (e.g. Cursor's many helper processes,
	// or a Claude daemon PID with no session file of its own) — prefer the
	// alive session with the most recent activity, so it isn't split
	// arbitrarily or duplicated across every card of that tool.
	representative := map[string]domain.SessionInfo{}
	for _, s := range snap.Sessions {
		if toolFilter != "" && s.Tool != toolFilter {
			continue
		}
		cur, ok := representative[s.Tool]
		if !ok || isBetterRepresentative(s, cur) {
			representative[s.Tool] = s
		}
	}

	matchedPID := map[int]bool{}
	for _, s := range snap.Sessions {
		if s.PID != 0 {
			if _, ok := procByPID[s.PID]; ok {
				matchedPID[s.PID] = true
			}
		}
	}
	leftoverCount := map[string]int{}
	leftoverCPU := map[string]float64{}
	for _, p := range snap.Processes {
		if matchedPID[p.PID] {
			continue
		}
		leftoverCount[p.Tool]++
		leftoverCPU[p.Tool] += p.CPUPct
	}

	cursorAgentIDs := map[string]bool{}
	for _, s := range snap.Sessions {
		if s.Tool == "cursor-agent" && s.ID != "" {
			cursorAgentIDs[s.ID] = true
		}
	}

	now := time.Now()
	var out []Card
	for _, s := range snap.Sessions {
		if toolFilter != "" && s.Tool != toolFilter {
			continue
		}
		if !s.Alive {
			// A known-but-dead session (e.g. a Codex rollout from weeks
			// ago, surfaced by Sessions() for historical visibility) is
			// not a running agent — it doesn't get a card. See
			// isBetterRepresentative/leftover attribution below, which
			// already prefer alive sessions for the same reason.
			continue
		}
		if s.Tool == "cursor" && s.ID != "" && cursorAgentIDs[s.ID] {
			// The exact same real task, observed twice: cursor-agent CLI
			// runs share their composerId with Cursor IDE's own composer
			// store (confirmed — a cursor-agent transcript file is
			// literally named after the same composerId), so without this
			// the identical task gets two cards. cursor-agent wins: its
			// own transcript is the more precise per-session source (real
			// tokens, more granular last action) than the composer-store
			// enrichment the cursor (IDE) adapter falls back to for the
			// same underlying data.
			continue
		}
		c := Card{
			Tool: s.Tool, SessionID: s.ID, PID: s.PID, Status: s.Status,
			Alive: s.Alive, CWD: s.CWD, Branch: s.Branch, Dirty: s.Dirty, Model: s.Model,
			LastAction: s.LastAction,
			Kind:       s.Kind, ParentPID: s.ParentPID,
			Name: s.Name, NameSource: s.NameSource,
			JobID: s.JobID, ParkedJobID: s.ParkedJobID,
			AgentType: s.AgentType, Entrypoint: s.Entrypoint, Version: s.Version,
			StartedAt: s.StartedAt,
			Subagents: s.Subagents, Workflows: s.Workflows,
		}
		if s.ParentPID != 0 {
			c.ParentSource = ParentFromPPID // may be upgraded by applyJobLineage
		}
		// Title precedence (see the Title field's doc): the real
		// transcript title first, then the harness's own session name.
		// This is what stops a freshly parked bg session — whose transcript
		// is still empty, so it has no ai-title at all — from rendering a
		// card with no label whatsoever.
		switch {
		case s.Title != "":
			c.Title, c.TitleSource = s.Title, TitleFromTranscript
		case s.Name != "":
			c.Title, c.TitleSource = s.Name, TitleFromSessionName
		}
		// The delegated tree's aggregate is NOT computed here: it depends on
		// the job lineage (which card really owns a shared workflow, and
		// which one merely borrows the reading), so it is resolved in one
		// pass over the whole board — see resolveTrees below.
		if !s.UpdatedAt.IsZero() {
			c.AgeSec = now.Sub(s.UpdatedAt).Seconds()
		}

		if s.PID != 0 {
			if p, ok := procByPID[s.PID]; ok {
				c.ProcCount++
				c.ProcCPUSum += p.CPUPct
			}
		}
		if rep, ok := representative[s.Tool]; ok && rep.ID == s.ID && rep.PID == s.PID {
			c.ProcCount += leftoverCount[s.Tool]
			c.ProcCPUSum += leftoverCPU[s.Tool]
		}

		// Tokens/context% come straight from THIS session (s.TokensIn/
		// TokensOut/ContextUsedPct) when the adapter has a per-session
		// source (Claude Code's own transcript) — never the tool-wide
		// usage below, which used to be applied identically to every
		// session's card and looked like a bug (two different sessions
		// showing the same token count, because it was the same number).
		if s.TokensIn > 0 || s.TokensOut > 0 {
			c.HasTokens = true
			c.TokensIn, c.TokensOut = s.TokensIn, s.TokensOut
		}
		if s.ContextUsedPct > 0 {
			c.HasContext = true
			c.ContextPct = s.ContextUsedPct
		}

		// Cost/rate-limits genuinely have no per-session source (the
		// cost-day file is a UUID-keyed sum across the whole tool, and
		// ccstatusline's cache is one rolling-window reading, not per
		// conversation) — tool-wide is the honest answer here, unlike
		// tokens above. A zero value means "this adapter has never
		// populated this field," not "confirmed zero," so it's treated
		// as unavailable — except cost, where a missing cost-day file
		// really does mean zero spend recorded.
		if u, ok := usageByTool[s.Tool]; ok && u.Available {
			c.HasCost = true
			c.CostTodayUSD = u.CostTodayUSD
			c.CostMonthUSD = u.CostMonthUSD
			c.LimitFiveHour = u.LimitFiveHour
			c.LimitWeekly = u.LimitWeekly
		}

		out = append(out, c)
	}

	applyJobLineage(out)
	resolveTrees(out)

	// Resolve each spawned child's ParentPID to the parent card's display
	// label — but only when the parent is itself on the board (carded). A
	// ParentPID that matches no card stays unlabeled, so the UI renders
	// "spawned (parent not on board)" instead of inventing a relationship
	// (invariant #2: never fabricate). Done as a second pass so a child can
	// name a parent that sorts after it.
	labelByPID := map[int]string{}
	for i := range out {
		if out[i].PID != 0 {
			labelByPID[out[i].PID] = cardLabel(out[i])
		}
	}
	for i := range out {
		if out[i].ParentPID != 0 {
			out[i].ParentLabel = labelByPID[out[i].ParentPID]
		}
	}
	return out
}

// treeBurn sums the delegated tree's BURN and counts the agents it summed.
// Subagents and workflow agents never overlap (the adapter reads the
// workflows/ subdir separately, and skips it when listing plain subagents), so
// this is a straight sum of real per-agent readings — an agent whose own
// transcript reported nothing contributes 0 and is still counted, because it
// demonstrably exists.
//
// It sums BurnIn/BurnOut and NOT TokensIn/TokensOut, and that choice is the
// whole point of this function:
//
//   - TokensIn is a CONTEXT WINDOW (input + cache_creation + cache_read of the
//     agent's latest turn). Adding N of them adds N windows of largely the
//     same cached bytes and names no real quantity.
//   - TokensOut is the LAST TURN's output, not a total. Measured on a real
//     29-turn agent: last-turn 1719 against a true summed output of 20766.
//     Summing that and calling it burn understates by 12x — a number that
//     exists, labelled as a quantity it is not.
//   - BurnIn/BurnOut are cumulative sums the adapter accumulates line by line.
//     Each token is produced once, by one agent, and never re-read, so these
//     are the only pair addition is meaningful over.
//
// complete=false means at least one agent's own burn was flagged unread
// (BurnRead=false): the total is then a FLOOR and the UI must say so. The
// agent is still counted and still contributes what was read — dropping it
// would understate silently, which is the failure mode being avoided.
func treeBurn(subs []domain.SubagentInfo, wfs []domain.WorkflowInfo) (in, out int64, agents int, complete bool) {
	complete = true
	add := func(a domain.SubagentInfo) {
		in += a.BurnIn
		out += a.BurnOut
		agents++
		if !a.BurnRead {
			complete = false
		}
	}
	for _, a := range subs {
		add(a)
	}
	for _, w := range wfs {
		for _, a := range w.Agents {
			add(a)
		}
	}
	return in, out, agents, complete
}

// applyJobLineage wires the tool's OWN file-backed lineage: a session that
// carries parkedJobId is the interactive one that parked the background job
// whose session carries the same value as jobId. It is the fix for the opaque
// bg card — that card's transcript is nearly empty, so without this link it
// has nothing to say and no relative on the board to point at.
//
// Precedence, decided here once and deliberately: THE JOB LINK WINS over RFC
// 0003's PPID walk whenever both resolve, because the job link is written by
// the harness itself into both session files, while the PPID walk is an
// inference over a live process tree that legitimately passes through
// untracked hosts. Both write the SAME ParentPID field — there is no second,
// competing hierarchy, and NestByParent keeps working unchanged.
// ParentSource records which source won, so the UI can be explicit rather
// than blur the two.
//
// Nothing is linked when the pairing is not unambiguous:
//   - a job id claimed by more than one parked-by card, or matching more than
//     one bg card, is skipped entirely (two candidate parents is not a parent);
//   - a card is never made its own parent;
//   - an assignment that would close a parent cycle is skipped, so the
//     hierarchy stays a forest.
func applyJobLineage(cs []Card) {
	if len(cs) < 2 {
		return
	}
	// Index both halves of the link, remembering ambiguity instead of
	// silently taking the first match.
	byJobID := map[string][]int{}
	byParkedJobID := map[string][]int{}
	for i, c := range cs {
		if c.JobID != "" {
			byJobID[c.JobID] = append(byJobID[c.JobID], i)
		}
		if c.ParkedJobID != "" {
			byParkedJobID[c.ParkedJobID] = append(byParkedJobID[c.ParkedJobID], i)
		}
	}

	parentOf := make([]int, len(cs)) // card index -> parent index, -1 = none
	for i := range parentOf {
		parentOf[i] = -1
	}
	// Seed with the links already established by the PPID walk, so the cycle
	// check below reasons about the real, final hierarchy.
	pidToIdx := pidIndex(cs)
	for i, c := range cs {
		if c.ParentPID != 0 {
			if p, ok := pidToIdx[c.ParentPID]; ok && p != i {
				parentOf[i] = p
			}
		}
	}

	for jobID, parked := range byParkedJobID {
		bg := byJobID[jobID]
		if len(parked) != 1 || len(bg) != 1 {
			continue // ambiguous (or unmatched): say nothing
		}
		child, parent := bg[0], parked[0]
		if child == parent || cs[parent].PID == 0 || cs[parent].PID == cs[child].PID {
			continue
		}
		if wouldCycle(parentOf, child, parent) {
			continue
		}
		parentOf[child] = parent
		cs[child].ParentPID = cs[parent].PID
		cs[child].ParentSource = ParentFromJobLink
	}

}

// resolveTrees fills every card's Tree* fields, in one pass over the whole
// board and strictly AFTER applyJobLineage has settled the lineage — step 2 is
// defined in terms of the job link, so it cannot run inside the per-session
// loop that builds the cards.
//
//  1. each card aggregates the tree hanging under it (TreeOwn);
//  2. a card with no tree of its own borrows its job-linked parent's reading,
//     tagged TreeLinked (see below).
//
// NOT a step here, deliberately: de-duplicating a workflow reported by two
// cards. When Claude Code parks a bg job it symlinks the interactive session's
// wf_<id> directory into the bg session's subtree, so it is fair to expect the
// same workflow from both — but the adapter never reports it twice, because
// os.ReadDir types entries by lstat and its wf_* filter takes real directories
// only, so the link is dropped at the reader (workflows.go documents this as
// the identity rule it is, and a test pins it). A dedup pass here would be
// code that never runs against real data while quietly asserting, in its own
// doc comment, a reader behaviour that is the opposite of the truth — which is
// exactly the failure ADAPTER.md's own history section warns about. The bg
// card gets its account of the work through TreeLinked below instead.
func resolveTrees(cs []Card) {
	for i := range cs {
		if in, out, n, complete := treeBurn(cs[i].Subagents, cs[i].Workflows); n > 0 {
			cs[i].HasTreeBurn = in > 0 || out > 0
			cs[i].TreeBurnIn, cs[i].TreeBurnOut, cs[i].TreeAgents = in, out, n
			cs[i].TreeBurnPartial = !complete
			cs[i].TreeSource, cs[i].TreeSessionID = TreeOwn, cs[i].SessionID
		}
	}

	// A bg card with no delegated tree of its own inherits the READING of
	// its job-linked parent's tree — the work it was parked to do runs
	// under the session that spawned it, so that tree is the only account of
	// it aitop can read at all. It stays in the Tree* fields (never in
	// TokensIn/TokensOut) and is tagged TreeLinked with the session id it
	// belongs to. Only the explicit job link earns this — a PPID-inferred
	// parent does not.
	//
	// What is inherited is the parent's WHOLE tree, not "the part of it that
	// belongs to this job" — nothing on disk carves the parent's tree up by
	// job, so that narrower number cannot be read and is therefore never
	// claimed. This is why the label the UI must show is "tree of <parent
	// session>" and not "this job's tree": the figure is exactly what it
	// says, the delegated burn hanging under that other session. The UI is
	// required to name the session (see treeSummaryRow and renderGutter,
	// which carries it even in GRID where there are no sub-rows).
	byPID := pidIndex(cs)
	for i := range cs {
		if cs[i].TreeSource != "" || cs[i].ParentSource != ParentFromJobLink {
			continue
		}
		p, ok := byPID[cs[i].ParentPID]
		if !ok || p == i || cs[p].TreeSource != TreeOwn {
			continue
		}
		cs[i].HasTreeBurn = cs[p].HasTreeBurn
		cs[i].TreeBurnIn, cs[i].TreeBurnOut = cs[p].TreeBurnIn, cs[p].TreeBurnOut
		cs[i].TreeBurnPartial = cs[p].TreeBurnPartial
		cs[i].TreeAgents = cs[p].TreeAgents
		cs[i].TreeSource, cs[i].TreeSessionID = TreeLinked, cs[p].SessionID
	}
}

// pidIndex maps a card's PID to its index. PID 0 ("no process reported") is
// never a key, so it can't collide two pidless cards onto each other.
func pidIndex(cs []Card) map[int]int {
	idx := make(map[int]int, len(cs))
	for i, c := range cs {
		if c.PID != 0 {
			idx[c.PID] = i
		}
	}
	return idx
}

// wouldCycle reports whether making parent the parent of child would close a
// loop in the current parentOf forest.
func wouldCycle(parentOf []int, child, parent int) bool {
	for i, hops := parent, 0; i >= 0 && hops <= len(parentOf); hops++ {
		if i == child {
			return true
		}
		i = parentOf[i]
	}
	return false
}

// cardLabel is how a card names itself when another card cites it as a
// spawning parent: its real Title when it has one, else the session ID —
// never a fabricated summary.
func cardLabel(c Card) string {
	if c.Title != "" {
		return c.Title
	}
	return c.SessionID
}

// NestByParent reorders cards (stably) so each spawned child sits directly
// under its parent card, and sets Card.Depth to the resulting indent level
// (0 = root). A child whose ParentPID isn't a carded PID keeps its sorted
// position at depth 0 — its provenance line already says the parent isn't
// on the board. Only the LIST layout calls this; GRID stays flat. The
// returned slice has the same length as the input (every card is emitted
// exactly once, even in a pathological parent cycle).
func NestByParent(cs []Card) []Card {
	onBoard := map[int]bool{}
	for _, c := range cs {
		if c.PID != 0 {
			onBoard[c.PID] = true
		}
	}
	childrenOf := map[int][]int{} // parent PID -> child indices, in input order
	var roots []int
	for i, c := range cs {
		if c.ParentPID != 0 && c.ParentPID != c.PID && onBoard[c.ParentPID] {
			childrenOf[c.ParentPID] = append(childrenOf[c.ParentPID], i)
		} else {
			roots = append(roots, i)
		}
	}

	out := make([]Card, 0, len(cs))
	visited := make([]bool, len(cs))
	var emit func(i, depth int)
	emit = func(i, depth int) {
		if visited[i] {
			return
		}
		visited[i] = true
		c := cs[i]
		c.Depth = depth
		out = append(out, c)
		for _, ci := range childrenOf[cs[i].PID] {
			emit(ci, depth+1)
		}
	}
	for _, i := range roots {
		emit(i, 0)
	}
	// Any card unreachable from a root (a parent cycle) still gets emitted,
	// flat, so nesting can never drop a card from the board.
	for i := range cs {
		if !visited[i] {
			c := cs[i]
			c.Depth = 0
			out = append(out, c)
		}
	}
	return out
}

func isBetterRepresentative(a, b domain.SessionInfo) bool {
	if a.Alive != b.Alive {
		return a.Alive
	}
	return a.UpdatedAt.After(b.UpdatedAt)
}

// Sort orders cards in place by the given column.
func Sort(cs []Card, col SortColumn) {
	sort.SliceStable(cs, func(i, j int) bool {
		switch col {
		case SortTokens:
			return cs[i].TokensIn+cs[i].TokensOut > cs[j].TokensIn+cs[j].TokensOut
		case SortAge:
			return cs[i].AgeSec > cs[j].AgeSec
		case SortTool:
			return cs[i].Tool < cs[j].Tool
		default: // SortContext
			return cs[i].ContextPct > cs[j].ContextPct
		}
	})
}
