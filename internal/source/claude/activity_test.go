package claude

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/grippado/aitop/internal/domain"
)

// credentialsFile is the file this whole package's path discipline exists to
// keep unreachable: ~/.claude/.credentials.json holds the OAuth tokens for the
// user's Claude account.
const credentialsFile = ".credentials.json"

// TestNoDirectoryWalkOverClaudeHome mirrors codex/allowlist_test.go: the
// claude adapter now derives far more paths than it used to (RFC 0004's
// subagent/workflow tree), so the same CI guard is worth its keep here. A
// Walk/Glob anywhere under ~/.claude is what would let a future change slurp
// .credentials.json by accident.
func TestNoDirectoryWalkOverClaudeHome(t *testing.T) {
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	forbidden := []string{"filepath.Walk", "filepath.WalkDir", "filepath.Glob", "os.Glob"}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range forbidden {
			if strings.Contains(string(raw), f) {
				t.Fatalf("%s contains forbidden directory-walk pattern %q — this adapter must only ever open paths it derived from a session id it already resolved", e.Name(), f)
			}
		}
	}
}

// TestOnlyRunnerTouchesTheFilesystem pins golden invariant 3 now that two new
// readers were added: runner.go is the sole file allowed to call os.* for
// files. Everything else goes through the package Reader, which is what makes
// every test above able to assert the exact set of paths a tick opens.
func TestOnlyRunnerTouchesTheFilesystem(t *testing.T) {
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	forbidden := []string{"os.ReadFile(", "os.ReadDir(", "os.Stat(", "os.Open("}
	for _, e := range entries {
		if e.IsDir() || e.Name() == "runner.go" || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range forbidden {
			if strings.Contains(string(raw), f) {
				t.Fatalf("%s calls %s directly; only runner.go may touch the filesystem", e.Name(), f)
			}
		}
	}
}

// TestSessions_HostileSessionFileNeverEscapesProjects is the functional half
// of the guard above. sessions/<pid>.json is written by another process and
// carries both halves of every path this adapter builds; filepath.Join
// normalizes "..", so a hostile sessionId/cwd pair would otherwise walk the
// activity readers out of projects/ and straight at the config root.
//
// Nothing the adapter opens may leave <configDir>/projects/, and nothing may
// name the credentials file.
func TestSessions_HostileSessionFileNeverEscapesProjects(t *testing.T) {
	configDir := "/home/test/.claude"
	f := &fakeReader{
		dirs: map[string][]string{configDir + "/sessions": {"1.json", "2.json", "3.json"}},
		files: map[string][]byte{
			configDir + "/sessions/1.json": []byte(`{"pid":1,"sessionId":"../../..","cwd":"/x","status":"idle"}`),
			configDir + "/sessions/2.json": []byte(`{"pid":2,"sessionId":"../..","cwd":"..","status":"idle"}`),
			configDir + "/sessions/3.json": []byte(`{"pid":3,"sessionId":"ok-1","cwd":"/x/../../..","status":"idle"}`),
		},
	}
	withFakeReader(t, f)
	withFakePpid(t, map[int]int{})
	withFakeAlive(t, map[int]bool{})

	a := &Adapter{configDir: configDir, transcript: newTranscriptTracker(), activity: newActivityTracker()}
	sessions, _ := a.Sessions(context.Background())
	if len(sessions) != 3 {
		t.Fatalf("expected the 3 session files to still be reported, got %d", len(sessions))
	}
	for _, s := range sessions {
		if len(s.Subagents) != 0 || len(s.Workflows) != 0 {
			t.Fatalf("session %q reported activity from a path it should never have built: %+v", s.ID, s)
		}
	}

	projects := configDir + "/projects"
	var opened []string
	opened = append(opened, f.statCalls...)
	opened = append(opened, f.readDirCalls...)
	opened = append(opened, f.readFileCalls...)
	for _, p := range opened {
		if strings.Contains(p, credentialsFile) {
			t.Fatalf("the adapter tried to open %q", p)
		}
		if strings.HasPrefix(p, configDir+"/sessions") {
			continue // the one directory Detect() already gates
		}
		clean := filepath.Clean(p)
		if clean != projects && !strings.HasPrefix(clean, projects+"/") {
			t.Fatalf("path %q (clean: %q) escapes %q — a session file must never steer a read out of projects/", p, clean, projects)
		}
	}
}

