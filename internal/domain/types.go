// Package domain holds the shared, JSON-pure data types that every Source
// adapter produces and every UI pane consumes. Types here must stay plain
// data: no context.Context, no runtime pointers to live OS handles, nothing
// that can't round-trip through encoding/json. That's what keeps the v2
// external-plugin path (subprocess + JSON-RPC) open without a refactor.
package domain

import "time"

// ProcessInfo describes a single OS process attributed to an AI tool.
type ProcessInfo struct {
	PID       int       `json:"pid"`
	PPID      int       `json:"ppid"`
	Tool      string    `json:"tool"`
	Label     string    `json:"label"`
	CPUPct    float64   `json:"cpu_pct"`
	MemMB     float64   `json:"mem_mb"`
	StartedAt time.Time `json:"started_at"`
}

// SessionInfo describes a logical agent session, which may or may not have a
// currently-live PID attached to it.
type SessionInfo struct {
	Tool      string    `json:"tool"`
	ID        string    `json:"id"`
	PID       int       `json:"pid,omitempty"`
	Alive     bool      `json:"alive"`
	CWD       string    `json:"cwd,omitempty"`
	Branch    string    `json:"branch,omitempty"`
	Dirty     bool      `json:"dirty,omitempty"`
	Model     string    `json:"model,omitempty"`
	Status    string    `json:"status"` // "busy" | "idle" | "unknown"
	UpdatedAt time.Time `json:"updated_at"`
	// LastAction is a short, human-readable summary of the most recent
	// tool call or thinking snippet found in the session's own transcript
	// (e.g. "🔧 Bash: go test ./..."), when the adapter can read one.
	// Empty when unavailable — never fabricated.
	LastAction string `json:"last_action,omitempty"`
	// Title is a short, descriptive label for what this session is
	// working on — e.g. Claude Code's own auto-generated "ai-title" for
	// the conversation. Empty when the adapter has no such source.
	Title string `json:"title,omitempty"`

	// TokensIn/TokensOut/ContextUsedPct are THIS session's own token
	// usage, when the adapter can read a per-session source (Claude
	// Code's own transcript today) — deliberately separate from
	// UsageInfo, which is tool-wide by contract and would otherwise show
	// the same numbers on every session's card. Zero/0 means
	// unavailable, not a real zero reading.
	TokensIn       int64   `json:"tokens_in,omitempty"`
	TokensOut      int64   `json:"tokens_out,omitempty"`
	ContextUsedPct float64 `json:"context_used_pct,omitempty"`

	// Subagents are the in-conversation Task subagents this session
	// delegated to, each read from its own transcript file under the
	// session's own subagents/ dir. An empty slice means "no subagent
	// files were found", which the UI renders as nothing at all — never
	// as "this session delegated nothing".
	Subagents []SubagentInfo `json:"subagents,omitempty"`
	// Workflows are the multi-agent workflows running under this session,
	// one per wf_<id> dir. Empty means no workflow dir was found, not
	// "this session runs no workflows".
	Workflows []WorkflowInfo `json:"workflows,omitempty"`

	// Name is the session name the harness itself assigned (Claude Code's
	// `name` key in sessions/<pid>.json). It exists even when the
	// transcript is empty — the only label a freshly-parked bg session
	// has — so it is the natural fallback behind Title, never a
	// replacement for it. Empty when the tool writes no such key.
	Name string `json:"name,omitempty"`
	// NameSource says where Name came from, verbatim from the tool
	// ("derived" = the harness invented it from context, not the user).
	// It matters for presentation: a derived Name must not be shown as
	// though it were a real, chosen title. Empty when unreported.
	NameSource string `json:"name_source,omitempty"`
	// JobID is the background job this session IS, when the tool tags it
	// as one. Empty means the session file carries no job tag.
	JobID string `json:"job_id,omitempty"`
	// ParkedJobID is the background job this session parked — the
	// file-backed other half of JobID, and an explicit link between an
	// interactive session and the bg session that took its work over
	// (no process-tree walk needed). Empty means nothing was parked.
	ParkedJobID string `json:"parked_job_id,omitempty"`
	// AgentType is the tool's own `agent` tag on the session (e.g.
	// "claude" for a bg session spawned via /agents), read verbatim.
	// Empty means the session file omits it — not "no agent".
	AgentType string `json:"agent_type,omitempty"`
	// Entrypoint is how the session was started as the tool records it
	// (Claude Code: "cli"). Empty when unreported.
	Entrypoint string `json:"entrypoint,omitempty"`
	// Version is the tool's own version string for this session (e.g.
	// "2.1.220"), read verbatim from its state — never derived from the
	// installed binary. Empty when unreported.
	Version string `json:"version,omitempty"`
	// StartedAt is when the tool says the session began. The zero time
	// means the state file carries no start timestamp, not "started at
	// the epoch".
	StartedAt time.Time `json:"started_at,omitempty"`

	// Kind is the session's own kind as reported by the tool itself
	// (Claude Code: "bg" | "interactive"), read verbatim from its state —
	// never synthesized. Empty for adapters whose tool has no such
	// concept, which the UI renders with no badge; an empty Kind means
	// "the tool doesn't tell us", not a real classification.
	Kind string `json:"kind,omitempty"`
	// ParentPID is the PID of another session ON THIS BOARD that spawned
	// this one, resolved by walking the OS process tree until the first
	// ancestor that is itself a tracked session. 0 means "no visible
	// parent on this board" — either a genuine root or a parent aitop
	// doesn't track — NOT "orphan proven". Never fabricated: set only when
	// the walk actually lands on a tracked session's PID.
	ParentPID int `json:"parent_pid,omitempty"`
}

