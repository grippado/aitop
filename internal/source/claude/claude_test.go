package claude

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/grippado/aitop/internal/domain"
)

// fakeFileInfo/fakeDirEntry model the ONE property of a real listing the
// readers now depend on: an entry's TYPE comes from the dirent (an lstat), so
// a symlink is neither a directory nor a regular file, whatever it points at.
// A fake that reported every entry as a plain file would let a symlink test
// pass for the wrong reason.
type fakeFileInfo struct {
	name  string
	isDir bool
	link  bool
	size  int64
}

func (f fakeFileInfo) Name() string { return f.name }
func (f fakeFileInfo) Size() int64  { return f.size }
func (f fakeFileInfo) Mode() fs.FileMode {
	switch {
	case f.link:
		return fs.ModeSymlink
	case f.isDir:
		return fs.ModeDir
	default:
		return 0
	}
}
func (f fakeFileInfo) ModTime() time.Time { return time.Time{} }
func (f fakeFileInfo) IsDir() bool        { return f.isDir }
func (f fakeFileInfo) Sys() interface{}   { return nil }

type fakeDirEntry struct{ info fakeFileInfo }

func (e fakeDirEntry) Name() string               { return e.info.name }
func (e fakeDirEntry) IsDir() bool                { return e.info.isDir }
func (e fakeDirEntry) Type() fs.FileMode          { return e.info.Mode().Type() }
func (e fakeDirEntry) Info() (fs.FileInfo, error) { return e.info, nil }

// fakeReader never touches a real ~/.claude directory — every path this
// adapter can request is served from an in-memory map instead.
type fakeReader struct {
	files map[string][]byte
	dirs  map[string][]string // dir path -> file names present
	// links are full paths that a listing must report as SYMLINKS. What they
	// resolve to is deliberately not modelled: a reader that refuses to
	// traverse them never needs to know.
	links map[string]bool
	// Call log, so a test can assert what an adapter tick actually COSTS
	// (see TestSessions_MissingActivityTreeCostsOneStat) — appended to on
	// every request, including the ones that fail.
	statCalls     []string
	readDirCalls  []string
	readFileCalls []string
	// readFromBytes counts the bytes the adapter actually asked for through
	// ReadFrom, so a test can assert that a second tick re-reads nothing.
	readFromBytes int64
}

func (f *fakeReader) ReadFile(path string) ([]byte, error) {
	f.readFileCalls = append(f.readFileCalls, path)
	if b, ok := f.files[path]; ok {
		return b, nil
	}
	return nil, os.ErrNotExist
}

func (f *fakeReader) ReadDir(path string) ([]os.DirEntry, error) {
	f.readDirCalls = append(f.readDirCalls, path)
	names, ok := f.dirs[path]
	if !ok {
		return nil, os.ErrNotExist
	}
	var out []os.DirEntry
	for _, n := range names {
		full := filepath.Join(path, n)
		_, isDir := f.dirs[full]
		link := f.links[full]
		out = append(out, fakeDirEntry{fakeFileInfo{name: n, isDir: isDir && !link, link: link}})
	}
	return out, nil
}

func (f *fakeReader) Stat(path string) (os.FileInfo, error) {
	f.statCalls = append(f.statCalls, path)
	if _, ok := f.dirs[path]; ok {
		return fakeFileInfo{name: path, isDir: true}, nil
	}
	if b, ok := f.files[path]; ok {
		return fakeFileInfo{name: path, size: int64(len(b))}, nil
	}
	return nil, os.ErrNotExist
}

func (f *fakeReader) ReadFrom(path string, offset int64) ([]byte, int64, error) {
	f.readFromBytes += int64(len(f.files[path])) - offset
	b, ok := f.files[path]
	if !ok {
		return nil, 0, os.ErrNotExist
	}
	size := int64(len(b))
	if offset > size {
		offset = 0
	}
	return b[offset:], size, nil
}

func withFakeReader(t *testing.T, f *fakeReader) {
	t.Helper()
	orig := reader
	reader = f
	t.Cleanup(func() { reader = orig })
}

// withFakeAlive states which session PIDs are alive, so a test never depends
// on whichever processes happen to exist on the machine running it — Alive now
// gates whether a workflow journal may report an agent as running.
func withFakeAlive(t *testing.T, alive map[int]bool) {
	t.Helper()
	orig := processAlive
	processAlive = func(pid int) bool { return alive[pid] }
	t.Cleanup(func() { processAlive = orig })
}

