# RFC 0005 — Workflow activity, Layer 0 session fields, and a border that means something

- Status: ✅ Accepted — built and green on `feat/subagent-workflow-activity`, not
  merged, so not 🚚 yet.   <!-- 🌱 Draft · 🔎 In review · ✅ Accepted · 🚚 Shipped · ⚰️ Superseded -->
- Type: feature
- Author: [@grippado](https://github.com/grippado)

## 🪄 Summary

[RFC 0004](./0004-subagent-activity.md) described one layer — a session's Task
subagents, one file each. Implementing it uncovered two more layers that were
sitting in the same tree, unread, and one honest use for a visual channel aitop
wasn't using. This RFC covers all three: (1) **workflow activity** —
`subagents/workflows/wf_<id>/`, its `journal.jsonl` (which is what finally makes
`running` vs `done` a *reading* instead of a guess), and the workflow script's
own `export const meta`; (2) **Layer 0** — the eight fields the adapter was
parsing away from `sessions/<pid>.json`, including the `jobId` ↔ `parkedJobId`
pair, a file-backed lineage edge stronger than RFC 0003's PPID walk; and (3) a
**gradient border that animates only while a workflow agent is genuinely
running** — a reading rendered as motion, not decoration. Verified on Claude
Code `2.1.220`.

A second pass over the same tree then corrected four things the first one had
believed about the layout — that a session's subagents and its workflow scripts
share a project dir, that a journal entry without a `result` means the agent is
alive, that a `wf_<id>` directory belongs to the session it sits under, and that
per-agent `TokensIn`/`TokensOut` can be added up. All four are recorded in
[Data provenance](#-data-provenance) as findings rather than fixes, because each
changes what the files on disk are understood to *mean*.

A third pass added the fifth: **every transcript line is timestamped**, so an
agent's duration and a workflow's elapsed are readings, not gaps — verified
against Claude Code's own `/workflows` board, which showed the same `3m08s` and
`10m41s` aitop derives independently from the files. Its lesson is structural
rather than local: a *tailing* reader sees the head of a file at most once, so
any field derived from the first line must be captured and carried, the way the
burn sums already were.

## 🤔 Motivation

The bug that started it: a `[bg]` card that was completely blank. Title, model,
tokens, last action — all `—`. Honest, and useless.

It was not a parser bug. Parking a job mints a **new** `sessionId`, and the new
transcript is born nearly empty: on this machine
`projects/<cwd>/9c66d3d9-….jsonl` was 830 bytes and 5 lines (`ai-title`,
`agent-name`, `mode`, `permission-mode`, a file-history snapshot) with **zero**
assistant turns. Another `bg` had no transcript in `projects/` at all. So
`usageFor()` correctly found nothing. Meanwhile the same board had a `bg`
workflow with **15 agents** burning real tokens, and aitop showed a blank
rectangle.

Three facts frame the design, all verified on-disk:

1. **The work is in a tree the adapter already had a path to.** Under
   `projects/<encoded-cwd>/<sessionId>/subagents/workflows/wf_<id>/` sit the
   workflow's agents, and next to them a `journal.jsonl`. Real data from this
   machine: `wf_1707945e-a7a` (`vozes-f2-posts`, 15 agents),
   `wf_0ebd22be-c24` (10 agents).

2. **The session file is richer than the struct that reads it.** `sessionFile`
   read `pid/sessionId/cwd/status/kind/updatedAt` and dropped `name`,
   `nameSource`, `jobId`, `parkedJobId`, `agent`, `entrypoint`, `version`,
   `startedAt`. `name` is the killer: the harness names a session **even when
   its transcript is empty**, which is exactly the blank-card case. The card was
   mute because aitop threw the label away, not because there wasn't one.

3. **The harness writes the lineage down.** The parked interactive session has
   `parkedJobId:"9c66d3d9"`; the background session it parked has
   `jobId:"9c66d3d9"`. That is an explicit, file-backed edge — the same edge RFC
   0003 infers by walking PPIDs over live processes. When a tool states a fact
   about itself in a file, aitop should prefer it over aitop's own inference.

## 🕵️ Data provenance

Every `—` here is a promise. The three runtime-only rows at the bottom are the
most important ones in the table: they are things the CLI's own `/workflows`
panel displays, that aitop deliberately does **not**, because they exist only in
that process's memory.

### Layer 0 — `sessions/<pid>.json`, verbatim passthrough

| domain field | available? | source on disk | notes |
|---|---|---|---|
| `SessionInfo.Name` | ✅ | `name` | The harness's own label; present even with an empty transcript. **Never copied into `Title`.** |
| `SessionInfo.NameSource` | ✅ | `nameSource` | `"derived"` means the harness made it up from context, not that a human chose it. Exposed raw so the UI can weight it below a real `ai-title`. |
| `SessionInfo.JobID` / `ParkedJobID` | ✅ | `jobId` / `parkedJobId` | The two halves of the lineage edge. Either can be absent; absence links nothing. |
| `SessionInfo.AgentType` | ✅ | `agent` | e.g. `"claude"` on a `bg` spawned by `/agents`. |
| `SessionInfo.Entrypoint` | ✅ | `entrypoint` | e.g. `"cli"`. |
| `SessionInfo.Version` | ✅ | `version` | e.g. `"2.1.220"` — the harness's claim about itself, not aitop's detection. |
| `SessionInfo.StartedAt` | ✅ | `startedAt` (epoch ms) | Through the existing `msToTime`; `0`/absent → zero `time.Time`, never "now". |
| `procStart`, `peerProtocol`, `statusUpdatedAt` | — | present, unread | Read nothing you can't display honestly. Left on disk rather than half-surfaced. |

### Layer 2 — workflows

| domain field | available? | source on disk | notes |
|---|---|---|---|
| `WorkflowInfo.ID` | ✅ | the `wf_<id>` **directory name** | The one field that always exists; a workflow with nothing else readable still appears, with `—` for its label. |
| `WorkflowInfo.Name` | ✅ / — | `workflows/scripts/<name>-wf_<id>.js` — filename, overridden by `meta.name` | **No JS is executed, ever** — a tolerant textual scan of the `export const meta` literal. The script is **not necessarily under the session's own project dir** (finding 1 below); when no candidate holds it → `—`, never a name synthesized from the id. |
| `WorkflowInfo.Description` | ✅ / — | `meta.description` in the same literal | `—` when the script is missing or the literal doesn't parse. |
| `WorkflowInfo.Phases` | ✅ / — | `meta.phases[].title`, in declaration order | The **declared** phase titles. See the runtime-only rows for what this is *not*. |
| `WorkflowInfo.Agents` | ✅ | one per `agent-<id>.jsonl` in the `wf_<id>` dir | |
| `WorkflowInfo.AgentsRead` | ✅ | whether the dir was actually listed | Separates "0 agents" (a reading) from "nobody counted" (`—`). Without it, a permissions error would render as an empty workflow. |
| `SubagentInfo.State` | ✅ / — | **two** records: `journal.jsonl` (`{"type":"started"\|"result","agentId":…}`) and the harness's interruption turn at the end of the agent's own transcript | Reconciled in one place (`wfAgentState`), in this order: `result` → `done`; interruption turn → `interrupted`; `started` + **dead owner** → `""`; else the journal's word, or `""`. Journal records are last-write-wins **in both directions**, so a restarted agent returns to `running` instead of being stuck `done`. See finding 2 — `started` with no `result` is *not*, by itself, evidence of life. |
| `SubagentInfo.Type` / `Title` | ✅ / — | `agent-<id>.meta.json` → `agentType` / `description` | The sidecar, never the parent transcript (see RFC 0004's correction). Read only when the directory listing typed it as a **regular** file. |
| `SubagentInfo.Model` / `Effort` / `TokensIn` / `TokensOut` / `LastAction` / `CWD` / `Branch` | ✅ | the agent's own `agent-<id>.jsonl` | Same line shape, same parser as a session transcript. `TokensIn` is a context **size** and `TokensOut` is the **last** turn's output — neither is a total, and neither may be summed (finding 4). |
| `SubagentInfo.BurnIn` / `BurnOut` / `BurnRead` | ✅ | `message.usage.input_tokens` / `output_tokens`, **summed over every** block of that transcript | The only additive figures in this table, and therefore the only ones the tree aggregate is built from. `BurnRead=false` says the sum is a floor (the file was first seen past the 4 MiB tail cap, or a line blew the scan limit) and must render `≥`, never as the total. `BurnRead=true` with zeros is a real reading: an agent that has produced no turns. |
| `SubagentInfo.StartedAt` / `LastActiveAt` / `DurationRead` | ✅ | the `timestamp` (RFC 3339) on the **first** and the **last** line of `agent-<id>.jsonl` | Two instants, not a duration — see finding 5. `StartedAt.IsZero()` is the honest empty: a transcript with a single stamped line spans `0s`, which is a *reading*, so seconds have no free "unknown" value. `DurationRead=false` makes the span a floor (`≥`), same posture as `BurnRead`. `LastActiveAt` is the last line **written**, not an end: for a `running` agent it is "so far", and the UI must not present it as a closed total. |
| `WorkflowInfo.StartedAt` / `LastActiveAt` / `DurationRead` | ✅ | `min`/`max` over its agents' spans (`wfSpan`) | The workflow's elapsed. Aggregated as extremes, never as a sum — agents overlap, so summed durations name no quantity. `DurationRead` is **strict**: one agent without a span, or with a floor, makes the whole aggregate a floor, because a missing agent can only pull the extremes inward. |

### Second pass — four provenance findings

The first implementation of the tables above was honest and, in four places,
**blind**: it read what it knew was there and reported `—` for the rest. A
second pass against real disk (same machine, Claude Code `2.1.220`) found that
three of those `—`s had a source after all, and that one number that *was*
being computed named nothing real. These are provenance discoveries, not
bugfixes: each one changes what the layout on disk is understood to mean.

**1. A session's `subagents/` and its `workflows/scripts/` can live under
DIFFERENT encoded cwds.** Both are keyed by the same `sessionId`, so the
adapter assumed both hung off the same `projects/<encoded-cwd>/` — they don't.
`subagents/` follows the cwd the session was **launched** in; `workflows/scripts/`
follows the cwd that was **current when the workflow was dispatched**, and the
Bash tool keeps cwd between calls, so a session that `cd`s during its life
splits the two. Verified for one session id: its subagent tree under
`projects/-Users-grippado/`, its workflow script under
`projects/-Users-grippado-www-personal-aitop/`. Consequence before the fix:
`readWorkflows` looked only under the session-file cwd, found no `.js`, and the
workflow rendered with an empty name, description and phase list — honest, and
blind. The source that resolves it without a scan is the session's **own
transcript**: every line carries a `cwd`, so the candidate set is
`{encoded(session-file cwd)} ∪ {encoded(cwd) observed in the transcript}`,
newest-first and capped (`maxSessionCWDs = 8`). That set is derived from data
already being read, is a handful of values, and is not a listing of `projects/`
— invariant intact. Rejected as the primary source: the `"Script file: <path>"`
line inside the parent's `Workflow` `tool_result`. It is harness UI text with no
contract, and it only exists for workflows dispatched in the background.
(The **agents'** cwds were also rejected, on measurement: of 11 agents in that
workflow, 10 reported `/Users/grippado` and only one the right path. It would
have worked there by luck.)

**2. `journal.jsonl` has no terminal marker, so `started` with no `result` is
not evidence of life.** Verified on `wf_0ebd22be-c24`, a workflow that had
already finished: 11 `started` records against 10 `result`s — one agent simply
never got its closing line. The rule "started and not resulted → running" was
therefore asserting a live process, forever, for a dead one, and the animated
border (§ "The border is a reading") was pulsing on that assertion. The
interruption **is** written down, just not in the journal: the harness appends a
final turn to the interrupted agent's own transcript, verbatim
`{"type":"user","message":{"content":[{"type":"text","text":"[Request interrupted by user]"}]}}`.
That is a record, not a heuristic, so it earns a real state
(`SubagentInterrupted`) rather than a degradation to `""` — `""` is reserved for
genuine silence, and spending it on a case disk actually answers erodes what it
means. Two traps, both paid for: the phrase is *content*, so it is matched
strictly (line `type` **and** exactly one text block **and** exact string
equality — never `strings.Contains`, or an agent quoting the sentence would be
marked interrupted); and it is a **last-turn** property, so records that are not
conversation turns (attachments, and `user` lines whose `content` is a bare
string rather than a block array) must not clear the flag on their way past.

**3. The same workflow exists under two session ids, because one of them is a
symlink.** Parking a background job leaves
`<bgSessionId>/subagents/workflows/wf_<id>` as a **symlink** to the interactive
session's real directory (verified: same id, same 21-line journal, both ends
present). Read naively, one workflow, its agents and its burn would be counted
on two cards — the bg card and the parked interactive one, which are precisely
the pair the `jobId` ↔ `parkedJobId` edge already joins. The resolution is
containment rather than deduplication: `os.ReadDir` types entries with `lstat`,
so the link reports `IsDir() == false` and the `wf_*` filter drops it. That is
now **intentional and tested**, where before it was accidental. It gives the
right answer to two different questions at once — *identity* (a session reports
the workflows whose bytes it owns, so one workflow is one row on the board) and
*containment* (`safePathSegment` validates path **segments** and cannot see past
a symlink, so refusing to traverse one is the only containment there is). The bg
card is not left silent by this: it gets the account through `TreeLinked`, named
and attributed. The same reasoning applies file-wise — every read here must be a
**regular** file from the listing, or an `agent-<id>.meta.json` symlinked at
`.credentials.json` would be slurped every tick.

**4. Only burn may be summed across agents; a context window may not.** The
first pass computed a tree aggregate from `TokensIn`/`TokensOut` and then, quite
correctly, refused to display it — but the deleted display was the symptom, not
the cause. `TokensIn` is `input + cache_creation + cache_read` of the latest
block, i.e. the *size of a context window*, dominated by cached bytes re-read
every turn; adding N agents adds N windows of largely the same bytes and names
no quantity anyone paid for. `TokensOut` is worse for a different reason: it is
only the **last** block's output — measured on a real 29-turn agent, 1719
against a true summed 20766, off by 12×. The additive quantity was always in the
file and simply wasn't being extracted: raw `input_tokens` / `output_tokens`
accumulated over *every* usage block. Those became `BurnIn`/`BurnOut`, and the
aggregate is now `TreeBurnIn`/`TreeBurnOut` — so "don't sum context windows" is
enforced by the shape of the data rather than by a caveat in a label.

### Third pass — finding 5: time was on disk all along, and the tail nearly ate it

**Every line of `agent-<id>.jsonl` carries a `timestamp`.** Not the sidecar, not
the journal — the transcript itself, on every record, RFC 3339
(`"2026-07-25T16:23:32.123Z"`). Last minus first is the agent's elapsed time, and
`min`/`max` across a workflow's agents is the workflow's. This was read as `—`
for two rounds purely because nobody looked at the field.

It was **verified against the harness's own board**, which is the only check
worth making here: Claude Code's `/workflows` panel showed `3m08s` for one agent
of `wf_76eee709-00f` and `10m41s` in its header, and aitop's independent read of
the same files produced `3m08s` and `10m41s`. Four agents cross-checked in that
run (`3m08s`, `2m50s`, `2m43s`, and a fourth), file arithmetic matching aitop
exactly in all four. The fourth is worth keeping in the record: the reference
figure for it was `3m26s` and aitop said `5m35s`, because the reference had been
read while that agent was **still running**. That is not a discrepancy, it is the
demonstration of the caveat — for a live agent this quantity is "elapsed so far",
and the same workflow grew from 9 agents / `10m41s` to 13 agents / `25m43s`
between the two observations.

**The structural lesson, which is the reason this finding is written up rather
than just shipped: a tailing reader gets exactly one look at the head of a
file.** The tracker reads from a byte cursor, and the *first* sighting of a
previously-unseen file is capped at 4 MiB **from the tail**. So the opening
timestamp — the whole basis of the span — is visible on at most one pass, and on
a large file may never be visible at all. A field derived from the first line
therefore cannot be recomputed per tick the way every last-writer-wins field can;
it has to be **carried**, exactly like `burnIn`/`burnOut` are carried. Hence
`agentReading.firstTS` is FIRST-WINS and lives in the tracker's per-file state,
and `tsUnread` is `burnUnread`'s twin: when the head was skipped (tail cap, or a
line too long for the scanner), the span is published as a floor and rendered
`≥`, never as a total. The precedent was already in the codebase — the mistake
would have been to invent a second discipline for the same hazard.

Three ways this reading is refused rather than fudged, all under test:

1. **No stamp at all** → both instants zero, `DurationRead=false`, renders `—`.
   Note why the pair of instants exists instead of a plain `Duration`: `0s` is a
   *real reading* (a transcript with one stamped line), so seconds have no honest
   empty value, and `time.Time.IsZero()` supplies one structurally.
2. **`lastTS` before `firstTS`** — a clock that jumped, or interleaved writes.
   No span at all. Not a negative, and not a silent swap, which would be
   inventing an ordering the file did not state.
3. **An implausible span.** `parseLineTimestamp` accepts any well-formed RFC
   3339, so a broken container clock can stamp 1970 or 2099 — and `time.Time.Sub`
   **saturates** on overflow instead of going negative, so guard 2 never sees it
   and `2562047h47m` would ship as a clean reading. `plausibleSpan`
   (`maxPlausibleSpan`, one year) refuses it. `wfSpan` re-checks the aggregate,
   because per-agent bounds do not imply it: two one-minute agents a decade apart
   aggregate to a decade. Because `firstTS` is first-wins and persisted, one
   poisoned head would otherwise follow that agent for the life of the process.

Cost: **zero new I/O**. The stamp comes out of the same `json.Unmarshal` that
already ran per line. Measured on the real tree, first pass `243 ms` / stable
pass `2.5 ms`, and 38 finished agents reported byte-identical durations across
two consecutive ticks of the same adapter — which is the incremental-tail
property being asserted, not assumed.

### Runtime-only — the rows that stay `—` on purpose

| thing | available? | why not |
|---|---|---|
| per-agent workflow label (`impl:api`, `impl:client`) | — | Exists only in the running CLI's memory, and this was **checked, not assumed**: every `agent-<id>.meta.json` of the two most recent workflow runs on this machine — including one still in flight — contains exactly `{"agentType":"workflow-subagent","spawnDepth":1}`. No label, no phase, nothing else. `journal.key` is a hash of (prompt, opts): **not reversible**. The honest substitute is `agentType` + model, which are real. |
| phase progress (`Implementar 2/4`) | — | Nothing on disk records which phase is current, and numbering requires the agent → phase mapping below. Listing the declared phase *titles* is a reading; numbering progress over them is not. |
| agent → phase mapping | — | Would require the above. **Never guessed** — a wrong mapping is worse than no mapping, because it looks like knowledge. |
| a label taken from the agent's first prompt line | — | *Tried and discarded* (see Alternatives). In the measured workflow all 9 agents open with the **same** shared preamble line, so the board would have printed 9 identical rows and called them labels. |
| per-subagent cost ($) | — | No per-agent cost source; billing is session/tool-wide. |
| a generic `agentType` printed as if it were a label | — | `agentType` is only informative when the workflow dispatched a **named** agent (`pr-reviewer-backend`, `pr-reviewer-frontend`, `Explore` were all observed). When it isn't, the sidecar says `workflow-subagent` for every agent in the run, and nine identical words down a card carry no information — so that one value is dropped from the row and the agent renders as `◇` plus the fields that do differ. Dropped ≠ unknown: an **empty** `agentType` still renders `—`. |
| tree tokens summed as `TokensIn`/`TokensOut` | — | *Computable, deliberately never shown.* `TokensIn` is a **context size** (input + cache read/write of the latest turn), so summing N agents adds the same cached context N times; `TokensOut` is only the **last turn's** output (measured: 1719 against a true 20766). Neither sum names a real quantity. What IS aggregated is `BurnIn/BurnOut` — the per-agent sums over every usage block, which are additive because each token is produced once. |

### Aggregation, and the line it must not cross

`Card.TokensIn/TokensOut` stay **exclusively** the session's own transcript.
The delegated tree goes into separate fields — `TreeBurnIn/TreeBurnOut`,
`TreeAgents`, `HasTreeBurn`, `TreeBurnPartial` — and the two are never added.
`TreeSource` says whose tree it is:

| value | meaning |
|---|---|
| `TreeOwn` | the tree hangs under this session (`TreeSessionID == SessionID`). |
| `TreeLinked` | this session has no tree; it is showing the tree of the session it is **job-linked** to. `TreeSessionID` names that session, and the UI must attribute it ("tree of \<session\>"), never pass it off as this card's own reading. |
| `""` | no tree. |

Only the explicit job link lends a tree. A PPID-inferred parent does **not** —
inference is good enough to draw an edge, not good enough to lend a reading.

A borrowed reading is the owner's **whole** tree. Nothing on disk splits a tree
by job, so the narrower "this job's share" figure is never claimed — which is
why `TreeSessionID` is named in the sub-row *and* in the card's token gutter,
since GRID draws no sub-rows and an unattributed six-figure number in a card's
token column is another session's work presented as this one's.

### What is still a limitation, after this round

Written down so the next pass doesn't mistake a known gap for an unexplored one.

- **A workflow whose script is under none of the observed cwds stays
  unlabelled.** The candidate list is capped at `maxSessionCWDs`, and a session
  that visited more directories than that before dispatching can push the right
  one off the end. It degrades to `—`, and the cap is the deliberate trade: a
  bounded miss instead of an unbounded probe.
- **`interrupted` is only readable for an agent whose transcript carries the
  harness's turn.** An agent killed by something other than a user interrupt
  (SIGKILL of the whole workflow, a machine reboot) leaves `started` with no
  `result` and no marker; that case still degrades to `""` via the liveness
  gate, i.e. "we can no longer tell", never `done`.
- **The liveness gate rests on a PID.** A recycled PID can make a dead
  workflow's `running` rest on a coincidence. Matching `StartedAt` against the
  process start time would close it; it isn't done.
- **`--once --json` is a per-session snapshot, not a board.** It serializes what
  each adapter reported for each session. Cross-card reconciliation (the
  `TreeLinked` attribution, the lineage edges) is a presentation-layer join and
  does not appear there. Since the symlinked `wf_*` dir is dropped at the reader
  (finding 3), the JSON does *not* double-report a workflow — but it also will
  not tell a consumer that the bg session's real work hangs off its twin.
- **`BurnIn`/`BurnOut` can be a floor.** An agent transcript first seen past the
  4 MiB tail cap yields `BurnRead=false`, and every aggregate built on it is a
  lower bound (`TreeBurnPartial`, rendered `≥`). A full sum would mean re-reading
  arbitrarily large files inside a 500 ms tick.
- **A running agent's duration is elapsed-so-far, not a total.** `LastActiveAt`
  is the last line *written*. Nothing on disk marks an agent as finished, so the
  figure keeps growing while the agent works, and the only thing qualifying it is
  the state badge next to it. Where there is no badge to qualify it — a plain
  Task subagent, which has no journal and therefore never has a `State` — the
  duration is printed as a floor (`≥`) instead.
- **The span trusts the writer's clock.** `plausibleSpan` bounds the result at
  one year, which catches a stamp from 1970 or 2099; it does not catch a clock
  that drifted by minutes. There is no second time source on disk to reconcile
  against, so a plausible-but-skewed span is indistinguishable from a true one.
- **One machine, one version.** Everything above is `2.1.220` on one host. The
  split-project-dir behaviour in particular depends on the harness's cwd
  bookkeeping, which is exactly the kind of thing that changes silently.

## 🗄️ Storage & mechanism

Plain files, through the package `Reader`. No new I/O primitive, no SQLite, no
subprocess.

**The cost gate.** Every one of these paths is per-session, per-tick, inside the
collector's 500 ms per-adapter budget, and the overwhelming majority of sessions
have no tree at all. So `activityFor` opens with exactly **one** `Stat` on
`projects/<encoded-cwd>/<sessionId>/` — a directory that only exists when there
*is* a tree (an ordinary session is just the sibling `<sessionId>.jsonl` file).
Fails → `nil, nil`, with zero `ReadDir`. Test:
`TestSessions_MissingActivityTreeCostsOneStat`.

**Tailing.** `activity.go`'s `activityTracker` gives every `agent-<id>.jsonl`
and `journal.jsonl` the same byte-offset cursor `transcript.go` already gave the
session transcript, so a tick parses only what was appended. The first sighting
of a file is capped at 4 MiB and otherwise read from the tail — every derived
field is last-writer-wins, so the head of a huge file cannot change the answer,
but reading 200 MB to learn the last turn's model can wedge a tick. Measured on
this machine's real tree: first pass **101 ms**, subsequent passes **2-3 ms**.
Before tailing, the 101 ms was the cost of *every* pass.

Workflow scripts are read through `readCapped` at 1 MiB, which **refuses**
rather than truncates: a truncated `meta` literal could parse into a
plausible-but-wrong name. Their parse is cached per (size, modtime), so a
labelled workflow costs a `Stat` per tick and not a re-read.

**The widened script lookup is bounded in both directions.** Finding 1's
candidate list only comes into play when the session's own project dir left a
workflow unlabelled, so a session that never changed directory pays nothing new,
and the session transcript's cwds are only folded (through the same
`activityTracker` cursor as the agents and journals, as a fourth tracked-file
kind) when the widening actually runs. Each candidate dir costs at most one
`ReadDir` per pass; a directory that produced a script is remembered, so the
sweep never runs again for that session; and a sweep that finds **nothing**
records the workflow-id set it failed to place, because unlabelable workflows do
exist on real disk and `remaining == 0` is an absorbing condition that would
otherwise re-sweep on every tick forever. The sweep memory is keyed on the
*post*-sweep unlabelled set — keying it on the pre-sweep set makes it alternate.
`ctx` is honoured between candidates.

