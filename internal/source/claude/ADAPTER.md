# `claude` adapter

`Source.Name()` → `"claude-code"`. Reads Claude Code's own session state,
transcripts, cost files, and the `ccstatusline` rate-limit cache.

## State on disk

- **Config dir** (`resolveConfigDir`): `CLAUDE_CONFIG_DIR` env wins; otherwise
  probes `~/.claude` then `~/cangaco/.ai/claude`, picking whichever has a
  `sessions/` dir, defaulting to `~/.claude`.
- **Detect target:** the resolved config dir has a `sessions/` dir.
- **Sessions:** `<configDir>/sessions/<pid>.json`.
- **Transcripts:** `<configDir>/projects/<encoded-cwd>/<sessionID>.jsonl`, where
  encoded-cwd is the cwd with every `/` replaced by `-`.
- **Delegated activity** (RFC 0004 / 0005), all under the session's own subtree
  `<configDir>/projects/<encoded-cwd>/<sessionID>/`:
  - `subagents/agent-<id>.jsonl` + `subagents/agent-<id>.meta.json`
  - `subagents/workflows/wf_<id>/agent-<id>.jsonl` (+ `.meta.json`) and
    `subagents/workflows/wf_<id>/journal.jsonl`
  - `workflows/scripts/<name>-wf_<id>.js` — the workflow's own `export const meta`.
    ⚠️ This one is **not** necessarily under the same `<encoded-cwd>` as the
    `subagents/` tree above it, even for the same `<sessionID>` (see quirks).
- **Cost:** `<configDir>/.cost-day-YYYY-MM-DD.json` and `.cost-month-YYYY-MM.json`.
- **Rate limits:** `~/.cache/ccstatusline/usage.json` (honors `XDG_CACHE_HOME`).

## Mechanism

All plain files through the package **`Reader`** (`runner.go`) — the only file
calling `os.ReadFile`/`ReadDir`/`Stat`. `ReadFrom(path, offset)` tail-follows a
growing transcript without re-reading the whole file each tick (offset resets on
shrink/rotation). **No SQLite.**

## Field availability

