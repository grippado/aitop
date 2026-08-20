package webserver

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/grippado/aitop/internal/domain"
	"github.com/grippado/aitop/internal/ui/panes/cards"
)

// fakeSnapshot is a known, hand-built Snapshot — the test never touches a real
// tool directory or the collector, only this fixture through a fake PullFunc.
//
// It deliberately covers every shape the payload has to get right: a rich
// session with a delegated tree, its job-linked bg child (a card with almost
// nothing read), a second tool whose session has no readings at all, and a dead
// session that must not become a card.
func fakeSnapshot() domain.Snapshot {
	t0 := time.Date(2026, 7, 14, 11, 50, 0, 0, time.UTC)
	return domain.Snapshot{
		TakenAt: time.Date(2026, 7, 14, 12, 0, 0, 0, time.UTC),
		Warming: false,
		System:  domain.SystemStats{PerCoreCPUPct: []float64{10, 20}, MemUsedMB: 4096, MemTotalMB: 16384},
		Tools: []domain.ToolStatus{
			{Tool: "claude-code", Installed: true, Running: true, SessionCount: 2},
			{Tool: "codex", Installed: true, Running: true, SessionCount: 1},
		},
		Processes: []domain.ProcessInfo{
			{PID: 4242, Tool: "claude-code", Label: "claude", CPUPct: 12.5, MemMB: 512},
			// No session owns this PID: it is the tool's leftover, attributed
			// to the representative card.
			{PID: 9999, Tool: "claude-code", Label: "claude helper", CPUPct: 1.5, MemMB: 64},
			{PID: 5000, Tool: "codex", Label: "codex", CPUPct: 3, MemMB: 128},
		},
		Sessions: []domain.SessionInfo{{
			Tool: "claude-code", ID: "sess-1", PID: 4242, Alive: true, Status: "busy",
			Model: "opus 4.8", Title: "wiring the web view",
			LastAction:     "🔧 Bash: go test ./...",
			TokensIn:       234000,
			TokensOut:      1200,
			ContextUsedPct: 23,
			UpdatedAt:      time.Date(2026, 7, 14, 11, 59, 0, 0, time.UTC),
			StartedAt:      t0,
			ParkedJobID:    "job-7",
			Entrypoint:     "cli",
			Version:        "2.1.220",
			Subagents: []domain.SubagentInfo{{
				ID: "ag-1", Type: "Explore", Title: "map the webserver",
				Model: "sonnet 4.8", Effort: "high",
				TokensIn: 40000, TokensOut: 900,
				BurnIn: 51000, BurnOut: 3100, BurnRead: true,
				StartedAt: t0, LastActiveAt: t0.Add(4 * time.Minute),
				DurationRead: true, State: domain.SubagentDone,
			}},
			Workflows: []domain.WorkflowInfo{{
				ID: "wf_7c31", Name: "port the board", Description: "serve Go cards",
				Phases:     []string{"read", "write", "verify"},
				AgentsRead: true,
				Agents: []domain.SubagentInfo{
					{
						ID: "ag-2", Type: "workflow-subagent", Title: "backend",
						Model: "opus 4.8", BurnIn: 120000, BurnOut: 8400, BurnRead: true,
						StartedAt: t0, LastActiveAt: t0.Add(6 * time.Minute),
						DurationRead: true, State: domain.SubagentRunning,
					},
					{
						// Burn unread: the tree total must be a floor.
						ID: "ag-3", Type: "workflow-subagent", Title: "frontend",
						BurnIn: 0, BurnOut: 0, BurnRead: false,
						State: domain.SubagentInterrupted,
					},
				},
				StartedAt: t0, LastActiveAt: t0.Add(6 * time.Minute),
			}},
		}, {
			// The parked bg job: job-linked to sess-1, and almost nothing of
			// its own was read.
			Tool: "claude-code", ID: "sess-2", PID: 4243, Alive: true, Status: "idle",
			Kind: "bg", JobID: "job-7", Name: "bg-runner", NameSource: "derived",
			UpdatedAt: time.Date(2026, 7, 14, 11, 58, 0, 0, time.UTC),
		}, {
			// A second tool with no per-session readings at all: the card that
			// must not leak zeros.
			Tool: "codex", ID: "sess-3", PID: 5000, Alive: true, Status: "unknown",
		}, {
			// Dead: Sessions() surfaces it for history, BuildCards drops it,
			// and so must the payload.
			Tool: "codex", ID: "sess-dead", PID: 0, Alive: false, Status: "idle",
		}},
		Usage: []domain.UsageInfo{
			// Available with zero cost: a real reading of "no spend recorded",
			// which the payload must carry as 0 and not as an absent key.
			{Tool: "claude-code", Available: true, CostTodayUSD: 0, CostMonthUSD: 12.75},
			{Tool: "codex", Available: false},
		},
	}
}

