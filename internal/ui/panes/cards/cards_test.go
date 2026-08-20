package cards

import (
	"encoding/json"
	"testing"

	"github.com/grippado/aitop/internal/domain"
)

// The ground-truth scenario RFC 0004 exists for: an interactive session
// parked a background job; the bg session got a brand-new session id whose
// transcript is still empty (no ai-title, no model, no tokens), while the
// real work runs in the workflow tree hanging under the session that
// spawned it. Before this join the bg card was mute — a header with no
// label and "—" everywhere.
func TestBuildCards_ParkedBgCardIsNoLongerOpaque(t *testing.T) {
	snap := domain.Snapshot{
		Sessions: []domain.SessionInfo{
			{
				Tool: "claude-code", ID: "16e72793", PID: 62699, Alive: true, Status: "idle",
				Kind: "interactive", CWD: "/w/p", Title: "Ship the posts feature",
				Name: "vozes-f2-posts-feature", NameSource: "derived", ParkedJobID: "9c66d3d9",
				TokensIn: 500, TokensOut: 20,
				Workflows: []domain.WorkflowInfo{{
					ID: "wf_7", Name: "ship",
					Agents: []domain.SubagentInfo{
						{ID: "a1", TokensIn: 1000, TokensOut: 50, BurnIn: 12, BurnOut: 900, BurnRead: true, State: domain.SubagentRunning},
						{ID: "a2", TokensIn: 300, TokensOut: 10, BurnIn: 4, BurnOut: 100, BurnRead: true, State: domain.SubagentDone},
					},
				}},
			},
			{
				Tool: "claude-code", ID: "9c66d3d9", PID: 45509, Alive: true, Status: "busy",
				Kind: "bg", CWD: "/w/p", JobID: "9c66d3d9",
				Name: "vozes-f2-posts-feature", NameSource: "derived",
			},
		},
	}

	cs := BuildCards(snap, "")
	bg := cardByPID(t, cs, 45509)
	parent := cardByPID(t, cs, 62699)

	// 1. It has a label at all, and says where the label came from.
	if bg.Title != "vozes-f2-posts-feature" || bg.TitleSource != TitleFromSessionName {
		t.Fatalf("bg title = %q (source %q), want the session file's own name", bg.Title, bg.TitleSource)
	}
	if parent.TitleSource != TitleFromTranscript {
		t.Fatalf("parent TitleSource = %q, want the transcript title to keep winning", parent.TitleSource)
	}

	// 2. It is linked to the session that parked it, by the file-backed pair.
	if bg.ParentPID != 62699 || bg.ParentSource != ParentFromJobLink {
		t.Fatalf("bg lineage = pid %d source %q, want 62699/job-link", bg.ParentPID, bg.ParentSource)
	}
	if bg.ParentLabel != "Ship the posts feature" {
		t.Fatalf("bg ParentLabel = %q, want the parent card's own label", bg.ParentLabel)
	}

	// 3. Its burn is the linked tree's, tagged as such and NEVER merged into
	//    the (absent) own-transcript reading.
	if bg.HasTokens || bg.TokensIn != 0 || bg.TokensOut != 0 {
		t.Fatalf("bg own tokens = %d/%d (has=%v), want none: its transcript is empty", bg.TokensIn, bg.TokensOut, bg.HasTokens)
	}
	// The aggregate is the tree's real BURN (summed input/output), never the
	// sum of per-agent TokensIn — which are context windows, and summing them
	// would name no quantity at all (see treeBurn).
	if !bg.HasTreeBurn || bg.TreeBurnIn != 16 || bg.TreeBurnOut != 1000 || bg.TreeAgents != 2 {
		t.Fatalf("bg tree burn = %d/%d over %d agents, want 16/1000 over 2", bg.TreeBurnIn, bg.TreeBurnOut, bg.TreeAgents)
	}
	if bg.TreeBurnPartial {
		t.Fatalf("bg tree marked partial, but every agent reported BurnRead")
	}
	if bg.TreeSource != TreeLinked || bg.TreeSessionID != "16e72793" {
		t.Fatalf("bg tree provenance = %q/%q, want linked to 16e72793", bg.TreeSource, bg.TreeSessionID)
	}

	// 4. The parent keeps its own reading and its own tree, side by side.
	if parent.TokensIn != 500 || parent.TokensOut != 20 {
		t.Fatalf("parent own tokens = %d/%d, want its transcript's 500/20 untouched by the tree", parent.TokensIn, parent.TokensOut)
	}
	if parent.TreeSource != TreeOwn || parent.TreeBurnIn != 16 || parent.TreeSessionID != "16e72793" {
		t.Fatalf("parent tree = %+v", parent)
	}
}