// Subagent lifecycle states. A SubagentInfo.State outside this set is not a
// state at all: the empty string means "no source on disk said either way".
const (
	SubagentRunning = "running"
	SubagentDone    = "done"
	// SubagentInterrupted is a TERMINAL state, and it is a reading, not an
	// inference: the harness itself appends a distinct final turn to an
	// agent's own transcript when the user interrupts it. It exists as its
	// own value because neither of the alternatives is true — the agent is
	// not running (nothing is executing) and it is not done (it never
	// produced a result), so collapsing it onto either would be a
	// fabrication. Renderers must treat it as finished-without-a-result:
	// it must never drive a "work is happening now" affordance.
	SubagentInterrupted = "interrupted"
)

// SubagentInfo describes one in-conversation Task subagent delegated by a
// session. It is never a card of its own: a subagent has no PID and no
// session file, it shares its parent's process, so it exists here only
// nested under the SessionInfo that spawned it.
type SubagentInfo struct {
	// ID is the agent id the tool itself assigned (the <id> in
	// agent-<id>.jsonl), used to join the transcript to a workflow
	// journal entry. Never synthesized — a subagent with no readable id
	// isn't reported at all.
	ID string `json:"id"`
	// Type is the kind of agent as the tool recorded it in the sidecar
	// metadata (e.g. "Explore", "workflow-subagent"). Empty when no
	// metadata file sits next to the transcript — the adapter does not
	// guess a type from the transcript's contents.
	Type string `json:"type,omitempty"`
	// Title is the human-readable description of the delegated task,
	// as written by the spawning turn (the metadata `description`).
	// Empty when unrecorded — never back-filled from the prompt.
	Title string `json:"title,omitempty"`
	// Model is the model actually driving this subagent, from its own
	// assistant turns — not inherited from the parent session. Empty
	// when the transcript has no assistant turn yet.
	Model string `json:"model,omitempty"`
	// Effort is the tool's own reasoning-effort tag on the subagent's
	// turns (e.g. "high", "max"), verbatim. Empty when absent.
	Effort string `json:"effort,omitempty"`
	// TokensIn/TokensOut are the LATEST usage block of this subagent's own
	// transcript, and they are two different KINDS of number — the naming
	// is inherited from SessionInfo, the meaning is not:
	//
	//   TokensIn  = input + cache_creation + cache_read of that block, i.e.
	//               the size of the agent's CONTEXT WINDOW this turn. It is
	//               dominated by cached bytes re-read every turn, so it is
	//               NOT additive: summing it across N agents sums N windows
	//               of mostly the same bytes and corresponds to no real
	//               quantity. Never aggregate it.
	//   TokensOut = output_tokens of that block, i.e. the agent's LAST
	//               turn's output. Also not a total.
	//
	// Zero means "nothing read yet", not a confirmed zero.
	TokensIn  int64 `json:"tokens_in,omitempty"`
	TokensOut int64 `json:"tokens_out,omitempty"`
	// BurnIn/BurnOut are the subagent's real cumulative burn: input_tokens
	// and output_tokens SUMMED over every usage block its transcript
	// carries. Unlike TokensIn/TokensOut these are genuinely additive —
	// each token is produced once, by one agent, and never re-read — so
	// they are the only figures a caller may aggregate across agents.
	//
	// BurnRead is what makes them safe to add: false means the sum is known
	// to be short (the transcript was first seen past the adapter's tail
	// read cap, or a line was too long to scan), so callers must render it
	// as a floor ("≥") or as "—", never as the total. BurnRead=true with
	// both sums zero is a real reading: an agent that produced no turns yet.
	BurnIn   int64 `json:"burn_in,omitempty"`
	BurnOut  int64 `json:"burn_out,omitempty"`
	BurnRead bool  `json:"burn_read,omitempty"`
	// StartedAt and LastActiveAt are the FIRST and LAST timestamps the
	// subagent's own transcript carries — both read off disk, neither
	// derived from the clock. Their difference is the agent's wall time,
	// which is exactly the figure the tool's own workflow board shows.
	//
	// They are stored as the two INSTANTS rather than as a duration on
	// purpose:
	//
	//   - A duration in seconds has no honest empty value. Zero is a real
	//     reading (a transcript with a single timestamped line spans no
	//     measurable time), so it cannot double as "nothing was read" —
	//     and inventing 0 for the unread case is the fabrication this
	//     project is defined against. Two instants say it structurally:
	//     zero time means no line stated a time.
	//   - Aggregating a workflow's span is a min/max over instants, not a
	//     sum of durations; agents overlap, so summing corresponds to no
	//     real quantity.
	//   - time.Time round-trips through encoding/json (RFC 3339), so this
	//     stays inside the JSON-pure contract.
	//
	// LastActiveAt is the last line WRITTEN, not an ending: for an agent
	// still running it is "as of now", so a renderer must not present the
	// span as a closed total unless State says the agent finished.
	//
	// DurationRead is BurnRead's counterpart and carries the same warning:
	// false with both instants set means StartedAt is not the transcript's
	// real first timestamp (its head was never read, past the adapter's
	// tail cap, or a line was too long to scan), so the span is a FLOOR and
	// must render as "≥". Both instants zero means nothing was read at all
	// and the answer is "—". DurationRead is never true unless both
	// instants are set.
	StartedAt    time.Time `json:"started_at,omitzero"`
	LastActiveAt time.Time `json:"last_active_at,omitzero"`
	DurationRead bool      `json:"duration_read,omitempty"`
	// CWD and Branch are the working dir and git branch recorded on the
	// subagent's own lines. Empty when the lines omit them.
	CWD    string `json:"cwd,omitempty"`
	Branch string `json:"branch,omitempty"`
	// LastAction is a short summary of this subagent's most recent tool
	// call, same shape as SessionInfo.LastAction. Empty when unavailable.
	LastAction string `json:"last_action,omitempty"`
	// State is deliberately a string, not a bool: only four values are
	// legal — SubagentRunning, SubagentDone, SubagentInterrupted, and ""
	// meaning literally "no source on disk can tell us". A bool would
	// collapse "not running" and "we don't know" into the same false, and
	// the UI must render the unknown case as neither running nor done.
	// Two sources are authoritative enough to set this, and only these
	// two: a workflow journal (started/result per agent id) and the
	// harness's own interruption turn at the end of an agent's transcript.
	// A plain subagent with neither keeps "".
	State string `json:"state,omitempty"`
}

