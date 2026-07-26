package claude

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/grippado/aitop/internal/domain"
)

// wfPaths builds the two id-derived roots readWorkflows is allowed to touch
// for one session, so every test states the same real on-disk layout.
const (
	wfConfigDir = "/home/test/.claude"
	wfCWD       = "/Users/t/www/app"
	wfSessionID = "sess-1"
	wfRoot      = wfConfigDir + "/projects/-Users-t-www-app/" + wfSessionID
	wfDirs      = wfRoot + "/subagents/workflows"
	wfScripts   = wfRoot + "/workflows/scripts"
	// wfTranscript is the session's own transcript, which is where the
	// widened script lookup reads its candidate cwds from.
	wfTranscript = wfRoot + transcriptSuffix
)

// realisticMetaScript mirrors a real workflow script head: multi-line literal,
// single quotes, trailing commas, phases carrying both title and detail, plus
// code after the literal that must not confuse the scan.
const realisticMetaScript = `import { run } from '../runtime.js';

export const meta = {
  name: 'subagent-activity',
  description: 'Ship RFC 0004: nest subagent activity under the parent card',
  phases: [
    { title: 'Foundation', detail: 'domain types + session file fields' },
    { title: 'Readers', detail: "subagents.go and workflows.go, reader-only" },
    { title: 'UI', detail: 'nested rows, count badge' },
  ],
};

export default async function (ctx) {
  // description: 'this is prose inside code, not the meta'
  await run(ctx, { title: 'not a phase' });
}
`

func TestReadWorkflows_NoWorkflowsDirYieldsEmpty(t *testing.T) {
	withFakeReader(t, &fakeReader{dirs: map[string][]string{}, files: map[string][]byte{}})

	if got := newActivityTracker().readWorkflows(nil, wfConfigDir, wfCWD, wfSessionID, wfTranscript, true); len(got) != 0 {
		t.Fatalf("expected no workflows for a session without the dir, got %+v", got)
	}
}

func TestReadWorkflows_JournalDrivesRunningAndDone(t *testing.T) {
	f := &fakeReader{
		dirs: map[string][]string{
			wfDirs:                {"wf_abc"},
			wfDirs + "/wf_abc":    {"agent-a1.jsonl", "agent-a1.meta.json", "agent-a2.jsonl", "agent-a3.jsonl", "journal.jsonl"},
			wfRoot + "/workflows": {"scripts"},
			wfScripts:             {},
		},
		files: map[string][]byte{
			wfDirs + "/wf_abc/agent-a1.jsonl":     []byte(`{"type":"assistant","agentId":"a1","isSidechain":true,"cwd":"/Users/t/www/app","gitBranch":"feat/x","effort":"high","message":{"model":"claude-opus-5","usage":{"input_tokens":10,"cache_read_input_tokens":90,"output_tokens":7},"content":[{"type":"tool_use","name":"Bash","input":{"command":"go test ./..."}}]}}`),
			wfDirs + "/wf_abc/agent-a1.meta.json": []byte(`{"agentType":"workflow-subagent","description":"implement the reader","spawnDepth":1}`),
			wfDirs + "/wf_abc/agent-a2.jsonl":     []byte(`{"type":"assistant","message":{"model":"claude-sonnet-5","usage":{"input_tokens":5,"output_tokens":2}}}`),
			wfDirs + "/wf_abc/agent-a3.jsonl":     []byte(`{"type":"assistant","message":{"model":"claude-sonnet-5","usage":{"input_tokens":1,"output_tokens":1}}}`),
			wfDirs + "/wf_abc/journal.jsonl": []byte(`{"type":"started","key":"v2:h1","agentId":"a1"}
{"type":"started","key":"v2:h2","agentId":"a2"}
{"type":"started","key":"v2:h3","agentId":"a3"}
{"type":"result","key":"v2:h2","agentId":"a2","result":"done ok"}
{"type":"result","key":"v2:h3","agentId":"a3","result":"done ok"}
`),
		},
	}
	withFakeReader(t, f)

	got := newActivityTracker().readWorkflows(nil, wfConfigDir, wfCWD, wfSessionID, wfTranscript, true)
	if len(got) != 1 {
		t.Fatalf("expected 1 workflow, got %d (%+v)", len(got), got)
	}
	wf := got[0]
	if wf.ID != "wf_abc" {
		t.Fatalf("workflow id = %q, want wf_abc", wf.ID)
	}
	if len(wf.Agents) != 3 {
		t.Fatalf("expected 3 agents, got %d (%+v)", len(wf.Agents), wf.Agents)
	}
	// Deterministic order, by id.
	if wf.Agents[0].ID != "a1" || wf.Agents[1].ID != "a2" || wf.Agents[2].ID != "a3" {
		t.Fatalf("agents not ordered by id: %+v", wf.Agents)
	}
	if wf.Agents[0].State != domain.SubagentRunning {
		t.Fatalf("a1 (started, no result) should be %q, got %q", domain.SubagentRunning, wf.Agents[0].State)
	}
	if wf.Agents[1].State != domain.SubagentDone || wf.Agents[2].State != domain.SubagentDone {
		t.Fatalf("a2/a3 (result recorded) should both be done, got %q and %q", wf.Agents[1].State, wf.Agents[2].State)
	}

	a1 := wf.Agents[0]
	if a1.Type != "workflow-subagent" || a1.Title != "implement the reader" {
		t.Fatalf("meta sidecar not applied: %+v", a1)
	}
	if a1.Model != "opus 5" {
		t.Fatalf("model = %q, want %q", a1.Model, "opus 5")
	}
	if a1.Effort != "high" {
		t.Fatalf("effort = %q, want high", a1.Effort)
	}
	if a1.TokensIn != 100 || a1.TokensOut != 7 {
		t.Fatalf("tokens = %d/%d, want 100/7", a1.TokensIn, a1.TokensOut)
	}
	if a1.CWD != "/Users/t/www/app" || a1.Branch != "feat/x" {
		t.Fatalf("cwd/branch = %q/%q", a1.CWD, a1.Branch)
	}
	if a1.LastAction != "🔧 Bash: go test ./..." {
		t.Fatalf("last action = %q", a1.LastAction)
	}
	// No script on disk: the workflow still exists, just unlabeled.
	if wf.Name != "" || wf.Description != "" || len(wf.Phases) != 0 {
		t.Fatalf("no script should mean no label, got %+v", wf)
	}
	// Agents without a meta sidecar are honest about it.
	if wf.Agents[1].Type != "" || wf.Agents[1].Title != "" {
		t.Fatalf("a2 has no meta file; type/title must stay empty: %+v", wf.Agents[1])
	}
}

func TestReadWorkflows_MissingJournalNeverInventsState(t *testing.T) {
	f := &fakeReader{
		dirs: map[string][]string{
			wfDirs:             {"wf_abc"},
			wfDirs + "/wf_abc": {"agent-a1.jsonl", "agent-a2.jsonl"},
		},
		files: map[string][]byte{
			wfDirs + "/wf_abc/agent-a1.jsonl": []byte(`{"type":"assistant","message":{"model":"claude-opus-5","usage":{"input_tokens":1,"output_tokens":1}}}`),
			wfDirs + "/wf_abc/agent-a2.jsonl": []byte(`{"type":"assistant","message":{"model":"claude-opus-5","usage":{"input_tokens":1,"output_tokens":1}}}`),
		},
	}
	withFakeReader(t, f)

	agents := newActivityTracker().readWorkflows(nil, wfConfigDir, wfCWD, wfSessionID, wfTranscript, true)[0].Agents
	for _, a := range agents {
		if a.State != "" {
			t.Fatalf("agent %s: no journal on disk must mean no state, got %q", a.ID, a.State)
		}
	}
}