// A session with a delegated tree must never see those tokens folded into
// its own reading — the two numbers stay separately addressable.
func TestBuildCards_TreeTokensAreNeverSummedIntoOwnTokens(t *testing.T) {
	snap := domain.Snapshot{
		Sessions: []domain.SessionInfo{{
			Tool: "claude-code", ID: "s1", PID: 10, Alive: true, Status: "busy",
			TokensIn: 100, TokensOut: 7,
			Subagents: []domain.SubagentInfo{{ID: "a1", TokensIn: 900, TokensOut: 33, BurnIn: 11, BurnOut: 90, BurnRead: true}},
		}},
	}

	c := BuildCards(snap, "")[0]
	if c.TokensIn != 100 || c.TokensOut != 7 {
		t.Fatalf("own tokens = %d/%d, want the transcript's 100/7 exactly", c.TokensIn, c.TokensOut)
	}
	if c.TreeBurnIn != 11 || c.TreeBurnOut != 90 || c.TreeAgents != 1 {
		t.Fatalf("tree burn = %d/%d over %d, want 11/90 over 1", c.TreeBurnIn, c.TreeBurnOut, c.TreeAgents)
	}
	if c.TreeSource != TreeOwn || c.TreeSessionID != "s1" {
		t.Fatalf("tree provenance = %q/%q, want own/s1", c.TreeSource, c.TreeSessionID)
	}
}

// An agent the adapter found but that reported no usage still counts as an
// agent — it demonstrably exists — without claiming a token reading.
func TestBuildCards_TreeWithNoUsageCountsAgentsButClaimsNoTokens(t *testing.T) {
	snap := domain.Snapshot{
		Sessions: []domain.SessionInfo{{
			Tool: "claude-code", ID: "s1", PID: 10, Alive: true, Status: "busy",
			Subagents: []domain.SubagentInfo{{ID: "a1"}},
		}},
	}

	c := BuildCards(snap, "")[0]
	if c.TreeAgents != 1 || c.TreeSource != TreeOwn {
		t.Fatalf("expected the agent to be counted, got %+v", c)
	}
	if c.HasTreeBurn || c.TreeBurnIn != 0 || c.TreeBurnOut != 0 {
		t.Fatalf("HasTreeBurn=%v burn=%d/%d, want no token claim at all", c.HasTreeBurn, c.TreeBurnIn, c.TreeBurnOut)
	}
}

// Two sources of lineage, one hierarchy: the file-backed job link overrides
// the PPID walk when they disagree.
func TestBuildCards_JobLinkOverridesPPIDWalk(t *testing.T) {
	snap := domain.Snapshot{
		Sessions: []domain.SessionInfo{
			{Tool: "claude-code", ID: "real-parent", PID: 100, Alive: true, Status: "idle", ParkedJobID: "job-x"},
			{Tool: "claude-code", ID: "ppid-parent", PID: 200, Alive: true, Status: "idle"},
			// The PPID walk landed this bg session on 200 (its process
			// happens to hang off that host); the harness's own files say
			// it is 100's parked job.
			{Tool: "claude-code", ID: "bg", PID: 300, Alive: true, Status: "busy", Kind: "bg", JobID: "job-x", ParentPID: 200},
		},
	}

	bg := cardByPID(t, BuildCards(snap, ""), 300)
	if bg.ParentPID != 100 || bg.ParentSource != ParentFromJobLink {
		t.Fatalf("bg parent = %d (%q), want 100 via the explicit job link", bg.ParentPID, bg.ParentSource)
	}
}

