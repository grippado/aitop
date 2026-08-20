package claude

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/grippado/aitop/internal/domain"
)

// Workflow activity lives entirely inside the projects/ subtree the adapter
// already reads, under two id-derived paths per session:
//
//	projects/<encoded-cwd>/<sessionId>/subagents/workflows/wf_<id>/
//	    agent-<id>.jsonl        the subagent's own transcript (same line shape
//	                            transcript.go parses)
//	    agent-<id>.meta.json    {"agentType":...,"description":...,"spawnDepth":N}
//	    journal.jsonl           {"type":"started"|"result","key":...,"agentId":...}
//	projects/<encoded-cwd>/<sessionId>/workflows/scripts/<name>-wf_<id>.js
//	    the workflow script, whose `export const meta = {...}` literal carries
//	    the real name/description/phase titles.
//
// Those two are NOT always under the same <encoded-cwd>. subagents/ hangs off
// the cwd the session was LAUNCHED in; workflows/scripts/ hangs off the cwd
// that was CURRENT when the workflow was dispatched — and the Bash tool keeps
// cwd between calls, so a session that changes directory splits the pair
// (confirmed on disk for one session id: subagents under
// projects/-Users-me/, its script under projects/-Users-me-www-app/). The
// script lookup therefore widens across the cwds the session's OWN transcript
// records; see wfApplyScripts.
//
// Every path here is derived from an id the adapter already resolved (the
// session's cwd and sessionId, then a wf_<id> dir name) and every listing is a
// ReadDir of one specific directory — no recursive walk, no glob, so
// ~/.claude/.credentials.json stays structurally unreachable (invariant 5).
//
// What is deliberately NOT read here: the per-agent phase labels the CLI's
// /workflows panel shows ("impl:api", "Implementar 2/4"). Those are runtime
// state that exists nowhere on disk — journal.key is a hash of (prompt, opts)
// and is not reversible to a label. Declared phase titles are reported as the
// workflow's own list; no agent is ever mapped onto a phase.

// wfDirPrefix is the only directory-name shape treated as a workflow.
const wfDirPrefix = "wf_"