Two reads were tightened by finding 3: every file opened in these trees must
have been typed as a **regular** file by the listing that named it (a
name-derived path is only read if the `ReadDir` vouched for it), and every
display string crosses `sanitizeText` at the adapter boundary. Tool commands,
agent descriptions and workflow `meta` literals are all agent-authored content
drawn into the terminal of whoever is watching; one ESC byte in one of them can
clear or spoof that screen. Control bytes are dropped there — and paths continue
to be derived from the **raw** value, never the sanitized copy, since a cwd that
needs sanitizing is one `safePathSegment` refuses anyway.

**Lineage.** `applyJobLineage` writes the **same** `ParentPID` field RFC 0003
writes — there is one hierarchy, not two — and records which source won in
`ParentSource` (`ParentFromJobLink` / `ParentFromPPID`). The job link wins when
both resolve. Nothing is linked when anything is ambiguous: a `jobId` claimed by
more than one card links nothing, a card is never its own parent, and an
assignment that would close a cycle is dropped (`wouldCycle`, over the forest
already seeded with the PPID parents). `NestByParent` is unchanged.

## 🔐 Credential surface

**None new**, and now CI-enforced rather than structural-by-convention.

The subtle risk this RFC introduced is that **both halves** of every constructed
path — `sessionId` and `cwd` — are read off disk from `sessions/<pid>.json`, and
`filepath.Join` *normalizes* `..`. A `sessionId` of `"../../.."` would have
walked the activity readers out of `projects/` and up to the config root, where
`.credentials.json` lives. `sessionSubtree` (`activity.go`) is the single choke
point: the encoded cwd and the session id must each be one ordinary path
segment, or **no path is built at all** — refused, not sanitized into shape. The
same check was retrofitted onto `transcriptTracker.resolvePath`, which had the
identical hole and predates this work.

