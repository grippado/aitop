package claude

import (
	"bufio"
	"bytes"
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

// transcriptUsage is the latest real token reading found in a session's
// own transcript — this is what actually fills the gap ccstatusline's
// usage.json leaves: it has rate limits (5h/7d) but no context-window
// size or token counts. Every Claude Code assistant turn's transcript
// line carries a real "usage" block (confirmed on this machine's actual
// session file) with these exact fields.
type transcriptUsage struct {
	Model                    string
	InputTokens              int64
	CacheCreationInputTokens int64
	CacheReadInputTokens     int64
	OutputTokens             int64
	// LastAction is a short summary of the most recent tool call or
	// thinking snippet, e.g. "🔧 Bash: go test ./..." — the same content
	// mutirao's stream-fmt.jq extracts from message.content[], just
	// condensed to one line instead of a live multi-line stream.
	LastAction string
	// Title is Claude Code's own auto-generated session title (a
	// top-level {"type":"ai-title","aiTitle":"..."} line it writes to the
	// transcript itself, re-titling as the conversation's topic shifts) —
	// the direct analog of mutirao's per-mão task title.
	Title string
}

// contextTokens is "how many tokens make up the model's context this
// turn" — input + everything cached in/out — the same quantity Claude
// Code's own statusLine hook divides by context_window_size to get a
// used-percentage. This is a real, computed approximation, not the exact
// number Claude Code's live hook would report (this adapter has no access
// to that live stream), but it's grounded in the same transcript data,
// not fabricated.
func (u transcriptUsage) contextTokens() int64 {
	return u.InputTokens + u.CacheCreationInputTokens + u.CacheReadInputTokens
}

// deriveTokenFields converts a transcriptUsage reading into the
// TokensIn/TokensOut/ContextUsedPct trio, applying the same "suppress a
// percentage that violates our own window guess" rule wherever tokens are
// derived from a transcript. A computed pct over 100% proves
// contextWindowForModel's guess is wrong for this session (observed in
// practice on a long-running one) — better to omit it than show a
// confidently wrong number. Tokens in/out don't depend on that guess and
// are always populated when usage has any reading at all.
func deriveTokenFields(usage transcriptUsage) (tokensIn, tokensOut int64, ctxPct float64, hasCtx bool) {
	tokensIn = usage.contextTokens()
	tokensOut = usage.OutputTokens
	if window := contextWindowForModel(usage.Model); window > 0 {
		if pct := float64(tokensIn) / float64(window) * 100; pct <= 100 {
			ctxPct = pct
			hasCtx = true
		}
	}
	return
}

// claudeModelPattern matches Claude's own API model id shape, e.g.
// "claude-opus-4-8" or "claude-sonnet-5" — confirmed on this machine's
// real transcripts, alongside "<synthetic>", a special internal marker
// some transcript lines carry that is NOT a real model (friendlyModelName
// deliberately returns "" for it: the regex just doesn't match).
var claudeModelPattern = regexp.MustCompile(`^claude-([a-z]+)-(\d+)(?:-(\d+))?$`)

// friendlyModelName turns a raw model id into the short display label
// cards show in their tool pill, e.g. "claude-opus-4-8" -> "opus 4.8",
// "claude-sonnet-5" -> "sonnet 5". Returns "" for anything that doesn't
// match this shape rather than showing a raw/internal id verbatim.
func friendlyModelName(model string) string {
	m := claudeModelPattern.FindStringSubmatch(model)
	if m == nil {
		return ""
	}
	if m[3] == "" {
		return m[1] + " " + m[2]
	}
	return m[1] + " " + m[2] + "." + m[3]
}

// contextWindowForModel is a best-effort lookup, corrected once already:
// this adapter originally guessed 200k and got a nonsensical 297% on a
// real long-running session. Checking that same session's token count
// against 1,000,000 instead (826034 / 1000000 = 82.6%) matches a
// reference reading of "817k/1000k (82%)" almost exactly (the small
// delta is just the session growing between the two readings) — so 1M is
// now the default. Still a guess, not read from Claude Code itself, and
// still subject to deriveTokenFields' >100% suppression if some other
// model's real window turns out smaller.
func contextWindowForModel(model string) int64 {
	return 1_000_000
}

// projectsScanEveryNMisses is how often resolvePath's projects/-listing
// fallback may be retried for a session it has already failed to place. At the
// adapter's 2s tick that is roughly once a minute.
const projectsScanEveryNMisses = 30

// contentBlock mirrors one entry of message.content[] — confirmed shape
// on this machine's real transcripts: {"type":"tool_use","name":"Bash",
// "input":{"command":"..."}} or {"type":"text","text":"..."}. Same
// fields mutirao's stream-fmt.jq reads (input.file_path // .command //
// .pattern // .description // .path).
type contentBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
	Name string `json:"name"`
	// synthesized is set (never by JSON, the field is unexported) when this
	// block was manufactured by contentBlocks.UnmarshalJSON out of a
	// STRING content, i.e. it is not a block the harness actually wrote.
	// Readers that match on an exact harness-written marker must refuse a
	// synthesized block — see isInterruptTurn.
	synthesized bool
	Input       struct {
		FilePath    string `json:"file_path"`
		Command     string `json:"command"`
		Pattern     string `json:"pattern"`
		Description string `json:"description"`
		Path        string `json:"path"`
	} `json:"input"`
}

