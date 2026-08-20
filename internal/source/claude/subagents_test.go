package claude

import (
	"strconv"
	"testing"

	"github.com/grippado/aitop/internal/domain"
)

const (
	testConfigDir  = "/home/test/.claude"
	testSessionID  = "16e72793"
	testSubagents  = testConfigDir + "/projects/-w-p/" + testSessionID + "/subagents"
	testSessionCWD = "/w/p"
)

// assistantLine is one realistic agent-transcript assistant turn — the
// exact line shape confirmed on disk (isSidechain + agentId + the parent
// sessionId, plus effort/cwd/gitBranch and a full usage block).
func assistantLine(agentID, model, effort string, in, out int64) string {
	return `{"type":"assistant","agentId":"` + agentID + `","isSidechain":true,` +
		`"sessionId":"` + testSessionID + `","cwd":"` + testSessionCWD + `","gitBranch":"main",` +
		`"effort":"` + effort + `","attributionAgent":"subagent",` +
		`"message":{"model":"` + model + `","content":[{"type":"tool_use","name":"Bash",` +
		`"input":{"command":"go test ./..."}}],"usage":{"input_tokens":` + itoa(in) +
		`,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":` + itoa(out) + `}}}`
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// N transcripts under a session's subagents/ dir must yield N
// SubagentInfo, each with its OWN model/tokens/meta — never one agent's
// numbers copied onto the other.
func TestSubagentsFor_ParsesEveryAgentFile(t *testing.T) {
	f := &fakeReader{
		dirs: map[string][]string{
			testSubagents: {"agent-bbb.jsonl", "agent-bbb.meta.json", "agent-aaa.jsonl", "agent-aaa.meta.json"},
		},
		files: map[string][]byte{
			testSubagents + "/agent-aaa.jsonl":     []byte(assistantLine("aaa", "claude-opus-5", "high", 1200, 340)),
			testSubagents + "/agent-aaa.meta.json": []byte(`{"agentType":"Explore","description":"Explore admin app","toolUseId":"toolu_1","spawnDepth":1}`),
			testSubagents + "/agent-bbb.jsonl":     []byte(assistantLine("bbb", "claude-sonnet-5", "max", 90, 12)),
			testSubagents + "/agent-bbb.meta.json": []byte(`{"agentType":"code-reviewer","description":"Review the diff","toolUseId":"toolu_2","spawnDepth":1}`),
		},
	}
	withFakeReader(t, f)

	got := newActivityTracker().subagentsFor(testConfigDir, testSessionCWD, testSessionID)
	if len(got) != 2 {
		t.Fatalf("expected 2 subagents, got %d (%+v)", len(got), got)
	}
	// Deterministic order (by id) regardless of ReadDir order.
	if got[0].ID != "aaa" || got[1].ID != "bbb" {
		t.Fatalf("expected ids sorted [aaa bbb], got [%s %s]", got[0].ID, got[1].ID)
	}

	a := got[0]
	if a.Type != "Explore" || a.Title != "Explore admin app" {
		t.Fatalf("Type/Title = %q/%q, want the meta file's agentType/description", a.Type, a.Title)
	}
	if a.Model != "opus 5" || a.Effort != "high" {
		t.Fatalf("Model/Effort = %q/%q, want opus 5/high", a.Model, a.Effort)
	}
	if a.TokensIn != 1200 || a.TokensOut != 340 {
		t.Fatalf("tokens = %d/%d, want 1200/340", a.TokensIn, a.TokensOut)
	}
	if a.CWD != testSessionCWD || a.Branch != "main" {
		t.Fatalf("CWD/Branch = %q/%q, want %q/main", a.CWD, a.Branch, testSessionCWD)
	}
	if a.LastAction != "🔧 Bash: go test ./..." {
		t.Fatalf("LastAction = %q", a.LastAction)
	}

	b := got[1]
	if b.Model != "sonnet 5" || b.TokensIn != 90 || b.TokensOut != 12 {
		t.Fatalf("second agent got another agent's readings: %+v", b)
	}
}

// The common case by far: no subagents dir at all. That is an answer, not
// an error — and it must not fall back to scanning anything.
func TestSubagentsFor_MissingDirIsEmptyAndSilent(t *testing.T) {
	f := &fakeReader{
		dirs:  map[string][]string{testConfigDir + "/projects": {"-w-p"}},
		files: map[string][]byte{},
	}
	withFakeReader(t, f)

	if got := newActivityTracker().subagentsFor(testConfigDir, testSessionCWD, testSessionID); len(got) != 0 {
		t.Fatalf("expected no subagents when the dir is absent, got %+v", got)
	}
	// Not even a projects/ dir: still no error, still nothing.
	withFakeReader(t, &fakeReader{})
	if got := newActivityTracker().subagentsFor(testConfigDir, testSessionCWD, testSessionID); len(got) != 0 {
		t.Fatalf("expected no subagents with no projects tree at all, got %+v", got)
	}
}

// A transcript with no meta sibling is still a real subagent — but its
// Type and Title must stay empty rather than being invented from the
// transcript's contents.
func TestSubagentsFor_NoMetaFileFabricatesNothing(t *testing.T) {
	f := &fakeReader{
		dirs: map[string][]string{testSubagents: {"agent-ccc.jsonl"}},
		files: map[string][]byte{
			testSubagents + "/agent-ccc.jsonl": []byte(assistantLine("ccc", "claude-opus-5", "", 10, 5)),
		},
	}
	withFakeReader(t, f)

	got := newActivityTracker().subagentsFor(testConfigDir, testSessionCWD, testSessionID)
	if len(got) != 1 {
		t.Fatalf("expected 1 subagent, got %d", len(got))
	}
	s := got[0]
	if s.ID != "ccc" {
		t.Fatalf("ID = %q, want ccc", s.ID)
	}
	if s.Type != "" || s.Title != "" {
		t.Fatalf("Type/Title = %q/%q, want empty with no meta file on disk", s.Type, s.Title)
	}
	if s.Effort != "" {
		t.Fatalf("Effort = %q, want empty when the line omits it", s.Effort)
	}
}

// An empty transcript (a subagent that hasn't produced a turn yet) still
// exists, and every field it can't back with a reading stays empty —
// no zeroes posing as measurements beyond the documented token contract.
func TestSubagentsFor_EmptyTranscriptStillExistsWithNoDerivedFields(t *testing.T) {
	f := &fakeReader{
		dirs: map[string][]string{testSubagents: {"agent-ddd.jsonl"}},
		files: map[string][]byte{
			testSubagents + "/agent-ddd.jsonl": []byte(""),
		},
	}
	withFakeReader(t, f)

	got := newActivityTracker().subagentsFor(testConfigDir, testSessionCWD, testSessionID)
	if len(got) != 1 {
		t.Fatalf("expected the subagent to be reported from its file alone, got %d", len(got))
	}
	s := got[0]
	if s.Model != "" || s.LastAction != "" || s.CWD != "" || s.Branch != "" {
		t.Fatalf("expected no derived fields from an empty transcript, got %+v", s)
	}
	if s.TokensIn != 0 || s.TokensOut != 0 {
		t.Fatalf("expected zero tokens (= no reading), got %d/%d", s.TokensIn, s.TokensOut)
	}
}

// The workflows/ subtree is Layer 2's; a workflow subagent must never be
// reported here as well, or it would show up twice on the card.
func TestSubagentsFor_IgnoresWorkflowsSubdir(t *testing.T) {
	wfDir := testSubagents + "/workflows/wf_1"
	f := &fakeReader{
		dirs: map[string][]string{
			testSubagents:                    {"agent-aaa.jsonl", "workflows"},
			testSubagents + "/workflows":     {"wf_1"},
			wfDir:                            {"agent-zzz.jsonl", "journal.jsonl"},
			testConfigDir + "/projects/-w-p": {testSessionID},
		},
		files: map[string][]byte{
			testSubagents + "/agent-aaa.jsonl": []byte(assistantLine("aaa", "claude-opus-5", "high", 1, 1)),
			wfDir + "/agent-zzz.jsonl":         []byte(assistantLine("zzz", "claude-opus-5", "high", 7, 7)),
		},
	}
	withFakeReader(t, f)

	got := newActivityTracker().subagentsFor(testConfigDir, testSessionCWD, testSessionID)
	if len(got) != 1 || got[0].ID != "aaa" {
		t.Fatalf("expected only the non-workflow agent, got %+v", got)
	}
}

// Only agent-<id>.jsonl proves a subagent exists; the meta sidecar and
// any other file in the dir must not spawn phantom rows.
func TestSubagentsFor_OnlyTranscriptsCount(t *testing.T) {
	f := &fakeReader{
		dirs: map[string][]string{
			testSubagents: {"agent-aaa.meta.json", "journal.jsonl", "agent-.jsonl", "notes.txt"},
		},
		files: map[string][]byte{
			testSubagents + "/agent-aaa.meta.json": []byte(`{"agentType":"Explore"}`),
			testSubagents + "/journal.jsonl":       []byte(`{"type":"started"}`),
			testSubagents + "/agent-.jsonl":        []byte(""),
			testSubagents + "/notes.txt":           []byte("x"),
		},
	}
	withFakeReader(t, f)

	if got := newActivityTracker().subagentsFor(testConfigDir, testSessionCWD, testSessionID); len(got) != 0 {
		t.Fatalf("expected no subagents without a real agent-<id>.jsonl, got %+v", got)
	}
}

// The honesty invariant of this layer: a plain subagent has no journal,
// so nothing on disk can say running or done. State MUST stay empty —
// mtime freshness is explicitly not a source (RFC 0004).
func TestSubagentsFor_StateStaysEmptyWithoutAJournal(t *testing.T) {
	f := &fakeReader{
		dirs: map[string][]string{testSubagents: {"agent-aaa.jsonl", "agent-bbb.jsonl"}},
		files: map[string][]byte{
			testSubagents + "/agent-aaa.jsonl": []byte(assistantLine("aaa", "claude-opus-5", "high", 5, 5)),
			testSubagents + "/agent-bbb.jsonl": []byte(""),
		},
	}
	withFakeReader(t, f)

	for _, s := range newActivityTracker().subagentsFor(testConfigDir, testSessionCWD, testSessionID) {
		if s.State != "" {
			t.Fatalf("subagent %s State = %q, want empty: no journal, no state", s.ID, s.State)
		}
		if s.State == domain.SubagentRunning || s.State == domain.SubagentDone {
			t.Fatalf("subagent %s fabricated a lifecycle state", s.ID)
		}
	}
}

// When the cwd-derived guess misses (the session's project dir is encoded
// some other way), the answer is NOTHING — not a scan. The old fallback here
// listed projects/ and Stat'ed every project dir, per session, per tick, which
// is precisely the cost the activityFor gate exists to avoid, and it also let
// this reader resolve a session that readWorkflows (direct encoding only)
// would not. No data renders "—", which is honest; a per-tick directory sweep
// of projects/ is not a price the honest answer is worth.
func TestSubagentsFor_MissedGuessNeverScansProjects(t *testing.T) {
	other := testConfigDir + "/projects/-some-other-proj/" + testSessionID + "/subagents"
	f := &fakeReader{
		dirs: map[string][]string{
			testConfigDir + "/projects":                                   {"-some-other-proj", "loose-file"},
			testConfigDir + "/projects/-some-other-proj":                  {testSessionID},
			testConfigDir + "/projects/-some-other-proj/" + testSessionID: {"subagents"},
			other: {"agent-aaa.jsonl"},
		},
		files: map[string][]byte{
			other + "/agent-aaa.jsonl": []byte(assistantLine("aaa", "claude-opus-5", "high", 3, 4)),
		},
	}
	withFakeReader(t, f)

	if got := newActivityTracker().subagentsFor(testConfigDir, "/nowhere/real", testSessionID); len(got) != 0 {
		t.Fatalf("a missed cwd guess must read nothing, got %+v", got)
	}
	for _, p := range f.readDirCalls {
		if p == testConfigDir+"/projects" {
			t.Fatalf("projects/ was listed: the fallback sweep must not exist (calls: %v)", f.readDirCalls)
		}
	}
}

// A sessionId is read off disk, so it is attacker-controlled input as far as
// this package is concerned — and filepath.Join NORMALIZES "..", so an
// unchecked one walks the built path clean out of projects/ and up towards
// ~/.claude/.credentials.json. Nothing may be read for such an id.
func TestSubagentsFor_TraversingIdentityBuildsNoPath(t *testing.T) {
	for _, tc := range []struct{ name, cwd, id string }{
		{"parent-dir id", testSessionCWD, "../.."},
		{"dot id", testSessionCWD, "."},
		{"separator in id", testSessionCWD, "a/b"},
		{"parent-dir cwd", "..", testSessionID},
		{"dot cwd", ".", testSessionID},
	} {
		f := &fakeReader{dirs: map[string][]string{}, files: map[string][]byte{}}
		withFakeReader(t, f)

		tr := newActivityTracker()
		if got := tr.subagentsFor(testConfigDir, tc.cwd, tc.id); got != nil {
			t.Fatalf("%s: expected nothing, got %+v", tc.name, got)
		}
		if got := tr.readWorkflows(nil, testConfigDir, tc.cwd, tc.id, wfTranscript, true); got != nil {
			t.Fatalf("%s: expected no workflows, got %+v", tc.name, got)
		}
		if n := len(f.readDirCalls) + len(f.statCalls) + len(f.readFileCalls); n != 0 {
			t.Fatalf("%s: %d filesystem call(s) made for a rejected identity: dirs=%v stats=%v files=%v",
				tc.name, n, f.readDirCalls, f.statCalls, f.readFileCalls)
		}
	}
}

// An empty sessionID can never derive a path — it must not degrade into
// listing something broader.
func TestSubagentsFor_EmptySessionIDReadsNothing(t *testing.T) {
	f := &fakeReader{
		dirs: map[string][]string{testConfigDir + "/projects": {"-w-p"}},
	}
	withFakeReader(t, f)

	if got := newActivityTracker().subagentsFor(testConfigDir, testSessionCWD, ""); len(got) != 0 {
		t.Fatalf("expected nothing for an empty sessionID, got %+v", got)
	}
}