Guards: `TestSessions_HostileSessionFileNeverEscapesProjects` (functional — feeds
a hostile session file and asserts every path a tick opens stays under
`projects/` and never names `.credentials.json`), plus
`TestNoDirectoryWalkOverClaudeHome` / `TestOnlyRunnerTouchesTheFilesystem`
mirroring `codex/allowlist_test.go`. No `Walk`, no `Glob`; every listing is a
`ReadDir` of one id-derived directory.

**The second pass found the hole that choke point structurally cannot close: a
symlink.** `safePathSegment` validates path **segments**, and a symlink is a
perfectly ordinary segment that resolves anywhere on the filesystem — including
out of `projects/` entirely. Since the harness genuinely does plant symlinked
`wf_*` dirs (finding 3), this is not hypothetical. The containment is therefore
*non-traversal*, enforced at the listing: a `wf_*` entry is only descended into
when `IsDir()` is true (`lstat`, so a link is false), and a file is only opened
when the listing typed it `Type().IsRegular()`. Both are pinned by tests, one of
which asserts a symlinked `agent-<id>.meta.json` is never `ReadFile`d — the shape
that would otherwise turn a name-derived read into a credential read. The
widened script lookup adds no new exposure here: it reads `workflows/scripts/*.js`
from a listing, never a `wf_*` directory.