func fakePull() domain.Snapshot { return fakeSnapshot() }

// newTestServer builds a server over a fake pull without starting the poll
// loop, so /api/snapshot and /api/stream both fall through to latest()'s
// on-demand pull. That keeps the test deterministic and time-independent.
func newTestServer(t *testing.T, pull PullFunc) *httptest.Server {
	t.Helper()
	h := newHub(pull, time.Second)
	srv := httptest.NewServer(handler(h))
	t.Cleanup(srv.Close)
	return srv
}

// getJSON fetches a path and returns it decoded as a generic map, so a test can
// assert on the PRESENCE or ABSENCE of a key — which typed decoding hides.
func getJSON(t *testing.T, url string) map[string]any {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s status = %d, want 200", url, resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "application/json") {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	var got map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatalf("decode %s: %v", url, err)
	}
	return got
}

func cardList(t *testing.T, payload map[string]any) []map[string]any {
	t.Helper()
	raw, ok := payload["cards"].([]any)
	if !ok {
		t.Fatalf("cards is not an array: %#v", payload["cards"])
	}
	out := make([]map[string]any, 0, len(raw))
	for i, c := range raw {
		m, ok := c.(map[string]any)
		if !ok {
			t.Fatalf("card %d is not an object: %#v", i, c)
		}
		out = append(out, m)
	}
	return out
}

func findCard(t *testing.T, cs []map[string]any, sessionID string) map[string]any {
	t.Helper()
	for _, c := range cs {
		if c["session_id"] == sessionID {
			return c
		}
	}
	t.Fatalf("no card for session %q (got %d cards)", sessionID, len(cs))
	return nil
}

// TestSnapshotPayloadShape pins the top-level contract: the keys the frontend
// codes against are present, and the raw arrays that only ever fed the now-dead
// client-side join are gone.
func TestSnapshotPayloadShape(t *testing.T) {
	srv := newTestServer(t, fakePull)
	got := getJSON(t, srv.URL+"/api/snapshot")

	for _, k := range []string{"taken_at", "warming", "system", "tools", "processes", "cards"} {
		if _, ok := got[k]; !ok {
			t.Errorf("payload is missing key %q", k)
		}
	}
	for _, k := range []string{"sessions", "usage"} {
		if _, ok := got[k]; ok {
			t.Errorf("payload still carries raw %q — the client-side join is gone", k)
		}
	}
	if n := len(got); n != 6 {
		t.Errorf("payload has %d keys, want exactly 6 (%v)", n, got)
	}

	cs := cardList(t, got)
	// Three alive sessions, one dead one dropped by BuildCards.
	if len(cs) != 3 {
		t.Fatalf("got %d cards, want 3: %v", len(cs), cs)
	}
	for _, c := range cs {
		if c["session_id"] == "sess-dead" {
			t.Error("dead session got a card")
		}
	}
}