// A PPID-inferred parent stays labelled as such, and does NOT lend its tree.
func TestBuildCards_PPIDParentKeepsItsSourceAndLendsNoTree(t *testing.T) {
	snap := domain.Snapshot{
		Sessions: []domain.SessionInfo{
			{Tool: "claude-code", ID: "p", PID: 100, Alive: true, Status: "idle",
				Subagents: []domain.SubagentInfo{{ID: "a1", TokensIn: 10, TokensOut: 1}}},
			{Tool: "claude-code", ID: "c", PID: 200, Alive: true, Status: "busy", ParentPID: 100},
		},
	}

	child := cardByPID(t, BuildCards(snap, ""), 200)
	if child.ParentSource != ParentFromPPID {
		t.Fatalf("ParentSource = %q, want ppid", child.ParentSource)
	}
	if child.TreeSource != "" || child.HasTreeBurn {
		t.Fatalf("a PPID-inferred parent must not lend its tree, got %+v", child)
	}
}

// Two sessions claiming the same parked job is not a parent — it's an
// ambiguity, and the honest answer is to link nothing.
func TestBuildCards_AmbiguousJobLinkLinksNothing(t *testing.T) {
	snap := domain.Snapshot{
		Sessions: []domain.SessionInfo{
			{Tool: "claude-code", ID: "a", PID: 100, Alive: true, Status: "idle", ParkedJobID: "job-x"},
			{Tool: "claude-code", ID: "b", PID: 200, Alive: true, Status: "idle", ParkedJobID: "job-x"},
			{Tool: "claude-code", ID: "bg", PID: 300, Alive: true, Status: "busy", JobID: "job-x"},
		},
	}

	bg := cardByPID(t, BuildCards(snap, ""), 300)
	if bg.ParentPID != 0 || bg.ParentSource != "" {
		t.Fatalf("bg parent = %d (%q), want none: two candidate parents is not a parent", bg.ParentPID, bg.ParentSource)
	}
}

// A pathological pair of session files that park each other must not close a
// parent cycle — the hierarchy stays a forest and NestByParent still emits
// every card exactly once.
func TestBuildCards_MutualJobLinksDoNotCycle(t *testing.T) {
	snap := domain.Snapshot{
		Sessions: []domain.SessionInfo{
			{Tool: "claude-code", ID: "a", PID: 100, Alive: true, Status: "idle", JobID: "job-a", ParkedJobID: "job-b"},
			{Tool: "claude-code", ID: "b", PID: 200, Alive: true, Status: "idle", JobID: "job-b", ParkedJobID: "job-a"},
		},
	}

	cs := BuildCards(snap, "")
	a, b := cardByPID(t, cs, 100), cardByPID(t, cs, 200)
	if a.ParentPID == 200 && b.ParentPID == 100 {
		t.Fatalf("mutual parenting formed a cycle: a<-%d, b<-%d", a.ParentPID, b.ParentPID)
	}
	if got := len(NestByParent(cs)); got != len(cs) {
		t.Fatalf("NestByParent emitted %d cards for %d inputs", got, len(cs))
	}
}

// A bg card with nothing behind it stays honestly empty: no title invented,
// no tree, no tokens.
func TestBuildCards_EmptyBgSessionFabricatesNothing(t *testing.T) {
	snap := domain.Snapshot{
		Sessions: []domain.SessionInfo{
			{Tool: "claude-code", ID: "bg", PID: 300, Alive: true, Status: "busy", Kind: "bg", JobID: "job-x"},
		},
	}

	c := BuildCards(snap, "")[0]
	if c.Title != "" || c.TitleSource != "" {
		t.Fatalf("title = %q (%q), want nothing: neither a transcript title nor a session name exists", c.Title, c.TitleSource)
	}
	if c.ParentPID != 0 || c.ParentSource != "" {
		t.Fatalf("parent = %d (%q), want none: no session parked this job", c.ParentPID, c.ParentSource)
	}
	if c.HasTokens || c.HasTreeBurn || c.TreeSource != "" || c.TreeAgents != 0 {
		t.Fatalf("expected no token or tree claim at all, got %+v", c)
	}
}