## 🧭 Alternatives considered

- **Derive `running` from file `mtime`.** Rejected — this is the alternative the
  whole RFC exists to avoid. A freshly-written file proves a write happened, not
  that a process is alive; a slow agent looks dead and a killed one looks alive.
  The journal states it outright.
- **Let a missing journal mean `done`.** Rejected: an agent with no journal has
  no source, and `done` is as much an invention as `running`. It stays `""`, and
  the UI renders neither badge.
- **Execute the workflow script to get `meta`.** Absolutely not — running code
  found on disk, inside a read-only monitor. A tolerant textual scan gets `name`,
  `description` and the phase titles; anything it can't understand degrades to
  `—`.
- **Reverse `journal.key` into a phase label.** Impossible: it's a hash of
  (prompt, opts). Listed here because it is the thing a future contributor will
  most want to try.
- **Map agents onto phases by order or by `spawnDepth`.** Rejected: it would
  produce a confident, wrong "Implementar 2/4". The declared phase list is shown
  as a list, unmapped.
- **Use the first line of the agent's prompt as its label.** Tried on real data
  and discarded there: in the measured 9-agent workflow every agent opens with
  the *same* shared preamble, so the card would have shown nine identical rows —
  a label that distinguishes nothing, occupying the space where the reader
  expects one that does. Worse than `—`, which at least says so.