// TestPayloadMatchesGoPipeline is the whole point of the refactor: the served
// cards are byte-identical to what the TUI's own pipeline produces, so the two
// surfaces cannot drift.
func TestPayloadMatchesGoPipeline(t *testing.T) {
	snap := fakeSnapshot()
	for _, tc := range []struct {
		name string
		v    view
		q    string
	}{
		{"all/ctx", view{tool: "", sort: cards.SortContext}, ""},
		{"claude/tokens", view{tool: "claude-code", sort: cards.SortTokens}, "?tool=claude-code&sort=tokens"},
		{"codex/age", view{tool: "codex", sort: cards.SortAge}, "?tool=codex&sort=age"},
		{"all/tool", view{tool: "", sort: cards.SortTool}, "?sort=tool"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := newTestServer(t, func() domain.Snapshot { return snap })
			resp, err := http.Get(srv.URL + "/api/snapshot" + tc.q)
			if err != nil {
				t.Fatalf("GET: %v", err)
			}
			defer resp.Body.Close()
			var served payload
			if err := json.NewDecoder(resp.Body).Decode(&served); err != nil {
				t.Fatalf("decode: %v", err)
			}

			want := cards.BuildCards(snap, tc.v.tool)
			cards.Sort(want, tc.v.sort)
			want = cards.NestByParent(want)

			// AgeSec is the one field measured against time.Now(), so the two
			// runs differ by microseconds. It is asserted separately below;
			// everything else must match byte for byte.
			gotJSON, _ := json.Marshal(zeroAges(served.Cards))
			wantJSON, _ := json.Marshal(zeroAges(want))
			if string(gotJSON) != string(wantJSON) {
				t.Errorf("served cards differ from the Go pipeline\n got: %s\nwant: %s", gotJSON, wantJSON)
			}
			for i := range served.Cards {
				if got, w := served.Cards[i].AgeSec, want[i].AgeSec; got != 0 && absDiff(got, w) > 5 {
					t.Errorf("card %d age_sec = %v, want ≈ %v", i, got, w)
				}
			}
		})
	}
}

// zeroAges copies the board with AgeSec cleared, so two runs of the same
// pipeline can be compared for everything that is NOT clock-dependent.
func zeroAges(cs []cards.Card) []cards.Card {
	out := make([]cards.Card, len(cs))
	copy(out, cs)
	for i := range out {
		out[i].AgeSec = 0
	}
	return out
}

func absDiff(a, b float64) float64 {
	if a > b {
		return a - b
	}
	return b - a
}

// TestToolFilterIsServerSide guards the reason the filter is a query parameter:
// BuildCards(snap, "codex") is not the same board as "filter BuildCards(snap,
// "") in the client", because the representative session that absorbs a tool's
// unattributable processes is chosen among the filtered sessions.
func TestToolFilterIsServerSide(t *testing.T) {
	srv := newTestServer(t, fakePull)

	all := cardList(t, getJSON(t, srv.URL+"/api/snapshot"))
	claude := cardList(t, getJSON(t, srv.URL+"/api/snapshot?tool=claude-code"))

	if len(claude) != 2 {
		t.Fatalf("filtered board has %d cards, want 2: %v", len(claude), claude)
	}
	for _, c := range claude {
		if c["tool"] != "claude-code" {
			t.Errorf("filtered board leaked tool %v", c["tool"])
		}
	}
	// Same session, same tool, same tick: the process attribution still has to
	// be the server's answer, not a client's re-derivation.
	if got, want := findCard(t, claude, "sess-1")["proc_count"], findCard(t, all, "sess-1")["proc_count"]; got != want {
		t.Errorf("proc_count under filter = %v, unfiltered = %v", got, want)
	}
}

func TestUnknownToolReturnsEmptyBoard(t *testing.T) {
	srv := newTestServer(t, fakePull)
	got := getJSON(t, srv.URL+"/api/snapshot?tool=nope")

	raw, ok := got["cards"]
	if !ok {
		t.Fatal("cards key missing for an unknown tool")
	}
	list, ok := raw.([]any)
	if !ok {
		t.Fatalf("cards = %#v, want an empty array (never null)", raw)
	}
	if len(list) != 0 {
		t.Errorf("cards = %v, want empty", list)
	}
	// The footer still has to work: an empty board is not an empty tick.
	if got["system"] == nil || got["taken_at"] == nil {
		t.Error("system/taken_at dropped on an empty board")
	}
}

// TestSortParamOrdersBoard checks the sort really is applied server-side, and
// that an unrecognized value falls back to the TUI default instead of erroring
// (a 4xx would put EventSource in a reconnect loop).
func TestSortParamOrdersBoard(t *testing.T) {
	srv := newTestServer(t, fakePull)

	byTool := cardList(t, getJSON(t, srv.URL+"/api/snapshot?sort=tool"))
	if byTool[0]["tool"] != "claude-code" {
		t.Errorf("sort=tool first card tool = %v, want claude-code", byTool[0]["tool"])
	}

	def := cardList(t, getJSON(t, srv.URL+"/api/snapshot"))
	bogus := cardList(t, getJSON(t, srv.URL+"/api/snapshot?sort=sideways"))
	if len(def) != len(bogus) {
		t.Fatalf("bogus sort changed the board size: %d vs %d", len(def), len(bogus))
	}
	for i := range def {
		if def[i]["session_id"] != bogus[i]["session_id"] {
			t.Errorf("bogus sort reordered the board at %d: %v vs %v", i, bogus[i]["session_id"], def[i]["session_id"])
		}
	}
}