func TestSessions_ParsesSessionFiles(t *testing.T) {
	configDir := "/home/test/.claude"
	f := &fakeReader{
		dirs: map[string][]string{
			configDir + "/sessions": {"111.json", "not-json.txt"},
		},
		files: map[string][]byte{
			configDir + "/sessions/111.json": []byte(`{"pid":111,"sessionId":"s1","cwd":"/x","status":"busy","updatedAt":1000}`),
		},
	}
	withFakeReader(t, f)
	// Guard the trailing PPID walk against live gopsutil (invariant 3) in case
	// PID 111 happens to be alive on the host running the suite.
	withFakePpid(t, map[int]int{})

	a := &Adapter{configDir: configDir, transcript: newTranscriptTracker(), activity: newActivityTracker()}
	sessions, err := a.Sessions(nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(sessions) != 1 {
		t.Fatalf("expected 1 session (non-.json file skipped), got %d", len(sessions))
	}
	s := sessions[0]
	if s.ID != "s1" || s.CWD != "/x" || s.Status != "busy" {
		t.Fatalf("unexpected session parsed: %+v", s)
	}
}

// A full session file must surface every Layer-0 key verbatim — these are
// the fields that make an otherwise-opaque bg card readable.
func TestSessions_PopulatesLayerZeroFieldsVerbatim(t *testing.T) {
	configDir := "/home/test/.claude"
	f := &fakeReader{
		dirs: map[string][]string{
			configDir + "/sessions": {"45509.json"},
		},
		files: map[string][]byte{
			configDir + "/sessions/45509.json": []byte(`{"pid":45509,"sessionId":"9c66d3d9","cwd":"/w/p",` +
				`"startedAt":1784996612833,"version":"2.1.220","kind":"bg","entrypoint":"cli",` +
				`"name":"vozes-f2-posts-feature","nameSource":"derived","jobId":"9c66d3d9","agent":"claude",` +
				`"status":"busy","updatedAt":1784996613463}`),
		},
	}
	withFakeReader(t, f)
	withFakePpid(t, map[int]int{})

	a := &Adapter{configDir: configDir, transcript: newTranscriptTracker(), activity: newActivityTracker()}
	sessions, err := a.Sessions(nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(sessions) != 1 {
		t.Fatalf("expected 1 session, got %d", len(sessions))
	}
	s := sessions[0]
	if s.Name != "vozes-f2-posts-feature" || s.NameSource != "derived" {
		t.Fatalf("Name/NameSource = %q/%q, want verbatim passthrough", s.Name, s.NameSource)
	}
	if s.JobID != "9c66d3d9" || s.ParkedJobID != "" {
		t.Fatalf("JobID/ParkedJobID = %q/%q; ParkedJobID must stay empty when the file omits it", s.JobID, s.ParkedJobID)
	}
	if s.AgentType != "claude" || s.Entrypoint != "cli" || s.Version != "2.1.220" {
		t.Fatalf("AgentType/Entrypoint/Version = %q/%q/%q", s.AgentType, s.Entrypoint, s.Version)
	}
	if !s.StartedAt.Equal(time.UnixMilli(1784996612833)) {
		t.Fatalf("StartedAt = %v, want the file's own startedAt", s.StartedAt)
	}
	// The transcript is absent here, so Title must NOT be back-filled from
	// Name: precedence is ai-title wins, Name stays a separate field.
	if s.Title != "" {
		t.Fatalf("Title = %q, want empty: no ai-title on disk and Name must not masquerade as one", s.Title)
	}
}

// The interactive half of the park link: parkedJobId is read, jobId is not
// invented to match it.
func TestSessions_ReadsParkedJobIDWithoutInventingJobID(t *testing.T) {
	configDir := "/home/test/.claude"
	f := &fakeReader{
		dirs: map[string][]string{configDir + "/sessions": {"62699.json"}},
		files: map[string][]byte{
			configDir + "/sessions/62699.json": []byte(`{"pid":62699,"sessionId":"16e72793","cwd":"/w/p",` +
				`"kind":"interactive","name":"vozes-f2-posts-feature","status":"idle","parkedJobId":"9c66d3d9"}`),
		},
	}
	withFakeReader(t, f)
	withFakePpid(t, map[int]int{})

	a := &Adapter{configDir: configDir, transcript: newTranscriptTracker(), activity: newActivityTracker()}
	sessions, _ := a.Sessions(nil)
	if len(sessions) != 1 {
		t.Fatalf("expected 1 session, got %d", len(sessions))
	}
	s := sessions[0]
	if s.ParkedJobID != "9c66d3d9" {
		t.Fatalf("ParkedJobID = %q, want 9c66d3d9", s.ParkedJobID)
	}
	if s.JobID != "" {
		t.Fatalf("JobID = %q, want empty: the parked job id is not this session's own job id", s.JobID)
	}
}

// A minimal session file must leave every new field at its zero value —
// absence is reported as absence, never filled in.
func TestSessions_MinimalFileFabricatesNothing(t *testing.T) {
	configDir := "/home/test/.claude"
	f := &fakeReader{
		dirs: map[string][]string{configDir + "/sessions": {"222.json"}},
		files: map[string][]byte{
			configDir + "/sessions/222.json": []byte(`{"pid":222,"sessionId":"s2","cwd":"/y","status":"idle","updatedAt":1000}`),
		},
	}
	withFakeReader(t, f)
	withFakePpid(t, map[int]int{})

	a := &Adapter{configDir: configDir, transcript: newTranscriptTracker(), activity: newActivityTracker()}
	sessions, _ := a.Sessions(nil)
	if len(sessions) != 1 {
		t.Fatalf("expected 1 session, got %d", len(sessions))
	}
	s := sessions[0]
	if s.Name != "" || s.NameSource != "" || s.JobID != "" || s.ParkedJobID != "" ||
		s.AgentType != "" || s.Entrypoint != "" || s.Version != "" {
		t.Fatalf("expected every omitted Layer-0 string field empty, got %+v", s)
	}
	if !s.StartedAt.IsZero() {
		t.Fatalf("StartedAt = %v, want the zero time when startedAt is absent (not the epoch)", s.StartedAt)
	}
	if len(s.Subagents) != 0 || len(s.Workflows) != 0 {
		t.Fatalf("expected no subagents/workflows from Layer 0 alone, got %+v / %+v", s.Subagents, s.Workflows)
	}
}

// The ground-truth case that motivated RFC 0004: a bg session whose own
// transcript doesn't exist yet (so model/tokens/title are all honestly
// absent) but which has a real subagent + workflow tree on disk. Sessions()
// must surface that tree, and must still not invent anything for the
// session itself.
func TestSessions_PopulatesSubagentAndWorkflowTree(t *testing.T) {
	configDir := "/home/test/.claude"
	sid := "9c66d3d9"
	root := configDir + "/projects/-w-p/" + sid
	agentLine := `{"type":"assistant","cwd":"/w/p","gitBranch":"feat/x","effort":"high",` +
		`"message":{"model":"claude-opus-5","content":[{"type":"tool_use","name":"Bash","input":{"command":"go test ./..."}}],` +
		`"usage":{"input_tokens":100,"cache_read_input_tokens":900,"output_tokens":50}}}`

	f := &fakeReader{
		dirs: map[string][]string{
			configDir + "/sessions":            {"45509.json"},
			configDir + "/projects":            {"-w-p"},
			configDir + "/projects/-w-p":       {sid},
			root:                               {"subagents", "workflows"},
			root + "/subagents":                {"agent-a1.jsonl", "agent-a1.meta.json", "workflows"},
			root + "/subagents/workflows":      {"wf_7"},
			root + "/subagents/workflows/wf_7": {"agent-a2.jsonl", "agent-a2.meta.json", "journal.jsonl"},
			root + "/workflows":                {"scripts"},
			root + "/workflows/scripts":        {"ship-wf_7.js"},
		},
		files: map[string][]byte{
			configDir + "/sessions/45509.json": []byte(`{"pid":45509,"sessionId":"` + sid + `","cwd":"/w/p",` +
				`"kind":"bg","name":"vozes-f2-posts-feature","nameSource":"derived","jobId":"` + sid + `","status":"busy"}`),
			root + "/subagents/agent-a1.jsonl":                    []byte(agentLine),
			root + "/subagents/agent-a1.meta.json":                []byte(`{"agentType":"Explore","description":"Explore admin app"}`),
			root + "/subagents/workflows/wf_7/agent-a2.jsonl":     []byte(agentLine),
			root + "/subagents/workflows/wf_7/agent-a2.meta.json": []byte(`{"agentType":"workflow-subagent"}`),
			root + "/subagents/workflows/wf_7/journal.jsonl":      []byte(`{"type":"started","key":"v2:h","agentId":"a2"}`),
			root + "/workflows/scripts/ship-wf_7.js": []byte(
				"export const meta = { name: 'ship', description: 'Ship it', phases: [{title: 'Impl', detail: 'd'}] };"),
		},
	}
	withFakeReader(t, f)
	withFakePpid(t, map[int]int{})
	// Stated, not inherited from whatever PIDs this machine happens to run:
	// a workflow journal may only report "running" while the session that
	// owns it is alive.
	withFakeAlive(t, map[int]bool{45509: true})

	a := &Adapter{configDir: configDir, transcript: newTranscriptTracker(), activity: newActivityTracker()}
	sessions, _ := a.Sessions(nil)
	if len(sessions) != 1 {
		t.Fatalf("expected 1 session, got %d", len(sessions))
	}
	s := sessions[0]

	// Nothing about the SESSION itself was invented from the tree below it.
	if s.Title != "" || s.Model != "" || s.TokensIn != 0 || s.TokensOut != 0 {
		t.Fatalf("bg session has no transcript of its own; want empty title/model/tokens, got %+v", s)
	}

	if len(s.Subagents) != 1 {
		t.Fatalf("expected 1 plain subagent (the workflows/ subdir must not double-report), got %+v", s.Subagents)
	}
	sub := s.Subagents[0]
	if sub.ID != "a1" || sub.Type != "Explore" || sub.Title != "Explore admin app" {
		t.Fatalf("subagent identity = %+v", sub)
	}
	if sub.Model != "opus 5" || sub.Effort != "high" || sub.Branch != "feat/x" {
		t.Fatalf("subagent readings = %+v", sub)
	}
	if sub.TokensIn != 1000 || sub.TokensOut != 50 {
		t.Fatalf("subagent tokens = %d/%d, want 1000/50", sub.TokensIn, sub.TokensOut)
	}
	if sub.State != "" {
		t.Fatalf("State = %q; a subagent with no journal must stay indeterminate", sub.State)
	}

	if len(s.Workflows) != 1 || len(s.Workflows[0].Agents) != 1 {
		t.Fatalf("expected 1 workflow with 1 agent, got %+v", s.Workflows)
	}
	w := s.Workflows[0]
	if w.ID != "wf_7" || w.Name != "ship" || w.Description != "Ship it" || len(w.Phases) != 1 {
		t.Fatalf("workflow meta = %+v", w)
	}
	if w.Agents[0].State != domain.SubagentRunning {
		t.Fatalf("workflow agent State = %q, want running (started with no result)", w.Agents[0].State)
	}
}

// Cost gate: the overwhelmingly common session delegated nothing, and must
// pay exactly ONE failing syscall for that answer — no listing of projects/,
// no per-directory probing.
func TestSessions_MissingActivityTreeCostsOneStat(t *testing.T) {
	configDir := "/home/test/.claude"
	f := &fakeReader{
		dirs: map[string][]string{configDir + "/sessions": {"222.json"}},
		files: map[string][]byte{
			configDir + "/sessions/222.json": []byte(`{"pid":222,"sessionId":"s2","cwd":"/y","status":"idle"}`),
		},
	}
	withFakeReader(t, f)
	withFakePpid(t, map[int]int{})

	a := &Adapter{configDir: configDir, transcript: newTranscriptTracker(), activity: newActivityTracker()}
	sessions, _ := a.Sessions(nil)
	if len(sessions) != 1 || len(sessions[0].Subagents) != 0 || len(sessions[0].Workflows) != 0 {
		t.Fatalf("expected one session with no tree, got %+v", sessions)
	}

	gateRoot := configDir + "/projects/-y/s2"
	gateStats := 0
	for _, p := range f.statCalls {
		if p == gateRoot {
			gateStats++
			continue
		}
		if strings.Contains(p, "/subagents") || strings.Contains(p, "/workflows") {
			t.Fatalf("stat of %q: the gate must fail before any tree path is probed", p)
		}
	}
	if gateStats != 1 {
		t.Fatalf("gate stats = %d, want exactly 1 (%s)", gateStats, gateRoot)
	}
	for _, p := range f.readDirCalls {
		if strings.Contains(p, "/subagents") || strings.Contains(p, "/workflows") {
			t.Fatalf("ReadDir of %q: a missing tree must not be listed at all", p)
		}
	}
}

func TestUsage_SumsCostFileAndSkipsMissing(t *testing.T) {
	configDir := "/home/test/.claude"
	now := time.Now()
	dayPath := costDayPath(configDir, now)

	f := &fakeReader{
		files: map[string][]byte{
			dayPath: []byte(`{"uuid-a":{"base":1.0,"current":2.5},"uuid-b":{"base":0,"current":0.75}}`),
		},
	}
	withFakeReader(t, f)

	a := &Adapter{configDir: configDir, transcript: newTranscriptTracker(), activity: newActivityTracker()}
	u, err := a.Usage(nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := (2.5 - 1.0) + (0.75 - 0)
	if u.CostTodayUSD != want {
		t.Fatalf("CostTodayUSD = %v, want %v", u.CostTodayUSD, want)
	}
	if u.CostMonthUSD != 0 {
		t.Fatalf("expected 0 for missing month file (real zero, not fabricated), got %v", u.CostMonthUSD)
	}
	if !u.Available {
		t.Fatalf("expected Available=true: at least the cost-day file was real data")
	}
}

func TestUsage_DiscardsExpiredRateLimitWindow(t *testing.T) {
	setFakeCacheDir(t, "/home/test/.cache")
	past := time.Now().Add(-time.Hour).Format(time.RFC3339Nano)

	f := &fakeReader{
		files: map[string][]byte{
			"/home/test/.cache/ccstatusline/usage.json": []byte(
				`{"sessionUsage":90,"sessionResetAt":"` + past + `","weeklyUsage":50,"weeklyResetAt":"` + past + `"}`),
		},
	}
	withFakeReader(t, f)

	a := &Adapter{configDir: "/home/test/.claude", transcript: newTranscriptTracker(), activity: newActivityTracker()}
	u, err := a.Usage(nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if u.LimitFiveHour != nil || u.LimitWeekly != nil {
		t.Fatalf("expected nil limits for an expired reset window, got 5h=%v 7d=%v", u.LimitFiveHour, u.LimitWeekly)
	}
	if u.Available {
		t.Fatalf("expected Available=false: no cost file and only an expired rate-limit reading, nothing real")
	}
}

func TestUsage_LiveCcstatuslineCacheIsUsed(t *testing.T) {
	setFakeCacheDir(t, "/home/test/.cache")
	future := time.Now().Add(2 * time.Hour).Format(time.RFC3339Nano)

	f := &fakeReader{
		files: map[string][]byte{
			"/home/test/.cache/ccstatusline/usage.json": []byte(
				`{"sessionUsage":0,"sessionResetAt":"` + future + `","weeklyUsage":22,"weeklyResetAt":"` + future + `"}`),
		},
	}
	withFakeReader(t, f)

	a := &Adapter{configDir: "/home/test/.claude", transcript: newTranscriptTracker(), activity: newActivityTracker()}
	u, err := a.Usage(nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if u.LimitFiveHour == nil || *u.LimitFiveHour != 0 {
		t.Fatalf("expected LimitFiveHour=0 (a real reading, not absent), got %v", u.LimitFiveHour)
	}
	if u.LimitWeekly == nil || *u.LimitWeekly != 22 {
		t.Fatalf("expected LimitWeekly=22, got %v", u.LimitWeekly)
	}
	if !u.Available {
		t.Fatalf("expected Available=true: live rate-limit reading counts as real data")
	}
}

func TestUsage_NothingFoundIsUnavailable(t *testing.T) {
	setFakeCacheDir(t, "/home/test/.cache")
	withFakeReader(t, &fakeReader{})

	a := &Adapter{configDir: "/home/test/.claude", transcript: newTranscriptTracker(), activity: newActivityTracker()}
	u, err := a.Usage(nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if u.Available {
		t.Fatalf("expected Available=false when no cost file and no rate-limit cache exist at all")
	}
	if u.CostTodayUSD != 0 || u.LimitFiveHour != nil || u.LimitWeekly != nil {
		t.Fatalf("expected all fields at zero-value/nil, got %+v", u)
	}
}

// setFakeCacheDir points ccstatuslineCacheDir() at a fake location for the
// duration of the test via XDG_CACHE_HOME, so no real ~/.cache is touched.
func setFakeCacheDir(t *testing.T, dir string) {
	t.Helper()
	t.Setenv("XDG_CACHE_HOME", dir)
}