// contentBlocks is message.content[], which the harness writes in TWO shapes:
// an array of blocks (every assistant turn, and every user turn carrying a
// tool_result) and a bare STRING (a user turn typed as plain text — verified
// on this machine: one such line in every workflow agent transcript, the
// agent's own opening prompt).
//
// Decoding it as []contentBlock alone made encoding/json fail the WHOLE line,
// so those turns were silently dropped. That is not a cosmetic loss: any rule
// phrased over "the last line of the transcript" (the interruption marker,
// see isInterruptTurn) would be answered from a line that is not the last one.
// So the string form is accepted and normalized into one text block, flagged
// synthesized so an exact-marker match can still refuse it.
type contentBlocks []contentBlock

func (c *contentBlocks) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimLeft(data, " \t\r\n")
	if len(trimmed) > 0 && trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return err
		}
		*c = contentBlocks{{Type: "text", Text: s, synthesized: true}}
		return nil
	}
	var blocks []contentBlock
	if err := json.Unmarshal(data, &blocks); err != nil {
		return err
	}
	*c = blocks
	return nil
}

type transcriptLine struct {
	Type    string `json:"type"`    // top-level: "assistant", "user", "ai-title", "bridge-session", ...
	AiTitle string `json:"aiTitle"` // populated only when Type == "ai-title"
	Message struct {
		Model   string        `json:"model"`
		Content contentBlocks `json:"content"`
		Usage   struct {
			InputTokens              int64 `json:"input_tokens"`
			CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
			CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
			OutputTokens             int64 `json:"output_tokens"`
		} `json:"usage"`
	} `json:"message"`
}