// TestNestingSurvivesEverySort is the constraint that made sorting a server
// concern: NestByParent needs parent-before-child, so any order the client can
// ask for must arrive already nested.
func TestNestingSurvivesEverySort(t *testing.T) {
	srv := newTestServer(t, fakePull)

	for _, s := range []string{"", "ctx", "tokens", "age", "tool"} {
		cs := cardList(t, getJSON(t, srv.URL+"/api/snapshot?sort="+s))
		var parentIdx, childIdx = -1, -1
		for i, c := range cs {
			switch c["session_id"] {
			case "sess-1":
				parentIdx = i
			case "sess-2":
				childIdx = i
			}
		}
		if parentIdx < 0 || childIdx < 0 {
			t.Fatalf("sort=%q: parent/child missing (%v)", s, cs)
		}
		if childIdx != parentIdx+1 {
			t.Errorf("sort=%q: child at %d, parent at %d — nesting broken", s, childIdx, parentIdx)
		}
		if cs[childIdx]["depth"] != float64(1) {
			t.Errorf("sort=%q: child depth = %v, want 1", s, cs[childIdx]["depth"])
		}
		if cs[parentIdx]["depth"] != float64(0) {
			t.Errorf("sort=%q: parent depth = %v, want 0", s, cs[parentIdx]["depth"])
		}
	}
}

// TestDelegatedActivitySerializesWholeTree: a card with a delegated tree ships
// the subagents and workflow agents in full (that is what the browser has to
// paint), plus the aggregate and its floor flag.
func TestDelegatedActivitySerializesWholeTree(t *testing.T) {
	srv := newTestServer(t, fakePull)
	c := findCard(t, cardList(t, getJSON(t, srv.URL+"/api/snapshot")), "sess-1")

	subs, ok := c["subagents"].([]any)
	if !ok || len(subs) != 1 {
		t.Fatalf("subagents = %#v, want 1", c["subagents"])
	}
	sub := subs[0].(map[string]any)
	for k, want := range map[string]any{
		"id": "ag-1", "type": "Explore", "title": "map the webserver",
		"model": "sonnet 4.8", "effort": "high", "state": "done",
		"burn_in": float64(51000), "burn_out": float64(3100), "burn_read": true,
	} {
		if sub[k] != want {
			t.Errorf("subagent %s = %#v, want %#v", k, sub[k], want)
		}
	}
	if _, ok := sub["started_at"]; !ok {
		t.Error("subagent started_at dropped — the span is a real reading")
	}

	wfs, ok := c["workflows"].([]any)
	if !ok || len(wfs) != 1 {
		t.Fatalf("workflows = %#v, want 1", c["workflows"])
	}
	wf := wfs[0].(map[string]any)
	if wf["id"] != "wf_7c31" || wf["name"] != "port the board" {
		t.Errorf("workflow identity = %v/%v", wf["id"], wf["name"])
	}
	if ph, _ := wf["phases"].([]any); len(ph) != 3 {
		t.Errorf("workflow phases = %#v, want 3", wf["phases"])
	}
	agents, _ := wf["agents"].([]any)
	if len(agents) != 2 {
		t.Fatalf("workflow agents = %#v, want 2", wf["agents"])
	}
	// The unread-burn agent must still be there, and must still say its burn
	// was not read — that is what makes the aggregate an honest floor.
	unread := agents[1].(map[string]any)
	if _, ok := unread["burn_read"]; ok {
		t.Errorf("agent with unread burn serialized burn_read = %v, want the key absent", unread["burn_read"])
	}
	if unread["state"] != "interrupted" {
		t.Errorf("interrupted agent state = %v", unread["state"])
	}

	// Aggregate: 51000+120000 in, 3100+8400 out, 3 agents, floor.
	for k, want := range map[string]any{
		"has_tree_burn": true, "tree_burn_in": float64(171000), "tree_burn_out": float64(11500),
		"tree_agents": float64(3), "tree_burn_partial": true,
		"tree_source": cards.TreeOwn, "tree_session_id": "sess-1",
	} {
		if c[k] != want {
			t.Errorf("%s = %#v, want %#v", k, c[k], want)
		}
	}

	// The job-linked bg child borrows that reading, tagged as linked.
	child := findCard(t, cardList(t, getJSON(t, srv.URL+"/api/snapshot")), "sess-2")
	if child["tree_source"] != cards.TreeLinked || child["tree_session_id"] != "sess-1" {
		t.Errorf("child tree provenance = %v/%v, want linked/sess-1", child["tree_source"], child["tree_session_id"])
	}
	if child["parent_source"] != cards.ParentFromJobLink {
		t.Errorf("child parent_source = %v, want %v", child["parent_source"], cards.ParentFromJobLink)
	}
}

