// Package demo produces synthetic snapshots for `aitop --demo` — used to
// build/screenshot/record the UI without depending on any real tool being
// installed or running. Also the fixture used by `aitop --once --demo`.
package demo

import (
	"math"
	"time"

	"github.com/grippado/aitop/internal/domain"
)

// Generator emits a Snapshot that oscillates over time so a live --demo
// session looks alive (moving CPU bars) rather than static.
type Generator struct {
	start time.Time
}

func New() *Generator {
	return &Generator{start: time.Now()}
}

// sessionPhase filters the fixed pool of demo sessions down to whichever
// subset is "present" at t seconds since the generator started — three
// phases, timed against vhs.tape's own Sleep durations, that build the board
// up rather than dumping everything at once:
//
//   - t <  4s: the RFC 0003 lineage group is on screen from the very first
//     frame — an interactive Claude Code root (root) with its TWO spawned
//     background children (bgTests, bgReview) whose ParentPID is the root's
//     PID — plus the RFC 0004 pair: the same root delegating two subagents,
//     and the background job it parked (bgWorkflow) running a workflow. Plus
//     codex and opencode. This is what `--once --demo` captures, so the
//     "spawned by" provenance, the nesting, and the delegated tree are always
//     visible in a screenshot.
//   - t < 11s: cursor-agent joins (cursorAgent).
//   - t >=11s: an unrelated second Claude Code root (secondRoot) joins
//     alongside Cursor (cursorIDE) — Cursor's card is genuinely the sparsest
//     one (the IDE adapter has no transcript/title source, see cards.go), so
//     it lands late, one card among many full ones, instead of being the
//     first thing a viewer sees.
func sessionPhase(t float64, root, bgTests, bgReview, bgWorkflow, secondRoot, codex, cursorIDE, cursorAgent, opencode domain.SessionInfo) []domain.SessionInfo {
	switch {
	case t < 4:
		return []domain.SessionInfo{root, bgTests, bgReview, bgWorkflow, codex, opencode}
	case t < 11:
		return []domain.SessionInfo{root, bgTests, bgReview, bgWorkflow, codex, opencode, cursorAgent}
	default:
		return []domain.SessionInfo{root, bgTests, bgReview, bgWorkflow, codex, opencode, cursorAgent, secondRoot, cursorIDE}
	}
}