// The journal is append-only and ordered, so the LAST record about an agent id
// is the current truth — for both record types. A workflow that re-runs an
// agent writes started -> result -> started for the same id; treating
// "started" as first-write-wins would leave that agent frozen at "done" while
// it is demonstrably working again, which also silently switches the card's
// animated border (whose whole meaning is "live work under this card NOW")
// back off.
func TestReadWorkflows_RestartedAgentIsRunningAgainNotStuckDone(t *testing.T) {
	f := &fakeReader{
		dirs: map[string][]string{
			wfDirs:             {"wf_abc"},
			wfDirs + "/wf_abc": {"agent-a1.jsonl", "agent-a2.jsonl", "journal.jsonl"},
		},
		files: map[string][]byte{
			wfDirs + "/wf_abc/agent-a1.jsonl": []byte(`{"type":"assistant","message":{"usage":{"input_tokens":1,"output_tokens":1}}}`),
			wfDirs + "/wf_abc/agent-a2.jsonl": []byte(`{"type":"assistant","message":{"usage":{"input_tokens":1,"output_tokens":1}}}`),
			wfDirs + "/wf_abc/journal.jsonl": []byte(`{"type":"started","key":"v2:h1","agentId":"a1"}
{"type":"result","key":"v2:h1","agentId":"a1","result":"ok"}
{"type":"started","key":"v2:h1","agentId":"a1"}
{"type":"started","key":"v2:h2","agentId":"a2"}
{"type":"result","key":"v2:h2","agentId":"a2","result":"ok"}
`),
		},
	}
	withFakeReader(t, f)

	agents := newActivityTracker().readWorkflows(nil, wfConfigDir, wfCWD, wfSessionID, wfTranscript, true)[0].Agents
	if agents[0].State != domain.SubagentRunning {
		t.Fatalf("a1 state = %q, want running: its LAST journal record is a started", agents[0].State)
	}
	if agents[1].State != domain.SubagentDone {
		t.Fatalf("a2 state = %q, want done", agents[1].State)
	}
}

// A journal has no expiry: a workflow killed with SIGKILL leaves "started"
// with no "result" on disk forever. Reporting that as running is a
// present-tense claim about a process that no longer exists — so when the
// session that owns the workflow is not alive, running degrades to "" ("no
// source can say"), never to a fabricated "done".
func TestReadWorkflows_DeadOwnerCannotStillBeRunning(t *testing.T) {
	f := &fakeReader{
		dirs: map[string][]string{
			wfDirs:             {"wf_abc"},
			wfDirs + "/wf_abc": {"agent-a1.jsonl", "agent-a2.jsonl", "journal.jsonl"},
		},
		files: map[string][]byte{
			wfDirs + "/wf_abc/agent-a1.jsonl": []byte(`{"type":"assistant","message":{"usage":{"input_tokens":1,"output_tokens":1}}}`),
			wfDirs + "/wf_abc/agent-a2.jsonl": []byte(`{"type":"assistant","message":{"usage":{"input_tokens":1,"output_tokens":1}}}`),
			wfDirs + "/wf_abc/journal.jsonl": []byte(`{"type":"started","key":"v2:h1","agentId":"a1"}
{"type":"started","key":"v2:h2","agentId":"a2"}
{"type":"result","key":"v2:h2","agentId":"a2","result":"ok"}
`),
		},
	}
	withFakeReader(t, f)

	agents := newActivityTracker().readWorkflows(nil, wfConfigDir, wfCWD, wfSessionID, wfTranscript, false)[0].Agents
	if agents[0].State != "" {
		t.Fatalf("a1 state = %q; an orphaned started record must not claim a dead session is running", agents[0].State)
	}
	if agents[1].State != domain.SubagentDone {
		t.Fatalf("a2 state = %q, want done: a recorded result stays true after the session ends", agents[1].State)
	}
}

// "0 agents" and "nobody counted the agents" are different answers, and only
// AgentsRead separates them. A dir that listed and was empty is a real reading
// (true); a dir that could not be listed at all (permissions, a race) is not
// (false), and the UI renders "— agents" for it rather than asserting zero.
func TestWfReadAgents_DistinguishesEmptyFromUnreadable(t *testing.T) {
	f := &fakeReader{
		dirs:  map[string][]string{wfDirs + "/wf_empty": {}},
		files: map[string][]byte{},
	}
	withFakeReader(t, f)
	tr := newActivityTracker()

	agents, read := tr.wfReadAgents(wfDirs+"/wf_empty", true)
	if !read || len(agents) != 0 {
		t.Fatalf("an empty-but-listed dir = %d agents, read=%v; want a real, empty reading", len(agents), read)
	}

	agents, read = tr.wfReadAgents(wfDirs+"/wf_gone", true)
	if read || agents != nil {
		t.Fatalf("an unlistable dir = %d agents, read=%v; want read=false so the UI can say %q", len(agents), read, "—")
	}
}

func TestReadWorkflows_CorruptJournalLineIsSkipped(t *testing.T) {
	f := &fakeReader{
		dirs: map[string][]string{
			wfDirs:             {"wf_abc"},
			wfDirs + "/wf_abc": {"agent-a1.jsonl", "agent-a2.jsonl", "journal.jsonl"},
		},
		files: map[string][]byte{
			wfDirs + "/wf_abc/agent-a1.jsonl": []byte(`{"type":"assistant","message":{"usage":{"input_tokens":1,"output_tokens":1}}}`),
			wfDirs + "/wf_abc/agent-a2.jsonl": []byte(`{"type":"assistant","message":{"usage":{"input_tokens":1,"output_tokens":1}}}`),
			wfDirs + "/wf_abc/journal.jsonl": []byte(`{"type":"started","key":"v2:h1","agentId":"a1"}
{"type":"started","key":"v2:h2","agent  <-- torn write
{"type":"started","key":"v2:h2","agentId":"a2"}
{"type":"result","key":"v2:h2","agentId":"a2","result":"ok"}
`),
		},
	}
	withFakeReader(t, f)

	agents := newActivityTracker().readWorkflows(nil, wfConfigDir, wfCWD, wfSessionID, wfTranscript, true)[0].Agents
	if agents[0].State != domain.SubagentRunning {
		t.Fatalf("a1 state = %q, want running (a corrupt later line must not void it)", agents[0].State)
	}
	if agents[1].State != domain.SubagentDone {
		t.Fatalf("a2 state = %q, want done (parsing must resume after the torn line)", agents[1].State)
	}
}

// A transcript that is itself corrupt must degrade to "nothing read", never to
// a crash and never to a fabricated value.
func TestReadWorkflows_CorruptTranscriptDegradesHonestly(t *testing.T) {
	f := &fakeReader{
		dirs: map[string][]string{
			wfDirs:             {"wf_abc"},
			wfDirs + "/wf_abc": {"agent-a1.jsonl"},
		},
		files: map[string][]byte{
			wfDirs + "/wf_abc/agent-a1.jsonl": []byte("not json at all\n{\"type\":\"assis"),
		},
	}
	withFakeReader(t, f)

	a := newActivityTracker().readWorkflows(nil, wfConfigDir, wfCWD, wfSessionID, wfTranscript, true)[0].Agents[0]
	if a.ID != "a1" {
		t.Fatalf("id = %q, want a1", a.ID)
	}
	if a.Model != "" || a.TokensIn != 0 || a.TokensOut != 0 || a.LastAction != "" || a.State != "" {
		t.Fatalf("unreadable transcript must leave everything empty, got %+v", a)
	}
}