// TestUnreadFieldsAreAbsentNotZero is invariant #2 in JSON form: a card whose
// session reported nothing must not ship a single fabricated zero, and every
// gated value must arrive with its gate off.
func TestUnreadFieldsAreAbsentNotZero(t *testing.T) {
	srv := newTestServer(t, fakePull)
	c := findCard(t, cardList(t, getJSON(t, srv.URL+"/api/snapshot")), "sess-3")

	// Absent means "no reading": the frontend renders "—".
	for _, k := range []string{
		"title", "title_source", "model", "cwd", "branch", "dirty", "last_action",
		"age_sec", "name", "name_source", "job_id", "parked_job_id", "agent_type",
		"entrypoint", "version", "started_at", "subagents", "workflows",
		"tree_source", "tree_session_id", "kind", "parent_pid", "parent_source",
		"parent_label", "limit_five_hour", "limit_weekly",
	} {
		if v, ok := c[k]; ok {
			t.Errorf("unread field %q serialized as %#v — want the key absent", k, v)
		}
	}
	// Gates off: the guarded numbers mean nothing and must never be painted.
	for k, want := range map[string]any{
		"has_tokens": false, "has_context": false, "has_cost": false, "has_tree_burn": false,
	} {
		if c[k] != want {
			t.Errorf("gate %s = %#v, want %#v", k, c[k], want)
		}
	}
	// Always-present fields whose zero IS a reading.
	for _, k := range []string{"tool", "session_id", "status", "alive", "depth", "proc_count", "proc_cpu_sum"} {
		if _, ok := c[k]; !ok {
			t.Errorf("field %q must always be present (its zero is a real reading)", k)
		}
	}
}

// TestConfirmedZeroCostIsServed is the mirror case: claude-code's usage IS
// available and today's spend really is 0, so has_cost must be true and
// cost_today_usd must be present as 0 — dropping it would render "—" over a
// confirmed reading.
func TestConfirmedZeroCostIsServed(t *testing.T) {
	srv := newTestServer(t, fakePull)
	c := findCard(t, cardList(t, getJSON(t, srv.URL+"/api/snapshot")), "sess-1")

	if c["has_cost"] != true {
		t.Fatalf("has_cost = %#v, want true", c["has_cost"])
	}
	v, ok := c["cost_today_usd"]
	if !ok {
		t.Fatal("cost_today_usd absent for an available usage reading of $0")
	}
	if v != float64(0) {
		t.Errorf("cost_today_usd = %#v, want 0", v)
	}
}

func TestStreamEmitsCards(t *testing.T) {
	srv := newTestServer(t, fakePull)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/stream?tool=claude-code", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /api/stream: %v", err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("Content-Type = %q, want text/event-stream", ct)
	}

	// The connection is primed with the current board immediately, so the
	// first "data:" frame must arrive without waiting for a poll tick.
	sc := bufio.NewScanner(resp.Body)
	var frame string
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "data: ") {
			frame = strings.TrimPrefix(line, "data: ")
			break
		}
	}
	if frame == "" {
		t.Fatal("no data frame received from /api/stream")
	}
	if strings.Contains(frame, "\n") {
		t.Error("SSE frame contains a newline — the event would be corrupt")
	}
	var got payload
	if err := json.Unmarshal([]byte(frame), &got); err != nil {
		t.Fatalf("stream frame not valid JSON: %v", err)
	}
	if len(got.Cards) != 2 {
		t.Fatalf("stream cards = %d, want the 2 claude-code cards", len(got.Cards))
	}
	if got.Cards[0].SessionID != "sess-1" || got.Cards[1].Depth != 1 {
		t.Errorf("stream board not nested: %+v", got.Cards)
	}
}