- **Store the agent's duration as a `time.Duration` (or seconds).** Rejected on
  the honesty invariant: `0` is a legitimate reading there (a transcript with one
  stamped line), so the type would have no value left to mean "not read", and the
  UI could not tell a real zero from silence. Two `time.Time`s give `IsZero()`
  for free, aggregate correctly as `min`/`max`, and round-trip through
  `encoding/json` as RFC 3339 — so `domain` stays JSON-pure (invariant 6).
- **Recompute the opening timestamp on each tick.** Not possible, and the trap
  worth naming: after the first pass the tailing reader only ever sees appended
  bytes, and on a file first seen past the 4 MiB cap it never saw the head at
  all. The stamp is captured once and carried in the tracker (finding 5).
- **Sum the agents' durations for the workflow's elapsed.** Rejected: workflow
  agents overlap by design, so the sum exceeds wall-clock and corresponds to
  nothing. The elapsed is `min(start)`→`max(last)`.
- **Replace the PPID walk with the job link.** Rejected: the job link only
  exists for parked background jobs. PPID still covers detached `claude -p`
  runs. Both feed the same field; `ParentSource` records which spoke.
- **Find the workflow script by scanning `projects/`.** Rejected, and it is the
  shape invariant 3 exists against: a `ReadDir` plus a `Stat` per project dir,
  per session, per tick. The transcript's own cwds give a bounded candidate list
  derived from data already read.