// A tick must not re-read what it already read. Before the tracker existed,
// every agent transcript of every workflow of every session was read IN FULL
// every 2s; with six agents of a few MB each that is enough to blow the
// collector's 500ms budget and stall the whole snapshot, not just this
// adapter.
func TestSessions_SecondTickRereadsNothing(t *testing.T) {
	configDir := "/home/test/.claude"
	sid := "sess-1"
	root := configDir + "/projects/-w-p/" + sid
	line := `{"type":"assistant","cwd":"/w/p","gitBranch":"main","effort":"high",` +
		`"message":{"model":"claude-opus-5","content":[{"type":"tool_use","name":"Bash","input":{"command":"go test ./..."}}],` +
		`"usage":{"input_tokens":100,"cache_read_input_tokens":900,"output_tokens":50}}}` + "\n"

	f := &fakeReader{
		dirs: map[string][]string{
			configDir + "/sessions":            {"7.json"},
			configDir + "/projects":            {"-w-p"},
			configDir + "/projects/-w-p":       {sid},
			root:                               {"subagents"},
			root + "/subagents":                {"agent-a1.jsonl", "workflows"},
			root + "/subagents/workflows":      {"wf_1"},
			root + "/subagents/workflows/wf_1": {"agent-a2.jsonl", "journal.jsonl"},
		},
		files: map[string][]byte{
			configDir + "/sessions/7.json":                    []byte(`{"pid":7,"sessionId":"` + sid + `","cwd":"/w/p","status":"busy"}`),
			root + "/subagents/agent-a1.jsonl":                []byte(line),
			root + "/subagents/workflows/wf_1/agent-a2.jsonl": []byte(line),
			root + "/subagents/workflows/wf_1/journal.jsonl":  []byte(`{"type":"started","agentId":"a2"}` + "\n"),
		},
	}
	withFakeReader(t, f)
	withFakePpid(t, map[int]int{})
	withFakeAlive(t, map[int]bool{7: true})

	a := &Adapter{configDir: configDir, transcript: newTranscriptTracker(), activity: newActivityTracker()}
	if _, err := a.Sessions(context.Background()); err != nil {
		t.Fatal(err)
	}
	firstTick := f.readFromBytes
	if firstTick <= 0 {
		t.Fatalf("first tick read %d bytes; expected it to actually read the tree", firstTick)
	}

	f.readFromBytes = 0
	sessions, _ := a.Sessions(context.Background())
	if f.readFromBytes != 0 {
		t.Fatalf("second tick re-read %d bytes of unchanged files; the tail cursor must make it free", f.readFromBytes)
	}

	// And the readings survive the tick that read nothing new.
	s := sessions[0]
	if len(s.Subagents) != 1 || s.Subagents[0].TokensIn != 1000 || s.Subagents[0].Model != "opus 5" {
		t.Fatalf("cached subagent reading lost across ticks: %+v", s.Subagents)
	}
	if len(s.Workflows) != 1 || len(s.Workflows[0].Agents) != 1 {
		t.Fatalf("cached workflow reading lost across ticks: %+v", s.Workflows)
	}
	if got := s.Workflows[0].Agents[0].State; got != domain.SubagentRunning {
		t.Fatalf("workflow agent state = %q after a second tick, want running", got)
	}
}

// A file that shrank was rotated or rewritten: everything derived from the
// bytes that are gone is void, and the tracker must re-read from zero rather
// than keep a reading no file backs any more.
func TestActivityTracker_TruncatedFileIsRereadFromScratch(t *testing.T) {
	path := "/x/agent-a.jsonl"
	first := `{"type":"assistant","message":{"model":"claude-opus-5","usage":{"input_tokens":500,"output_tokens":9}}}` + "\n"
	f := &fakeReader{files: map[string][]byte{path: []byte(first)}}
	withFakeReader(t, f)

	tr := newActivityTracker()
	r, ok := tr.agentReadingFor(path)
	if !ok || r.usage.InputTokens != 500 {
		t.Fatalf("first read = %+v ok=%v", r, ok)
	}

	// Strictly shorter, so the shrink is unambiguous — the same signal
	// transcript.go's own tail uses.
	f.files[path] = []byte(`{"message":{"model":"claude-sonnet-5","usage":{"input_tokens":7,"output_tokens":1}}}` + "\n")
	r, ok = tr.agentReadingFor(path)
	if !ok {
		t.Fatal("read after truncation failed")
	}
	if r.usage.InputTokens != 7 || r.usage.Model != "claude-sonnet-5" {
		t.Fatalf("after truncation the tracker kept a stale reading: %+v", r)
	}
}