// summarizeLastAction condenses the LAST content block of a turn into a
// short description — mirrors mutirao's tool_use/text handling, minus the
// live multi-line stream (aitop polls a snapshot, it doesn't tail a
// pane). Returns "" for block types with nothing worth summarizing
// (e.g. empty text, or a type this adapter doesn't recognize). Text is
// only lightly clamped here (200 runes) — actual line-wrapping to fit the
// card is the UI layer's job (internal/ui/panes/cards), which knows the
// real available width and line budget.
func summarizeLastAction(blocks []contentBlock) string {
	if len(blocks) == 0 {
		return ""
	}
	b := blocks[len(blocks)-1]
	switch b.Type {
	case "tool_use":
		name := b.Name
		if name == "" {
			name = "tool"
		}
		detail := firstNonEmpty(b.Input.FilePath, b.Input.Command, b.Input.Pattern, b.Input.Description, b.Input.Path)
		if detail == "" {
			return "🔧 " + name
		}
		return "🔧 " + name + ": " + clampText(detail, 200)
	case "text":
		txt := strings.TrimSpace(b.Text)
		if txt == "" {
			return ""
		}
		return "💭 " + clampText(txt, 200)
	default:
		return ""
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// sanitizeText strips the control characters out of a string that came off
// disk before it can reach a terminal.
//
// Why this is not paranoia: every display string this adapter produces is
// content an agent wrote — a tool command it chose to run, a description it
// generated, a workflow script's meta literal. An agent under prompt
// injection can put a real ESC byte in any of them (the harness JSON-encodes
// it as a JSON \u001b escape and encoding/json hands us the raw byte back),
// and aitop draws that straight into the terminal of whoever is WATCHING:
// ESC[2J clears their screen, ESC]0; retitles their window, OSC 8 plants a
// link that lies about where it goes. strings.Fields does not help here —
// ESC is not a space.
//
// So: C0 (except the whitespace that clampText is about to collapse anyway),
// DEL, and the C1 range U+0080-U+009F are dropped outright. Nothing is
// escaped or substituted — a control byte is not information aitop has any
// reason to render, and dropping it cannot change the meaning of the text
// around it.
func sanitizeText(s string) string {
	if strings.IndexFunc(s, isControlRune) < 0 {
		return s // overwhelmingly the common case: nothing to do, no alloc
	}
	return strings.Map(func(r rune) rune {
		if isControlRune(r) {
			return -1
		}
		return r
	}, s)
}

func isControlRune(r rune) bool {
	switch r {
	case '\t', '\n', '\r':
		return false // collapsed to a space by clampText / strings.Fields
	}
	return r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f)
}

// clampText sanitizes (see sanitizeText), collapses whitespace/newlines
// (mirrors mutirao's gsub("\\s+";" ")) and truncates to n runes with an
// ellipsis.
func clampText(s string, n int) string {
	s = strings.Join(strings.Fields(sanitizeText(s)), " ")
	r := []rune(s)
	if len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// transcriptTracker tail-follows each session's transcript file for its
// most recent token usage, mirroring the byte-offset + rotation-safe
// approach used for Cursor's process-monitor log: only new bytes are
// read each call, and a shrink/rotation resets the offset instead of
// seeking into garbage.
type transcriptTracker struct {
	mu    sync.Mutex
	paths map[string]string // sessionID -> resolved transcript path, cached (doesn't move)
	// misses counts how many times resolvePath has failed for a session, so
	// the projects/-listing fallback can be RATE-LIMITED rather than paid on
	// every tick forever. A session whose transcript is nowhere to be found
	// (measured on a real machine: one such session, 1 ReadDir + ~30 Stats,
	// every single tick) otherwise costs more than everything this adapter
	// does on purpose. Rate-limited and not cached-forever because the
	// answer can legitimately appear later: a just-started session's
	// transcript is written a moment after its session file.
	misses  map[string]int
	sizes   map[string]int64 // sessionID -> file size as of last read (detects shrink)
	offsets map[string]int64
	latest  map[string]transcriptUsage
}

func newTranscriptTracker() *transcriptTracker {
	return &transcriptTracker{
		paths:   map[string]string{},
		misses:  map[string]int{},
		sizes:   map[string]int64{},
		offsets: map[string]int64{},
		latest:  map[string]transcriptUsage{},
	}
}

// usageFor returns the latest known usage for sessionID, tailing its
// transcript for any new data first. ok=false means no usage line has
// ever been found for this session (not "zero usage" — genuinely no
// reading yet).
func (t *transcriptTracker) usageFor(configDir, cwd, sessionID string) (transcriptUsage, bool) {
	path := t.resolvePath(configDir, cwd, sessionID)
	if path == "" {
		return t.get(sessionID)
	}

	info, err := reader.Stat(path)
	if err != nil {
		return t.get(sessionID)
	}
	size := info.Size()

	t.mu.Lock()
	offset := t.offsets[sessionID]
	if t.sizes[sessionID] > size {
		offset = 0 // rotated/truncated since we last looked
	}
	t.mu.Unlock()

	if size > offset {
		data, newSize, err := reader.ReadFrom(path, offset)
		if err == nil {
			t.ingest(sessionID, data)
			t.mu.Lock()
			t.offsets[sessionID] = newSize
			t.sizes[sessionID] = newSize
			t.mu.Unlock()
		}
	}

	return t.get(sessionID)
}

func (t *transcriptTracker) get(sessionID string) (transcriptUsage, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	u, ok := t.latest[sessionID]
	return u, ok
}

func (t *transcriptTracker) ingest(sessionID string, data []byte) {
	t.mu.Lock()
	found := t.latest[sessionID] // preserve whatever was already known
	t.mu.Unlock()
	have := false

	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		var l transcriptLine
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			continue
		}

		if l.Type == "ai-title" && l.AiTitle != "" {
			found.Title = clampText(l.AiTitle, 200)
			have = true
		}

		u := l.Message.Usage
		if u.InputTokens != 0 || u.OutputTokens != 0 || u.CacheReadInputTokens != 0 || u.CacheCreationInputTokens != 0 {
			found.Model = l.Message.Model
			found.InputTokens = u.InputTokens
			found.CacheCreationInputTokens = u.CacheCreationInputTokens
			found.CacheReadInputTokens = u.CacheReadInputTokens
			found.OutputTokens = u.OutputTokens
			have = true
		}

		// Deliberately not fed from "user" lines. Those carry either
		// tool_result blocks (which summarizeLastAction already ignores) or,
		// since contentBlocks learned to decode the string form, the user's
		// own prompt — and LastAction is contracted to be what the AGENT is
		// doing, not what the human typed.
		if action := summarizeLastAction(l.Message.Content); action != "" && l.Type != "user" {
			found.LastAction = action
			have = true
		}
	}
	if !have {
		return
	}
	t.mu.Lock()
	t.latest[sessionID] = found
	t.mu.Unlock()
}