- **Take the script path from the `"Script file: <path>"` line in the parent's
  `Workflow` tool_result.** Rejected as a primary source: harness UI text with
  no contract, present only for background dispatches. Fine as corroboration,
  never as the only source.
- **Dedup the doubled workflow in the presentation layer.** Rejected once the
  reader was measured: the symlinked `wf_*` dir never reaches presentation
  (finding 3), so a dedup pass there would be dead code whose existence asserts
  the opposite of what the reader does. Worse, it would have been *cross-card*
  state in a layer that should be able to render one card at a time. The guard
  belongs where the bytes are read.
- **Let a `started`-without-`result` agent stay `running` because the journal
  is the authority.** Rejected: the journal has no terminal marker at all
  (finding 2), so "no `result`" is silence, not a statement. Silence cannot
  license a present-tense claim, least of all one wired to an animation.
- **Collapse `interrupted` onto `""`.** Rejected: `""` means "no source said
  either way", and here a source said exactly what happened. Overloading `""`
  with resolved cases costs the value its meaning.
- **Add tree tokens into the card's own token counters.** Rejected — it is the
  single most tempting fabrication in this whole feature. Separate fields,
  never summed, always attributed.
- **A fixed, taller card so sub-rows always fit.** Rejected: most cards delegate
  nothing, so it would spend the terminal's scarcest resource (height) on blank
  space and *still* overflow on an 8-agent fan-out. Card height is variable and
  computed by `cards.CardHeightOf`, which counts the rows from the same function
  the renderer uses.
