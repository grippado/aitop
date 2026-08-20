// Package webserver serves aitop's read-only browser view: the very cards the
// TUI renders, exposed over HTTP as JSON plus a Server-Sent Events stream, with
// a self-contained SPA (embedded via go:embed) on top. See
// docs/rfcs/0006-aitop-web-view.md.
//
// It serves CARDS, not a raw Snapshot, and that is the point: the browser used
// to re-implement cards.BuildCards in JavaScript, and the copy drifted from the
// Go original (RFC 0006's parity principle says the two surfaces must never
// diverge in content). Now internal/webserver calls cards.BuildCards /
// cards.Sort / cards.NestByParent — the exact pipeline ui.Model.orderedCards
// runs — and the frontend is a paint layer. Whatever the TUI gains, the browser
// gains with it, structurally.
//
// Invariants this package upholds (they are the whole point):
//   - Read-only. Only GET routes; nothing mutates tool state. Default bind is
//     127.0.0.1, never 0.0.0.0 — routable exposure is an explicit user choice.
//   - No new dependencies, no cgo. Only net/http + embed from the stdlib (plus
//     internal/ui/panes/cards, which pulls lipgloss — already a dependency —
//     and NOT the Bubble Tea program tree; importing internal/ui itself, which
//     does, remains off-limits and would also be a cycle).
//   - Never fabricate. This layer computes no reading of its own: it serializes
//     what the collector produced and what the card builder joined. The "—"
//     honesty lives in the frontend, which renders an absent/gated field as a
//     dash, never a zero — see the Card struct's JSON-tag contract for which
//     keys are absent-when-unread and which are always present because zero is
//     a real reading.
//   - No tool-state reads. Unlike an adapter, the server never opens a tool
//     directory — the Reader rule (invariant #3) simply doesn't apply here
//     because there is no filesystem access to gate.
package webserver

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/grippado/aitop/internal/domain"
	"github.com/grippado/aitop/internal/ui/panes/cards"
)

// PullFunc fetches the latest snapshot. It is the exact same signature the TUI
// uses (ui.PullFunc); declared locally so this package doesn't import
// internal/ui (which would be a cycle and pull the whole Bubble Tea tree in).
type PullFunc func() domain.Snapshot

// payload is what /api/snapshot and /api/stream emit: one view of one tick.
//
// The contract, field by field:
//
//   - Cards is the board, already built, sorted and nested by the Go pipeline
//     (BuildCards → Sort → NestByParent). Cards arrive PARENT BEFORE CHILD with
//     Depth set, so the client must never reorder individual cards — doing so
//     breaks the nesting. Order and content are both the server's answer.
//   - Tools feeds the tool-filter selector, System and TakenAt/Warming the
//     footer. All three are verbatim Snapshot fields.
//   - Processes is here for ONE reason: the footer's AI-vs-system CPU/MEM
//     segmentation (which internal/ui/panes/system.RenderFooter computes by
//     summing ProcessInfo.CPUPct/MemMB), because no Card carries MemMB at all.
//     It is NOT a join input — per-card process attribution is already resolved
//     on the card (proc_count / proc_cpu_sum) and must not be recomputed from
//     this list.
//
// Deliberately absent: the raw Sessions and Usage arrays. They existed only to
// feed the client-side join that no longer happens, and keeping them would be
// an open invitation to re-derive (differently) what Cards already states.
//
// The three slices are normalized to empty rather than left nil: "[]" and
// "null" mean the same thing here (nothing was reported), and a stable type is
// kinder to the client. That is a shape choice, not an invented reading — no
// numeric field is ever defaulted.
type payload struct {
	TakenAt   time.Time            `json:"taken_at"`
	Warming   bool                 `json:"warming"`
	System    domain.SystemStats   `json:"system"`
	Tools     []domain.ToolStatus  `json:"tools"`
	Processes []domain.ProcessInfo `json:"processes"`
	Cards     []cards.Card         `json:"cards"`
}