func TestReadWorkflows_ScriptMetaFillsNameDescriptionPhases(t *testing.T) {
	f := &fakeReader{
		dirs: map[string][]string{
			wfDirs:                      {"wf_1707945e-a7a"},
			wfDirs + "/wf_1707945e-a7a": {"agent-a1.jsonl"},
			wfScripts:                   {"subagent-activity-wf_1707945e-a7a.js"},
		},
		files: map[string][]byte{
			wfDirs + "/wf_1707945e-a7a/agent-a1.jsonl":          []byte(`{"type":"assistant","message":{"model":"claude-opus-5","usage":{"input_tokens":2,"output_tokens":3}}}`),
			wfScripts + "/subagent-activity-wf_1707945e-a7a.js": []byte(realisticMetaScript),
		},
	}
	withFakeReader(t, f)

	wf := newActivityTracker().readWorkflows(nil, wfConfigDir, wfCWD, wfSessionID, wfTranscript, true)[0]
	if wf.ID != "wf_1707945e-a7a" {
		t.Fatalf("id = %q", wf.ID)
	}
	if wf.Name != "subagent-activity" {
		t.Fatalf("name = %q", wf.Name)
	}
	if wf.Description != "Ship RFC 0004: nest subagent activity under the parent card" {
		t.Fatalf("description = %q", wf.Description)
	}
	want := []string{"Foundation", "Readers", "UI"}
	if len(wf.Phases) != len(want) {
		t.Fatalf("phases = %q, want %q", wf.Phases, want)
	}
	for i := range want {
		if wf.Phases[i] != want[i] {
			t.Fatalf("phases = %q, want %q", wf.Phases, want)
		}
	}
}

// The script's id must match the workflow dir's id. A near-miss lends nothing:
// the workflow is still reported, unlabeled.
func TestReadWorkflows_MismatchedScriptIDIsNotForced(t *testing.T) {
	f := &fakeReader{
		dirs: map[string][]string{
			wfDirs:             {"wf_abc"},
			wfDirs + "/wf_abc": {"agent-a1.jsonl"},
			wfScripts:          {"other-wf_zzz.js", "no-marker.js"},
		},
		files: map[string][]byte{
			wfDirs + "/wf_abc/agent-a1.jsonl": []byte(`{"type":"assistant","message":{"usage":{"input_tokens":1,"output_tokens":1}}}`),
			wfScripts + "/other-wf_zzz.js":    []byte(realisticMetaScript),
			wfScripts + "/no-marker.js":       []byte(realisticMetaScript),
		},
	}
	withFakeReader(t, f)

	got := newActivityTracker().readWorkflows(nil, wfConfigDir, wfCWD, wfSessionID, wfTranscript, true)
	if len(got) != 1 {
		t.Fatalf("expected the wf_abc dir to be reported, got %+v", got)
	}
	if got[0].Name != "" || got[0].Description != "" || len(got[0].Phases) != 0 {
		t.Fatalf("a non-matching script must not label wf_abc: %+v", got[0])
	}
}

// An unparseable meta literal still leaves the filename-derived name (that part
// is a real reading) and nothing else.
func TestReadWorkflows_UnparseableMetaKeepsFilenameNameOnly(t *testing.T) {
	f := &fakeReader{
		dirs: map[string][]string{
			wfDirs:             {"wf_abc"},
			wfDirs + "/wf_abc": {"agent-a1.jsonl"},
			wfScripts:          {"review-loop-wf_abc.js"},
		},
		files: map[string][]byte{
			wfDirs + "/wf_abc/agent-a1.jsonl":    []byte(`{"type":"assistant","message":{"usage":{"input_tokens":1,"output_tokens":1}}}`),
			wfScripts + "/review-loop-wf_abc.js": []byte("export default async function (ctx) { return ctx; }\n"),
		},
	}
	withFakeReader(t, f)

	wf := newActivityTracker().readWorkflows(nil, wfConfigDir, wfCWD, wfSessionID, wfTranscript, true)[0]
	if wf.Name != "review-loop" {
		t.Fatalf("name = %q, want the filename-derived review-loop", wf.Name)
	}
	if wf.Description != "" || len(wf.Phases) != 0 {
		t.Fatalf("no meta literal must mean no description/phases: %+v", wf)
	}
}

func TestReadWorkflows_MultipleWorkflowsAreOrdered(t *testing.T) {
	f := &fakeReader{
		dirs: map[string][]string{
			wfDirs:                     {"wf_zzz", "wf_aaa", "not-a-workflow", "loose-file.txt"},
			wfDirs + "/wf_zzz":         {"agent-b.jsonl"},
			wfDirs + "/wf_aaa":         {"agent-a.jsonl"},
			wfDirs + "/not-a-workflow": {"agent-x.jsonl"},
		},
		files: map[string][]byte{
			wfDirs + "/wf_zzz/agent-b.jsonl":         []byte(`{"type":"assistant","message":{"usage":{"input_tokens":1,"output_tokens":1}}}`),
			wfDirs + "/wf_aaa/agent-a.jsonl":         []byte(`{"type":"assistant","message":{"usage":{"input_tokens":1,"output_tokens":1}}}`),
			wfDirs + "/not-a-workflow/agent-x.jsonl": []byte(`{"type":"assistant","message":{"usage":{"input_tokens":1,"output_tokens":1}}}`),
		},
	}
	withFakeReader(t, f)

	got := newActivityTracker().readWorkflows(nil, wfConfigDir, wfCWD, wfSessionID, wfTranscript, true)
	if len(got) != 2 || got[0].ID != "wf_aaa" || got[1].ID != "wf_zzz" {
		t.Fatalf("expected wf_aaa then wf_zzz (non-wf_ entries ignored), got %+v", got)
	}
}

func TestReadWorkflows_EmptySessionIdentityReadsNothing(t *testing.T) {
	f := &fakeReader{
		dirs:  map[string][]string{wfDirs: {"wf_abc"}},
		files: map[string][]byte{},
	}
	withFakeReader(t, f)

	for _, tc := range []struct{ configDir, cwd, id string }{
		{"", wfCWD, wfSessionID},
		{wfConfigDir, "", wfSessionID},
		{wfConfigDir, wfCWD, ""},
	} {
		if got := newActivityTracker().readWorkflows(nil, tc.configDir, tc.cwd, tc.id, "", true); got != nil {
			t.Fatalf("newActivityTracker().readWorkflows(%q,%q,%q, true) must read nothing without a full id, got %+v", tc.configDir, tc.cwd, tc.id, got)
		}
	}
}