// --- RFC 0005 gap 4: one workflow, symlinked into two sessions --------------

// The ground truth: parking a job SYMLINKS the interactive session's workflow
// dir into the bg session's subtree, so it is fair to WORRY that both sessions
// report the same wf id and the board draws one real workflow as two.
//
// They don't, and the reason is a property of the reader, not of this package:
// os.ReadDir types entries from the dirent, so a symlink-to-directory has
// IsDir()==false and workflows.go's wf_* filter drops it (pinned by
// TestReadWorkflows_SymlinkedWorkflowDirIsNotThisSessionsWorkflow, and verified
// against this machine's real ~/.claude, where the bg session reports only the
// workflow whose bytes it owns). So there is deliberately NO dedup pass here:
// code that never runs on real data, justified by a comment asserting the
// opposite of what the reader does, is worse than no code.
//
// What this test pins is the shape the board must produce for that real pair:
// the workflow is carded once, under the session that owns it, and the bg card
// is not left mute — it borrows that tree, labelled with whose it is.
func TestBuildCards_ParkedBgCardBorrowsTheOwnersTreeExactlyOnce(t *testing.T) {
	snap := domain.Snapshot{
		Sessions: []domain.SessionInfo{
			{
				Tool: "claude-code", ID: "interactive", PID: 62699, Alive: true, Status: "idle",
				Kind: "interactive", ParkedJobID: "job-x", TokensIn: 500, TokensOut: 20,
				Workflows: []domain.WorkflowInfo{{
					ID: "wf_0ebd22be-c24", Name: "ship", AgentsRead: true,
					Agents: []domain.SubagentInfo{
						{ID: "a1", TokensIn: 40_000, BurnIn: 40, BurnOut: 900, BurnRead: true, State: domain.SubagentRunning},
						{ID: "a2", TokensIn: 30_000, BurnIn: 30, BurnOut: 100, BurnRead: true, State: domain.SubagentDone},
					},
				}},
			},
			{
				// Reports NO workflow: its only entry for wf_0ebd22be-c24 is a
				// symlink, which the reader refused to traverse.
				Tool: "claude-code", ID: "bgsession", PID: 45509, Alive: true, Status: "busy",
				Kind: "bg", JobID: "job-x",
			},
		},
	}

	cs := BuildCards(snap, "")
	parent := cardByPID(t, cs, 62699)
	bg := cardByPID(t, cs, 45509)

	if total := len(parent.Workflows) + len(bg.Workflows); total != 1 || len(parent.Workflows) != 1 {
		t.Fatalf("workflow count = %d (parent %d, bg %d), want exactly one, on the owner",
			total, len(parent.Workflows), len(bg.Workflows))
	}
	if parent.TreeAgents != 2 || parent.TreeBurnIn != 70 || parent.TreeBurnOut != 1_000 {
		t.Fatalf("parent tree burn = %d/%d over %d agents, want 70/1000 over 2",
			parent.TreeBurnIn, parent.TreeBurnOut, parent.TreeAgents)
	}
	if bg.TreeSource != TreeLinked || bg.TreeSessionID != "interactive" {
		t.Fatalf("bg tree provenance = %q/%q, want linked/interactive — it must point at the owner, not fall silent",
			bg.TreeSource, bg.TreeSessionID)
	}
	if bg.TreeAgents != 2 || bg.TreeBurnIn != 70 || bg.TreeBurnOut != 1_000 {
		t.Fatalf("bg tree burn = %d/%d over %d agents, want the owner's 70/1000 over 2, counted once",
			bg.TreeBurnIn, bg.TreeBurnOut, bg.TreeAgents)
	}
	if bg.HasTokens {
		t.Fatalf("bg own tokens = %d/%d, want none: its transcript is empty", bg.TokensIn, bg.TokensOut)
	}
}