// view is the pair of parameters that selects WHICH board a client wants. Both
// are resolved server-side, and both have to be:
//
//   - tool: BuildCards(snap, "codex") is NOT the same as filtering the output
//     of BuildCards(snap, "") — the "representative session" that absorbs a
//     tool's unattributable processes is picked among the FILTERED sessions, so
//     client-side filtering would show process counts and CPU sums the TUI
//     never shows. The filter has to happen where the join happens.
//   - sort: NestByParent requires parent-before-child, so re-sorting the flat
//     card list in the client would undo the nesting. Sorting here keeps the
//     ONE pipeline (Sort then Nest) that the TUI already runs, instead of
//     re-implementing group-aware ordering in JS — which is the exact class of
//     duplicated logic this refactor removes.
type view struct {
	tool string
	sort cards.SortColumn
}

// viewFromRequest reads the view off the query string: ?tool=codex&sort=age.
// An unknown/absent tool yields an empty board (a filter that matches nothing
// is not an error), and an unrecognized sort falls back to the TUI's own
// default rather than failing the request — a 4xx on /api/stream would put
// EventSource into a reconnect loop over what is a client typo.
func viewFromRequest(r *http.Request) view {
	q := r.URL.Query()
	return view{tool: q.Get("tool"), sort: parseSort(q.Get("sort"))}
}

func parseSort(s string) cards.SortColumn {
	switch s {
	case "tokens":
		return cards.SortTokens
	case "age":
		return cards.SortAge
	case "tool":
		return cards.SortTool
	default: // "" and "ctx"
		return cards.SortContext
	}
}

// buildPayload runs the same card pipeline as ui.Model.orderedCards, in the
// same order, so the browser board IS the terminal board.
func buildPayload(snap domain.Snapshot, v view) payload {
	cs := cards.BuildCards(snap, v.tool)
	cards.Sort(cs, v.sort)
	cs = cards.NestByParent(cs)

	p := payload{
		TakenAt:   snap.TakenAt,
		Warming:   snap.Warming,
		System:    snap.System,
		Tools:     snap.Tools,
		Processes: snap.Processes,
		Cards:     cs,
	}
	if p.Tools == nil {
		p.Tools = []domain.ToolStatus{}
	}
	if p.Processes == nil {
		p.Processes = []domain.ProcessInfo{}
	}
	if p.Cards == nil {
		p.Cards = []cards.Card{}
	}
	return p
}

// Run starts the read-only web dashboard and blocks until the server stops
// (i.e. until the process is killed). pull is polled once per refresh by a
// single hub goroutine and fanned out to every connected SSE client. addr is
// a host:port; callers should default it to a loopback address.
func Run(pull PullFunc, refresh time.Duration, addr string) error {
	h := newHub(pull, refresh)
	go h.loop()

	srv := &http.Server{
		Addr:              addr,
		Handler:           handler(h),
		ReadHeaderTimeout: 5 * time.Second,
	}
	return srv.ListenAndServe()
}

// handler wires the read-only routes onto a hub. Split out from Run so tests
// can exercise the HTTP surface with httptest, without binding a port or
// running the poll loop.
func handler(h *hub) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/snapshot", h.handleSnapshot)
	mux.HandleFunc("/api/stream", h.handleStream)
	mux.Handle("/", assetsHandler())
	return getOnly(mux)
}

// getOnly rejects any method other than GET/HEAD, enforcing the read-only
// contract at the transport edge — no handler can accidentally accept a
// mutating request because none is ever routed.
func getOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "aitop serve is read-only", http.StatusMethodNotAllowed)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// hub owns the single poll loop. One ticker calls pull() at the refresh
// cadence, caches the latest Snapshot, and broadcasts it to every subscribed
// SSE client — so N browser tabs cost one poll, not N (collector.Snapshot
// samples CPU for 200ms and documents that it isn't built for concurrent
// callers).
//
// Because the board is now built server-side, a tick also costs one card build
// + one JSON encode PER DISTINCT VIEW that has a live subscriber — not per
// client. Subscribers are grouped by view for exactly that reason: ten tabs
// watching the unfiltered board share one frame.
type hub struct {
	pull    PullFunc
	refresh time.Duration

	mu      sync.RWMutex
	last    domain.Snapshot
	hasLast bool

	subMu sync.Mutex
	subs  map[view]map[chan []byte]struct{}

	// frames counts SSE frames actually built (one card-build + encode each).
	// It exists so a test can pin the "one frame per distinct view per tick"
	// property, which is otherwise unobservable from outside.
	frames atomic.Int64
}