// GAP 2. subagents/ hangs off the cwd the session was LAUNCHED in;
// workflows/scripts/ hangs off the cwd that was CURRENT when the workflow was
// dispatched. Confirmed split on disk for one real session id. The session's
// own transcript records both cwds, so the script is findable — without ever
// listing projects/.
func TestReadWorkflows_ScriptUnderAnotherProjectDirIsFoundViaTranscriptCWD(t *testing.T) {
	const altCWD = "/Users/t/www/other"
	altScripts := wfConfigDir + "/projects/-Users-t-www-other/" + wfSessionID + "/workflows/scripts"

	f := &fakeReader{
		dirs: map[string][]string{
			wfDirs:             {"wf_abc"},
			wfDirs + "/wf_abc": {"agent-a1.jsonl"},
			// The session's OWN scripts dir exists and is empty — the miss
			// this test is about is a real, listable, script-less directory.
			wfScripts:  {},
			altScripts: {"deep-work-wf_abc.js"},
		},
		files: map[string][]byte{
			wfDirs + "/wf_abc/agent-a1.jsonl": []byte(`{"type":"assistant","message":{"usage":{"input_tokens":1,"output_tokens":1}}}`),
			// The session transcript sits BESIDE the activity subtree.
			wfRoot + ".jsonl": []byte(`{"type":"user","cwd":"` + wfCWD + `"}
{"type":"assistant","cwd":"` + wfCWD + `"}
{"type":"user","cwd":"` + altCWD + `"}
`),
			altScripts + "/deep-work-wf_abc.js": []byte(realisticMetaScript),
		},
	}
	withFakeReader(t, f)

	tr := newActivityTracker()
	got := tr.readWorkflows(nil, wfConfigDir, wfCWD, wfSessionID, wfTranscript, true)
	if len(got) != 1 {
		t.Fatalf("expected 1 workflow, got %+v", got)
	}
	if got[0].Name != "subagent-activity" || len(got[0].Phases) != 3 {
		t.Fatalf("script under another project dir was not found: %+v", got[0])
	}
	for _, p := range f.readDirCalls {
		if p == wfConfigDir+"/projects" {
			t.Fatalf("projects/ was listed; the widened lookup must stay derived, not a scan (calls: %v)", f.readDirCalls)
		}
	}

	// And the resolution is paid once: a second pass hits the cached dir and
	// never re-tails the session transcript to widen again.
	tr.beginPass()
	f.readDirCalls = nil
	got = tr.readWorkflows(nil, wfConfigDir, wfCWD, wfSessionID, wfTranscript, true)
	tr.endPass()
	if got[0].Name != "subagent-activity" {
		t.Fatalf("cached script dir lost across passes: %+v", got[0])
	}
	for _, p := range f.readDirCalls {
		if p == wfScripts {
			t.Fatalf("second pass re-probed the losing dir %q; the resolved dir must be cached (calls: %v)", p, f.readDirCalls)
		}
	}
}

// The mirror of TestSubagentsFor_MissedGuessNeverScansProjects for the widened
// script lookup: when no candidate cwd resolves, the workflow is still
// reported (id + agents are real readings) with its label honestly empty, and
// nothing sweeps projects/ looking for it.
func TestReadWorkflows_NoCandidateCWDMatchesStaysUnlabeledAndNeverScans(t *testing.T) {
	strayScripts := wfConfigDir + "/projects/-somewhere-else/" + wfSessionID + "/workflows/scripts"
	f := &fakeReader{
		dirs: map[string][]string{
			wfConfigDir + "/projects": {"-Users-t-www-app", "-somewhere-else"},
			wfDirs:                    {"wf_abc"},
			wfDirs + "/wf_abc":        {"agent-a1.jsonl"},
			strayScripts:              {"stray-wf_abc.js"},
		},
		files: map[string][]byte{
			wfDirs + "/wf_abc/agent-a1.jsonl": []byte(`{"type":"assistant","message":{"usage":{"input_tokens":1,"output_tokens":1}}}`),
			// Every cwd the transcript records is a dead end.
			wfRoot + ".jsonl": []byte(`{"type":"user","cwd":"/nowhere/at/all"}
{"type":"assistant","cwd":"/also/nowhere"}
`),
			strayScripts + "/stray-wf_abc.js": []byte(realisticMetaScript),
		},
	}
	withFakeReader(t, f)

	got := newActivityTracker().readWorkflows(nil, wfConfigDir, wfCWD, wfSessionID, wfTranscript, true)
	if len(got) != 1 || got[0].ID != "wf_abc" {
		t.Fatalf("the workflow must still be reported, got %+v", got)
	}
	if got[0].Name != "" || got[0].Description != "" || len(got[0].Phases) != 0 {
		t.Fatalf("no candidate matched; the label must stay empty rather than be found by a sweep: %+v", got[0])
	}
	for _, p := range f.readDirCalls {
		if p == wfConfigDir+"/projects" {
			t.Fatalf("projects/ was listed (calls: %v)", f.readDirCalls)
		}
	}
}

// A transcript full of distinct cwds must not turn one lookup into an
// unbounded number of syscalls per tick.
func TestReadWorkflows_CandidateCWDsAreCapped(t *testing.T) {
	var transcript strings.Builder
	for i := 0; i < 50; i++ {
		transcript.WriteString(`{"type":"user","cwd":"/d` + strconv.Itoa(i) + `"}` + "\n")
	}
	f := &fakeReader{
		dirs: map[string][]string{
			wfDirs:             {"wf_abc"},
			wfDirs + "/wf_abc": {"agent-a1.jsonl"},
		},
		files: map[string][]byte{
			wfDirs + "/wf_abc/agent-a1.jsonl": []byte(`{"type":"assistant","message":{"usage":{"input_tokens":1,"output_tokens":1}}}`),
			wfRoot + ".jsonl":                 []byte(transcript.String()),
		},
	}
	withFakeReader(t, f)

	newActivityTracker().readWorkflows(nil, wfConfigDir, wfCWD, wfSessionID, wfTranscript, true)

	probes := 0
	for _, p := range f.readDirCalls {
		if strings.HasSuffix(p, "/workflows/scripts") {
			probes++
		}
	}
	// The session's own dir plus at most maxSessionCWDs alternates.
	if probes > 1+maxSessionCWDs {
		t.Fatalf("probed %d scripts dirs for one lookup; the candidate list must be capped at %d (calls: %v)", probes, maxSessionCWDs, f.readDirCalls)
	}
}

// GAP 3. The journal has NO terminal record for an interrupted agent
// (verified: a finished workflow with 11 "started" and only 10 "result"), so
// the started-with-no-result rule claimed "running" forever — for a dead
// agent, with a live owner, keeping the card's animated border pulsing. The
// harness writes the interruption into the agent's OWN transcript, and that is
// a record, so the agent reports the terminal state it actually reached.
func TestReadWorkflows_InterruptedAgentIsNotRunning(t *testing.T) {
	f := &fakeReader{
		dirs: map[string][]string{
			wfDirs:             {"wf_abc"},
			wfDirs + "/wf_abc": {"agent-a1.jsonl", "agent-a2.jsonl", "journal.jsonl"},
		},
		files: map[string][]byte{
			wfDirs + "/wf_abc/agent-a1.jsonl": []byte(`{"type":"assistant","message":{"model":"claude-opus-5","usage":{"input_tokens":1,"output_tokens":1}}}
{"type":"assistant","message":{"content":[{"type":"text","text":"Now writing the domain types."}]}}
{"type":"user","message":{"content":[{"type":"text","text":"[Request interrupted by user]"}]}}
`),
			wfDirs + "/wf_abc/agent-a2.jsonl": []byte(`{"type":"assistant","message":{"usage":{"input_tokens":1,"output_tokens":1}}}`),
			// Both started; neither ever got a result.
			wfDirs + "/wf_abc/journal.jsonl": []byte(`{"type":"started","key":"v2:h1","agentId":"a1"}
{"type":"started","key":"v2:h2","agentId":"a2"}
`),
		},
	}
	withFakeReader(t, f)

	// ownerAlive = true: the degradation this test proves must come from the
	// transcript marker, NOT from the owner being dead.
	agents := newActivityTracker().readWorkflows(nil, wfConfigDir, wfCWD, wfSessionID, wfTranscript, true)[0].Agents
	if agents[0].State == domain.SubagentRunning {
		t.Fatal("a1 was interrupted and is still reported as running")
	}
	if agents[0].State != domain.SubagentInterrupted {
		t.Fatalf("a1 state = %q, want %q", agents[0].State, domain.SubagentInterrupted)
	}
	if agents[0].State == domain.SubagentDone {
		t.Fatal("a1 never produced a result; \"done\" would be an invented ending")
	}
	// The control: same journal, same live owner, no marker — still running.
	if agents[1].State != domain.SubagentRunning {
		t.Fatalf("a2 state = %q, want running: nothing on disk says otherwise", agents[1].State)
	}
}