// WorkflowInfo describes one multi-agent workflow running under a session,
// i.e. one wf_<id> dir with its own fan-out of subagents.
type WorkflowInfo struct {
	// ID is the workflow id (the "wf_..." token), taken from the dir /
	// script filename the tool itself wrote.
	ID string `json:"id"`
	// Name and Description come from the workflow script's own exported
	// meta literal, parsed textually. Both empty when the script is
	// missing or unparseable — the workflow still exists (id + agents),
	// it just has no label, and the UI renders "—" rather than a guess.
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
	// Phases are the real phase titles declared in that same meta
	// literal, in declaration order. Empty when unparseable. Note these
	// are the workflow's *declared* phases: which phase is currently
	// executing is runtime state that exists nowhere on disk, so no
	// agent is ever mapped to a phase here.
	Phases []string `json:"phases,omitempty"`
	// Agents are the subagents belonging to this workflow, read from the
	// transcripts inside its own dir. Empty means none were found.
	Agents []SubagentInfo `json:"agents,omitempty"`
	// AgentsRead says whether the workflow's own directory was actually
	// listed. It is what separates "this workflow has no agents" (read,
	// empty) from "nobody could count them" (a permission error, a race) —
	// without it, len(Agents) == 0 would be rendered as the claim "0
	// agents" for a workflow that was never read at all.
	AgentsRead bool `json:"agents_read,omitempty"`
	// StartedAt and LastActiveAt are the workflow's own span, aggregated
	// from its agents: the earliest StartedAt and the latest LastActiveAt
	// any of them stated. There is no workflow-level timestamp anywhere on
	// disk — the wf_<id> dir carries none — so this is a real min/max over
	// readings, never a separate source.
	//
	// DurationRead follows the same rule as SubagentInfo.DurationRead, and
	// it is deliberately strict: it is true only when EVERY agent of the
	// workflow contributed a complete span of its own. One agent whose
	// transcript had no readable timestamps, or whose own span is already a
	// floor, can only push the aggregate inward — the workflow may well
	// have started earlier or be more recent than the agents that were
	// read — so the aggregate is then a floor too, and says so.
	StartedAt    time.Time `json:"started_at,omitzero"`
	LastActiveAt time.Time `json:"last_active_at,omitzero"`
	DurationRead bool      `json:"duration_read,omitempty"`
}