// The tracker must not accumulate an entry per file it ever saw: sessions and
// workflows come and go, and a long-running aitop would otherwise hold the
// readings of every agent that ever ran on the machine.
func TestActivityTracker_EvictsFilesAPassDidNotTouch(t *testing.T) {
	f := &fakeReader{files: map[string][]byte{
		"/x/agent-a.jsonl": []byte("{}\n"),
		"/x/agent-b.jsonl": []byte("{}\n"),
	}}
	withFakeReader(t, f)

	tr := newActivityTracker()
	tr.beginPass()
	tr.agentReadingFor("/x/agent-a.jsonl")
	tr.agentReadingFor("/x/agent-b.jsonl")
	tr.endPass()
	if len(tr.agents) != 2 {
		t.Fatalf("expected both files tracked, got %d", len(tr.agents))
	}

	tr.beginPass()
	tr.agentReadingFor("/x/agent-a.jsonl")
	tr.endPass()
	if len(tr.agents) != 1 {
		t.Fatalf("expected the untouched file evicted, tracker holds %d", len(tr.agents))
	}
	if _, ok := tr.agents["/x/agent-a.jsonl"]; !ok {
		t.Fatal("the file the pass DID touch was evicted instead")
	}
}

// readCapped refuses rather than truncates: half a workflow script parsed as
// if it were the whole one could report a name/description that the file
// doesn't actually declare.
func TestReadCapped_RefusesInsteadOfTruncating(t *testing.T) {
	f := &fakeReader{files: map[string][]byte{"/x/big.js": []byte(strings.Repeat("a", 100))}}
	withFakeReader(t, f)

	if _, err := readCapped("/x/big.js", 99); err != errTooLarge {
		t.Fatalf("err = %v, want errTooLarge", err)
	}
	got, err := readCapped("/x/big.js", 100)
	if err != nil || len(got) != 100 {
		t.Fatalf("readCapped within the cap = %d bytes, err %v", len(got), err)
	}
}

// stampedLine is one agent transcript line carrying a timestamp and a usage
// block — the exact two things a span reading and a burn reading come from.
func stampedLine(ts string, out int64) string {
	return `{"type":"assistant","timestamp":"` + ts + `",` +
		`"message":{"model":"claude-opus-5","usage":{"input_tokens":1,"output_tokens":` +
		strconv.FormatInt(out, 10) + `}}}` + "\n"
}

// The span is first-stamp to last-stamp, which is precisely what the CLI's own
// /workflows board reports (verified: 3m08s for agent a14af72b8 of workflow
// wf_76eee709-00f, to the second).
func TestParseAgentLines_SpanIsFirstToLastTimestamp(t *testing.T) {
	lines := stampedLine("2026-07-25T16:20:24Z", 3) +
		stampedLine("2026-07-25T16:21:00Z", 4) +
		stampedLine("2026-07-25T16:23:32Z", 5)

	var r agentReading
	parseAgentLines([]byte(lines), &r)

	var agent domain.SubagentInfo
	applyReading(&agent, r)
	if !agent.DurationRead {
		t.Fatal("DurationRead = false for a transcript read whole from byte 0")
	}
	if got := agent.LastActiveAt.Sub(agent.StartedAt); got != 3*time.Minute+8*time.Second {
		t.Fatalf("span = %v, want 3m08s (last stamp minus first)", got)
	}
	if !agent.StartedAt.Equal(time.Date(2026, 7, 25, 16, 20, 24, 0, time.UTC)) {
		t.Fatalf("StartedAt = %v, want the FIRST line's stamp", agent.StartedAt)
	}
}