// resolvePath finds a session's transcript under
// <configDir>/projects/<encoded-cwd>/<sessionID>.jsonl. The encoded-cwd
// guess (cwd with every "/" replaced by "-") is Claude Code's usual
// convention and avoids a directory scan in the common case; if that
// exact file doesn't exist, a bounded fallback lists projects/ once and
// checks each project dir for <sessionID>.jsonl directly (no deeper
// recursion). Resolved paths are cached — a transcript's location never
// changes for the life of a session.
//
// sessionID comes off disk (sessions/<pid>.json), so it is checked with
// safePathSegment before it is ever spliced into a path: filepath.Join
// normalizes "..", and a sessionId of "../../.." would otherwise walk this
// lookup out of projects/ and into the config root, where .credentials.json
// lives. Same guard, same reason, as sessionSubtree in activity.go.
func (t *transcriptTracker) resolvePath(configDir, cwd, sessionID string) string {
	if !safePathSegment(sessionID) {
		return ""
	}
	t.mu.Lock()
	if p, ok := t.paths[sessionID]; ok {
		t.mu.Unlock()
		return p
	}
	misses := t.misses[sessionID]
	t.misses[sessionID] = misses + 1
	t.mu.Unlock()

	projectsDir := filepath.Join(configDir, "projects")

	if cwd != "" {
		guess := filepath.Join(projectsDir, strings.ReplaceAll(cwd, "/", "-"), sessionID+".jsonl")
		if _, err := reader.Stat(guess); err == nil {
			t.mu.Lock()
			t.paths[sessionID] = guess
			delete(t.misses, sessionID)
			t.mu.Unlock()
			return guess
		}
	}

	// The fallback below is the expensive half (one ReadDir of projects/ plus
	// a Stat per project dir). The direct guess above is retried every tick —
	// it is one Stat — but this one is retried only every
	// projectsScanEveryNMisses ticks, so a session with no transcript at all
	// degrades to that same single Stat instead of scanning forever.
	if misses%projectsScanEveryNMisses != 0 {
		return ""
	}

	entries, err := reader.ReadDir(projectsDir)
	if err != nil {
		return ""
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		candidate := filepath.Join(projectsDir, e.Name(), sessionID+".jsonl")
		if _, err := reader.Stat(candidate); err == nil {
			t.mu.Lock()
			t.paths[sessionID] = candidate
			delete(t.misses, sessionID)
			t.mu.Unlock()
			return candidate
		}
	}
	return ""
}