// Snapshot returns the current synthetic state.
func (g *Generator) Snapshot() domain.Snapshot {
	now := time.Now()
	t := now.Sub(g.start).Seconds()

	const cores = 8
	perCore := make([]float64, cores)
	for i := range perCore {
		perCore[i] = 10 + 45*math.Abs(math.Sin(t/3+float64(i)))
	}

	fiveHour := 34.0
	weekly := 12.0
	codexFiveHour := 8.0

	// Context% oscillates gently so a live --demo session visibly "fills
	// up" over time, selling the context-monitor thesis rather than
	// sitting static.
	// Agent/workflow spans (RFC 0005) are two real instants, never a
	// duration in seconds: the adapter reads the FIRST and the LAST
	// timestamp of a transcript, and has no honest way to say "0s" when it
	// read no stamp at all. wfAt/wf2At anchor the two demo workflows so
	// every agent span below lands inside its own workflow's span — a
	// workflow's StartedAt/LastActiveAt are exactly the min/max over its
	// agents, which is the only thing readWorkflows can aggregate.
	wfStart := now.Add(-(10*time.Minute + 41*time.Second))
	wfAt := func(d time.Duration) time.Time { return wfStart.Add(d) }
	wf2Start := now.Add(-16 * time.Minute)
	wf2At := func(d time.Duration) time.Time { return wf2Start.Add(d) }

	claudeCtx := 55 + 10*math.Sin(t/9)
	bgTestsCtx := 31 + 7*math.Sin(t/8+1)
	bgReviewCtx := 44 + 9*math.Sin(t/6+2)
	codexCtx := 22 + 6*math.Sin(t/11+1)
	opencodeCtx := 59 + 8*math.Sin(t/7+2)

	return domain.Snapshot{
		TakenAt: now,
		Warming: false,
		System: domain.SystemStats{
			PerCoreCPUPct: perCore,
			MemUsedMB:     11000 + 500*math.Sin(t/5),
			MemTotalMB:    32768,
			NetUpBps:      12000 + 4000*math.Abs(math.Sin(t/2)),
			NetDownBps:    340,
		},
		Tools: []domain.ToolStatus{
			{Tool: "claude-code", Installed: true, Running: true, SessionCount: 5, OldestSessionSec: 2*3600 + 14*60},
			{Tool: "codex", Installed: true, Running: true, SessionCount: 1, OldestSessionSec: 6 * 60},
			{Tool: "cursor", Installed: true, Running: true, SessionCount: 1, OldestSessionSec: 41 * 60},
			{Tool: "cursor-agent", Installed: true, Running: true, SessionCount: 1, OldestSessionSec: 3 * 60},
			{Tool: "opencode", Installed: true, Running: true, SessionCount: 1, OldestSessionSec: 19 * 60},
		},
		Processes: []domain.ProcessInfo{
			{PID: 41221, Tool: "claude-code", Label: "claude", CPUPct: 8 + 4*math.Abs(math.Sin(t)), MemMB: 350, StartedAt: g.start},
			{PID: 41501, Tool: "claude-code", Label: "claude (bg)", CPUPct: 5 + 3*math.Abs(math.Sin(t/2+1)), MemMB: 240, StartedAt: g.start},
			{PID: 41502, Tool: "claude-code", Label: "claude (bg)", CPUPct: 4 + 2*math.Abs(math.Sin(t/3+2)), MemMB: 210, StartedAt: g.start},
			{PID: 41503, Tool: "claude-code", Label: "claude (bg)", CPUPct: 7 + 5*math.Abs(math.Sin(t/2+3)), MemMB: 305, StartedAt: g.start},
			{PID: 41090, Tool: "claude-code", Label: "claude daemon", CPUPct: 0.1, MemMB: 190, StartedAt: g.start},
			{PID: 60123, Tool: "codex", Label: "codex", CPUPct: 3 + 2*math.Abs(math.Sin(t/2)), MemMB: 210, StartedAt: g.start},
			{PID: 52110, Tool: "cursor", Label: "Cursor Helper: mcp-process", CPUPct: 2.0, MemMB: 130, StartedAt: g.start},
			{PID: 52111, Tool: "cursor", Label: "Cursor Helper (Renderer)", CPUPct: 5.5, MemMB: 620, StartedAt: g.start},
			{PID: 71340, Tool: "cursor-agent", Label: "cursor-agent", CPUPct: 4 + 2*math.Abs(math.Sin(t/2+1)), MemMB: 275, StartedAt: g.start},
			{PID: 81552, Tool: "opencode", Label: "opencode", CPUPct: 6 + 3*math.Abs(math.Sin(t/3+2)), MemMB: 410, StartedAt: g.start},
		},
		// Sessions carry their OWN tokens/context/title/last-action — kept
		// deliberately distinct per session (unlike Usage below, which is
		// tool-wide cost/limits only) to preview the exact thing a real
		// bug report was about: two sessions of the same tool must never
		// show identical numbers.
		//
		// The set itself isn't static either: it builds up over time (six
		// sessions -> seven -> nine) as if agents were actually starting one
		// after another — a live board actually changing shape, not just
		// its numbers wiggling. See sessionPhase above for the exact
		// timing this is tuned against (vhs.tape's Sleep durations).
		//
		// The claude-code lineage (RFC 0003): demo-1 is an INTERACTIVE root,
		// and demo-1a/demo-1b are its two BACKGROUND children — their
		// ParentPID (41221) is demo-1's own PID, so the UI can honestly draw
		// "▸ spawned by Corrigir tábua de marés" and nest them under it.
		// demo-2 is an unrelated second interactive root (ParentPID 0), to
		// prove roots and children read differently.
		//
		// The delegated activity (RFC 0004) rides on the same group: demo-1
		// delegates two subagents AND parks a background job, and demo-1c IS
		// that job — linked by ParkedJobID/JobID ("9c66d3d9"), a link the
		// tool itself writes to disk, not a PPID inference, which is why
		// demo-1c's own ParentPID stays 0. demo-1c is the card that used to
		// be entirely mute: no title, no model, no tokens of its own, yet
		// two whole workflows and eleven agents underneath it — one whose
		// script was found (name, description, phase titles) and one whose
		// script was not (id and agents only).
		Sessions: sessionPhase(t,
			domain.SessionInfo{
				Tool: "claude-code", ID: "demo-1", PID: 41221, Alive: true, CWD: "/Users/demo/www/guia-cumuru", Branch: "main", Dirty: true, Model: "opus 4.8", Status: "busy", UpdatedAt: now.Add(-14 * time.Minute),
				Title: "Corrigir tábua de marés", LastAction: "🔧 Bash: go test ./modules/mares/... -run TestTabua",
				TokensIn: 70000, TokensOut: 21000, ContextUsedPct: claudeCtx,
				Kind: "interactive",
				// RFC 0004, half one: two in-conversation Task subagents.
				// The first has the sidecar metadata (Type/Title), the
				// second deliberately does NOT — that card must render "—"
				// for both, which is exactly the honest-gap case the demo
				// exists to show. Neither carries a State: a plain subagent
				// has no workflow journal, so nothing on disk can say
				// running or done, and the UI must show neither badge.
				Subagents: []domain.SubagentInfo{
					{
						ID: "a7a94f10", Type: "Explore", Title: "Mapear onde a tábua de marés é consumida",
						Model: "sonnet 5", Effort: "high",
						TokensIn: 18400, TokensOut: 2600, BurnIn: 900, BurnOut: 21400, BurnRead: true,
						CWD: "/Users/demo/www/guia-cumuru", Branch: "main",
						LastAction:   "🔧 Grep: pattern=\"TabuaMares\" path=modules",
						StartedAt:    now.Add(-12 * time.Minute),
						LastActiveAt: now.Add(-(9*time.Minute + 30*time.Second)),
						DurationRead: true,
					},
					{
						ID:       "c1d2e3f4",
						Model:    "haiku 4.5",
						TokensIn: 4100, TokensOut: 900, BurnIn: 210, BurnOut: 5300, BurnRead: true,
						CWD: "/Users/demo/www/guia-cumuru", Branch: "main",
						LastAction:   "🔧 Read: modules/mares/tabua.go",
						StartedAt:    now.Add(-6 * time.Minute),
						LastActiveAt: now.Add(-(5*time.Minute + 18*time.Second)),
						DurationRead: true,
					},
				},
				// The file-backed other half of bgWorkflow's JobID: this
				// interactive session parked that background job, so the UI
				// links the two without any process-tree walk.
				ParkedJobID: "9c66d3d9",
			},
			domain.SessionInfo{
				Tool: "claude-code", ID: "demo-1a", PID: 41501, Alive: true, CWD: "/Users/demo/www/guia-cumuru", Branch: "main", Model: "sonnet 5", Status: "busy", UpdatedAt: now.Add(-1 * time.Minute),
				Title: "Rodar suíte de testes de marés", LastAction: "🔧 Bash: go test ./modules/mares/...",
				TokensIn: 8200, TokensOut: 1400, ContextUsedPct: bgTestsCtx,
				Kind: "bg", ParentPID: 41221,
			},
			domain.SessionInfo{
				Tool: "claude-code", ID: "demo-1b", PID: 41502, Alive: true, CWD: "/Users/demo/www/guia-cumuru", Branch: "main", Model: "sonnet 5", Status: "busy", UpdatedAt: now.Add(-2 * time.Minute),
				Title: "Revisar diff dos módulos", LastAction: "🔧 Read: modules/mares/tabua.go",
				TokensIn: 12600, TokensOut: 2100, ContextUsedPct: bgReviewCtx,
				Kind: "bg", ParentPID: 41221,
			},
			// RFC 0004, half two: a PARKED background job. Its own
			// transcript is genuinely empty — a parked job gets a brand-new
			// sessionId whose .jsonl has no assistant turn yet — so Title,
			// Model, tokens and context% are all left zero on purpose: the
			// card must show "—" for its own reading. Everything it can
			// honestly say comes from the session file (Name/NameSource/
			// JobID/Version/StartedAt) and from the workflow tree hanging
			// under it, whose tokens are aggregated into the Tree* fields
			// and never summed into the session's own.
			domain.SessionInfo{
				Tool: "claude-code", ID: "demo-1c", PID: 41503, Alive: true, CWD: "/Users/demo/www/guia-cumuru", Branch: "main", Status: "busy", UpdatedAt: now.Add(-40 * time.Second),
				Name: "mares-entrega-tabua", NameSource: "derived",
				JobID: "9c66d3d9", Kind: "bg", Entrypoint: "cli", Version: "2.1.220",
				StartedAt: now.Add(-17 * time.Minute),
				Workflows: []domain.WorkflowInfo{{
					ID: "wf_7c31",
					// Name/Description/Phases are what the workflow script's
					// own `export const meta` declares — real labels, in
					// declaration order. Which phase is executing right now
					// is runtime state that exists nowhere on disk, so no
					// agent below is mapped to a phase.
					Name:        "entrega-mares",
					Description: "Implementar, testar e documentar a tábua de marés",
					Phases:      []string{"Planejar", "Implementar", "Testar", "Documentar"},
					// AgentsRead mirrors what the real adapter sets after it
					// successfully listed the wf_<id> dir — the demo fixture
					// stands for a workflow whose agents WERE counted, so the
					// card shows a number rather than "—".
					AgentsRead: true,
					// The workflow's own span is the min/max over its agents
					// below — never a sum, because agents overlap and summing
					// their durations would correspond to no real quantity.
					StartedAt:    wfAt(0),
					LastActiveAt: wfAt(10*time.Minute + 41*time.Second),
					DurationRead: true,
					// Nine agents: seven done, two running — enough to push
					// past the card's agent cap so the "+N more agents" line
					// shows up on a card that isn't selected, and collapses
					// into the full list when it is.
					//
					// State here is legitimate because a workflow
					// journal.jsonl says so (started without a matching
					// result = running). A RUNNING agent's LastActiveAt is
					// the last line it WROTE, not an ending, so its span is
					// elapsed-so-far and the UI must not present it as a
					// closed total — it decides that from State.
					//
					// Type is what the agent's .meta.json really carries:
					// "workflow-subagent" for an anonymous workflow agent
					// (which the UI drops, since nine identical labels
					// inform nothing), a real name when the workflow spawned
					// a named agent.
					Agents: []domain.SubagentInfo{
						{
							ID: "a14af72b", Type: "workflow-subagent", Model: "opus 5", Effort: "high",
							TokensIn: 49200, TokensOut: 6100, BurnIn: 1800, BurnOut: 13400, BurnRead: true,
							CWD: "/Users/demo/www/guia-cumuru", Branch: "main",
							LastAction:   "🔧 Read: modules/mares/tabua.go",
							State:        domain.SubagentDone,
							StartedAt:    wfAt(0),
							LastActiveAt: wfAt(3*time.Minute + 8*time.Second),
							DurationRead: true,
						},
						{
							ID: "a249f8f4", Type: "workflow-subagent", Model: "opus 5",
							TokensIn: 73100, TokensOut: 5200, BurnIn: 1400, BurnOut: 9800, BurnRead: true,
							CWD: "/Users/demo/www/guia-cumuru", Branch: "main",
							LastAction:   "🔧 Grep: pattern=\"TabuaMares\" path=modules",
							State:        domain.SubagentDone,
							StartedAt:    wfAt(4 * time.Second),
							LastActiveAt: wfAt(3*time.Minute + 30*time.Second),
							DurationRead: true,
						},
						{
							ID: "a3de1cf3", Type: "workflow-subagent", Model: "sonnet 5",
							TokensIn: 31800, TokensOut: 3900, BurnIn: 810, BurnOut: 7200, BurnRead: true,
							CWD: "/Users/demo/www/guia-cumuru", Branch: "main",
							LastAction:   "🔧 Read: docs/mares.md",
							State:        domain.SubagentDone,
							StartedAt:    wfAt(6 * time.Second),
							LastActiveAt: wfAt(2*time.Minute + 56*time.Second),
							DurationRead: true,
						},
						{
							ID: "a41448c2", Type: "workflow-subagent", Model: "sonnet 5",
							TokensIn: 27400, TokensOut: 3100, BurnIn: 690, BurnOut: 6100, BurnRead: true,
							CWD: "/Users/demo/www/guia-cumuru", Branch: "main",
							LastAction:   "🔧 Glob: pattern=\"modules/**/*.go\"",
							State:        domain.SubagentDone,
							StartedAt:    wfAt(8 * time.Second),
							LastActiveAt: wfAt(2*time.Minute + 51*time.Second),
							DurationRead: true,
						},
						{
							// A NAMED agent: its .meta.json carries the real
							// agentType, so the label earns its place on the
							// line instead of being dropped as noise.
							ID: "b7c2019d", Type: "pr-reviewer-backend", Model: "opus 5", Effort: "high",
							TokensIn: 84600, TokensOut: 7300, BurnIn: 2100, BurnOut: 12500, BurnRead: true,
							CWD: "/Users/demo/www/guia-cumuru", Branch: "main",
							LastAction:   "🔧 Bash: git diff --stat origin/main",
							State:        domain.SubagentDone,
							StartedAt:    wfAt(3*time.Minute + 40*time.Second),
							LastActiveAt: wfAt(7*time.Minute + 49*time.Second),
							DurationRead: true,
						},
						{
							ID: "c0e5f331", Type: "Explore", Model: "haiku 4.5",
							TokensIn: 12900, TokensOut: 1500, BurnIn: 320, BurnOut: 3400, BurnRead: true,
							CWD: "/Users/demo/www/guia-cumuru", Branch: "main",
							LastAction:   "🔧 Grep: pattern=\"func Tabua\" path=modules",
							State:        domain.SubagentDone,
							StartedAt:    wfAt(3*time.Minute + 45*time.Second),
							LastActiveAt: wfAt(5*time.Minute + 2*time.Second),
							DurationRead: true,
						},
						{
							ID: "d19a4b70", Type: "workflow-subagent", Model: "sonnet 5",
							TokensIn: 38200, TokensOut: 4400, BurnIn: 980, BurnOut: 8700, BurnRead: true,
							CWD: "/Users/demo/www/guia-cumuru", Branch: "main",
							LastAction:   "🔧 Write: modules/mares/tabua_test.go",
							State:        domain.SubagentDone,
							StartedAt:    wfAt(5*time.Minute + 10*time.Second),
							LastActiveAt: wfAt(8*time.Minute + 40*time.Second),
							DurationRead: true,
						},
						{
							ID: "e2b77c45", Type: "workflow-subagent", Model: "opus 5", Effort: "high",
							TokensIn: 56700, TokensOut: 5900, BurnIn: 1600, BurnOut: 11200, BurnRead: true,
							CWD: "/Users/demo/www/guia-cumuru", Branch: "main",
							LastAction:   "🔧 Edit: modules/mares/tabua.go",
							State:        domain.SubagentRunning,
							StartedAt:    wfAt(7*time.Minute + 55*time.Second),
							LastActiveAt: wfAt(10*time.Minute + 41*time.Second),
							DurationRead: true,
						},
						{
							ID: "f4a90e18", Type: "workflow-subagent", Model: "haiku 4.5",
							TokensIn: 9800, TokensOut: 1200, BurnIn: 260, BurnOut: 2900, BurnRead: true,
							CWD: "/Users/demo/www/guia-cumuru", Branch: "main",
							LastAction:   "🔧 Bash: go test ./modules/mares/...",
							State:        domain.SubagentRunning,
							StartedAt:    wfAt(8*time.Minute + 2*time.Second),
							LastActiveAt: wfAt(10*time.Minute + 35*time.Second),
							DurationRead: true,
						},
					},
				}, {
					// The other honest shape of a workflow: its wf_<id> dir
					// is right there in the session's subtree, but no
					// matching script was found under workflows/scripts (the
					// script may never have been written, or the session
					// changed directory and the pair is split). Name,
					// Description and Phases are therefore EMPTY — the id and
					// the agents are all this workflow can truthfully say.
					// The id sorts AFTER wf_7c31 on purpose: readWorkflows
					// orders a session's workflows by id, so a demo roster
					// that listed them any other way would show an output
					// the adapter cannot produce.
					ID:         "wf_9e4d1a2",
					AgentsRead: true,
					// A FLOOR span: one agent below could not be read from
					// its first byte, so the aggregate cannot be a closed
					// total either — wfSpan is strict, and one floor agent
					// makes the whole workflow a floor ("≥").
					StartedAt:    wf2At(0),
					LastActiveAt: wf2At(15*time.Minute + 50*time.Second),
					DurationRead: false,
					Agents: []domain.SubagentInfo{
						{
							// The head of this transcript was skipped by the
							// first-read size cap, which is exactly the one
							// thing that makes BOTH the burn and the span a
							// floor: the opening timestamp and the earliest
							// usage lines are in the bytes never seen. The
							// two flags always fall together for that reason.
							ID: "aa10b2c3", Type: "workflow-subagent", Model: "sonnet 5",
							TokensIn: 41500, TokensOut: 4800, BurnIn: 1100, BurnOut: 9400, BurnRead: false,
							CWD: "/Users/demo/www/guia-cumuru", Branch: "main",
							LastAction:   "🔧 Read: modules/mares/leitura.go",
							State:        domain.SubagentDone,
							StartedAt:    wf2At(0),
							LastActiveAt: wf2At(6*time.Minute + 12*time.Second),
							DurationRead: false,
						},
						{
							ID: "bb20c4d5", Type: "workflow-subagent", Model: "opus 5",
							TokensIn: 63200, TokensOut: 6600, BurnIn: 1700, BurnOut: 10800, BurnRead: true,
							CWD: "/Users/demo/www/guia-cumuru", Branch: "main",
							LastAction:   "🔧 Bash: go build ./...",
							State:        domain.SubagentRunning,
							StartedAt:    wf2At(5 * time.Minute),
							LastActiveAt: wf2At(15*time.Minute + 50*time.Second),
							DurationRead: true,
						},
					},
				}},
			},
			domain.SessionInfo{
				Tool: "claude-code", ID: "demo-2", PID: 41090, Alive: true, CWD: "/Users/demo/cangaco", Branch: "main", Model: "sonnet 5", Status: "idle", UpdatedAt: now.Add(-2*time.Hour - 14*time.Minute),
				Title: "Sincronizar dotfiles", LastAction: "💭 Aguardando confirmação do usuário para o merge",
				TokensIn: 12400, TokensOut: 3100,
				Kind: "interactive",
			},
			domain.SessionInfo{
				Tool: "codex", ID: "demo-3", PID: 60123, Alive: true, CWD: "/Users/demo/www/isaac/backoffice", Model: "gpt-5.4-mini", Status: "busy", UpdatedAt: now.Add(-6 * time.Minute),
				LastAction: "🔧 shell: pnpm --filter backoffice build",
				TokensIn:   5000, TokensOut: 1200, ContextUsedPct: codexCtx,
			},
			domain.SessionInfo{Tool: "cursor", ID: "demo-4", PID: 52110, Alive: true, CWD: "/Users/demo/www/aitop", Status: "busy", UpdatedAt: now.Add(-41 * time.Minute)},
			domain.SessionInfo{
				Tool: "cursor-agent", ID: "demo-5", PID: 71340, Alive: true, CWD: "/Users/demo", Model: "sonnet 5", Status: "busy", UpdatedAt: now.Add(-3 * time.Minute),
				Title: "Revisar contrato da API de pagamentos", LastAction: "🔧 Grep: pattern=\"func.*Charge\" path=internal/billing",
			},
			domain.SessionInfo{
				Tool: "opencode", ID: "demo-6", PID: 81552, Alive: true, CWD: "/Users/demo/www/personal/gripp-link", Model: "deepseek v4 flash free", Status: "busy", UpdatedAt: now.Add(-19 * time.Minute),
				Title: "Ajustar SEO da landing page", LastAction: "🔧 bash: pnpm build && pnpm lighthouse",
				TokensIn: 118298, TokensOut: 4006, ContextUsedPct: opencodeCtx,
			},
		),
		// Usage stays tool-wide: cost and rate limits genuinely have no
		// per-session source, unlike tokens/context% above.
		Usage: []domain.UsageInfo{
			{Tool: "claude-code", Available: true, CostTodayUSD: 0.43, CostMonthUSD: 12.10, LimitFiveHour: &fiveHour, LimitWeekly: &weekly},
			{Tool: "codex", Available: true, LimitFiveHour: &codexFiveHour},
			{Tool: "cursor", Available: false},
			{Tool: "cursor-agent", Available: false},
			{Tool: "opencode", Available: false},
		},
	}
}