// THE tailing trap. After the first pass the tracker only ever sees appended
// bytes, so a field taken from the file's FIRST line has to be persisted per
// file the way the burn sums already are. Without that, the span silently
// becomes "the last chunk" one tick after it was right — and the regression
// only shows up several ticks in, which is exactly when nobody is looking.
func TestAgentReadingFor_IncrementalPassKeepsTheOpeningTimestamp(t *testing.T) {
	path := "/x/agent-a1.jsonl"
	head := stampedLine("2026-07-25T16:20:24Z", 3) + stampedLine("2026-07-25T16:21:00Z", 4)
	f := &fakeReader{files: map[string][]byte{path: []byte(head)}}
	withFakeReader(t, f)

	tr := newActivityTracker()
	tr.beginPass()
	if _, ok := tr.agentReadingFor(path); !ok {
		t.Fatal("first pass could not read the transcript")
	}
	tr.endPass()

	// The writer appends; the next pass may only pay for what was appended.
	tail := stampedLine("2026-07-25T16:23:32Z", 5)
	f.files[path] = []byte(head + tail)
	f.readFromBytes = 0

	tr.beginPass()
	r, ok := tr.agentReadingFor(path)
	tr.endPass()
	if !ok {
		t.Fatal("second pass could not read the transcript")
	}
	if f.readFromBytes != int64(len(tail)) {
		t.Fatalf("second pass read %d bytes, want only the %d appended ones",
			f.readFromBytes, len(tail))
	}

	var agent domain.SubagentInfo
	applyReading(&agent, r)
	if !agent.StartedAt.Equal(time.Date(2026, 7, 25, 16, 20, 24, 0, time.UTC)) {
		t.Fatalf("StartedAt = %v after an incremental pass; the opening stamp was lost", agent.StartedAt)
	}
	if got := agent.LastActiveAt.Sub(agent.StartedAt); got != 3*time.Minute+8*time.Second {
		t.Fatalf("span after the incremental pass = %v, want 3m08s", got)
	}
	if !agent.DurationRead {
		t.Fatal("DurationRead = false although every byte of the file was parsed")
	}
}

// A transcript first seen past the tail cap never had its head read, so its
// opening stamp is some later line's: the span is a FLOOR. Publishing it as
// the total would move the understatement rather than fix it — the same rule
// BurnRead already encodes for the sums.
func TestAgentReadingFor_HeadSkippedTranscriptMakesSpanAFloor(t *testing.T) {
	path := "/x/agent-a1.jsonl"
	tail := stampedLine("2026-07-25T16:22:00Z", 3) + stampedLine("2026-07-25T16:23:32Z", 4)
	big := strings.Repeat(strings.Repeat("x", 127)+"\n", (maxTailFirstRead/128)+16) + tail
	f := &fakeReader{files: map[string][]byte{path: []byte(big)}}
	withFakeReader(t, f)

	tr := newActivityTracker()
	tr.beginPass()
	r, ok := tr.agentReadingFor(path)
	if !ok {
		t.Fatal("agentReadingFor() could not read the transcript")
	}
	if !r.tsUnread {
		t.Fatal("tsUnread = false for a transcript whose head was never read")
	}

	var agent domain.SubagentInfo
	applyReading(&agent, r)
	if agent.DurationRead {
		t.Fatal("DurationRead = true on a head-skipped reading; a floor would be presented as a total")
	}
	// The floor is still worth publishing — it is a real lower bound — but
	// only alongside the flag that says so.
	if got := agent.LastActiveAt.Sub(agent.StartedAt); got != 92*time.Second {
		t.Fatalf("floor span = %v, want the 1m32s actually covered by the bytes read", got)
	}
}