| domain field | avail | source / reason |
|---|---|---|
| `SessionInfo.Model` | ✅ | each assistant message's `message.model`, via `friendlyModelName` (returns `""` for unknown / `<synthetic>` ids) |
| `SessionInfo.Title` | ✅ | **native** — Claude's own `{"type":"ai-title"}` transcript line |
| `SessionInfo.LastAction` | ✅ | latest tool call / thinking snippet from the transcript |
| `SessionInfo.TokensIn` / `TokensOut` | ✅ | per-session, from the transcript `usage` block (`deriveTokenFields`) |
| `SessionInfo.ContextUsedPct` | ✅ | derived against a hardcoded `1_000_000` window; any computed pct > 100% is **omitted** (see quirks) |
| `SessionInfo.CWD` | ✅ | from the session file |
| `SessionInfo.Kind` | ✅ | verbatim passthrough of the session file's `kind` key (`"bg"` \| `"interactive"`); left empty if the file omits it — never synthesized |
| `SessionInfo.ParentPID` | ✅ | bounded gopsutil PPID walk (`resolveParentPIDs`, cap `maxParentWalkHops = 40`) from each **alive** session up to the FIRST ancestor that is itself a tracked session PID; the walk passes *through* untracked hosts (`claude`, `bg-pty-host`) and stops at that first tracked ancestor. A root / orphan (walk ends or hits the cap without a tracked ancestor) keeps `0`. Never set to the session's own PID |
| `SessionInfo.Name` / `NameSource` | ✅ | verbatim `name` / `nameSource` from `sessions/<pid>.json`. The harness names a session even when its transcript is empty, which is what makes a parked `bg` card legible at all. `nameSource:"derived"` is passed through **raw** so the UI can weigh a harness label lower than a real `ai-title`; `Name` is never copied into `Title` |
| `SessionInfo.JobID` / `ParkedJobID` | ✅ | verbatim `jobId` / `parkedJobId` from the session file. The two halves of Claude Code's own background-job link (see quirks: it outranks the PPID walk) |
| `SessionInfo.AgentType` | ✅ | verbatim `agent` key (e.g. `"claude"` on a `bg` spawned via `/agents`); empty when absent |
| `SessionInfo.Entrypoint` / `Version` | ✅ | verbatim `entrypoint` (`"cli"`) / `version` (`"2.1.220"`) |
| `SessionInfo.StartedAt` | ✅ | `startedAt` epoch-ms through the existing `msToTime`; `0`/absent → zero `time.Time`, never "now" |
| `SessionInfo.Subagents` | ✅ | one per `subagents/agent-<id>.jsonl` under the session's own subtree; `Type`/`Title` only from the `.meta.json` sidecar. `State` is **never** set here — a plain subagent has no journal |
| `SessionInfo.Workflows` | ✅ | one per `subagents/workflows/wf_<id>/` **directory** — a `wf_*` entry that is a symlink is not this session's workflow and is not traversed (see quirks). `Name`/`Description`/`Phases` from a **textual** parse of the script's `export const meta` (no JS is ever executed); the script may live under a different project dir, which is the one lookup that legitimately widens |
| `SubagentInfo.State` | ⚠️ | reconciled by `wfAgentState` from exactly TWO written records, in this precedence: (1) a workflow `journal.jsonl` `result` → `done`; (2) the harness's own interruption turn at the end of the agent's transcript → `interrupted`; (3) journal `started` with a **dead owning process** → `""` (a journal has no expiry; a SIGKILLed workflow leaves `started` with no `result` forever); (4) otherwise the journal's word, or `""` = "no source said either way". `interrupted` is a legal value and a terminal one — never a live-work affordance |
| `SubagentInfo.Model` / `Effort` / `TokensIn` / `TokensOut` / `LastAction` | ✅ | the agent's own `agent-<id>.jsonl`, parsed by the **same** reader as a session transcript (`message.model`, `effort`, `message.usage`, last tool_use). ⚠️ `TokensIn` is a CONTEXT WINDOW and `TokensOut` is the LAST TURN's output — neither is a total, and neither may be summed across agents |
| `SubagentInfo.BurnIn` / `BurnOut` / `BurnRead` | ✅ | `input_tokens` / `output_tokens` **summed over every** usage block in the agent's transcript — the only additive figures here, and the only ones a caller may aggregate. `BurnRead=false` means the sum is a floor (the transcript was first seen past the 4 MiB tail cap, or a line exceeded the scan limit) and must render as `≥` or `—` |
| `SubagentInfo.CWD` / `Branch` | ✅ | `cwd` / `gitBranch` on the agent's own transcript lines |
| `SubagentInfo.StartedAt` / `LastActiveAt` / `DurationRead` | ✅ | the RFC 3339 `timestamp` on the **first** and the **last** line of `agent-<id>.jsonl` (every line carries one). Two instants, never a `Duration`: `0s` is a real reading (a one-line transcript), so seconds would have no honest "unread" value — `StartedAt.IsZero()` is that value. `DurationRead=false` ⇒ the span is a **floor** and must render `≥` (identical posture to `BurnRead`); it is never `true` with a zero instant. `LastActiveAt` is the last line *written*, so for a `running` agent it is elapsed-so-far, not a total |
| `WorkflowInfo.AgentsRead` | ✅ | whether the `wf_<id>` dir was actually listed — separates "0 agents" (a reading) from "nobody counted" (renders `—`) |
| `WorkflowInfo.StartedAt` / `LastActiveAt` / `DurationRead` | ✅ | `wfSpan`: `min` of the agents' `StartedAt`, `max` of their `LastActiveAt`. Extremes, **never a sum** — agents overlap, so summed durations exceed wall-clock and name nothing. `DurationRead` is strict: one agent with no span, or with a floor, makes the aggregate a floor, since a missing agent can only pull the extremes inward |
| `WorkflowInfo.Description` / `Phases` | ✅ / — | `meta.description` / `meta.phases[].title` from the textual `export const meta` scan; declaration order. `—` when the script isn't found or the literal doesn't parse. The titles are **declared**, never a progress reading |
| per-agent phase label (`impl:api`) | — | **runtime-only,** and checked rather than assumed: every `agent-<id>.meta.json` of the two most recent runs on this machine (one still in flight) holds exactly `{"agentType":"workflow-subagent","spawnDepth":1}`. The CLI's `/workflows` panel holds the label in memory; `journal.key` is a hash of (prompt, opts) and is not reversible to it. Declared phase *titles* are shown as the workflow's own list; no agent is ever mapped onto a phase |
| workflow phase progress (`Implementar 2/4`) | — | **runtime-only**, same reason. Nothing on disk records which phase is current, and numbering needs the agent→phase mapping above |
| a label derived from the agent's first prompt line | — | **tried and discarded on real data**: the 9 agents of one measured workflow all open with the *same* shared preamble, so it would have printed 9 identical rows. A label that distinguishes nothing is worse than `—` |
| per-subagent cost ($) | — | no per-agent cost source exists; billing is session/tool-wide |
| `UsageInfo.CostTodayUSD` / `CostMonthUSD` | ✅ | summed `current - base` across UUIDs in the cost files |
| `UsageInfo.LimitFiveHour` / `LimitWeekly` | ✅ | ccstatusline cache, **only** if the reset time is in the future |
| `UsageInfo` tokens/context | — | deliberately **not** set tool-wide — lives per-`SessionInfo` so two sessions never show identical numbers |