// Nothing is dropped from a card just because another card mentions the same
// workflow id. Two sessions that both report one are reporting what they each
// read, and this package has no basis to pick a winner — the reader is what
// guarantees a symlinked view never reaches here in the first place.
func TestBuildCards_CardsSharingAWorkflowIDAreLeftAlone(t *testing.T) {
	shared := []domain.WorkflowInfo{{ID: "wf_1", Name: "ship", AgentsRead: true,
		Agents: []domain.SubagentInfo{{ID: "a1", TokensIn: 10, BurnIn: 1, BurnOut: 2, BurnRead: true}}}}
	snap := domain.Snapshot{
		Sessions: []domain.SessionInfo{
			{Tool: "claude-code", ID: "s1", PID: 10, Alive: true, Status: "busy", ParkedJobID: "job-x", Workflows: shared},
			{Tool: "claude-code", ID: "s2", PID: 20, Alive: true, Status: "busy", JobID: "job-x", Workflows: shared},
		},
	}

	for _, c := range BuildCards(snap, "") {
		if len(c.Workflows) != 1 || c.TreeAgents != 1 || c.TreeSource != TreeOwn {
			t.Fatalf("card %s = %d workflows / %d agents / %q, want each session's own report untouched",
				c.SessionID, len(c.Workflows), c.TreeAgents, c.TreeSource)
		}
	}
}

// An agent whose burn could not be fully read makes the whole aggregate a
// floor. It still counts and still contributes what was read — dropping it
// would understate silently, which is the failure this flag exists to prevent.
func TestBuildCards_PartiallyReadAgentMarksTheTreeAggregateAsAFloor(t *testing.T) {
	snap := domain.Snapshot{
		Sessions: []domain.SessionInfo{{
			Tool: "claude-code", ID: "s1", PID: 10, Alive: true, Status: "busy",
			Subagents: []domain.SubagentInfo{
				{ID: "a1", BurnIn: 10, BurnOut: 100, BurnRead: true},
				{ID: "a2", BurnIn: 5, BurnOut: 50, BurnRead: false},
			},
		}},
	}

	c := BuildCards(snap, "")[0]
	if !c.TreeBurnPartial {
		t.Fatalf("TreeBurnPartial = false, want true: one agent's burn was flagged unread")
	}
	if c.TreeBurnIn != 15 || c.TreeBurnOut != 150 || c.TreeAgents != 2 {
		t.Fatalf("tree burn = %d/%d over %d, want 15/150 over 2 — the partial agent still contributes",
			c.TreeBurnIn, c.TreeBurnOut, c.TreeAgents)
	}
}

func cardByPID(t *testing.T, cs []Card, pid int) Card {
	t.Helper()
	for _, c := range cs {
		if c.PID == pid {
			return c
		}
	}
	t.Fatalf("no card with PID %d in %+v", pid, cs)
	return Card{}
}

func TestBuildCards_DropsCursorDuplicateOfLiveCursorAgentSession(t *testing.T) {
	snap := domain.Snapshot{
		Sessions: []domain.SessionInfo{
			{Tool: "cursor", ID: "shared-id", Alive: true, Title: "From composer store", Status: "busy"},
			{Tool: "cursor-agent", ID: "shared-id", Alive: true, Title: "From its own transcript", Status: "busy"},
		},
	}

	cs := BuildCards(snap, "")
	if len(cs) != 1 {
		t.Fatalf("expected exactly 1 card for the shared session ID, got %d: %+v", len(cs), cs)
	}
	if cs[0].Tool != "cursor-agent" {
		t.Fatalf("expected cursor-agent's card to win (richer per-session source), got tool=%q", cs[0].Tool)
	}
}

func TestBuildCards_KeepsCursorCardWhenNoLiveCursorAgentMatch(t *testing.T) {
	snap := domain.Snapshot{
		Sessions: []domain.SessionInfo{
			// cursor-agent's own process exited (task finished from the
			// CLI's perspective) but Cursor IDE still has the composer
			// open — the IDE card must take over, not disappear.
			{Tool: "cursor", ID: "shared-id", Alive: true, Title: "Still visible in the IDE", Status: "busy"},
		},
	}

	cs := BuildCards(snap, "")
	if len(cs) != 1 || cs[0].Tool != "cursor" {
		t.Fatalf("expected the cursor card to survive with no cursor-agent session to dedup against, got %+v", cs)
	}
}