// No stamp anywhere is "—", and it must stay distinguishable from the real
// reading of a transcript that spans no measurable time. Zero is never a
// placeholder here.
func TestApplyReading_UnstampedTranscriptHasNoSpanAtAll(t *testing.T) {
	var r agentReading
	parseAgentLines([]byte(`{"type":"assistant","message":{"usage":{"input_tokens":1,"output_tokens":2}}}`+"\n"), &r)

	var agent domain.SubagentInfo
	applyReading(&agent, r)
	if !agent.StartedAt.IsZero() || !agent.LastActiveAt.IsZero() {
		t.Fatalf("unstamped transcript produced instants %v/%v", agent.StartedAt, agent.LastActiveAt)
	}
	if agent.DurationRead {
		t.Fatal("DurationRead = true with nothing read; the UI would render a fabricated 0s")
	}

	// And the honest zero-length span is NOT the same thing: one stamped
	// line is a real reading of "no measurable time".
	var single agentReading
	parseAgentLines([]byte(stampedLine("2026-07-25T16:20:24Z", 1)), &single)
	var one domain.SubagentInfo
	applyReading(&one, single)
	if !one.DurationRead || one.StartedAt.IsZero() || !one.LastActiveAt.Equal(one.StartedAt) {
		t.Fatalf("single-stamp reading = %v..%v read=%v, want a real zero-length span",
			one.StartedAt, one.LastActiveAt, one.DurationRead)
	}
}

// A file whose last stamp precedes its first contradicts itself (a clock that
// jumped back, an interleaved write). Reporting the difference would be a
// negative duration; swapping the two would invent a span nothing stated.
func TestApplyReading_EndBeforeStartYieldsNoSpanNotANegativeOne(t *testing.T) {
	lines := stampedLine("2026-07-25T16:23:32Z", 3) + stampedLine("2026-07-25T16:20:24Z", 4)

	var r agentReading
	parseAgentLines([]byte(lines), &r)
	if r.lastTS.After(r.firstTS) {
		t.Fatal("test setup no longer produces an out-of-order transcript")
	}

	var agent domain.SubagentInfo
	applyReading(&agent, r)
	if !agent.StartedAt.IsZero() || !agent.LastActiveAt.IsZero() || agent.DurationRead {
		t.Fatalf("contradictory stamps produced %v..%v read=%v, want no span at all",
			agent.StartedAt, agent.LastActiveAt, agent.DurationRead)
	}
	if d := agent.LastActiveAt.Sub(agent.StartedAt); d < 0 {
		t.Fatalf("negative duration %v reached the domain", d)
	}
}

// A malformed or absent stamp on one line does not void the instants already
// read from the lines around it.
func TestParseAgentLines_UnparseableStampNeverClobbersTheSpan(t *testing.T) {
	lines := stampedLine("2026-07-25T16:20:24Z", 3) +
		`{"type":"assistant","timestamp":"yesterday","message":{"usage":{"output_tokens":1}}}` + "\n" +
		`{"type":"assistant","timestamp":"","message":{"usage":{"output_tokens":1}}}` + "\n" +
		stampedLine("2026-07-25T16:23:32Z", 5)

	var r agentReading
	parseAgentLines([]byte(lines), &r)
	var agent domain.SubagentInfo
	applyReading(&agent, r)
	if got := agent.LastActiveAt.Sub(agent.StartedAt); got != 3*time.Minute+8*time.Second {
		t.Fatalf("span = %v, want the 3m08s the two READABLE stamps state", got)
	}
	if !agent.DurationRead {
		t.Fatal("DurationRead = false; an unreadable line is not an unread head")
	}
}