func newHub(pull PullFunc, refresh time.Duration) *hub {
	if refresh <= 0 {
		refresh = 2 * time.Second
	}
	return &hub{
		pull:    pull,
		refresh: refresh,
		subs:    make(map[view]map[chan []byte]struct{}),
	}
}

// loop is the sole caller of pull() on the timed path. It polls once
// immediately (so the first client doesn't wait a full refresh for data) and
// then every refresh, publishing each snapshot to subscribers.
func (h *hub) loop() {
	h.publish(h.pull())
	t := time.NewTicker(h.refresh)
	defer t.Stop()
	for range t.C {
		h.publish(h.pull())
	}
}

func (h *hub) publish(snap domain.Snapshot) {
	h.mu.Lock()
	h.last = snap
	h.hasLast = true
	h.mu.Unlock()

	h.subMu.Lock()
	defer h.subMu.Unlock()
	for v, chans := range h.subs {
		if len(chans) == 0 {
			continue
		}
		frame, ok := h.frame(snap, v)
		if !ok {
			continue
		}
		for ch := range chans {
			// Non-blocking send: a slow/stuck client must never wedge the poll
			// loop. It just misses this tick and gets the next one.
			select {
			case ch <- frame:
			default:
			}
		}
	}
}

// frame builds one ready-to-write SSE frame for a view. Compact (not indented)
// JSON is required — an SSE data field is newline-delimited, so embedded
// newlines would corrupt the frame. The result is shared, read-only, by every
// subscriber of that view.
func (h *hub) frame(snap domain.Snapshot, v view) ([]byte, bool) {
	b, err := json.Marshal(buildPayload(snap, v))
	if err != nil {
		return nil, false
	}
	h.frames.Add(1)
	return []byte(fmt.Sprintf("data: %s\n\n", b)), true
}

// latest returns the cached snapshot, pulling once on demand if the loop
// hasn't produced one yet (e.g. a request that races startup).
func (h *hub) latest() domain.Snapshot {
	h.mu.RLock()
	if h.hasLast {
		defer h.mu.RUnlock()
		return h.last
	}
	h.mu.RUnlock()
	return h.pull()
}

func (h *hub) subscribe(v view) chan []byte {
	ch := make(chan []byte, 1)
	h.subMu.Lock()
	if h.subs[v] == nil {
		h.subs[v] = make(map[chan []byte]struct{})
	}
	h.subs[v][ch] = struct{}{}
	h.subMu.Unlock()
	return ch
}

func (h *hub) unsubscribe(v view, ch chan []byte) {
	h.subMu.Lock()
	if chans, ok := h.subs[v]; ok {
		delete(chans, ch)
		if len(chans) == 0 {
			// Drop the empty group so a tick never builds a frame nobody is
			// waiting for (and so an unbounded stream of distinct ?tool=
			// values can't leave residue behind).
			delete(h.subs, v)
		}
	}
	h.subMu.Unlock()
}

// handleSnapshot serves one view of one tick as indented JSON — the same
// payload the SSE stream emits, so the two surfaces are a single contract.
func (h *hub) handleSnapshot(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(buildPayload(h.latest(), viewFromRequest(r)))
}

// handleStream serves the live feed as Server-Sent Events: the current board
// immediately, then one compact-JSON event per poll tick, for the view named in
// the query string.
func (h *hub) handleStream(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Connection", "keep-alive")

	v := viewFromRequest(r)
	ch := h.subscribe(v)
	defer h.unsubscribe(v, ch)

	// Prime the connection with the current board so a freshly-opened tab
	// paints immediately instead of waiting for the next tick.
	if frame, ok := h.frame(h.latest(), v); ok {
		if _, err := w.Write(frame); err != nil {
			return
		}
		flusher.Flush()
	}

	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case frame := <-ch:
			if _, err := w.Write(frame); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}