- **Animate the border on any activity, or on selection.** Rejected: motion is a
  claim. It fires only on `SubagentRunning`, and selection (true for exactly one
  card, and driven by the user) outranks liveness (true for many) for the
  border's look.

## 🎨 The border is a reading

aitop had an unused visual channel — the card border — and animating it "because
it looks alive" would have been the project's own thesis violated in the most
visible possible place. So the rule is narrow and stated in code:

- It lights up **only** when at least one workflow agent on that card has
  `State == SubagentRunning`. `""` and `done` do not light it. Non-workflow
  subagents never light it: they have no journal that could authorize the claim.
- The frame counter lives in the UI model and advances on `tickMsg` only, so
  **nothing is animated while the app is paused** — a paused aitop has stopped
  verifying that liveness, and continuing to animate would keep asserting it.
- No clock is read during render: `rampIndex(p, perim, rampLen, frame)` is pure,
  so the animation is deterministic and testable without parsing ANSI escapes.
- Geometry is *proved*, not assumed: the gradient path renders the same inner
  box with the same padding and borrows its glyphs from
  `lipgloss.RoundedBorder()`, and a test compares both paths line by line
  (`TestGradientBorder_MatchesTheSolidBorderGeometry`). A liveness signal that
  resizes the card would be a worse bug than no signal.
- Two ramps (24-step truecolor, 6-entry 256-color ping-pong) chosen via
  `lipgloss.ColorProfile()`, because handing a 24-step hex ramp to a 256-color
  terminal quantizes it to ~2 indices and the signal disappears. Both are
  cyclic — a wrap step larger than the internal steps would show a seam once per
  lap.

## ❓ Open questions

These are genuinely open, not rhetorical.

- **Does the layout hold across Claude Code versions?** Everything here is
  verified on `2.1.220` and on one machine. `2.1.x` already moved subagents out
  of the parent transcript once (the correction in RFC 0004). The failure mode is
  graceful — a renamed directory yields no activity, which renders `—` — but a
  version matrix from `aitop-pattern-scout` would turn "graceful" into "known".
  Finding 1 raised the stakes: the failure there was not a renamed directory but
  a *correct* directory in an unexpected place, which reads as "this workflow
  has no script" rather than as "aitop looked in the wrong project dir". A
  layout assumption that degrades to a plausible `—` is harder to notice than
  one that degrades to nothing at all.
- **Is `TreeLinked` inheritance one hop or transitive?** Today a session inherits
  the tree of the session it is job-linked to, exactly one hop, and only from a
  `TreeOwn` parent. If job chains nest in practice, does the reading propagate,
  and does it stay attributable when it does? Unknown — no chained example was
  observed.
- **~~What should the UI do with the tree aggregate?~~ Answered.** It renders
  the tree's summed BURN (`treeBurn`), labelled `Σ burn`, in the gutter and in a
  full-width sub-row — with `TreeSessionID` named in BOTH, because GRID draws no
  sub-rows and an unattributed six-figure number in a card's token column is
  another session's work presented as this one's. A borrowed reading is the
  owner's WHOLE tree; nothing on disk splits it by job, so that narrower figure
  is never claimed.
- **Orphan journals on a restarted machine.** The liveness gate compares against
  a live PID. A PID can be recycled by an unrelated process; a `running` claim
  would then rest on a coincidence. Narrow, but real. Matching `StartedAt`
  against the process start time would close it.
