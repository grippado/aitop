# RFC 0004 — Subagent activity: nesting in-conversation Task subagents under their parent

- Status: 🌱 Draft   <!-- 🌱 Draft · 🔎 In review · ✅ Accepted · 🚚 Shipped · ⚰️ Superseded -->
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
| Tokens (in/out) | ✅ | subagent file `message.usage` | Same `transcriptUsage` parse the adapter already does. |
| Type + description (Title) | ✅ | the parent transcript's Agent/Task invocation block | Present (verified: `context-keeper` / "Persist session context to vault" appear in the parent transcript), but the block is **not** named `Task` for background agents — the exact block shape must be pinned by the scout before this is promoted from `—`. |
| cwd / branch | ✅ | subagent file first line (`cwd`, `gitBranch`) | |
| Running vs done | ✅ / — | derived: subagent file `mtime` freshness + whether the parent has recorded the subagent's result yet | A **derived** state, not a raw field — must be honest (see Open questions); if it can't be determined, render neither running nor done, just the static row. |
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

- **Exact parent block for Type/description.** The subagent type + description
  are in the parent transcript but not under a `Task`-named tool_use for
  background agents. The scout must pin the exact block shape before Title is
  promoted from `—`. If it proves unrecoverable, fall back to a generic label
  (`subagent`) rather than guessing.
- **Running-vs-done honesty.** How to derive "active" without fabricating: file
  `mtime` within N seconds, or the parent transcript lacking the result line
  yet? A stale-but-unfinished agent must not read as "running." When unsure,
  show no state.
- **UI density.** How many subagents to show inline before collapsing (a session
  can fan out to 8+, as this very session did)? A `+N more` summary line?
- **Interaction with 0003 nesting.** A card can be both a spawned `bg` child
  (0003, indented under its process-parent) *and* have its own subagents (0004,
  sub-rows). The list-view indent rules must compose without ambiguity.
- **Grid view.** Same open question as 0003: likely a compact `◇N` count badge
  rather than full sub-rows.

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

This refines, and partially supersedes, the "in-process subagents can never be
observed" framing in [RFC 0003](./0003-session-lineage-spawned-by.md): they can't
be *cards*, but they can be *nested activity*.

---

<sub>📚 New to aitop RFCs? Read [0001](./0001-agentic-contribution-architecture.md) (why this structure exists) and [0002](./0002-evolving-agentic-structures.md) (how it evolves). RFCs are how the agent structure records its own evolution — welcome aboard. 💛</sub>
