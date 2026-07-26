package claude

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/grippado/aitop/internal/domain"
)

// This file owns the two things the delegated-activity readers (subagents.go,
// workflows.go) must share rather than each reinvent:
//
//  1. PATH SAFETY. Every path either reader builds is derived from a sessionId
//     and a cwd that were READ OFF DISK (sessions/<pid>.json), i.e. from data
//     an attacker who can write that file controls. filepath.Join NORMALIZES
//     "..", so a sessionId of "../../.." would silently walk the constructed
//     root out of projects/ and into the config root — where .credentials.json
//     lives. sessionSubtree is the single choke point that refuses that: the
//     session id and the encoded cwd must each be one ordinary path segment,
//     or no path is built at all.
//
//  2. COST. Both readers used to re-read every agent transcript IN FULL on
//     every adapter tick (2s). A workflow of six agents with multi-MB
//     transcripts meant tens of MB parsed per tick, per session — and since
//     Sessions() is what the collector's 500ms budget wraps, that stalls the
//     whole snapshot, not just this adapter. activityTracker gives those files
//     the same treatment transcript.go already gives the main session
//     transcript: a byte offset per file, so a tick only parses what was
//     actually appended since the last one.
//
// Both readers go through this file; neither talks to reader.ReadFile for a
// transcript or a journal directly any more, which also collapses the two
// near-duplicate transcript parsers into one.

const (
	// maxTailFirstRead bounds the ONE full read a file gets when the tracker
	// first sees it. Past that, the tail is taken from the end: every field
	// derived from a transcript is a last-writer-wins reading, so the head of
	// a huge file cannot change the answer — but reading 200MB to learn the
	// last turn's model can wedge a tick.
	maxTailFirstRead = 4 << 20 // 4 MiB

	// maxWorkflowScriptBytes bounds a workflow script before it is read. The
	// meta literal lives in the first few hundred bytes; a pathologically
	// large file in workflows/scripts/ must not be slurped into memory (and
	// concatenated by wfParseMeta) every tick.
	maxWorkflowScriptBytes = 1 << 20 // 1 MiB

	// scanLineLimit matches transcript.go's own per-line ceiling.
	scanLineLimit = 4 * 1024 * 1024

	// maxSessionCWDs bounds how many DISTINCT working directories one
	// session's transcript may contribute as project-dir candidates (see
	// sessionCWDsFor). A session that spends its life cd-ing around must not
	// turn one workflow lookup into an unbounded number of syscalls per tick.
	maxSessionCWDs = 8
)

// transcriptSuffix is the extension Claude Code gives a session transcript,
// which sits BESIDE the session's activity subtree:
// projects/<encoded-cwd>/<sessionId>.jsonl next to
// projects/<encoded-cwd>/<sessionId>/. Appending it to a root sessionSubtree
// already validated is what keeps the transcript path inside the same choke
// point as every other path this package builds.
const transcriptSuffix = ".jsonl"

// sessionSubtree returns <configDir>/projects/<encoded-cwd>/<sessionID>, the
// ONLY root either activity reader may hang paths off, or ok=false when the
// identity it was given cannot be trusted to stay inside projects/.
//
// The rejection is deliberately blunt: cwd is encoded Claude Code's way
// ("/" -> "-"), which already neutralizes embedded separators, and then both
// the encoded cwd and the session id must be plain single segments — no "/",
// no "\", no "." and no "..". Anything else is not sanitized into shape, it is
// refused, and the caller reports no activity at all (which renders "—").
func sessionSubtree(configDir, cwd, sessionID string) (string, bool) {
	if configDir == "" || cwd == "" || sessionID == "" {
		return "", false
	}
	encoded := strings.ReplaceAll(cwd, "/", "-")
	if !safePathSegment(encoded) || !safePathSegment(sessionID) {
		return "", false
	}
	return filepath.Join(configDir, "projects", encoded, sessionID), true
}