- **Does `spawnDepth > 1` happen, and should nesting show it?** The sidecar
  carries it; the current UI ignores it and renders one flat level of agents per
  workflow. No deeper tree was observed to design against.
- **Should a `bg` card with a `TitleFromSessionName` title be visually weaker?**
  `NameSource == "derived"` means the harness made the label up. The renderer
  currently has both facts (`TitleSource`, `NameSource`) and treats a
  session-name title more weakly than an `ai-title`, but "how much weaker" is
  unvalidated taste.

## 🚚 Rollout

Built in this order; each step was green before the next started.

1. **Layer 0** — the eight session-file fields plus `SubagentInfo` /
   `WorkflowInfo` in `domain` (JSON-pure, invariant 6), verbatim passthrough,
   nothing renamed. Anchor: `TestSessions_PopulatesLayerZeroFieldsVerbatim`.
2. **Readers** — `subagents.go` (Layer 1), `workflows.go` (Layer 2),
   `activity.go` (the shared path-safety choke point and the tail cursor).
3. **Wiring** — `activityFor` behind the one-`Stat` gate; `applyJobLineage` and
   the `Tree*` fields on `Card`, with the "never summed" rule under test
   (`TestBuildCards_TreeTokensAreNeverSummedIntoOwnTokens`,
   `TestBuildCards_ParkedBgCardBorrowsTheOwnersTreeExactlyOnce`,
   `TestBuildCards_JobLinkOverridesPPIDWalk`,
   `TestBuildCards_AmbiguousJobLinkLinksNothing`,
   `TestBuildCards_MutualJobLinksDoNotCycle`).
4. **UI sub-rows** — variable card height via `cards.CardHeightOf`, the scroll
   offset rewritten to sum real heights, the grid `◇N ⧉N` badge, and the
   density/overflow rules. Anchor: `TestRenderCard_HeightMatchesCardHeightOf`.
5. **The border** — theme ramps + `animatedBorderRamp`, with the geometry proof.
6. **`aitop-security-auditor` gate** — six 🟡 findings, all confirmed against
   the real code, all fixed: the unbounded per-tick read, the path-traversal
   surface, a `projects/` scan fallback (removed), journal first-write-wins
   (now symmetric), orphan-journal liveness (now PID-gated), and the summed
   workflow tokens (now not displayed).
7. **Docs** — this RFC, RFC 0004's resolutions, the `ADAPTER.md` correction and
   field table, the README card description.
8. **Verify** — `gofmt -l`, `go build ./...`, `go vet ./...`,
   `CGO_ENABLED=1 go test -race ./...`, `CGO_ENABLED=0 go test ./...`, plus
   `--once --json` against real state and `--once --demo`.
9. **Second pass** — the four provenance findings above, each proved against
   real disk before and after: the widened script lookup with its cache and its
   sweep memory; `SubagentInterrupted` in `domain`, reconciled by `wfAgentState`
   and rendered as its own `⊘` chip that does **not** light the border; the
   `IsDir()` / `IsRegular()` containment turned from accidental into tested,
   with the presentation-layer dedup deleted; and `BurnIn`/`BurnOut`/`BurnRead`
   replacing the summed context windows all the way up to `TreeBurnIn/Out`.
   Then `sanitizeText` at the adapter boundary, and this documentation pass.
10. **Third pass — time** (finding 5). `StartedAt`/`LastActiveAt`/`DurationRead`
    on both `SubagentInfo` and `WorkflowInfo`, with `firstTS` carried in the
    tracker and `tsUnread` mirroring `burnUnread`; `plausibleSpan` at the reader
    and `maxRenderableSpan` again at the renderer (the UI cannot import a source
    package, and the second bound has to hold for a v2 external plugin's reading
    too). Rendered per agent and per workflow, alongside the workflow's
    `description` and declared phase titles, which had been parsed since the
    second pass and never drawn. The card's agent budget went 4 → 8 inline, and
    the **selected** card expands every workflow and every agent with no `+N
    more` at all — which made the selected card taller than the viewport and
    exposed a real defect: `j`/`k` move the *selection*, so the tail of an
    oversized card was not merely off-screen, it was unreachable. `J`/`K`
    (`PgDn`/`PgUp`) now scroll **inside** the selected card, bounded by
    `maxCardScroll`, which is derived from the same `cards.CardHeightOf` the
    renderer consumes and is reset whenever the selection or the card's height
    changes. Two guards found in the same pass, both fixed: `widgets.TruncateRight`
    measured its budget in columns but cut in **runes**, so one wide glyph could
    return a string wider than `max` and make lipgloss wrap a line that
    `CardHeightOf` had not counted — geometry drift feeding straight into the
    scroll arithmetic; and `tailBytes` handed the unterminated trailing line to
    the burn accumulator, double-counting it on the next tick with
    `BurnRead=true`. The first is now pinned by a rendered-vs-predicted height
    matrix (widths × emoji/CJK descriptions × phases × agent counts), the second
    by the committed/tentative split described under Known quirks.

---

<sub>📚 New to aitop RFCs? Read [0001](./0001-agentic-contribution-architecture.md) (why this structure exists) and [0002](./0002-evolving-agentic-structures.md) (how it evolves). RFCs are how the agent structure records its own evolution — welcome aboard. 💛</sub>
