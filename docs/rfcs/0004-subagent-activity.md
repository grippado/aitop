# RFC 0004 — Subagent activity: nesting in-conversation Task subagents under their parent

- Status: ✅ Accepted — built and green on `feat/subagent-workflow-activity`, not
  merged, so not 🚚 yet.   <!-- 🌱 Draft · 🔎 In review · ✅ Accepted · 🚚 Shipped · ⚰️ Superseded -->
- Type: feature
- Author: [@grippado](https://github.com/grippado)

## 🪄 Summary

A Claude Code session that delegates to a Task subagent (a `code-reviewer`, a
`context-keeper`, etc.) currently shows nothing about it in aitop, because an
in-conversation subagent has no PID and no `sessions/<pid>.json` — so it can
never be a top-level card, and [RFC 0003](./0003-session-lineage-spawned-by.md)
(process-level lineage by PPID) doesn't reach it. But the subagent's live
activity *is* on disk, right inside the tree the claude adapter already reads:
`~/.claude/projects/<cwd>/<parent-sessionId>/subagents/agent-<id>.jsonl`, one
file per subagent, carrying its model, real token burn, cwd/branch, and
`isSidechain: true`. This RFC surfaces that as a **nested sub-row under the
parent session's card** (never a competing card): `◇ subagent · <type> · <model>
· <tokens> · <running|done>`. Honest by construction — every field is a real
reading from that file (or the parent transcript), or it renders `—`.

## 🤔 Motivation

Observed live: the interactive session `grippado-64` spun up a `context-keeper`
subagent (the screenshot that prompted this RFC — Claude Code's own UI shows it
burning tokens: `15s · 16.6k tokens`). aitop showed a single unchanged card and
nothing about the delegated work. When a session fans out to several subagents
(a review, a mutirão-style enhance), the most interesting thing happening on the
machine — *what is that agent actually doing right now* — is invisible.

Two facts frame the design, both verified on-disk on this machine (Claude Code
`2.1.206`):

1. **A Task subagent is genuinely observable — this refines RFC 0003's known
   gap.** RFC 0003's `ADAPTER.md` note says a sidechain "exists only as
   `isSidechain:true` lines inside the parent's transcript." That is **now
   inaccurate**: `2.1.x` writes each subagent to its **own file** under
   `projects/<encoded-cwd>/<parent-sessionId>/subagents/agent-<id>.jsonl`. The
   parent transcript on this machine had **0** inline sidechain lines and **0**
   `Task` tool_use blocks; the subagent data lives entirely in those separate
   files. The *structural* half of the note still holds — no
   `sessions/<pid>.json`, so still not a top-level card — but the "only inline"
   claim must be corrected as part of this RFC (see Rollout). Same honesty
   lesson as the "0/204" fix in 0003: a doc claim outran ground truth.

2. **The parent link is unambiguous.** The subagent file sits under a directory
   named for its parent's `sessionId`, and each line also carries
   `sessionId: <parent>`. aitop always knows which card to nest a subagent
   under — no heuristic.

## 🕵️ Data provenance

Per-subagent fields aitop can surface. Every `—` is a promise.

| field | available? | source on disk | notes |
|---|---|---|---|
| Parent session | ✅ | `projects/<cwd>/<parentSessionId>/subagents/` dir name (+ each line's `sessionId`) | Unambiguous; no matching heuristic. |
| Model | ✅ | subagent `agent-<id>.jsonl` assistant-turn `message.model` | e.g. `claude-sonnet-5`; reuse `friendlyModelName`. |
| Tokens (in/out) | ✅ | subagent file `message.usage` | Same `transcriptUsage` parse the adapter already does. ⚠️ **Amended by RFC 0005:** what that parse yields is the LATEST block — a context *window* in, a *last turn's* output out. Neither is a total and neither may be summed across agents. The cumulative figures (`BurnIn`/`BurnOut`) are a separate, later addition. |
| Type + description (Title) | ✅ | ~~the parent transcript's Agent/Task invocation block~~ → **`agent-<id>.meta.json`**, the sidecar next to the transcript | **Resolved** (see Open questions): `{"agentType":"Explore","description":"Explore admin app","toolUseId":…,"spawnDepth":1}`. No block has to be hunted in the parent at all. A missing sidecar renders `—`; the type is never inferred from the transcript's contents. |
| cwd / branch | ✅ | subagent file first line (`cwd`, `gitBranch`) | |
| Effort | ✅ | assistant-turn `effort` on the subagent's own transcript | Not in the original table; it was simply there once the existing parser was pointed at the file. |
| Running vs done | ✅ / — | a workflow's `journal.jsonl`, **plus** the harness's own interruption turn at the end of an agent's transcript | **Resolved, and narrower than proposed.** `mtime` freshness was rejected outright. A subagent outside a workflow keeps `State == ""` unless its own transcript ends in the interruption turn — the UI then renders neither badge. ⚠️ This row said "`journal.jsonl` **and nothing else**" until RFC 0005's second pass: the journal has **no terminal marker**, so it cannot by itself distinguish a running agent from an abandoned one, and a second written source was needed. See RFC 0005 for the reconciliation order and the liveness gate. |
| Cost ($) | — | — | No per-subagent cost source; billing is session/tool-wide. Stays `—`. |

## 🗄️ Storage & mechanism

Plain files — the package `Reader`, **no new I/O primitive and no new tree**.
The subagents live *inside* `projects/<encoded-cwd>/`, which the claude adapter
already reads for the parent transcript. The addition is: for a resolved
session, also list its `.../<sessionId>/subagents/` dir (a scoped, id-derived
path — never a broad `Walk`/`Glob`) and parse each `agent-<id>.jsonl` with the
**existing** transcript parser (`transcript.go` already extracts model, usage,
and last action from exactly this line shape).

Proposed `domain` shape (JSON-pure, invariant 6): `SessionInfo` gains
`Subagents []SubagentInfo`, where `SubagentInfo` = `{ ID, Type, Title, Model,
TokensIn, TokensOut, Active }`. A session with no subagents has an empty slice
(renders nothing). Kept on `SessionInfo` (not a top-level list) because a
subagent is only meaningful relative to its parent.

*As built*, one field changed shape: `Active bool` became `State string` with
exactly three legal values (`SubagentRunning`, `SubagentDone`, and `""` meaning
"no source on disk said either way"). A `bool` has no way to express the third,
and the third is the common case — most subagents have no journal. `Effort`,
`CWD`, `Branch` and `LastAction` were added because the existing transcript
parser already produced them for free.

## 🔐 Credential surface

**None new.** The read stays within `projects/<encoded-cwd>/`, an already-read
subtree, and is scoped to the id-derived `<sessionId>/subagents/` path — no
`Walk`/`Glob`, no config root, `.credentials.json` still unreachable (invariant
5 intact).

## 🧭 Alternatives considered

- **A top-level card per subagent.** Rejected: a subagent has no PID and shares
  its parent's process and context window — a separate card would double-count
  context and imply an independent session that doesn't exist. Nesting is the
  only honest shape.
- **Reuse RFC 0003's `ParentPID` path.** Doesn't apply: no PID to walk. 0003 is
  process lineage; this is in-process delegation. Different mechanism, different
  source, deliberately a separate feature.
- **Read the harness task dir** (`/private/tmp/claude-<uid>/<session>/tasks/`).
  Rejected: those are just symlinks *into* the `projects/.../subagents/` files
  anyway, and `/private/tmp` is more ephemeral/version-specific. Read the real
  files under `~/.claude/projects/` directly.
- **Leave it as a permanent gap** (status quo). Rejected precisely because the
  data turned out to be real and honestly readable — the gap was an assumption,
  not a fact.

## ❓ Open questions

All five are now closed. They are kept, with their answers, because the two
that mattered were closed by *finding a file*, not by choosing a heuristic —
and that is the reusable lesson.

- **~~Exact parent block for Type/description.~~ Resolved: there is no parent
  block.** The question presupposed the data was in the parent transcript
  because the old `ADAPTER.md` said sidechains lived there. It doesn't: the
  harness writes `agent-<id>.meta.json` next to each `agent-<id>.jsonl`, with
  `agentType` and `description` as plain keys. The generic-`subagent` fallback
  the RFC was ready to accept was never needed. Verified on `2.1.220`.
- **~~Running-vs-done honesty.~~ Resolved: `journal.jsonl`, or silence.** Both
  proposed derivations (mtime freshness, parent-transcript result line) were
  rejected — the first is a guess about a process, the second doesn't exist.
  A workflow's `journal.jsonl` records `{"type":"started"|"result","agentId":…}`,
  so `started` with no `result` **is** the running state, deterministically, with
  no clock involved. Two refinements the implementation added: the records are
  read last-write-wins in both directions (a restarted agent goes back to
  running instead of being stuck `done`), and `running` additionally requires the
  owning session's process to be alive, because a SIGKILLed workflow leaves
  `started` on disk forever. When that gate fails the state degrades to `""`,
  never to `done` — an invented ending is still an invention. Outside a workflow
  there is no journal, which is why `State` is a string rather than the
  `bool Active` first sketched: a bool collapses "not running" and "we don't
  know" into the same `false`.
  **Amended by RFC 0005's second pass:** "the journal, or silence" was still one
  source short. The journal has no terminal record at all (a finished workflow
  was measured with 11 `started` against 10 `result`s), so silence there is not
  evidence of anything, and the liveness gate was the only thing keeping a dead
  agent from claiming `running` — for as long as the owning process happened to
  survive. The harness does write the interruption down, in the agent's own
  transcript, which earned a **fourth** legal value: `SubagentInterrupted`. Four
  values now: `running`, `done`, `interrupted`, `""`.
- **~~UI density.~~ Resolved: inline with an explicit overflow count.** Three
  subagent rows inline, eight on the selected card; two workflows; four agents
  per workflow, and only on the selected card. The remainder collapses into
  `◇ +N more subagents` / `↳ +N more agents` / `⧉ +N more workflows` — a count,
  never a silent truncation. Card height became variable
  (`cards.CardHeightOf(c, selected)`), derived from the *same* function the
  renderer uses so scroll math can't drift; the fixed-height alternative would
  have spent 4-8 blank lines on the majority of cards that delegate nothing.
- **~~Interaction with 0003 nesting.~~ Resolved: they compose because they are
  different axes.** 0003 nests *cards* (a card is a process); 0004 adds
  *sub-rows inside* a card (a subagent is not a process and never becomes a
  card). A card can be indented under its parent and still carry its own
  sub-rows, with no ambiguity about which is which. RFC 0005 adds the one real
  interaction: a second, stronger source for the *same* `ParentPID` edge.
- **~~Grid view.~~ Resolved as predicted:** a compact `◇3 ⧉1` badge beside the
  kind badge in the header, no sub-rows, so grid stays uniform-height.

## 🚚 Rollout

1. **Correct RFC 0003's known-gap note first** (`internal/source/claude/ADAPTER.md`
   and the header comment in `claude.go` if it repeats it): a sidechain is not
   "only inline in the parent transcript" — on `2.1.x` it's a separate
   `projects/<sid>/subagents/agent-*.jsonl` file. Keep the still-true structural
   point (no `sessions/<pid>.json` → not a top-level card).
2. `aitop-pattern-scout`: pin the subagents dir layout across a couple of Claude
   Code versions and the exact parent block carrying type/description.
3. `domain`: add `SubagentInfo` + `SessionInfo.Subagents` (JSON-pure).
4. `aitop-adapter-engineer` (`/aitop-enhance claude`): list the scoped subagents
   dir, parse each with the existing transcript parser, derive `Active` honestly.
5. `aitop-test-engineer`: faked-`Reader` tests — a session with N subagent files
   populates N `SubagentInfo`; no dir → empty slice; a stale file → not `Active`.
6. `aitop-ui-integrator`: nested `◇ subagent · …` sub-rows under the parent card
   (list), a count badge (grid), `--demo` roster with one parent + 2 subagents.
7. `aitop-security-auditor` gate over the diff; `aitop-docs-scribe` for README +
   `ADAPTER.md`.
8. Verify: `go build ./... && go vet ./... && CGO_ENABLED=1 go test -race ./...`.

Step 1 is done: the `ADAPTER.md` note now keeps the still-true structural point
and records the corrected claim as a dated lesson rather than deleting it.

This refines, and partially supersedes, the "in-process subagents can never be
observed" framing in [RFC 0003](./0003-session-lineage-spawned-by.md): they can't
be *cards*, but they can be *nested activity*.

Implementing this turned up a whole layer the RFC hadn't seen — multi-agent
*workflows*, the session-file fields the adapter was parsing away, and the
file-backed job link between a parked card and its background twin. That is
[RFC 0005](./0005-workflow-activity-and-file-backed-lineage.md); this RFC stays
scoped to the single-subagent layer it actually described.

---

<sub>📚 New to aitop RFCs? Read [0001](./0001-agentic-contribution-architecture.md) (why this structure exists) and [0002](./0002-evolving-agentic-structures.md) (how it evolves). RFCs are how the agent structure records its own evolution — welcome aboard. 💛</sub>