// readWorkflows returns the workflows running under one session, or an empty
// slice when the session has none (the overwhelmingly common case: a missing
// directory is not an error). Ordering is deterministic: workflows by id,
// agents by id.
//
// ownerAlive is the liveness of the session that OWNS these workflows, and it
// gates the running state — see wfReadAgents.
//
// transcriptPath is where this session's own transcript really is, resolved by
// the transcript tracker (which already handles the case of a session whose
// transcript is NOT under the direct cwd encoding). It is used for one thing:
// the cwd set that widens the script lookup. Empty means no widening.
func (t *activityTracker) readWorkflows(ctx context.Context, configDir, cwd, sessionID, transcriptPath string, ownerAlive bool) []domain.WorkflowInfo {
	root, ok := sessionSubtree(configDir, cwd, sessionID)
	if !ok {
		return nil
	}

	workflowsDir := filepath.Join(root, "subagents", "workflows")
	entries, err := reader.ReadDir(workflowsDir)
	if err != nil {
		return nil
	}

	var out []domain.WorkflowInfo
	for _, e := range entries {
		// e.IsDir() is TRUE ONLY FOR A REAL DIRECTORY. os.ReadDir types each
		// entry from the dirent itself (an lstat, never a stat), so a symlink
		// to a directory has IsDir() == false and is dropped right here. That
		// is not incidental — it is this reader's answer to two separate
		// problems, and it is asserted by
		// TestReadWorkflows_SymlinkedWorkflowDirIsNotThisSessionsWorkflow:
		//
		//  1. IDENTITY. When Claude Code parks a background job it SYMLINKS
		//     the interactive session's wf_<id> dir into the bg session's
		//     subtree (verified on this machine: bg 2d502f86's
		//     wf_0ebd22be-c24 -> interactive 82787379's real dir, same id,
		//     same journal). Following it would make ONE workflow, its
		//     agents and its tokens appear under TWO sessions. A session
		//     reports the workflows whose bytes live in its own subtree; the
		//     other session reports that one, and the UI links the two cards
		//     by the job id it already reads.
		//  2. CONTAINMENT. safePathSegment guards path SEGMENTS, which a
		//     symlink walks straight past — a wf_* link could point anywhere
		//     on the filesystem, and everything below (journal, agent
		//     transcripts, meta sidecars) would be read from wherever it
		//     landed. Refusing to traverse it is the only check that holds.
		if !e.IsDir() || !strings.HasPrefix(e.Name(), wfDirPrefix) || !safePathSegment(e.Name()) {
			continue
		}
		id := e.Name()
		agents, agentsRead := t.wfReadAgents(filepath.Join(workflowsDir, id), ownerAlive)
		start, last, spanRead := wfSpan(agents)
		out = append(out, domain.WorkflowInfo{
			ID:           id,
			Agents:       agents,
			AgentsRead:   agentsRead,
			StartedAt:    start,
			LastActiveAt: last,
			DurationRead: spanRead,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	t.wfApplyScripts(ctx, configDir, cwd, sessionID, root, transcriptPath, out)
	return out
}

// wfApplyScripts labels as many of out as it can find scripts for, trying the
// candidate scripts dirs in decreasing order of likelihood and stopping the
// moment every workflow is labeled.
//
// The candidates, and why the list looks like this:
//
//  1. the dir that worked LAST time for this session (cached);
//  2. the session's own subtree — the only candidate before this change, and
//     still the right answer whenever the session never changed directory;
//  3. one dir per distinct cwd the session's own transcript records, newest
//     first, capped at maxSessionCWDs.
//
// Every one of those is a path DERIVED from data already read (a session id,
// plus cwd strings read out of a transcript) and routed through sessionSubtree,
// the same choke point as everything else here. None of it is a listing of
// projects/: a candidate that doesn't exist simply fails its own ReadDir, and
// the workflow stays honestly unlabeled — id and agents, name/description/
// phases empty — exactly as before.
//
// TWO BOUNDS, both of which the first version of this function was missing and
// both of which are load-bearing for the tick budget:
//
//   - `tried` makes each directory cost at most one ReadDir per pass. Without
//     it the cached dir (step 1) was ReadDir'd, its scripts re-read and
//     re-parsed a SECOND time when the candidate loop reached the same cwd.
//   - The sweep key makes step 3 idempotent across ticks. Step 3 was gated
//     only on "something is still unlabeled", which is an ABSORBING state: a
//     workflow whose script does not exist anywhere (verified on this machine
//     — a wf_ dir whose script was never written, and a session with three
//     workflows and no workflows/scripts dir at all) kept the full sweep
//     running on every tick for the life of the session. Now a sweep that
//     comes up empty records exactly which ids it failed on; while that set
//     is unchanged there is nothing new to look for. A new workflow id
//     changes the key and earns a fresh sweep.
//
// ctx is honored between candidates: the collector's 500ms budget is shared by
// every adapter, and a probe into a slow or network-mounted cwd must not be
// able to burn it with no way out.
func (t *activityTracker) wfApplyScripts(ctx context.Context, configDir, cwd, sessionID, root, transcriptPath string, out []domain.WorkflowInfo) {
	if len(out) == 0 {
		return
	}
	labeled := make([]bool, len(out))
	remaining := len(out)
	primary := filepath.Join(root, "workflows", "scripts")
	tried := map[string]bool{}

	// try labels whatever it can from one candidate dir and reports whether
	// every workflow is now labeled (i.e. whether the search is over).
	try := func(scriptsDir string) bool {
		if scriptsDir == "" || tried[scriptsDir] {
			return remaining == 0
		}
		tried[scriptsDir] = true
		hit := false
		for id, s := range t.wfReadScripts(scriptsDir) {
			for i := range out {
				// A script whose id doesn't match a workflow dir lends
				// nothing: an unmatched workflow is still reported, just
				// without a label.
				if labeled[i] || out[i].ID != id {
					continue
				}
				out[i].Name = s.name
				out[i].Description = s.description
				out[i].Phases = s.phases
				labeled[i], remaining, hit = true, remaining-1, true
			}
		}
		// Only a NON-primary hit is worth remembering: primary is tried every
		// pass regardless, and caching it would just make the cache flip
		// between the two dirs of a split session, tick after tick.
		if hit && scriptsDir != primary {
			t.rememberScriptDir(sessionID, scriptsDir)
		}
		return remaining == 0
	}

	cached, sweptKey := t.scriptDirFor(sessionID)
	if try(cached) {
		return
	}
	if try(primary) {
		return
	}

	// The comparison is pre-sweep-unlabeled against post-sweep-unlabeled, and
	// it has to be, because a sweep that labels SOME workflows still leaves
	// the rest to look for: recording what it started with would make the
	// next pass think it had a different question and sweep again, forever
	// alternating. What is remembered is what a full sweep could not place.
	if wfUnlabeledKey(out, labeled) == sweptKey {
		return
	}
	if transcriptPath == "" {
		return
	}
	for _, observed := range t.sessionCWDsFor(transcriptPath) {
		if err := ctxErr(ctx); err != nil {
			return // deliberately no sweep memory: this one never finished
		}
		altRoot, ok := sessionSubtree(configDir, observed, sessionID)
		if !ok {
			continue
		}
		if try(filepath.Join(altRoot, "workflows", "scripts")) {
			return
		}
	}
	t.rememberSweep(sessionID, wfUnlabeledKey(out, labeled))
}

// wfUnlabeledKey identifies the set of workflows a sweep is about to look for,
// so a later pass can tell "same question, already answered" from "a new
// workflow appeared". Ids come from directory names and are sorted already.
func wfUnlabeledKey(out []domain.WorkflowInfo, labeled []bool) string {
	var b strings.Builder
	for i := range out {
		if labeled[i] {
			continue
		}
		b.WriteString(out[i].ID)
		b.WriteByte('\n')
	}
	return b.String()
}

// wfReadAgents parses every agent-<id>.jsonl in one wf_<id> dir, joining each
// with its sidecar .meta.json and with the journal's started/result record.
//
// read=false means the dir itself could not be listed (permissions, a race) —
// which is NOT the same as "this workflow has no agents", and the UI must be
// able to tell the two apart instead of rendering "0 agents" for a workflow
// nobody actually counted.
//
// State is never guessed here: it is reconciled from written records only, by
// wfAgentState, which documents the precedence between the journal, the
// agent's own interruption turn, and ownerAlive.
func (t *activityTracker) wfReadAgents(wfDir string, ownerAlive bool) (agents []domain.SubagentInfo, read bool) {
	entries, err := reader.ReadDir(wfDir)
	if err != nil {
		return nil, false
	}

	states := t.journalStatesFor(filepath.Join(wfDir, "journal.jsonl"))
	regular := regularFileNames(entries)

	var out []domain.SubagentInfo
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		id, ok := agentIDFromTranscriptName(e.Name())
		if !ok {
			continue
		}

		agent := domain.SubagentInfo{ID: id}
		r, haveReading := t.agentReadingFor(filepath.Join(wfDir, e.Name()))
		if haveReading {
			applyReading(&agent, r)
		}
		if meta := "agent-" + id + ".meta.json"; regular[meta] {
			wfApplyMeta(&agent, filepath.Join(wfDir, meta))
		}
		agent.State = wfAgentState(states[id], haveReading && r.interrupted, ownerAlive)

		out = append(out, agent)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, true
}

// wfAgentState reconciles the two on-disk records that can speak to an agent's
// lifecycle, plus the liveness of the session that owns it. Nothing here is
// inferred from mtime, file size, or anything else that isn't a written record.
//
// Precedence, and the reason for each step:
//
//   - A journal "result" is the workflow runner's own terminal record. It
//     stays true forever, and outranks everything below.
//   - An interruption turn at the END of the agent's transcript is a terminal
//     record too — written by the harness, not deduced — and it is the answer
//     to the bug this function exists for: the journal has NO terminal marker
//     for an interrupted agent (verified: a finished workflow with 11 "started"
//     and only 10 "result" records), so the started-with-no-result rule below
//     would otherwise keep claiming, forever, that a dead agent is running.
//     It is reported as its own state rather than degraded to "": we genuinely
//     read how this agent ended, and throwing that away would be as
//     wrong-in-the-other-direction as inventing "done".
//   - A journal "started" with neither of the above is the only remaining
//     evidence, and it is only present-tense while the owning session is
//     alive. When that session is gone, running degrades to "" — "no source
//     can say" — never to a fabricated ending.
//   - Anything else is "": the honest answer when nothing on disk spoke.
func wfAgentState(journalState string, interrupted, ownerAlive bool) string {
	if journalState == domain.SubagentDone {
		return domain.SubagentDone
	}
	if interrupted {
		return domain.SubagentInterrupted
	}
	if journalState == domain.SubagentRunning && !ownerAlive {
		return ""
	}
	return journalState
}

// wfSpan aggregates the agents' own spans into the workflow's. There is no
// workflow-level timestamp on disk — no wf_<id> dir carries one, and the
// journal's records are untimed — so the only honest workflow elapsed is the
// interval its agents actually cover: the earliest start any agent stated to
// the latest activity any agent stated. That is the same grandeur the CLI's
// own /workflows header shows.
//
// read=true is deliberately the strict case: EVERY agent must have
// contributed a complete span of its own. An agent whose transcript carried no
// usable stamps, or whose span is already a floor, can only pull the aggregate
// inward — the workflow may well have started earlier — so the aggregate is a
// floor as well and must be rendered as one. No agent contributing anything at
// all means no span, not a zero-length one.
func wfSpan(agents []domain.SubagentInfo) (start, last time.Time, read bool) {
	complete := len(agents) > 0
	for _, a := range agents {
		if a.StartedAt.IsZero() || a.LastActiveAt.IsZero() || !a.DurationRead {
			complete = false
		}
		if a.StartedAt.IsZero() || a.LastActiveAt.IsZero() {
			continue
		}
		if start.IsZero() || a.StartedAt.Before(start) {
			start = a.StartedAt
		}
		if a.LastActiveAt.After(last) {
			last = a.LastActiveAt
		}
	}
	// The aggregate gets the same plausibility bound each agent's own span
	// already passed. Per-agent bounds do NOT imply it: two agents each
	// spanning a minute, one of them stamped a decade off, still aggregate to
	// a decade. Refused rather than published — "—", not "87600h00m".
	if !plausibleSpan(start, last) {
		return time.Time{}, time.Time{}, false
	}
	return start, last, complete
}

// wfAgentMeta is the sidecar written next to each agent transcript. It is the
// authoritative source for type/description — the parent transcript carries no
// Task tool_use block for these agents at all.
type wfAgentMeta struct {
	AgentType   string `json:"agentType"`
	Description string `json:"description"`
}

func wfApplyMeta(agent *domain.SubagentInfo, path string) {
	data, err := reader.ReadFile(path)
	if err != nil {
		return
	}
	var m wfAgentMeta
	if err := json.Unmarshal(data, &m); err != nil {
		return
	}
	// Sanitized: both strings are agent-authored content on its way to a
	// terminal (see sanitizeText).
	agent.Type = sanitizeText(m.AgentType)
	agent.Title = sanitizeText(m.Description)
}

// regularFileNames is the set of entries in a listing that are ORDINARY FILES
// — not directories, and above all not symlinks.
//
// It exists because a few paths in this package are built by NAME rather than
// taken from a dirent (agent-<id>.meta.json, derived from the transcript
// beside it). Reading such a path blindly means following whatever it happens
// to be: a `wf_x/agent-a1.meta.json` symlinked to ~/.claude/.credentials.json
// would be slurped into memory every tick. The segment guard cannot see that —
// the name is a perfectly ordinary segment — so the listing has to.
func regularFileNames(entries []os.DirEntry) map[string]bool {
	out := make(map[string]bool, len(entries))
	for _, e := range entries {
		if e.Type().IsRegular() {
			out[e.Name()] = true
		}
	}
	return out
}

// wfScript is what the workflow's own script file states about itself.
type wfScript struct {
	name        string
	description string
	phases      []string
}

// wfReadScripts indexes workflows/scripts/<name>-wf_<id>.js by workflow id. The
// id and name come from the filename itself (no JS is executed, ever);
// description and phase titles come from a tolerant textual parse of the
// exported meta literal. A file that doesn't carry the "-wf_" marker is skipped
// rather than force-matched onto some workflow.
func (t *activityTracker) wfReadScripts(scriptsDir string) map[string]wfScript {
	out := map[string]wfScript{}
	entries, err := reader.ReadDir(scriptsDir)
	if err != nil {
		return out
	}
	for _, e := range entries {
		if !e.Type().IsRegular() || !strings.HasSuffix(e.Name(), ".js") {
			continue
		}
		base := strings.TrimSuffix(e.Name(), ".js")
		marker := strings.LastIndex(base, "-"+wfDirPrefix)
		if marker <= 0 {
			continue
		}
		id := base[marker+1:]
		fromName := wfScript{name: sanitizeText(base[:marker])}

		path := filepath.Join(scriptsDir, e.Name())
		info, err := reader.Stat(path)
		if err != nil || info.Size() > maxWorkflowScriptBytes {
			// Too big to read is not "read as empty": the filename still
			// names the workflow, and nothing else is claimed.
			out[id] = fromName
			continue
		}
		// Parsed at most once per (size, modtime): a workflow script is
		// written at dispatch and never edited, and re-reading tens of KB of
		// JS on every 2s tick was the single biggest byte cost this adapter
		// had.
		s, ok := t.scriptFor(path, info, func() (wfScript, bool) {
			data, err := reader.ReadFile(path)
			if err != nil {
				return wfScript{}, false
			}
			parsed := fromName
			if name, desc, phases, ok := wfParseMeta(string(data)); ok {
				if name != "" {
					parsed.name = sanitizeText(name)
				}
				parsed.description = sanitizeText(desc)
				parsed.phases = sanitizeAll(phases)
			}
			return parsed, true
		})
		if !ok {
			s = fromName
		}
		out[id] = s
	}
	return out
}

func sanitizeAll(in []string) []string {
	for i, s := range in {
		in[i] = sanitizeText(s)
	}
	return in
}

// wfParseMeta reads `export const meta = { name, description, phases: [{title,
// detail}, ...] }` out of a workflow script with a tolerant textual scan — no
// JS engine, no eval, nothing executed. It tolerates single/double/backtick
// quotes, trailing commas, comments in odd places and extra keys; anything it
// can't understand comes back empty (ok=false), never guessed.
func wfParseMeta(src string) (name, description string, phases []string, ok bool) {
	start := strings.Index(src, "const meta")
	if start < 0 {
		return "", "", nil, false
	}
	open := strings.IndexByte(src[start:], '{')
	if open < 0 {
		return "", "", nil, false
	}
	open += start
	shut := wfMatchBracket(src, open)
	if shut < 0 {
		return "", "", nil, false
	}
	body := src[open+1 : shut]

	// Pull the phases array out first so its nested `title`/`detail` keys
	// can't be mistaken for the top-level name/description.
	scalars := body
	if at := wfFindValue(body, "phases", 0); at >= 0 && at < len(body) && body[at] == '[' {
		if end := wfMatchBracket(body, at); end > at {
			phases = wfPhaseTitles(body[at+1 : end])
			scalars = body[:at] + body[end+1:]
		}
	}

	name, _ = wfStringValue(scalars, "name")
	description, _ = wfStringValue(scalars, "description")
	return name, description, phases, true
}

// wfPhaseTitles collects every `title:` string value inside the phases array,
// in declaration order. A phase whose title isn't a plain string literal is
// skipped — a phase list is only worth showing if the titles are real.
func wfPhaseTitles(arr string) []string {
	var out []string
	for i := 0; i < len(arr); {
		at := wfFindValue(arr, "title", i)
		if at < 0 {
			break
		}
		v, end, ok := wfStringAt(arr, at)
		if !ok {
			i = at + 1
			continue
		}
		if v != "" {
			out = append(out, v)
		}
		i = end
	}
	return out
}

// wfStringValue returns the string literal assigned to key, if any.
func wfStringValue(s, key string) (string, bool) {
	at := wfFindValue(s, key, 0)
	if at < 0 {
		return "", false
	}
	v, _, ok := wfStringAt(s, at)
	return v, ok
}

// wfFindValue finds `key:` anywhere in s (at any nesting depth, with the key
// bare or quoted) and returns the index of the first non-space character of its
// value, or -1. Occurrences inside string literals are skipped, so a key name
// mentioned inside prose never matches.
func wfFindValue(s, key string, from int) int {
	for i := from; i < len(s); {
		c := s[i]
		switch {
		case c == '\'' || c == '"' || c == '`':
			lit, end, ok := wfStringAt(s, i)
			if !ok {
				return -1
			}
			if lit == key {
				if at, isKey := wfValueAfterColon(s, end); isKey {
					return at
				}
			}
			i = end
		case wfIsIdentByte(c):
			j := i
			for j < len(s) && wfIsIdentByte(s[j]) {
				j++
			}
			if s[i:j] == key {
				if at, isKey := wfValueAfterColon(s, j); isKey {
					return at
				}
			}
			i = j
		default:
			i++
		}
	}
	return -1
}

// wfValueAfterColon reports whether position i (just past a key token) is
// followed by ':' and, if so, where the value starts.
func wfValueAfterColon(s string, i int) (int, bool) {
	j := wfSkipSpace(s, i)
	if j >= len(s) || s[j] != ':' {
		return 0, false
	}
	j = wfSkipSpace(s, j+1)
	if j >= len(s) {
		return 0, false
	}
	return j, true
}

// wfStringAt reads the string literal starting at s[i] (', " or `), returning
// its unescaped content and the index just past the closing quote.
func wfStringAt(s string, i int) (string, int, bool) {
	if i >= len(s) {
		return "", i, false
	}
	q := s[i]
	if q != '\'' && q != '"' && q != '`' {
		return "", i, false
	}
	var b strings.Builder
	for j := i + 1; j < len(s); j++ {
		switch s[j] {
		case '\\':
			if j+1 >= len(s) {
				return "", i, false
			}
			j++
			switch s[j] {
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			case 'r':
				b.WriteByte('\r')
			default:
				b.WriteByte(s[j])
			}
		case q:
			return b.String(), j + 1, true
		default:
			b.WriteByte(s[j])
		}
	}
	return "", i, false // unterminated literal: unparseable, not guessed
}

// wfMatchBracket returns the index of the bracket closing the one at open,
// skipping over string literals, or -1 when unbalanced.
func wfMatchBracket(s string, open int) int {
	if open >= len(s) {
		return -1
	}
	var closer byte
	switch s[open] {
	case '{':
		closer = '}'
	case '[':
		closer = ']'
	default:
		return -1
	}
	opener := s[open]
	depth := 0
	for i := open; i < len(s); {
		switch c := s[i]; {
		case c == '\'' || c == '"' || c == '`':
			_, end, ok := wfStringAt(s, i)
			if !ok {
				return -1
			}
			i = end
		case c == opener:
			depth++
			i++
		case c == closer:
			depth--
			if depth == 0 {
				return i
			}
			i++
		default:
			i++
		}
	}
	return -1
}

func wfSkipSpace(s string, i int) int {
	for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\n' || s[i] == '\r') {
		i++
	}
	return i
}

func wfIsIdentByte(c byte) bool {
	return c == '_' || c == '$' ||
		(c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}