// safePathSegment reports whether s is a single, non-traversing path segment.
func safePathSegment(s string) bool {
	if s == "" || s == "." || s == ".." {
		return false
	}
	if strings.ContainsAny(s, `/\`) {
		return false
	}
	// NUL and other control bytes have no business in a path we build.
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 {
			return false
		}
	}
	return true
}

// errTooLarge is returned by readCapped instead of a partial, silently
// truncated body: half a file parsed as if it were the whole one is exactly
// the kind of half-reading this project renders as "—" rather than a guess.
var errTooLarge = errors.New("claude: file exceeds the read cap")

// readCapped reads a whole small file, refusing outright when it is bigger
// than max. Used for the files aitop reads in full every tick and whose real
// size is known to be tiny (a workflow script's meta literal).
func readCapped(path string, max int64) ([]byte, error) {
	info, err := reader.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.Size() > max {
		return nil, errTooLarge
	}
	return reader.ReadFile(path)
}

// fileTail is the per-file read cursor: how far into the file we have already
// parsed, and how big it was then (a shrink means it was rotated/replaced, so
// everything derived from it is void).
type fileTail struct {
	offset int64
	size   int64
	// partial records that this file was NOT read from byte 0: it was
	// already bigger than maxTailFirstRead when first seen, so the head was
	// skipped. Every last-writer-wins field survives that untouched, but a
	// CUMULATIVE one (agentReading.burn*) is then a floor, not a total, and
	// must be reported as unread rather than as the answer.
	partial bool
}

// tailBytes returns the bytes of path that have not been parsed yet, advancing
// ft past the last COMPLETE line it returns. A trailing partial line is
// returned (so a file that never ends in "\n" is still fully readable) but not
// consumed, so the next tick sees it again once the writer finished it —
// nothing is ever skipped over.
//
// consumed is where that unconsumed remainder starts: data[:consumed] is the
// region the cursor has moved past and which therefore will NEVER be seen
// again, while data[consumed:] is a tentative re-readable tail. Callers that
// only fold LAST-WRITER-WINS fields can ignore the split (re-folding the same
// line is idempotent). A caller that ACCUMULATES must not: adding a line's
// tokens on the tick that saw it half-written and again on the tick that saw
// it whole is a double count, and — because the sum is published with
// BurnRead=true — one presented as an exact total. Measured on the real
// tracker before this split: a true 200-token file reported 300.
//
// reset=true means the file shrank since the last read: the caller must throw
// away whatever it had accumulated, because those bytes are gone.
func tailBytes(path string, ft *fileTail) (data []byte, consumed int, reset bool, ok bool) {
	skipHead := false
	if ft.offset == 0 && ft.size == 0 {
		info, err := reader.Stat(path)
		if err != nil {
			return nil, 0, false, false
		}
		if info.Size() > maxTailFirstRead {
			ft.offset = info.Size() - maxTailFirstRead
			skipHead, ft.partial = true, true
		}
	}

	raw, size, err := reader.ReadFrom(path, ft.offset)
	if err != nil {
		return nil, 0, false, false
	}
	base := ft.offset
	if size < ft.offset {
		// ReadFrom restarted at 0 for us; everything read before is void —
		// including whatever made the previous pass partial, since this one
		// really does start at byte 0.
		reset, base, skipHead, ft.partial = true, 0, false, false
	}
	if skipHead {
		// Started mid-file: drop the leading fragment so the first line
		// parsed is a whole line.
		i := bytes.IndexByte(raw, '\n')
		if i < 0 {
			ft.offset, ft.size = size, size
			return nil, 0, reset, true
		}
		base += int64(i) + 1
		raw = raw[i+1:]
	}

	consumed = 0
	if i := bytes.LastIndexByte(raw, '\n'); i >= 0 {
		consumed = i + 1
	}
	ft.offset = base + int64(consumed)
	ft.size = size
	return raw, consumed, reset, true
}

// agentEntry is one tracked agent transcript: its cursor plus everything the
// lines seen so far stated about the agent.
type agentEntry struct {
	gen  uint64
	tail fileTail
	r    agentReading
}

// journalEntry is one tracked workflow journal: its cursor plus the
// agent-id -> lifecycle state map the lines seen so far build up.
type journalEntry struct {
	gen    uint64
	tail   fileTail
	states map[string]string
}

// cwdEntry is one tracked SESSION transcript, followed for exactly one thing:
// the set of working directories that session has actually run in. It gets its
// own cursor rather than a second full read per tick, same as every other file
// this tracker follows.
type cwdEntry struct {
	gen  uint64
	tail fileTail
	// cwds is most-recently-observed FIRST and capped at maxSessionCWDs. The
	// ordering matters: a workflow's script dir hangs off the cwd that was
	// current when the workflow was dispatched, so the newest cwd is the best
	// first guess and the oldest is the one worth dropping.
	cwds []string
}

// scriptDirEntry is one session's memory of the workflow-script lookup.
//
// dir is the directory that last actually yielded a script, so the widened
// search is paid once and not once per tick on the HAPPY path.
//
// sweptKey is what makes the UNHAPPY path bounded too, and it exists because
// the first version of this cache did not: `dir` alone only short-circuits
// when every workflow ends up labeled, so a single workflow whose script is
// nowhere reachable (verified on this machine: sessions with a wf_ dir and no
// script anywhere under projects/) re-ran the entire widened sweep on every
// tick, forever. sweptKey records WHICH set of workflow ids the last full
// sweep already failed to place; while that set is unchanged there is nothing
// new to find, so the sweep is skipped. A new workflow id changes the key and
// earns a fresh sweep.
type scriptDirEntry struct {
	gen      uint64
	dir      string
	sweptKey string
}

// scriptFileEntry caches one parsed workflow script. A script is written once,
// at dispatch, and never edited, so re-reading and re-parsing every .js in the
// winning directory on every tick (measured: 54KB/tick on this machine, the
// bulk of the adapter's entire per-tick byte count) buys nothing. The Stat is
// kept — it is what detects a rewrite — and only the ReadFile+parse is
// skipped when size and modtime are unchanged.
type scriptFileEntry struct {
	gen     uint64
	size    int64
	modUnix int64
	script  wfScript
}

// activityTracker caches the read cursors (and the readings derived from them)
// for every agent transcript and workflow journal under the sessions this
// adapter reports. One instance lives on the Adapter, so it survives ticks —
// which is the whole point.
//
// Entries are dropped when a pass no longer touches them (a session ended, a
// workflow dir was cleaned up), so the maps track live state rather than grow
// forever.
type activityTracker struct {
	mu       sync.Mutex
	gen      uint64
	agents   map[string]*agentEntry
	journals map[string]*journalEntry
	// cwds is keyed by session-transcript path; scriptDirs by session id;
	// scripts by workflow-script file path.
	cwds       map[string]*cwdEntry
	scriptDirs map[string]*scriptDirEntry
	scripts    map[string]*scriptFileEntry
}

func newActivityTracker() *activityTracker {
	return &activityTracker{
		agents:     map[string]*agentEntry{},
		journals:   map[string]*journalEntry{},
		cwds:       map[string]*cwdEntry{},
		scriptDirs: map[string]*scriptDirEntry{},
		scripts:    map[string]*scriptFileEntry{},
	}
}

// beginPass opens one adapter pass over all sessions; endPass closes it and
// evicts everything the pass didn't look at.
func (t *activityTracker) beginPass() {
	t.mu.Lock()
	t.gen++
	t.mu.Unlock()
}

func (t *activityTracker) endPass() {
	t.mu.Lock()
	defer t.mu.Unlock()
	for p, e := range t.agents {
		if e.gen != t.gen {
			delete(t.agents, p)
		}
	}
	for p, e := range t.journals {
		if e.gen != t.gen {
			delete(t.journals, p)
		}
	}
	for p, e := range t.cwds {
		if e.gen != t.gen {
			delete(t.cwds, p)
		}
	}
	for id, e := range t.scriptDirs {
		if e.gen != t.gen {
			delete(t.scriptDirs, id)
		}
	}
	for p, e := range t.scripts {
		if e.gen != t.gen {
			delete(t.scripts, p)
		}
	}
}

// sessionCWDsFor returns every distinct working directory the session whose
// transcript lives at path has been observed running in, newest first, capped
// at maxSessionCWDs.
//
// Why this exists: a session's activity subtree (subagents/, and therefore its
// workflows' journals and agent transcripts) hangs off the cwd the session was
// LAUNCHED in, but a workflow's script is written under the cwd that was
// CURRENT when it was dispatched — and the two diverge the moment a session
// changes directory, which the Bash tool makes routine. The session's own
// transcript records the cwd on every line, so the set of project dirs worth
// probing is a real reading off disk, not a scan of projects/.
//
// It is tailed by byte offset like every other file here, and the caller only
// ever asks for it when the direct lookup already missed.
func (t *activityTracker) sessionCWDsFor(path string) []string {
	t.mu.Lock()
	defer t.mu.Unlock()

	e, ok := t.cwds[path]
	if !ok {
		e = &cwdEntry{}
		t.cwds[path] = e
	}
	e.gen = t.gen

	// The consumed/tentative split is irrelevant here: foldCWDs only ever
	// moves an already-known cwd back to the front, so re-folding the same
	// line on the next tick is a no-op.
	data, _, reset, ok := tailBytes(path, &e.tail)
	if !ok {
		// No transcript (or it vanished): no candidates, and emphatically no
		// fallback that widens into a directory listing.
		return append([]string(nil), e.cwds...)
	}
	if reset {
		e.cwds = nil
	}
	e.cwds = foldCWDs(e.cwds, data)
	// A COPY. The caller iterates this outside the lock while a later call
	// may be rewriting the slice in place (foldCWDs moves entries around);
	// today the collector serializes passes, but that is its scheduling
	// choice, not a property this type should depend on.
	return append([]string(nil), e.cwds...)
}

// cwdLine is the ONLY field this pass wants out of a session transcript. It is
// deliberately its own tiny type: decoding full transcript lines here would
// duplicate transcript.go's parse for no gain.
type cwdLine struct {
	CWD string `json:"cwd"`
}

// foldCWDs folds a chunk of transcript lines into the bounded, newest-first
// distinct cwd list. A repeat sighting moves an entry back to the front rather
// than adding a duplicate, and the oldest entry falls off the end at the cap.
func foldCWDs(cwds []string, data []byte) []string {
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64*1024), scanLineLimit)
	for sc.Scan() {
		var l cwdLine
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			continue
		}
		// An unusable cwd is dropped here rather than at probe time, so the
		// capped list never fills up with entries no path could be built from.
		if l.CWD == "" || !safePathSegment(strings.ReplaceAll(l.CWD, "/", "-")) {
			continue
		}
		if len(cwds) > 0 && cwds[0] == l.CWD {
			continue // overwhelmingly the common case: the same cwd, again
		}
		for i, c := range cwds {
			if c == l.CWD {
				cwds = append(cwds[:i], cwds[i+1:]...)
				break
			}
		}
		cwds = append([]string{l.CWD}, cwds...)
		if len(cwds) > maxSessionCWDs {
			cwds = cwds[:maxSessionCWDs]
		}
	}
	return cwds
}

// scriptDirFor returns the directory that last actually yielded a workflow
// script for this session, plus the workflow-id set the last exhaustive sweep
// already came up empty on. Reading it counts as touching the entry, so a
// session that keeps resolving from cache doesn't get its cache evicted.
func (t *activityTracker) scriptDirFor(sessionID string) (dir, sweptKey string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e, ok := t.scriptDirs[sessionID]
	if !ok {
		return "", ""
	}
	e.gen = t.gen
	return e.dir, e.sweptKey
}

// rememberScriptDir records a directory that actually produced a script,
// WITHOUT disturbing the sweep memory (the two are set on different paths and
// clobbering one from the other is how the cache started oscillating).
func (t *activityTracker) rememberScriptDir(sessionID, dir string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.scriptEntryLocked(sessionID)
	e.dir = dir
}

// rememberSweep records that an exhaustive candidate sweep found nothing for
// exactly this set of still-unlabeled workflow ids.
func (t *activityTracker) rememberSweep(sessionID, key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.scriptEntryLocked(sessionID)
	e.sweptKey = key
}

func (t *activityTracker) scriptEntryLocked(sessionID string) *scriptDirEntry {
	e, ok := t.scriptDirs[sessionID]
	if !ok {
		e = &scriptDirEntry{}
		t.scriptDirs[sessionID] = e
	}
	e.gen = t.gen
	return e
}

// scriptFor returns the parsed script at path, re-reading it only when its
// size or modtime says it changed since the last look. parse is called at most
// once per real change and never under a lock it doesn't need.
func (t *activityTracker) scriptFor(path string, info os.FileInfo, parse func() (wfScript, bool)) (wfScript, bool) {
	size, mod := info.Size(), info.ModTime().UnixNano()

	t.mu.Lock()
	e, ok := t.scripts[path]
	if ok && e.size == size && e.modUnix == mod {
		e.gen = t.gen
		s := e.script
		t.mu.Unlock()
		return s, true
	}
	t.mu.Unlock()

	s, ok := parse()
	if !ok {
		return wfScript{}, false
	}

	t.mu.Lock()
	t.scripts[path] = &scriptFileEntry{gen: t.gen, size: size, modUnix: mod, script: s}
	t.mu.Unlock()
	return s, true
}

// agentReadingFor returns the accumulated reading for one agent transcript,
// parsing only the bytes appended since the last call. ok=false means the file
// could not be read at all (it vanished between listing and reading).
func (t *activityTracker) agentReadingFor(path string) (agentReading, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()

	e, cached := t.agents[path]
	if !cached {
		e = &agentEntry{}
		t.agents[path] = e
	}
	e.gen = t.gen

	data, consumed, reset, ok := tailBytes(path, &e.tail)
	if !ok {
		if cached {
			// A transient read failure keeps the last real reading rather
			// than blanking a subagent that demonstrably existed.
			return e.r, true
		}
		delete(t.agents, path)
		return agentReading{}, false
	}
	if reset {
		e.r = agentReading{}
	}
	// Two folds, and the split is what keeps the burn sums exact. The cursor
	// has moved past data[:consumed] and will never offer those bytes again,
	// so they may be ACCUMULATED. data[consumed:] is a line the writer had not
	// terminated yet; it is folded for its last-writer-wins fields (so a file
	// that never ends in "\n" is still readable) but its usage block is NOT
	// added, because the next tick will see that same line again, complete,
	// and add it then. Exactly once, either way.
	parseAgentLines(data[:consumed], &e.r)
	if consumed < len(data) {
		foldAgentLines(data[consumed:], &e.r, false)
	}
	// The cursor knows something the parser can't: whether the file's head
	// was ever read at all. Only the cumulative fields care.
	if e.tail.partial {
		e.r.burnUnread = true
		e.r.tsUnread = true
	}
	return e.r, true
}

// journalStatesFor returns the accumulated agent-id -> state map for one
// workflow journal, parsing only what was appended since the last call. A
// missing or unreadable journal yields an empty map — never a guess.
func (t *activityTracker) journalStatesFor(path string) map[string]string {
	t.mu.Lock()
	defer t.mu.Unlock()

	e, ok := t.journals[path]
	if !ok {
		e = &journalEntry{states: map[string]string{}}
		t.journals[path] = e
	}
	e.gen = t.gen

	// Journal states are last-writer-wins per agent id, so a tentative
	// trailing line re-read next tick lands on the same value.
	data, _, reset, ok := tailBytes(path, &e.tail)
	if ok {
		if reset {
			e.states = map[string]string{}
		}
		parseJournalLines(data, e.states)
	}
	// A COPY, for the same reason sessionCWDsFor returns one: the caller
	// reads this map outside the lock. A live map handed out here is a
	// "concurrent map read and map write" fatal error waiting for the day
	// two passes overlap.
	out := make(map[string]string, len(e.states))
	for k, v := range e.states {
		out[k] = v
	}
	return out
}

// agentTranscriptLine is one line of an agent-<id>.jsonl. It embeds the
// existing transcriptLine (so the model/usage/content parsing stays in exactly
// one place — transcript.go) and adds the three keys a subagent transcript
// carries that a top-level session transcript doesn't: the reasoning-effort
// tag and the agent's own cwd/branch.
type agentTranscriptLine struct {
	transcriptLine
	Effort    string `json:"effort"`
	CWD       string `json:"cwd"`
	GitBranch string `json:"gitBranch"`
	// Timestamp is the ISO-8601 instant the harness stamps on EVERY line of
	// an agent transcript ("2026-07-25T16:23:32.123Z"). First-to-last is the
	// agent's wall time, and it was verified against the CLI's own
	// /workflows board (3m08s for the same agent, to the second).
	Timestamp string `json:"timestamp"`
}

// agentReading is everything an agent transcript could tell us. Each field is
// populated only if some line actually carried it.
type agentReading struct {
	usage  transcriptUsage
	effort string
	cwd    string
	branch string
	// burnIn/burnOut are input_tokens and output_tokens SUMMED over every
	// usage block seen so far — the agent's real, additive burn, as opposed
	// to usage's last-writer-wins snapshot of its context window. Summing
	// composes with the byte-offset cursor for free: each line is parsed
	// exactly once, ever.
	//
	// burnUnread says the sums are a floor rather than a total: the head of
	// the file was never read (past maxTailFirstRead) or a line was too long
	// to scan, so an unknown number of usage blocks were never counted.
	burnIn, burnOut int64
	burnUnread      bool
	// firstTS/lastTS are the timestamps of the first and the last line seen
	// SO FAR, and they are the reason this struct is cached per file rather
	// than rebuilt per chunk. Tailing means a second pass only ever sees the
	// end of the file: firstTS must be captured on the pass that read the
	// head and then carried, exactly like the burn sums, or the span would
	// silently collapse to "the last chunk" one tick after it was right.
	//
	// tsUnread is firstTS's burnUnread: it says the head was never read
	// (past maxTailFirstRead, or a line too long to scan), so firstTS is
	// some later line's stamp and the span it yields is a floor.
	firstTS, lastTS time.Time
	tsUnread        bool
	// interrupted is true when the last conversational TURN of the
	// transcript is the harness's own interruption turn (see
	// agentInterruptMarker). It is a last-turn property, not a "was ever
	// seen" one: an agent that was interrupted and then produced further
	// turns is no longer interrupted.
	interrupted bool
}

// agentInterruptMarker is the exact text Claude Code appends to an agent's own
// transcript, as a whole user turn, when the user interrupts it. It is a
// record the harness wrote, which is what makes it readable evidence rather
// than a heuristic — but it is also plain conversational CONTENT, so a message
// that merely quotes the phrase must never be mistaken for it. isInterruptTurn
// therefore matches structurally (line type, single content block, block type)
// and by exact string, never with a substring test.
const agentInterruptMarker = "[Request interrupted by user]"

func isInterruptTurn(l *agentTranscriptLine) bool {
	if l.Type != "user" || len(l.Message.Content) != 1 {
		return false
	}
	b := l.Message.Content[0]
	// !synthesized: the block must be one the harness really wrote as a
	// block. A user turn whose content is the bare STRING "[Request
	// interrupted by user]" is a human typing the phrase, and
	// contentBlocks.UnmarshalJSON marks the block it manufactures for it.
	return !b.synthesized && b.Type == "text" && b.Text == agentInterruptMarker
}

// isConversationTurn reports whether a transcript line is a TURN — the only
// kind of line the interruption rule is defined over.
//
// This distinction is load-bearing, and getting it wrong is exactly how the
// bug this fixes reappears. A transcript is not only turns: verified on this
// machine, every workflow agent's file also carries "attachment" records, and
// they routinely follow a user turn. Treating "the last line" as "the last
// turn" meant one attachment written after an interruption silently cleared
// the flag — putting a dead agent back to "running", the very claim
// SubagentInterrupted exists to stop.
func isConversationTurn(t string) bool {
	return t == "user" || t == "assistant"
}

// parseAgentLines folds a chunk of transcript lines into r. Two folding rules
// live here, and which one a field gets is a statement about what the field
// MEANS:
//
//   - LAST-WRITER-WINS for every snapshot field (model, usage, cwd, branch,
//     effort, last action). An older chunk can never out-rank a newer one, so
//     a chunk taken from the middle of a file yields the same answer the whole
//     file would.
//   - SUMMED for burnIn/burnOut, which are cumulative by definition. That is
//     equally sound under tailing — a byte offset guarantees each line is
//     parsed exactly once — but it is NOT sound over a chunk whose head was
//     skipped, which is why fileTail.partial is propagated into burnUnread.
//
// The interruption flag is neither: it is a property of the last conversation
// TURN, so non-turn records (attachments) leave it alone entirely.
//
// A line that fails to unmarshal is not guessed at (the last line of a chunk
// is routinely a half-written one), but it is not simply ignored either: if
// its top-level type can still be read and it is a turn, the turn happened,
// and an interruption recorded before it is no longer the last word.
func parseAgentLines(data []byte, r *agentReading) bool {
	return foldAgentLines(data, r, true)
}

// foldAgentLines is parseAgentLines with the one knob that distinguishes a
// chunk the read cursor has COMMITTED to from one it is only previewing.
//
// cumulative=false means "fold everything that is a snapshot, accumulate
// nothing": the caller is showing a trailing line the writer had not finished,
// which the next tick will present again. Every last-writer-wins field is
// idempotent under that repeat, and so is firstTS (first-wins: the repeat
// carries the same stamp) and lastTS (last-wins: same). burnIn/burnOut are
// not — they are the only additive fields in the whole reading — so they are
// the only ones the flag gates.
func foldAgentLines(data []byte, r *agentReading, cumulative bool) bool {
	found := false
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64*1024), scanLineLimit)
	for sc.Scan() {
		var l agentTranscriptLine
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			var kind struct {
				Type string `json:"type"`
			}
			if json.Unmarshal(sc.Bytes(), &kind) == nil && isConversationTurn(kind.Type) {
				r.interrupted = false
			}
			continue
		}
		if isConversationTurn(l.Type) {
			r.interrupted = isInterruptTurn(&l)
		}
		if l.CWD != "" {
			r.cwd, found = sanitizeText(l.CWD), true
		}
		if l.GitBranch != "" {
			r.branch, found = sanitizeText(l.GitBranch), true
		}
		if l.Effort != "" {
			r.effort, found = sanitizeText(l.Effort), true
		}
		// FIRST-WINS for firstTS (the file's opening instant, captured once
		// and then carried across every later chunk) and LAST-WINS for
		// lastTS. A line whose stamp is missing or unparseable simply does
		// not speak: it never zeroes an instant already read.
		if ts, ok := parseLineTimestamp(l.Timestamp); ok {
			if r.firstTS.IsZero() {
				r.firstTS = ts
			}
			r.lastTS, found = ts, true
		}
		u := l.Message.Usage
		if u.InputTokens != 0 || u.OutputTokens != 0 || u.CacheReadInputTokens != 0 || u.CacheCreationInputTokens != 0 {
			r.usage.Model = l.Message.Model
			r.usage.InputTokens = u.InputTokens
			r.usage.CacheCreationInputTokens = u.CacheCreationInputTokens
			r.usage.CacheReadInputTokens = u.CacheReadInputTokens
			r.usage.OutputTokens = u.OutputTokens
			if cumulative {
				r.burnIn += u.InputTokens
				r.burnOut += u.OutputTokens
			}
			found = true
		}
		// See transcriptTracker.ingest: a user line's content is either a
		// tool_result or the human's own prompt, and neither is "what this
		// agent is doing".
		if action := summarizeLastAction(l.Message.Content); action != "" && l.Type != "user" {
			r.usage.LastAction, found = action, true
		}
	}
	if sc.Err() != nil {
		// A line past scanLineLimit stops the scan mid-chunk, and the cursor
		// has already moved past it: those usage blocks are gone for good, so
		// the sums are a floor from here on. Say so rather than presenting a
		// short total as the answer. The same holds for the span — the lines
		// that were skipped could have carried the opening or the closing
		// stamp — so it is a floor from here on too.
		r.burnUnread, r.tsUnread = true, true
	}
	return found
}

// parseLineTimestamp reads a transcript line's ISO-8601 stamp. Absent, empty
// or unparseable is ok=false — "this line did not state a time" — never a zero
// instant standing in for one. The zero Time itself is rejected as well: it is
// this package's "no reading" sentinel, so a line literally claiming year 1
// must not be able to impersonate an absence (or, worse, be published as a
// real start).
func parseLineTimestamp(s string) (time.Time, bool) {
	if s == "" {
		return time.Time{}, false
	}
	ts, err := time.Parse(time.RFC3339, s)
	if err != nil || ts.IsZero() {
		return time.Time{}, false
	}
	return ts, true
}

// readingSpan turns the two instants a transcript stated into the span the
// domain publishes, and it is the one place the two ways a span can be
// unusable are handled:
//
//   - Nothing stamped: both instants stay zero, DurationRead false. The UI
//     renders "—". Never a zero duration, which is a legitimate READING (a
//     transcript with a single line spans no measurable time) and must stay
//     distinguishable from an absent one.
//   - lastTS BEFORE firstTS: the file contradicts itself (a clock that jumped
//     back, an interleaved write). Reporting the difference would be a
//     negative duration; swapping the two would invent a span the file never
//     stated. Both are refused: the span goes back to "no reading".
//   - a span longer than maxPlausibleSpan: same posture, different symptom.
func readingSpan(r agentReading) (start, last time.Time, read bool) {
	if !plausibleSpan(r.firstTS, r.lastTS) {
		return time.Time{}, time.Time{}, false
	}
	return r.firstTS, r.lastTS, !r.tsUnread
}

// maxPlausibleSpan bounds a span before it is published. A single agent
// transcript is one delegated task: minutes, occasionally hours. A span of
// years is not a long agent, it is a corrupt stamp — a container whose clock
// is at the Unix epoch, or a line dated 2099 — and because firstTS is
// FIRST-WINS and persisted for the life of the process, one such line at the
// head of a file would poison that agent forever, and wfSpan would propagate
// the same min to the whole workflow's header.
//
// It has to be caught here rather than downstream, because time.Time.Sub
// SATURATES on int64-nanosecond overflow instead of wrapping: a stamp far
// enough away yields a huge POSITIVE duration, so the negative-span guard
// never sees it and "2562047h47m" renders as a clean reading. A refused span
// renders "—", which is the honest answer for a file whose clock cannot be
// believed.
const maxPlausibleSpan = 365 * 24 * time.Hour

// plausibleSpan reports whether two instants form a span worth publishing:
// both actually read, ordered, and inside maxPlausibleSpan.
func plausibleSpan(start, last time.Time) bool {
	if start.IsZero() || last.IsZero() || last.Before(start) {
		return false
	}
	return last.Sub(start) <= maxPlausibleSpan
}

// applyReading writes an agentReading onto the domain type, in ONE place so
// the plain-subagent path and the workflow path can never drift on what each
// number means:
//
//   - TokensIn is contextTokens() — input + cache in/out of the LATEST usage
//     block, the same quantity a session card's ↑ shows. A window size.
//   - TokensOut is that same block's output_tokens. The last turn's output.
//   - BurnIn/BurnOut are the SUMS, which is the only pair anyone may add up
//     across agents. BurnRead gates them: measured on a real 29-turn agent,
//     summed output was 20766 against a last-block 1719, so publishing the
//     sum without saying whether it is complete would just move the lie.
//   - StartedAt/LastActiveAt are the transcript's own first and last stamps,
//     gated by DurationRead for exactly the reason BurnRead gates the sums.
//     readingSpan documents the two cases that yield no span at all.
func applyReading(agent *domain.SubagentInfo, r agentReading) {
	agent.Model = friendlyModelName(r.usage.Model)
	agent.Effort = r.effort
	agent.CWD = r.cwd
	agent.Branch = r.branch
	agent.LastAction = r.usage.LastAction
	agent.TokensIn = r.usage.contextTokens()
	agent.TokensOut = r.usage.OutputTokens
	agent.BurnIn, agent.BurnOut = r.burnIn, r.burnOut
	agent.BurnRead = !r.burnUnread
	agent.StartedAt, agent.LastActiveAt, agent.DurationRead = readingSpan(r)
}

type wfJournalLine struct {
	Type    string `json:"type"`
	AgentID string `json:"agentId"`
}

// parseJournalLines folds journal lines into states, LAST-WRITER-WINS for both
// record types. The journal is append-only and ordered, so the last record
// about an agent id is the current truth: started -> result -> started (the
// same agent re-run) must end at "running", not stay stuck on the earlier
// "done". Ids the journal never mentions stay absent from the map, which is
// what leaves their state "" — "no source said either way".
func parseJournalLines(data []byte, states map[string]string) {
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64*1024), scanLineLimit)
	for sc.Scan() {
		var l wfJournalLine
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			continue // one corrupt line must not void the whole journal
		}
		if l.AgentID == "" {
			continue
		}
		switch l.Type {
		case "result":
			states[l.AgentID] = domain.SubagentDone
		case "started":
			states[l.AgentID] = domain.SubagentRunning
		}
	}
}