func TestBuildCards_DoesNotDedupDifferentSessionIDs(t *testing.T) {
	snap := domain.Snapshot{
		Sessions: []domain.SessionInfo{
			{Tool: "cursor", ID: "id-a", Alive: true, Status: "busy"},
			{Tool: "cursor-agent", ID: "id-b", Alive: true, Status: "busy"},
		},
	}

	cs := BuildCards(snap, "")
	if len(cs) != 2 {
		t.Fatalf("expected 2 unrelated cards (different session IDs), got %d: %+v", len(cs), cs)
	}
}

func TestBuildCards_EmptyIDsNeverDedupAgainstEachOther(t *testing.T) {
	// Both adapters can legitimately report ID == "" (no session-tagged
	// data resolved yet) — that must never be treated as a shared ID.
	snap := domain.Snapshot{
		Sessions: []domain.SessionInfo{
			{Tool: "cursor", ID: "", Alive: true, Status: "busy"},
			{Tool: "cursor-agent", ID: "", Alive: true, Status: "busy"},
		},
	}

	cs := BuildCards(snap, "")
	if len(cs) != 2 {
		t.Fatalf("expected both empty-ID sessions to keep their own cards, got %d: %+v", len(cs), cs)
	}
}

// TestCardJSONContract pins the Card struct's JSON tags, which internal/webserver
// serves straight to the browser and the frontend codes against. Two rules, and
// they are the honesty invariant expressed in JSON:
//
//   - a field whose zero means "nothing was read" must be ABSENT, so the
//     renderer paints "—";
//   - a field whose zero is a REAL reading must be PRESENT at zero, so the
//     renderer paints the zero — including every gate, since a gated value with
//     its gate off must never be painted at all.
//
// This test lives here, next to the struct, so the contract can't be broken by
// an edit that never runs the webserver's tests.
func TestCardJSONContract(t *testing.T) {
	keys := func(c Card) map[string]bool {
		b, err := json.Marshal(c)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		var m map[string]json.RawMessage
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		out := map[string]bool{}
		for k := range m {
			out[k] = true
		}
		return out
	}

	// A card with nothing read: only the always-present keys may show up.
	bare := keys(Card{})
	alwaysPresent := []string{
		"tool", "session_id", "status", "alive", "depth",
		"has_context", "context_pct",
		"has_tokens", "tokens_in", "tokens_out",
		"has_cost", "cost_today_usd", "cost_month_usd",
		"has_tree_burn", "tree_burn_in", "tree_burn_out", "tree_burn_partial", "tree_agents",
		"proc_count", "proc_cpu_sum",
	}
	for _, k := range alwaysPresent {
		if !bare[k] {
			t.Errorf("key %q must always be serialized (its zero is a real reading)", k)
		}
	}
	if len(bare) != len(alwaysPresent) {
		t.Errorf("empty card serialized %d keys, want exactly the %d always-present ones: %v",
			len(bare), len(alwaysPresent), bare)
	}
	for _, k := range []string{
		"pid", "cwd", "branch", "dirty", "model", "title", "title_source", "last_action",
		"age_sec", "name", "name_source", "job_id", "parked_job_id", "agent_type",
		"entrypoint", "version", "started_at", "subagents", "workflows",
		"tree_source", "tree_session_id", "kind", "parent_pid", "parent_source",
		"parent_label", "limit_five_hour", "limit_weekly",
	} {
		if bare[k] {
			t.Errorf("key %q must be absent when unread, not zero", k)
		}
	}

	// A limit that really reads zero is a pointer to zero, and it must survive:
	// nil ("no limit reported") and 0 ("a real zero") cannot collapse.
	zero := 0.0
	if !keys(Card{LimitWeekly: &zero})["limit_weekly"] {
		t.Error("a real zero rate-limit reading was dropped")
	}
}