`UsageInfo.Available = costFound || limitsFound` — never true with all fields at
zero (which would read as "confirmed $0" when nothing was found). `sumCostFile`
returning `ok=false` means "no reading," not "zero spend."

## Credential surface

**`~/.claude/.credentials.json`** (Claude Code's OAuth token / API credential)
lives directly under `~/.claude`, a sibling of `sessions/`. It is
**structurally unreachable** by this adapter: the package only ever `ReadDir`s
the `sessions/` and `projects/` subtrees and reads named cost/cache files —
never the config root, never a recursive walk or glob.

Since RFC 0004 this is **CI-enforced** (`activity_test.go`), not just
structural-by-convention:

- `TestNoDirectoryWalkOverClaudeHome` / `TestOnlyRunnerTouchesTheFilesystem`
  grep the package's own sources, the same guard `codex/allowlist_test.go` runs.
- `TestSessions_HostileSessionFileNeverEscapesProjects` is the functional half.
  Both halves of every derived path (`sessionId`, `cwd`) are **read off disk**
  from `sessions/<pid>.json`, and `filepath.Join` *normalizes* `..` — so a
  `sessionId` of `"../../.."` would silently walk the activity readers out of
  `projects/` and at the config root. `sessionSubtree` (`activity.go`) is the
  single choke point that refuses it: the encoded cwd and the session id must
  each be one ordinary path segment, or **no path is built at all**. The test
  asserts every path a tick opens stays under `projects/` and never names
  `.credentials.json`.

## Known quirks

- **Claude Desktop VM gap:** Desktop "local agent mode" / Cowork runs Claude Code
  inside an isolated VM; those sessions live in the guest FS and are invisible
  here — this adapter only reads the **host's** `~/.claude/sessions/`.
- **In-process Task subagents (sidechains) can never be cards:** aitop's cards
  come exclusively from `sessions/<pid>.json`, one per on-board session, and a
  Task subagent has no such file — it runs inside its parent's process, with no
  PID or session file of its own. So a sidechain never surfaces as a card, and
  structurally no card is ever a sidechain; `ParentPID` therefore links only
  real, file-backed sessions to each other, never an in-process subagent. That
  structural half is still true and is why RFC 0004 nests subagents instead of
  carding them.
- **Correction (RFC 0004, verified on `2.1.220`): a sidechain does NOT exist
  "only as `isSidechain:true` lines inside the parent's transcript."** This file
  said exactly that until RFC 0004, and it was wrong for `2.1.x`. On the machine
  where it was checked, a parent transcript that had really delegated work
  carried **0** `isSidechain` lines and **0** `Task` tool_use blocks: the harness
  writes each delegated agent to its **own** file under
  `projects/<encoded-cwd>/<sessionId>/subagents/`, with an `agent-<id>.meta.json`
  sidecar next to it. The claim is kept here, struck rather than deleted,
  because the same failure mode produced the `0/204` bug fixed in RFC 0003: a
  doc sentence outlived the ground truth it was derived from, and the next agent
  believed the doc. If you find yourself writing "X exists only in Y", date it
  and name the version you checked — as this bullet now does.
- **Context window is a guess:** originally 200k (gave a nonsensical 297%); now
  hardcoded `1_000_000`, with >100% suppression as the load-bearing honesty
  mechanism ("better to omit it than show a confidently wrong number"). Codex and
  opencode get an authoritative window instead.
- **Model:** `friendlyModelName` returns `""` for non-matching ids including the
  `<synthetic>` internal marker.
- **Transcript tail** is rotation-safe: offset resets on shrink; `resolvePath`
  caches the transcript location and falls back to a bounded `projects/` scan.
- **The delegated-activity tree is tailed too** (`activity.go`): every
  `agent-<id>.jsonl` and `journal.jsonl` gets the same byte-offset cursor, so a
  tick parses only what was appended. It was a full re-read per file per tick,
  which on a real six-agent workflow cost ~100 ms per pass — a fifth of the
  collector's whole 500 ms per-adapter budget, and growing with the transcripts.
  These readers never LIST `projects/`: that would cost a `ReadDir` plus a
  `Stat` per project dir, per session, per tick. The session's own activity
  subtree is resolved **only** through the direct `"/"→"-"` cwd encoding, and a
  missed guess reports no activity, which renders `—`.
- **A tailed chunk has a COMMITTED part and a TENTATIVE part**, and only the
  committed part may be accumulated. `tailBytes` returns the trailing line the
  writer has not newline-terminated yet (so a file that never ends in `\n` is
  still readable) *without* advancing the cursor past it, which means the next
  tick sees that same line again. Every last-writer-wins field is idempotent
  under the repeat; `burnIn`/`burnOut` are not. Folding them from the tentative
  region reported **300 output tokens for a file whose true total is 200** —
  with `BurnRead=true`, i.e. a fabricated figure presented as an exact reading.
  Hence the `consumed` return and `foldAgentLines`'s `cumulative` flag: an
  unterminated line contributes its model/stamps now and its tokens on the tick
  that sees it whole. Any new cumulative field must follow the same rule.
- **A span survives the tail, and is bounded before it is published.**
  `agentReading.firstTS` is FIRST-WINS and persisted per file in the tracker,
  exactly like the burn sums — after the first pass the tailing reader never
  sees the head again, so a field derived from the opening line has to be
  carried, not re-derived. It is also *bounded*: `parseLineTimestamp` accepts
  any well-formed RFC 3339, so a broken container clock can stamp 1970 or 2099,
  and `time.Time.Sub` **saturates** on overflow rather than going negative — so
  the inverted-span guard alone would let `2562047h47m` out as a clean reading.
  `plausibleSpan` (`maxPlausibleSpan`, 1 year) refuses it; the field renders
  `—`. `wfSpan` re-checks the aggregate, because per-agent bounds do not imply
  it (two one-minute agents a decade apart aggregate to a decade).
  The reading is **cross-checked against the harness's own `/workflows` board**,
  which is the only available oracle: it showed `3m08s` for one agent of
  `wf_76eee709-00f` and `10m41s` in its header, and aitop's independent read of
  the same files agreed to the second. A fourth agent that appeared to disagree
  (`5m35s` against a noted `3m26s`) was the caveat demonstrating itself — the
  note had been taken while that agent was still running. There is no new I/O
  for any of this: the stamp comes out of the same per-line `json.Unmarshal`
  that already ran, and the stable pass stayed at ~2.5 ms, with 38 finished
  agents reporting byte-identical durations on two consecutive ticks.
- **A generic `agentType` is dropped by the UI, and that is not the same as
  unknown.** The adapter passes `agentType` through verbatim, always. When a
  workflow dispatches a *named* agent the sidecar carries the real name
  (`pr-reviewer-backend`, `pr-reviewer-frontend`, `Explore` observed); when it
  doesn't, every agent in the run says `workflow-subagent`, and nine identical
  words down a card inform nobody — so the renderer omits that one literal
  (`genericAgentType`) and keeps the fields that differ. An **empty**
  `agentType` still renders `—`. Omitting a value known to be uninformative and
  reporting a value nobody wrote are different acts; don't collapse them.
- **The one lookup that legitimately leaves the session's own project dir is
  the workflow SCRIPT** (`wfApplyScripts`), because the harness writes it under
  a different one: `subagents/` hangs off the cwd the session was LAUNCHED in,
  `workflows/scripts/` off the cwd that was CURRENT when the workflow was
  dispatched, and the Bash tool keeps cwd between calls (verified for one
  session id: subagents under `projects/-Users-grippado/`, its script under
  `projects/-Users-grippado-www-personal-aitop/`). The widening is still not a
  scan — the candidate dirs are the distinct `cwd` values the session's OWN
  transcript records, newest first, capped at `maxSessionCWDs`, each re-validated
  through `sessionSubtree`. It is bounded in BOTH directions: the winning dir is
  cached, and a sweep that comes up empty records which workflow ids it failed
  to place, so an unlabelable workflow (they exist on real disk) is not swept
  for again until that set changes. Each candidate is probed at most once per
  pass, and `ctx` is honored between candidates.
- **`journal.jsonl` has NO terminal marker, so `started` without `result` is
  silence, not liveness.** Measured on a workflow that had already finished:
  11 `started` records, 10 `result`s — one agent never got its closing line, and
  the old "started and not resulted → running" rule therefore claimed a live
  process forever, with the animated border pulsing on it. The interruption is
  written down elsewhere: the harness appends a final turn to the interrupted
  agent's **own** transcript, verbatim
  `{"type":"user","message":{"content":[{"type":"text","text":"[Request interrupted by user]"}]}}`.
  Two things about matching it, both of which were bugs first:
  1. **It is content.** An agent that merely *quotes* the phrase must not be
     marked interrupted, so `isInterruptTurn` requires line `type == "user"`
     **and** exactly one content block **and** `type == "text"` **and** exact
     string equality. Never `strings.Contains`, never a substring, never a
     regexp that would tolerate surrounding prose.
  2. **It is a LAST-TURN property, not a latch.** Real transcripts interleave
     records that are not conversation turns — `attachment` lines, and `user`
     lines whose `content` is a bare string rather than a block array (the
     opening prompt). The flag is updated only on conversation turns
     (`isConversationTurn`), so those cannot clear it on their way past; a line
     that fails to decode still has its `type` read, so a turn we could not
     parse *does* clear it. This is what makes the incremental tail give the
     same answer a whole-file read would. If you touch `parseAgentLines`, the
     four near-miss sub-tests in `TestParseAgentLines_*` are the contract.
- **A parked `bg` session gets a NEW, near-empty transcript.** This is why `bg`
  cards used to read as blank rather than broken: parking a job mints a fresh
  `sessionId` whose `.jsonl` holds only the header lines (`ai-title`,
  `agent-name`, `mode`, `permission-mode`, a file-history snapshot) and **zero**
  assistant turns, so model/tokens/last-action honestly resolve to `—`. Some
  `bg` sessions have no transcript in `projects/` at all. The real work is in the
  delegated tree hanging off the session that *originated* the job — which is
  what `TreeLinked` exists to say out loud.
- **The job link outranks the PPID walk.** `jobId` ↔ `parkedJobId` is written by
  the harness into both session files; RFC 0003's PPID walk is aitop's own
  inference over live processes. When both resolve, the file-backed one wins and
  `Card.ParentSource` records which did (`ParentFromJobLink` / `ParentFromPPID`).
  There is still exactly one hierarchy — the job link writes the same
  `ParentPID` field. Ambiguity links nothing: a `jobId` claimed by more than one
  card, a self-parent, or an assignment that would close a cycle is dropped.
- **A symlinked `wf_<id>` belongs to another session, and is not traversed.**
  Parking a bg job symlinks the interactive session's real workflow dir into the
  bg session's subtree (verified: `2d502f86/.../wf_0ebd22be-c24` → `82787379`'s
  real dir, same id, same journal). `os.ReadDir` types entries by `lstat`, so
  the link has `IsDir() == false` and `readWorkflows`' `wf_*` filter drops it.
  That is deliberate on two counts: one workflow stays one workflow on the board
  (no dedup pass is needed anywhere, and the bg card gets its account through
  `TreeLinked`), and `safePathSegment` — which validates path SEGMENTS — cannot
  see past a symlink, so refusing to traverse is the only containment there is.
  For the same reason every file read here must be a REGULAR file from the
  listing: an `agent-<id>.meta.json` symlinked at `~/.claude/.credentials.json`
  would otherwise be slurped every tick.