func TestServesIndex(t *testing.T) {
	srv := newTestServer(t, fakePull)

	resp, err := http.Get(srv.URL + "/")
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	buf := make([]byte, 256)
	n, _ := resp.Body.Read(buf)
	if !strings.Contains(string(buf[:n]), "<!doctype html>") {
		t.Errorf("index.html not served (got %q)", string(buf[:n]))
	}
}

func TestReadOnlyRejectsMutations(t *testing.T) {
	srv := newTestServer(t, fakePull)

	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		req, _ := http.NewRequest(method, srv.URL+"/api/snapshot", nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s: %v", method, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("%s status = %d, want 405", method, resp.StatusCode)
		}
	}
}

// TestSinglePollFanout asserts the hub polls once per publish and every SSE
// subscriber sees that tick — i.e. N clients don't cause N pulls.
func TestSinglePollFanout(t *testing.T) {
	var pulls int64
	pull := func() domain.Snapshot {
		atomic.AddInt64(&pulls, 1)
		return fakeSnapshot()
	}
	h := newHub(pull, time.Second)

	v := view{sort: cards.SortContext}
	subs := []chan []byte{h.subscribe(v), h.subscribe(v), h.subscribe(v)}
	before := atomic.LoadInt64(&pulls)
	h.publish(h.pull()) // one pull, fanned out to all three
	if got := atomic.LoadInt64(&pulls) - before; got != 1 {
		t.Fatalf("pulls during one publish = %d, want 1", got)
	}
	for i, ch := range subs {
		select {
		case frame := <-ch:
			if !strings.HasPrefix(string(frame), "data: ") {
				t.Errorf("sub %d got a malformed frame: %q", i, frame)
			}
		default:
			t.Errorf("sub %d received no broadcast", i)
		}
	}
}

// TestOneFramePerDistinctView is the cost guard for server-side views: a tick
// builds and encodes ONE frame per distinct view that has subscribers, however
// many clients share it — and none at all for a view nobody watches anymore.
func TestOneFramePerDistinctView(t *testing.T) {
	h := newHub(fakePull, time.Second)

	all := view{sort: cards.SortContext}
	claudeByAge := view{tool: "claude-code", sort: cards.SortAge}
	chans := []chan []byte{
		h.subscribe(all), h.subscribe(all), h.subscribe(all),
		h.subscribe(claudeByAge), h.subscribe(claudeByAge),
	}

	before := h.frames.Load()
	h.publish(fakeSnapshot())
	if got := h.frames.Load() - before; got != 2 {
		t.Fatalf("frames built for 5 clients on 2 views = %d, want 2", got)
	}
	for i, ch := range chans {
		select {
		case <-ch:
		default:
			t.Errorf("client %d got no frame", i)
		}
	}
	// The two views really are different boards, not one frame reused.
	firstAll := h.mustFrame(t, all)
	firstFiltered := h.mustFrame(t, claudeByAge)
	if firstAll == firstFiltered {
		t.Error("distinct views produced identical frames")
	}

	// Drop every subscriber of one view: that view must stop costing anything.
	for _, ch := range chans[3:] {
		h.unsubscribe(claudeByAge, ch)
	}
	before = h.frames.Load()
	h.publish(fakeSnapshot())
	if got := h.frames.Load() - before; got != 1 {
		t.Errorf("frames after unsubscribing a whole view = %d, want 1", got)
	}
}

// mustFrame renders one frame for a view, for comparison purposes. It uses the
// same code path the hub does, so it can't drift from it.
func (h *hub) mustFrame(t *testing.T, v view) string {
	t.Helper()
	b, ok := h.frame(fakeSnapshot(), v)
	if !ok {
		t.Fatalf("frame(%+v) failed", v)
	}
	return string(b)
}