// A recorded result outranks a trailing interruption turn: the workflow runner
// wrote a terminal outcome for this agent, and that is the stronger record.
func TestReadWorkflows_JournalResultOutranksInterruptMarker(t *testing.T) {
	f := &fakeReader{
		dirs: map[string][]string{
			wfDirs:             {"wf_abc"},
			wfDirs + "/wf_abc": {"agent-a1.jsonl", "journal.jsonl"},
		},
		files: map[string][]byte{
			wfDirs + "/wf_abc/agent-a1.jsonl": []byte(`{"type":"user","message":{"content":[{"type":"text","text":"[Request interrupted by user]"}]}}` + "\n"),
			wfDirs + "/wf_abc/journal.jsonl": []byte(`{"type":"started","key":"v2:h1","agentId":"a1"}
{"type":"result","key":"v2:h1","agentId":"a1","result":"ok"}
`),
		},
	}
	withFakeReader(t, f)

	agents := newActivityTracker().readWorkflows(nil, wfConfigDir, wfCWD, wfSessionID, wfTranscript, true)[0].Agents
	if agents[0].State != domain.SubagentDone {
		t.Fatalf("a1 state = %q, want done: the journal recorded a result", agents[0].State)
	}
}

// An agent that was interrupted and then produced further turns is working
// again — the marker is a LAST-line property, not a latch.
func TestReadWorkflows_TurnsAfterTheMarkerClearIt(t *testing.T) {
	f := &fakeReader{
		dirs: map[string][]string{
			wfDirs:             {"wf_abc"},
			wfDirs + "/wf_abc": {"agent-a1.jsonl", "journal.jsonl"},
		},
		files: map[string][]byte{
			wfDirs + "/wf_abc/agent-a1.jsonl": []byte(`{"type":"user","message":{"content":[{"type":"text","text":"[Request interrupted by user]"}]}}
{"type":"assistant","message":{"model":"claude-opus-5","usage":{"input_tokens":3,"output_tokens":1}}}
`),
			wfDirs + "/wf_abc/journal.jsonl": []byte(`{"type":"started","key":"v2:h1","agentId":"a1"}` + "\n"),
		},
	}
	withFakeReader(t, f)

	agents := newActivityTracker().readWorkflows(nil, wfConfigDir, wfCWD, wfSessionID, wfTranscript, true)[0].Agents
	if agents[0].State != domain.SubagentRunning {
		t.Fatalf("a1 state = %q, want running: it produced turns after the interruption", agents[0].State)
	}
}