// TestAgentReadingFor_UnterminatedLineIsNeverCountedTwice is the double-count
// regression, and it lands on the one field in this whole reading that is
// ADDITIVE — so a repeat is not a harmless re-fold, it is a total that grows
// past what the file says while BurnRead keeps claiming it was read whole.
//
// tailBytes deliberately RETURNS a trailing line the writer had not
// newline-terminated yet (so a file that never ends in "\n" is still readable)
// without consuming it. Folding that line's usage block on the tick that saw
// it half-written and again on the tick that saw it whole reported 300 output
// tokens for a file whose true total is 200 — measured against the real
// tracker before the fix.
func TestAgentReadingFor_UnterminatedLineIsNeverCountedTwice(t *testing.T) {
	path := "/x/agent-a1.jsonl"
	first := stampedLine("2026-07-25T16:20:24Z", 100)
	second := stampedLine("2026-07-25T16:21:00Z", 100)
	unterminated := strings.TrimSuffix(second, "\n")

	f := &fakeReader{files: map[string][]byte{path: []byte(first + unterminated)}}
	withFakeReader(t, f)
	tr := newActivityTracker()

	tr.beginPass()
	r, ok := tr.agentReadingFor(path)
	tr.endPass()
	if !ok {
		t.Fatal("first pass could not read the transcript")
	}
	// 100, not 200: an unterminated line is not a record yet. The alternative
	// — count it now and count it again when the newline lands — is the bug,
	// and it published 300 for a file whose true total is 200. Deferring by
	// one tick self-corrects; over-counting never does.
	if r.burnOut != 100 {
		t.Fatalf("pass 1 burnOut = %d, want 100 — only the committed line is a record", r.burnOut)
	}

	// The writer finishes the line. The tracker sees it again; it must not add
	// it again.
	f.files[path] = []byte(first + second)
	tr.beginPass()
	r, _ = tr.agentReadingFor(path)
	tr.endPass()
	if r.burnOut != 200 {
		t.Fatalf("pass 2 burnOut = %d, want 200 — the newline arriving is not 100 more tokens", r.burnOut)
	}
	if r.burnUnread {
		t.Fatal("burnUnread = true: nothing was skipped, the sum is a real total and must be published as one")
	}

	// And a genuinely new line still lands.
	f.files[path] = []byte(first + second + stampedLine("2026-07-25T16:23:32Z", 50))
	tr.beginPass()
	r, _ = tr.agentReadingFor(path)
	tr.endPass()
	if r.burnOut != 250 {
		t.Fatalf("pass 3 burnOut = %d, want 250 — a real append must still be counted", r.burnOut)
	}
}

// TestAgentReadingFor_UnterminatedLineStillSpeaksForSnapshotFields: the split
// gates the ADDITIVE fields only. A tentative line's model/usage/stamps are
// last-writer-wins (and firstTS first-wins), all idempotent under the repeat,
// so a file whose only line has no trailing newline must still be readable —
// that is why tailBytes returns it at all.
func TestAgentReadingFor_UnterminatedLineStillSpeaksForSnapshotFields(t *testing.T) {
	path := "/x/agent-a1.jsonl"
	only := strings.TrimSuffix(stampedLine("2026-07-25T16:20:24Z", 7), "\n")
	f := &fakeReader{files: map[string][]byte{path: []byte(only)}}
	withFakeReader(t, f)

	tr := newActivityTracker()
	tr.beginPass()
	r, ok := tr.agentReadingFor(path)
	tr.endPass()
	if !ok {
		t.Fatal("could not read the transcript")
	}
	if r.usage.Model != "claude-opus-5" {
		t.Fatalf("model = %q, a file with no trailing newline must still be readable", r.usage.Model)
	}
	if r.firstTS.IsZero() || !r.firstTS.Equal(r.lastTS) {
		t.Fatalf("span = (%v, %v), want the single line's stamp on both ends", r.firstTS, r.lastTS)
	}
}

// TestReadingSpan_AnAbsurdSpanIsRefused: parseLineTimestamp accepts any
// well-formed RFC3339, so a container with a broken clock can stamp a line
// with 1970 or 2099. firstTS is FIRST-WINS and persisted for the life of the
// process, so one such line at the head of a file poisons that agent forever
// — and time.Time.Sub saturates rather than overflowing, so the inverted-span
// guard never sees it and "2562047h47m" comes out looking like a reading.
func TestReadingSpan_AnAbsurdSpanIsRefused(t *testing.T) {
	start := time.Date(2026, 7, 25, 16, 20, 24, 0, time.UTC)
	cases := []struct {
		name        string
		first, last time.Time
	}{
		{"a stamp from the far future", start, time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)},
		{"a head stamped at the epoch", time.Date(1970, 1, 1, 0, 0, 1, 0, time.UTC), start},
		{"just past the bound", start, start.Add(maxPlausibleSpan + time.Second)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, l, read := readingSpan(agentReading{firstTS: tc.first, lastTS: tc.last})
			if !s.IsZero() || !l.IsZero() || read {
				t.Fatalf("readingSpan() = (%v, %v, %v), want no reading at all", s, l, read)
			}
		})
	}
	// Right at the bound is still a reading: this refuses corrupt clocks, not
	// long work.
	if _, _, read := readingSpan(agentReading{firstTS: start, lastTS: start.Add(maxPlausibleSpan)}); !read {
		t.Fatal("readingSpan() refused a span exactly at the bound")
	}
}