- **Every display string is sanitized** (`sanitizeText`). Tool commands, agent
  descriptions and workflow meta literals are all agent-authored content that
  aitop draws into the terminal of whoever is watching; a real ESC byte in one
  of them can clear or spoof that screen. Control bytes are dropped at the
  adapter boundary. Paths are still DERIVED from the raw value, never the
  sanitized copy.
- **Aggregated tree burn is a separate quantity from the session's own.**
  `TokensIn/TokensOut` remain exclusively the session's own transcript;
  `TreeBurnIn/Out` are the delegated tree's summed BURN, in their own fields,
  and the two are never added together. It is burn and not summed
  `TokensIn/TokensOut` for a measured reason: on a real 29-turn agent the last
  usage block reported 1719 output tokens against a true summed 20766, and
  summing per-agent `TokensIn` would add N context windows of largely the same
  cached bytes. `TreeSource` says whose tree it is: `TreeOwn`, or
  `TreeLinked` (this session has none and is showing the tree of the session it
  is job-linked to — `TreeSessionID` names it, and the UI must attribute it,
  never pass it off as the card's own reading). Only the explicit job link lends
  a tree; a PPID-inferred parent does not.
- **The animated card border is a reading, not decoration.** It lights up only
  when at least one workflow agent on that card is `SubagentRunning`, i.e. only
  when a `journal.jsonl` said `started` with no `result` *and* the owning
  process is alive. `State == ""` and `done` do not light it, and non-workflow
  subagents never do — they have no journal that could authorize the claim. The
  frame counter is also frozen while the app is paused, because a paused app has
  stopped verifying that liveness.
- **A workflow's agent tokens are never summed onto its row.** Each agent's
  `TokensIn` is a *context* size (input + cache in/out of its latest turn), so
  adding N agents adds the same cached context N times; the sum corresponds to
  no real quantity and is not displayed (see `workflowRow`). Nor is `TokensOut`
  summable — it is only the LAST turn's output (measured: 1719 on an agent whose
  true summed output was 20766, off by 12×). The aggregate that IS shown is
  built from `BurnIn`/`BurnOut` instead, which are cumulative by construction,
  and the per-agent rows print both grandeurs under their own labels
  (`ctx↑` for the window, `burn↓` for the total) so the two can't be read as one.