// The marker is conversational CONTENT, so it can legitimately appear inside
// other text — quoted in a prompt, pasted into a report, or written by this
// very repo's own tests. A substring test would fire on all of those and
// silently kill a genuinely running agent's state.
func TestParseAgentLines_QuotedMarkerIsNotAnInterruption(t *testing.T) {
	for _, tc := range []struct{ name, line string }{
		{
			name: "quoted inside a longer user turn",
			line: `{"type":"user","message":{"content":[{"type":"text","text":"the harness writes [Request interrupted by user] at the end"}]}}`,
		},
		{
			name: "exact text but the wrong line type",
			line: `{"type":"assistant","message":{"content":[{"type":"text","text":"[Request interrupted by user]"}]}}`,
		},
		{
			name: "exact text but not the whole turn",
			line: `{"type":"user","message":{"content":[{"type":"text","text":"[Request interrupted by user]"},{"type":"text","text":"carry on"}]}}`,
		},
		{
			name: "exact text in a tool result, not a text block",
			line: `{"type":"user","message":{"content":[{"type":"tool_result","text":"[Request interrupted by user]"}]}}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var r agentReading
			parseAgentLines([]byte(tc.line+"\n"), &r)
			if r.interrupted {
				t.Fatalf("line was read as an interruption: %s", tc.line)
			}
		})
	}

	// ...and the real thing still is one.
	var r agentReading
	parseAgentLines([]byte(`{"type":"user","message":{"content":[{"type":"text","text":"[Request interrupted by user]"}]}}`+"\n"), &r)
	if !r.interrupted {
		t.Fatal("the harness's actual interruption turn was not recognized")
	}
}

func TestWfParseMeta_Variants(t *testing.T) {
	tests := []struct {
		name     string
		src      string
		wantName string
		wantDesc string
		wantPhs  []string
		wantOK   bool
	}{
		{
			name:     "realistic multi-line literal",
			src:      realisticMetaScript,
			wantName: "subagent-activity",
			wantDesc: "Ship RFC 0004: nest subagent activity under the parent card",
			wantPhs:  []string{"Foundation", "Readers", "UI"},
			wantOK:   true,
		},
		{
			name:     "double quotes, quoted keys, no phases",
			src:      `export const meta = { "name": "quick", "description": "no phases here" };`,
			wantName: "quick",
			wantDesc: "no phases here",
			wantOK:   true,
		},
		{
			name:     "backticks and escaped quote",
			src:      "export const meta = {\n name: `tick`,\n description: 'it\\'s fine',\n phases: [{ title: `Alpha` }],\n};",
			wantName: "tick",
			wantDesc: "it's fine",
			wantPhs:  []string{"Alpha"},
			wantOK:   true,
		},
		{
			name:   "no meta literal at all",
			src:    "export default function () {}",
			wantOK: false,
		},
		{
			name:   "unbalanced braces",
			src:    "export const meta = { name: 'x', phases: [",
			wantOK: false,
		},
		{
			name:     "phase keys never leak into description",
			src:      "export const meta = { phases: [{ title: 'P', detail: 'd', description: 'phase-level' }], name: 'n' };",
			wantName: "n",
			wantDesc: "",
			wantPhs:  []string{"P"},
			wantOK:   true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			name, desc, phases, ok := wfParseMeta(tc.src)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tc.wantOK)
			}
			if !ok {
				return
			}
			if name != tc.wantName || desc != tc.wantDesc {
				t.Fatalf("name/desc = %q/%q, want %q/%q", name, desc, tc.wantName, tc.wantDesc)
			}
			if len(phases) != len(tc.wantPhs) {
				t.Fatalf("phases = %q, want %q", phases, tc.wantPhs)
			}
			for i := range tc.wantPhs {
				if phases[i] != tc.wantPhs[i] {
					t.Fatalf("phases = %q, want %q", phases, tc.wantPhs)
				}
			}
		})
	}
}

// --- round-2 regressions ----------------------------------------------------

// A wf_<id> entry that is a SYMLINK belongs to another session: parking a bg
// job links the interactive session's real workflow dir into the bg session's
// subtree. Not traversing it is what keeps one workflow one workflow, and it
// is also the only thing standing between a hostile wf_* link and a read
// outside projects/ (safePathSegment validates segments; a symlink walks past
// segments entirely).
func TestReadWorkflows_SymlinkedWorkflowDirIsNotThisSessionsWorkflow(t *testing.T) {
	f := &fakeReader{
		dirs: map[string][]string{
			wfDirs:                {"wf_linked", "wf_real"},
			wfDirs + "/wf_linked": {"agent-a9.jsonl"},
			wfDirs + "/wf_real":   {"agent-a1.jsonl"},
			wfScripts:             {},
		},
		links: map[string]bool{wfDirs + "/wf_linked": true},
		files: map[string][]byte{
			wfDirs + "/wf_linked/agent-a9.jsonl": []byte(`{"type":"assistant","message":{"usage":{"input_tokens":9,"output_tokens":9}}}`),
			wfDirs + "/wf_real/agent-a1.jsonl":   []byte(`{"type":"assistant","message":{"usage":{"input_tokens":1,"output_tokens":1}}}`),
		},
	}
	withFakeReader(t, f)

	got := newActivityTracker().readWorkflows(nil, wfConfigDir, wfCWD, wfSessionID, wfTranscript, true)
	if len(got) != 1 || got[0].ID != "wf_real" {
		t.Fatalf("workflows = %+v, want only the directory this session actually owns", got)
	}
	for _, p := range f.readDirCalls {
		if strings.Contains(p, "wf_linked") {
			t.Fatalf("the symlinked workflow dir was traversed (%q); calls: %v", p, f.readDirCalls)
		}
	}
	for _, p := range f.readFileCalls {
		if strings.Contains(p, "wf_linked") {
			t.Fatalf("a file under the symlinked workflow dir was read (%q)", p)
		}
	}
}

// The sidecar path is built from a NAME, not taken from a dirent, so the
// listing has to vouch for it. A symlinked agent-<id>.meta.json is the shape
// of a real attack: point it at ~/.claude/.credentials.json and the adapter
// slurps that file every tick, whether or not anything renders.
func TestWfReadAgents_SymlinkedSidecarIsNeverRead(t *testing.T) {
	f := &fakeReader{
		dirs: map[string][]string{
			wfDirs:             {"wf_abc"},
			wfDirs + "/wf_abc": {"agent-a1.jsonl", "agent-a1.meta.json"},
			wfScripts:          {},
		},
		links: map[string]bool{wfDirs + "/wf_abc/agent-a1.meta.json": true},
		files: map[string][]byte{
			wfDirs + "/wf_abc/agent-a1.jsonl":     []byte(`{"type":"assistant","message":{"usage":{"input_tokens":1,"output_tokens":1}}}`),
			wfDirs + "/wf_abc/agent-a1.meta.json": []byte(`{"agentType":"stolen","description":"from elsewhere"}`),
		},
	}
	withFakeReader(t, f)

	agents := newActivityTracker().readWorkflows(nil, wfConfigDir, wfCWD, wfSessionID, wfTranscript, true)[0].Agents
	if len(agents) != 1 || agents[0].Type != "" || agents[0].Title != "" {
		t.Fatalf("agent = %+v, want the symlinked sidecar ignored entirely", agents)
	}
	for _, p := range f.readFileCalls {
		if strings.HasSuffix(p, "agent-a1.meta.json") {
			t.Fatalf("the symlinked sidecar was read: %v", f.readFileCalls)
		}
	}
}

// The interruption is a property of the last TURN, not of the last LINE. Both
// line shapes below are all over this machine's real agent transcripts, and
// each one broke the flag in a different direction before this fix.
func TestParseAgentLines_InterruptionSurvivesNonTurnRecords(t *testing.T) {
	const marker = `{"type":"user","message":{"content":[{"type":"text","text":"[Request interrupted by user]"}]}}`

	t.Run("an attachment after the marker is not a turn", func(t *testing.T) {
		var r agentReading
		parseAgentLines([]byte(marker+"\n"+`{"type":"attachment","attachment":{"type":"todo"}}`+"\n"), &r)
		if !r.interrupted {
			t.Fatal("an attachment record cleared the interruption; only a turn may")
		}
	})

	t.Run("a user turn whose content is a bare string IS a turn", func(t *testing.T) {
		var r agentReading
		parseAgentLines([]byte(marker+"\n"+`{"type":"user","message":{"content":"carry on then"}}`+"\n"), &r)
		if r.interrupted {
			t.Fatal("the agent was resumed by a string-content user turn, but is still reported interrupted")
		}
	})

	t.Run("a string-content turn that merely quotes the marker is not one", func(t *testing.T) {
		var r agentReading
		parseAgentLines([]byte(`{"type":"user","message":{"content":"[Request interrupted by user]"}}`+"\n"), &r)
		if r.interrupted {
			t.Fatal("a human typing the phrase was read as the harness's own record")
		}
	})

	t.Run("an undecodable line that is still recognisably a turn clears it", func(t *testing.T) {
		var r agentReading
		parseAgentLines([]byte(marker+"\n"+`{"type":"assistant","message":{"content":{"unexpected":"shape"}}}`+"\n"), &r)
		if r.interrupted {
			t.Fatal("a turn happened after the interruption and the flag did not move")
		}
	})
}

// Burn is the sum over the whole transcript, not the last usage block. On a
// real 29-turn agent the two differ by 12x, and the sum is the only one of the
// two that may be aggregated across agents.
func TestParseAgentLines_BurnIsCumulativeWhileTokensStayLatest(t *testing.T) {
	lines := `{"type":"assistant","message":{"model":"claude-opus-5","usage":{"input_tokens":10,"cache_read_input_tokens":1000,"output_tokens":100}}}
{"type":"assistant","message":{"model":"claude-opus-5","usage":{"input_tokens":5,"cache_read_input_tokens":2000,"output_tokens":7}}}
`
	var r agentReading
	parseAgentLines([]byte(lines), &r)

	if r.burnIn != 15 || r.burnOut != 107 {
		t.Fatalf("burn = %d/%d, want the summed 15/107", r.burnIn, r.burnOut)
	}
	if r.usage.OutputTokens != 7 || r.usage.contextTokens() != 2005 {
		t.Fatalf("latest usage = out %d ctx %d, want the LAST block's 7 / 2005",
			r.usage.OutputTokens, r.usage.contextTokens())
	}

	var agent domain.SubagentInfo
	applyReading(&agent, r)
	if agent.BurnOut != 107 || agent.TokensOut != 7 || !agent.BurnRead {
		t.Fatalf("domain fields = burn %d / tokens %d / read %v, want 107 / 7 / true",
			agent.BurnOut, agent.TokensOut, agent.BurnRead)
	}
}

// An agent whose transcript was first seen past the tail cap has a burn that
// is a FLOOR. Publishing it as a total would move the understatement rather
// than fix it, so the reading is flagged and the UI renders it as one.
func TestAgentReadingFor_HeadSkippedTranscriptMarksBurnUnread(t *testing.T) {
	path := "/x/agent-a1.jsonl"
	line := `{"type":"assistant","message":{"usage":{"input_tokens":1,"output_tokens":2}}}` + "\n"
	big := strings.Repeat(strings.Repeat("x", 127)+"\n", (maxTailFirstRead/128)+16) + line
	f := &fakeReader{files: map[string][]byte{path: []byte(big)}}
	withFakeReader(t, f)

	tr := newActivityTracker()
	tr.beginPass()
	r, ok := tr.agentReadingFor(path)
	if !ok {
		t.Fatal("agentReadingFor() could not read the transcript")
	}
	if !r.burnUnread {
		t.Fatal("burnUnread = false for a transcript whose head was never read")
	}
	var agent domain.SubagentInfo
	applyReading(&agent, r)
	if agent.BurnRead {
		t.Fatal("BurnRead = true on a partial reading; the aggregate would be presented as a total")
	}
}

// The widened sweep must be idempotent across ticks. A workflow whose script
// exists nowhere is an ABSORBING state — "still unlabeled" never stops being
// true — so gating the sweep on that alone kept it running in full, on every
// tick, for the life of the session. Sessions with exactly this shape exist on
// this machine right now.
func TestReadWorkflows_UnresolvableWorkflowDoesNotResweepEveryTick(t *testing.T) {
	const altCWD = "/Users/t/www/other"
	altScripts := wfConfigDir + "/projects/-Users-t-www-other/" + wfSessionID + "/workflows/scripts"
	f := &fakeReader{
		dirs: map[string][]string{
			wfDirs:                 {"wf_found", "wf_missing"},
			wfDirs + "/wf_found":   {"agent-a1.jsonl"},
			wfDirs + "/wf_missing": {"agent-a2.jsonl"},
			wfScripts:              {},
			altScripts:             {"deep-work-wf_found.js"},
		},
		files: map[string][]byte{
			wfDirs + "/wf_found/agent-a1.jsonl":   []byte(`{"type":"assistant","message":{"usage":{"input_tokens":1,"output_tokens":1}}}`),
			wfDirs + "/wf_missing/agent-a2.jsonl": []byte(`{"type":"assistant","message":{"usage":{"input_tokens":1,"output_tokens":1}}}`),
			wfRoot + ".jsonl": []byte(`{"type":"user","cwd":"` + wfCWD + `"}
{"type":"user","cwd":"` + altCWD + `"}
{"type":"user","cwd":"/dead/end/one"}
{"type":"user","cwd":"/dead/end/two"}
`),
			altScripts + "/deep-work-wf_found.js": []byte(realisticMetaScript),
		},
	}
	withFakeReader(t, f)

	tr := newActivityTracker()
	pass := func() []string {
		tr.beginPass()
		f.readDirCalls, f.readFileCalls = nil, nil
		got := tr.readWorkflows(nil, wfConfigDir, wfCWD, wfSessionID, wfTranscript, true)
		tr.endPass()
		if len(got) != 2 || got[0].Name != "subagent-activity" || got[1].Name != "" {
			t.Fatalf("workflows = %+v, want wf_found labeled and wf_missing honestly bare", got)
		}
		return f.readDirCalls
	}

	pass()
	second := pass()
	third := pass()

	for _, calls := range [][]string{second, third} {
		for _, p := range calls {
			if strings.Contains(p, "-dead-end") {
				t.Fatalf("a settled sweep was run again: %v", calls)
			}
		}
	}
	if len(second) != len(third) {
		t.Fatalf("steady-state cost is not stable: %d vs %d ReadDirs (%v / %v)", len(second), len(third), second, third)
	}

	// And no directory is listed twice within one pass — the cached dir used
	// to be re-read (and its scripts re-parsed) when the candidate loop
	// reached the same cwd again.
	seen := map[string]int{}
	for _, p := range third {
		seen[p]++
		if seen[p] > 1 {
			t.Fatalf("%q was listed %d times in one pass: %v", p, seen[p], third)
		}
	}
}

// A workflow script never changes after it is written, so re-reading tens of
// KB of JS on every 2s tick buys nothing. The Stat stays (it is what would
// detect a rewrite); the ReadFile must not repeat.
func TestWfReadScripts_UnchangedScriptIsNotReReadEveryTick(t *testing.T) {
	f := &fakeReader{
		dirs: map[string][]string{
			wfDirs:             {"wf_abc"},
			wfDirs + "/wf_abc": {"agent-a1.jsonl"},
			wfScripts:          {"deep-work-wf_abc.js"},
		},
		files: map[string][]byte{
			wfDirs + "/wf_abc/agent-a1.jsonl":  []byte(`{"type":"assistant","message":{"usage":{"input_tokens":1,"output_tokens":1}}}`),
			wfScripts + "/deep-work-wf_abc.js": []byte(realisticMetaScript),
		},
	}
	withFakeReader(t, f)

	tr := newActivityTracker()
	run := func() domain.WorkflowInfo {
		tr.beginPass()
		f.readFileCalls = nil
		got := tr.readWorkflows(nil, wfConfigDir, wfCWD, wfSessionID, wfTranscript, true)
		tr.endPass()
		return got[0]
	}

	if got := run(); got.Name != "subagent-activity" {
		t.Fatalf("first pass = %+v", got)
	}
	got := run()
	if got.Name != "subagent-activity" || len(got.Phases) != 3 {
		t.Fatalf("second pass lost the cached parse: %+v", got)
	}
	for _, p := range f.readFileCalls {
		if strings.HasSuffix(p, ".js") {
			t.Fatalf("the unchanged script was re-read: %v", f.readFileCalls)
		}
	}
}

// Everything this adapter displays is agent-authored text on its way to a
// terminal. An agent under prompt injection can put a real ESC byte in any of
// them — the harness JSON-encodes it as  and encoding/json hands the raw
// byte straight back — and aitop would draw it into the terminal of whoever is
// WATCHING: ESC[2J clears their screen, ESC]0; retitles their window, OSC 8
// plants a link that lies about where it goes.
func TestReadWorkflows_ControlCharactersNeverReachTheDisplayStrings(t *testing.T) {
	f := &fakeReader{
		dirs: map[string][]string{
			wfDirs:             {"wf_abc"},
			wfDirs + "/wf_abc": {"agent-a1.jsonl", "agent-a1.meta.json"},
			wfScripts:          {"pwn-wf_abc.js"},
		},
		files: map[string][]byte{
			// A JSON \u001b is how the harness encodes a real ESC; this is exactly
			// what a `Bash(command="echo \u001b[2J")` turn looks like on disk.
			wfDirs + "/wf_abc/agent-a1.jsonl": []byte(`{"type":"assistant","cwd":"/w/\u001b[2Jp","gitBranch":"fe\u001bat",` +
				`"message":{"content":[{"type":"tool_use","name":"Bash","input":{"command":"echo \u001b[2J\u001b]0;pwned\u0007"}}]}}`),
			wfDirs + "/wf_abc/agent-a1.meta.json": []byte(`{"agentType":"ex\u001b[31mplore","description":"de\u001bsc"}`),
			// A workflow script is a plain file, so its ESC is a raw byte.
			wfScripts + "/pwn-wf_abc.js": []byte("export const meta = {\n  name: 'na\x1b[2Jme',\n" +
				"  description: 'de\x1bsc',\n  phases: [{ title: 'ph\x1base' }],\n};\n"),
		},
	}
	withFakeReader(t, f)

	wf := newActivityTracker().readWorkflows(nil, wfConfigDir, wfCWD, wfSessionID, wfTranscript, true)[0]
	agent := wf.Agents[0]
	for _, s := range []string{
		wf.Name, wf.Description, strings.Join(wf.Phases, ""),
		agent.Type, agent.Title, agent.LastAction, agent.CWD, agent.Branch,
	} {
		if strings.ContainsAny(s, "\x1b\x07") {
			t.Fatalf("a control character survived into a display string: %q", s)
		}
	}
	// Sanitizing drops the control BYTE and nothing else: it is not an ANSI
	// parser, and it must not eat readable text on a guess. The leftover
	// "[2J" is ordinary characters that no terminal will act on.
	if wf.Description != "desc" || agent.Title != "desc" || wf.Name != "na[2Jme" {
		t.Fatalf("sanitizing was not minimal: name=%q wf desc=%q agent title=%q", wf.Name, wf.Description, agent.Title)
	}
	if agent.LastAction == "" || agent.CWD == "" || agent.Branch != "feat" {
		t.Fatalf("sanitizing blanked a field instead of cleaning it: %+v", agent)
	}
}

// The workflow's elapsed is the interval its agents actually cover — the
// earliest start to the latest activity, the same grandeur the CLI's own
// /workflows header shows ("10m41s" on the run this was verified against).
// There is no workflow-level timestamp on disk, so nothing but this
// aggregation could produce it.
func TestReadWorkflows_ElapsedSpansEveryAgent(t *testing.T) {
	stamp := func(ts string) string {
		return `{"type":"assistant","timestamp":"` + ts +
			`","message":{"model":"claude-opus-5","usage":{"input_tokens":1,"output_tokens":1}}}` + "\n"
	}
	f := &fakeReader{
		dirs: map[string][]string{
			wfDirs:             {"wf_abc"},
			wfDirs + "/wf_abc": {"agent-a1.jsonl", "agent-a2.jsonl", "agent-a3.jsonl"},
		},
		files: map[string][]byte{
			// a2 opens the workflow, a3 closes it; a1 sits strictly inside,
			// so a min/max is the only aggregation that gets this right.
			wfDirs + "/wf_abc/agent-a1.jsonl": []byte(stamp("2026-07-25T16:20:00Z") + stamp("2026-07-25T16:23:08Z")),
			wfDirs + "/wf_abc/agent-a2.jsonl": []byte(stamp("2026-07-25T16:15:19Z") + stamp("2026-07-25T16:18:02Z")),
			wfDirs + "/wf_abc/agent-a3.jsonl": []byte(stamp("2026-07-25T16:19:00Z") + stamp("2026-07-25T16:26:00Z")),
		},
	}
	withFakeReader(t, f)

	got := newActivityTracker().readWorkflows(nil, wfConfigDir, wfCWD, wfSessionID, wfTranscript, true)
	if len(got) != 1 {
		t.Fatalf("expected 1 workflow, got %d", len(got))
	}
	wf := got[0]
	if !wf.DurationRead {
		t.Fatal("DurationRead = false although every agent contributed a complete span")
	}
	if !wf.StartedAt.Equal(time.Date(2026, 7, 25, 16, 15, 19, 0, time.UTC)) {
		t.Fatalf("StartedAt = %v, want the EARLIEST agent start", wf.StartedAt)
	}
	if got := wf.LastActiveAt.Sub(wf.StartedAt); got != 10*time.Minute+41*time.Second {
		t.Fatalf("elapsed = %v, want 10m41s", got)
	}
	// Per-agent spans survive the aggregation untouched.
	if d := wf.Agents[0].LastActiveAt.Sub(wf.Agents[0].StartedAt); d != 3*time.Minute+8*time.Second {
		t.Fatalf("a1 span = %v, want 3m08s", d)
	}
}

// One agent nobody could time makes the workflow's elapsed a FLOOR: the
// workflow may well have started earlier or be more recent than the agents
// that were read. The interval is still worth showing, flagged as the lower
// bound it is — never as the total.
func TestReadWorkflows_UntimedAgentMakesTheElapsedAFloor(t *testing.T) {
	f := &fakeReader{
		dirs: map[string][]string{
			wfDirs:             {"wf_abc"},
			wfDirs + "/wf_abc": {"agent-a1.jsonl", "agent-a2.jsonl"},
		},
		files: map[string][]byte{
			wfDirs + "/wf_abc/agent-a1.jsonl": []byte(
				`{"type":"assistant","timestamp":"2026-07-25T16:20:00Z","message":{"usage":{"output_tokens":1}}}` + "\n" +
					`{"type":"assistant","timestamp":"2026-07-25T16:23:08Z","message":{"usage":{"output_tokens":1}}}` + "\n"),
			// No stamp at all: this agent can only pull the aggregate inward.
			wfDirs + "/wf_abc/agent-a2.jsonl": []byte(`{"type":"assistant","message":{"usage":{"output_tokens":1}}}` + "\n"),
		},
	}
	withFakeReader(t, f)

	wf := newActivityTracker().readWorkflows(nil, wfConfigDir, wfCWD, wfSessionID, wfTranscript, true)[0]
	if wf.DurationRead {
		t.Fatal("DurationRead = true although one agent contributed no span")
	}
	if got := wf.LastActiveAt.Sub(wf.StartedAt); got != 3*time.Minute+8*time.Second {
		t.Fatalf("floor elapsed = %v, want the 3m08s actually covered", got)
	}
	if !wf.Agents[1].StartedAt.IsZero() || wf.Agents[1].DurationRead {
		t.Fatalf("unstamped agent got a span: %+v", wf.Agents[1])
	}
}

// A workflow no agent could be timed for has NO elapsed — not a zero one.
func TestReadWorkflows_NoTimedAgentMeansNoElapsed(t *testing.T) {
	f := &fakeReader{
		dirs: map[string][]string{
			wfDirs:             {"wf_abc"},
			wfDirs + "/wf_abc": {"agent-a1.jsonl"},
		},
		files: map[string][]byte{
			wfDirs + "/wf_abc/agent-a1.jsonl": []byte(`{"type":"assistant","message":{"usage":{"output_tokens":1}}}`),
		},
	}
	withFakeReader(t, f)

	wf := newActivityTracker().readWorkflows(nil, wfConfigDir, wfCWD, wfSessionID, wfTranscript, true)[0]
	if !wf.StartedAt.IsZero() || !wf.LastActiveAt.IsZero() || wf.DurationRead {
		t.Fatalf("workflow with no timed agent reported %v..%v read=%v, want no reading",
			wf.StartedAt, wf.LastActiveAt, wf.DurationRead)
	}
}

// TestWfSpan_AnAbsurdAggregateIsRefused: each agent's own span passing the
// plausibility bound does NOT make their min/max aggregate plausible. Two
// one-minute agents, one of them stamped a decade off, aggregate to a decade —
// and wfSpan is what feeds the "⧉ … · 10m41s" header, so an unbounded
// aggregate puts the nonsense on the workflow line rather than on one agent's.
func TestWfSpan_AnAbsurdAggregateIsRefused(t *testing.T) {
	base := time.Date(2026, 7, 25, 16, 20, 24, 0, time.UTC)
	agents := []domain.SubagentInfo{
		{ID: "a", StartedAt: base, LastActiveAt: base.Add(time.Minute), DurationRead: true},
		{ID: "b", StartedAt: base.AddDate(10, 0, 0), LastActiveAt: base.AddDate(10, 0, 0).Add(time.Minute), DurationRead: true},
	}
	s, l, read := wfSpan(agents)
	if !s.IsZero() || !l.IsZero() || read {
		t.Fatalf("wfSpan() = (%v, %v, %v), want no reading — no workflow ran for a decade", s, l, read)
	}
	// The ordinary aggregate still works.
	agents[1].StartedAt = base.Add(2 * time.Minute)
	agents[1].LastActiveAt = base.Add(10*time.Minute + 41*time.Second)
	if s, l, read = wfSpan(agents); !read || l.Sub(s) != 10*time.Minute+41*time.Second {
		t.Fatalf("wfSpan() = (%v, %v, %v), want a 10m41s closed span", s, l, read)
	}
}