// UsageInfo describes cost/token/rate-limit usage for a tool. Available=false
// means the tool genuinely has no usage data (e.g. Cursor) — callers must
// render that as "—", never as a fabricated zero.
type UsageInfo struct {
	Tool           string   `json:"tool"`
	Available      bool     `json:"available"`
	CostTodayUSD   float64  `json:"cost_today_usd,omitempty"`
	CostMonthUSD   float64  `json:"cost_month_usd,omitempty"`
	TokensIn       int64    `json:"tokens_in,omitempty"`
	TokensOut      int64    `json:"tokens_out,omitempty"`
	ContextUsedPct float64  `json:"context_used_pct,omitempty"`
	LimitFiveHour  *float64 `json:"limit_five_hour,omitempty"`
	LimitWeekly    *float64 `json:"limit_weekly,omitempty"`
}

// ToolStatus is the at-a-glance per-tool summary for the status-strip pane.
type ToolStatus struct {
	Tool             string  `json:"tool"`
	Installed        bool    `json:"installed"`
	Running          bool    `json:"running"`
	SessionCount     int     `json:"session_count"`
	OldestSessionSec float64 `json:"oldest_session_sec,omitempty"`
	// Note surfaces best-effort/degraded states honestly, e.g.
	// "detectado, log não parseável" — never fail silently.
	Note string `json:"note,omitempty"`
}

// SystemStats is real, whole-machine resource usage — the same category of
// numbers a real btop shows — independent of which processes are AI tools.
// Panes overlay the AI-process share on top of these for the "AI-total: N%
// of system" annotation.
type SystemStats struct {
	PerCoreCPUPct []float64 `json:"per_core_cpu_pct"`
	MemUsedMB     float64   `json:"mem_used_mb"`
	MemTotalMB    float64   `json:"mem_total_mb"`
	NetUpBps      float64   `json:"net_up_bps"`
	NetDownBps    float64   `json:"net_down_bps"`
}

// Snapshot is the full state emitted by the collector on each tick, and the
// exact shape `aitop --once --json` prints.
type Snapshot struct {
	TakenAt   time.Time     `json:"taken_at"`
	Warming   bool          `json:"warming"` // true on the first live tick / --once, CPU% has no baseline yet
	System    SystemStats   `json:"system"`
	Tools     []ToolStatus  `json:"tools"`
	Processes []ProcessInfo `json:"processes"`
	Sessions  []SessionInfo `json:"sessions"`
	Usage     []UsageInfo   `json:"usage"`
}
