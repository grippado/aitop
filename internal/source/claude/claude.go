// Package claude adapts Claude Code CLI state (~/.claude/) into aitop's
// Source interface: active/recent sessions, real process CPU/mem, and
// cost/rate-limit usage.
//
// Known gap: Claude Desktop's "local agent mode" / Cowork feature runs its
// own embedded Claude Code sessions inside an isolated VM (confirmed on
// this machine: Apple's Virtualization.framework hosts it — see
// ~/Library/Application Support/Claude/vm_bundles/claudevm.bundle/, which
// has real VM disk images (rootfs.img, sessiondata.img, efivars.fd), plus
// ~/Library/Application Support/Claude/claude-code-vm/<version>/claude,
// the guest-side binary). That session's process and its own
// ~/.claude/sessions/ equivalent live inside the VM's guest filesystem —
// invisible to this adapter, which only ever reads the HOST's
// ~/.claude/sessions/ and scans HOST processes. There is no host-visible
// PID or session file for a Desktop-embedded session to pick up, by the
// sandbox's own design. Not fixed here — would require querying the VM
// itself (it exposes an internal IP via vm_bundles/claudevm.bundle/vmIP),
// which is out of scope: no documented/stable API to rely on.
package claude

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	gproc "github.com/shirou/gopsutil/v3/process"

	"github.com/grippado/aitop/internal/domain"
	"github.com/grippado/aitop/internal/procstat"
)

// Name identifies this Source.
const Name = "claude-code"

// namePatterns match Claude Code process command lines not covered by a
// session file (e.g. the daemon), used as a fallback in Processes.
var namePatterns = []string{"claude --dangerously-skip-permissions", "claude daemon run", "/claude "}

type Adapter struct {
	// configDir is the resolved Claude Code data directory (contains
	// sessions/, .cost-day-*.json, etc) — see resolveConfigDir.
	configDir  string
	procs      *procstat.Cache
	transcript *transcriptTracker
	// activity tail-follows the delegated-work tree (RFC 0004) across ticks,
	// so a workflow's agent transcripts are parsed incrementally instead of
	// re-read whole every 2s. See activity.go.
	activity *activityTracker
}

func New() *Adapter {
	home, _ := os.UserHomeDir()
	return &Adapter{
		configDir:  resolveConfigDir(home),
		procs:      procstat.NewCache(),
		transcript: newTranscriptTracker(),
		activity:   newActivityTracker(),
	}
}

// resolveConfigDir finds Claude Code's actual runtime data directory.
// CLAUDE_CONFIG_DIR wins if set (explicit override, no guessing). Otherwise
// this machine's dotfiles route Claude *config* (commands/skills/settings)
// through ~/cangaco/.ai/claude/ via symlinks, but *runtime* data
// (sessions/, cost files) is written directly by Claude Code — so both
// candidates are probed and whichever actually has a sessions/ dir wins,
// defaulting to the ~/.claude convention if neither does (Detect() then
// honestly reports false).
func resolveConfigDir(home string) string {
	if v := os.Getenv("CLAUDE_CONFIG_DIR"); v != "" {
		return v
	}
	candidates := []string{
		filepath.Join(home, ".claude"),
		filepath.Join(home, "cangaco", ".ai", "claude"),
	}
	for _, c := range candidates {
		if _, err := reader.Stat(filepath.Join(c, "sessions")); err == nil {
			return c
		}
	}
	return candidates[0]
}

func (a *Adapter) Name() string { return Name }

func (a *Adapter) sessionsDir() string { return filepath.Join(a.configDir, "sessions") }

func (a *Adapter) Detect(ctx context.Context) bool {
	_, err := reader.Stat(a.sessionsDir())
	return err == nil
}

// sessionFile mirrors the fields aitop actually uses from
// ~/.claude/sessions/<pid>.json — confirmed on-disk shape, not a guess.
// Every key here is a real key Claude Code writes; keys it may omit simply
// unmarshal to their zero value, which the adapter passes through as
// "unreported" rather than filling in.
type sessionFile struct {
	PID       int    `json:"pid"`
	SessionID string `json:"sessionId"`
	CWD       string `json:"cwd"`
	Status    string `json:"status"`
	Kind      string `json:"kind"`      // Claude Code's own tag: "bg" | "interactive"
	UpdatedAt int64  `json:"updatedAt"` // unix ms
	// Name is the harness-assigned session name; NameSource says whether
	// it was derived by the harness ("derived") or chosen. Name is the
	// only label a freshly-parked bg session has, since its transcript is
	// still empty.
	Name       string `json:"name"`
	NameSource string `json:"nameSource"`
	// JobID / ParkedJobID are the two halves of Claude Code's own,
	// file-backed link between an interactive session and the background
	// job it parked: the bg session carries jobId, the interactive one
	// carries parkedJobId with the same value.
	JobID       string `json:"jobId"`
	ParkedJobID string `json:"parkedJobId"`
	// Agent is the harness's `agent` tag on sessions spawned via /agents.
	Agent string `json:"agent"`
	// Entrypoint is how the session was launched ("cli"); Version is the
	// Claude Code version that wrote this file; StartedAt is unix ms.
	Entrypoint string `json:"entrypoint"`
	Version    string `json:"version"`
	StartedAt  int64  `json:"startedAt"` // unix ms
}

func (a *Adapter) Sessions(ctx context.Context) ([]domain.SessionInfo, error) {
	entries, err := reader.ReadDir(a.sessionsDir())
	if err != nil {
		return nil, nil // Detect() already gated existence; a race here is not an error
	}

	a.activity.beginPass()
	defer a.activity.endPass()

	var out []domain.SessionInfo
	for _, e := range entries {
		// The collector gives every adapter a 500ms budget and then waits on
		// all of them; a slice of that budget spent per session adds up on a
		// machine with many of them. Honor the deadline INSIDE the loop, so a
		// cancelled tick returns the sessions read so far instead of holding
		// the whole snapshot (and every other adapter) hostage.
		if err := ctxErr(ctx); err != nil {
			break
		}
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		raw, err := reader.ReadFile(filepath.Join(a.sessionsDir(), e.Name()))
		if err != nil {
			continue
		}
		var sf sessionFile
		if err := json.Unmarshal(raw, &sf); err != nil {
			continue
		}
		si := domain.SessionInfo{
			Tool:      Name,
			ID:        sf.SessionID,
			PID:       sf.PID,
			Alive:     sf.PID != 0 && processAlive(sf.PID),
			CWD:       sanitizeText(sf.CWD),
			Kind:      sanitizeText(sf.Kind), // verbatim passthrough; empty if the file omits it
			Status:    normalizeStatus(sf.Status),
			UpdatedAt: msToTime(sf.UpdatedAt),
			// Same verbatim-passthrough contract as Kind above: each of
			// these is either a key Claude Code actually wrote, or the
			// zero value meaning "the file omits it". Nothing here is
			// derived, defaulted or cross-filled from another key.
			// Sanitized, not rewritten: these are display strings read off
			// disk, and a control byte in one of them reaches the watching
			// terminal verbatim (see sanitizeText). Note sf.CWD, not si.CWD,
			// is what every path in this package is derived from — the
			// sanitized copy is for the screen only, and a cwd that needed
			// sanitizing is one safePathSegment refuses anyway.
			Name:        sanitizeText(sf.Name),
			NameSource:  sanitizeText(sf.NameSource),
			JobID:       sf.JobID,
			ParkedJobID: sf.ParkedJobID,
			AgentType:   sanitizeText(sf.Agent),
			Entrypoint:  sanitizeText(sf.Entrypoint),
			Version:     sanitizeText(sf.Version),
			StartedAt:   msToTime(sf.StartedAt),
		}
		// Title precedence, deliberately unchanged for existing readers:
		// the transcript's own ai-title still wins whenever it exists, and
		// the session file's Name is exposed SEPARATELY (never copied into
		// Title) rather than competing with it. Presentation picks the
		// fallback — a session whose transcript is empty (the just-parked
		// bg case) has no ai-title at all, so the UI should fall back to
		// Name, taking NameSource into account since a "derived" name is a
		// harness label, not a chosen title.
		if usage, ok := a.transcript.usageFor(a.configDir, sf.CWD, sf.SessionID); ok {
			si.LastAction = usage.LastAction
			si.Title = usage.Title
			si.Model = friendlyModelName(usage.Model)
			si.TokensIn, si.TokensOut, si.ContextUsedPct, _ = deriveTokenFields(usage)
		}
		si.Subagents, si.Workflows = a.activityFor(ctx, sf.CWD, sf.SessionID, si.Alive)
		out = append(out, si)
	}
	resolveParentPIDs(ctx, out)
	return out, nil
}

// activityFor reads the delegated-work tree hanging under one session (RFC
// 0004): its Task subagents and its multi-agent workflows. Both readers own
// their own honesty rules; this is only the cost gate in front of them.
//
// Cost matters: this runs once per session on every adapter tick, and the
// overwhelmingly common case is a session that delegated nothing at all. So
// the gate is a SINGLE Stat of the session's own subtree root,
// projects/<encoded-cwd>/<sessionId>/ — a directory Claude Code only creates
// once there is something under it (a plain session is just a sibling
// <sessionId>.jsonl FILE). One failing syscall and we are done: no listing of
// projects/, no per-session directory scan.
//
// The deliberate trade-off: both readers locate the session's activity subtree
// through the direct "/"->"-" encoding of its own cwd and nothing else — there
// is no projects/-listing fallback anywhere on this path. Such a fallback would
// cost a full ReadDir plus one Stat per project dir, per session, per tick (the
// exact cost this gate exists to avoid), and it would let the two readers
// disagree about the same session's identity. When the direct encoding misses,
// the honest result is no subagent/workflow data at all, which renders "—" —
// never a guessed tree.
//
// The one lookup that legitimately reaches outside the session's own encoded
// cwd is the workflow SCRIPT (wfApplyScripts), because the harness genuinely
// writes it under a different project dir when the session changed directory.
// That widening is still not a scan: the extra dirs are derived from cwd values
// read out of the session's own transcript, capped, cached once resolved, and
// bounded on failure too (a set of ids a full sweep already missed is not swept
// again until the set itself changes).
//
// The transcript those cwds are read from is located by the transcript
// tracker, NOT by re-deriving the direct encoding here. They differ more often
// than one would like — on this machine one live session's transcript is not
// under its own encoded cwd at all — and re-deriving it would have quietly
// switched the widening off for exactly the sessions that need it most.
//
// alive is the session's own process liveness, passed down so a workflow
// journal left mid-flight by a killed session can't keep claiming an agent is
// running (see wfReadAgents).
func (a *Adapter) activityFor(ctx context.Context, cwd, sessionID string, alive bool) ([]domain.SubagentInfo, []domain.WorkflowInfo) {
	root, ok := sessionSubtree(a.configDir, cwd, sessionID)
	if !ok {
		return nil, nil
	}
	if _, err := reader.Stat(root); err != nil {
		return nil, nil
	}
	transcriptPath := a.transcript.resolvePath(a.configDir, cwd, sessionID)
	return a.activity.subagentsFor(a.configDir, cwd, sessionID),
		a.activity.readWorkflows(ctx, a.configDir, cwd, sessionID, transcriptPath, alive)
}

// ctxErr is context.Context.Err() tolerant of a nil ctx (the Source interface
// always passes one; tests and --once callers sometimes don't).
func ctxErr(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	return ctx.Err()
}

// maxParentWalkHops bounds the PPID walk so a pathological / cyclic process
// tree can never spin the adapter. 40 matches the probe used to verify RFC
// 0003 on a real machine (a bg child resolved to its interactive parent in
// far fewer hops, through non-session hosts).
const maxParentWalkHops = 40

// ppidOf returns the parent PID of pid via gopsutil. It is a package-level var
// so tests can inject a synthetic process tree and never touch the live
// machine (golden invariant 3: the walk uses the gopsutil process API, the
// same category as the daemon-fallback scan — never the file Reader). ok=false
// means the process left the tree / can't be inspected, which ends the walk.
var ppidOf = func(ctx context.Context, pid int) (ppid int, ok bool) {
	p, err := gproc.NewProcessWithContext(ctx, int32(pid))
	if err != nil {
		return 0, false
	}
	pp, err := p.PpidWithContext(ctx)
	if err != nil {
		return 0, false
	}
	return int(pp), true
}

// resolveParentPIDs sets ParentPID on each ALIVE session by walking its PPID
// chain until it reaches the FIRST ancestor that is itself a tracked session
// PID. The chain legitimately passes through untracked hosts ("claude",
// "bg-pty-host") before reaching the real parent session, so the walk does NOT
// stop at the first non-session ancestor. A root / orphan (walk ends or hits
// the cap without finding a tracked ancestor) keeps ParentPID 0. Never sets a
// session's ParentPID to its own PID.
func resolveParentPIDs(ctx context.Context, sessions []domain.SessionInfo) {
	sessionPIDs := make(map[int]bool, len(sessions))
	for _, s := range sessions {
		if s.PID != 0 {
			sessionPIDs[s.PID] = true
		}
	}
	for i := range sessions {
		s := &sessions[i]
		if s.PID == 0 || !s.Alive {
			continue
		}
		pid := s.PID
		for hop := 0; hop < maxParentWalkHops; hop++ {
			ppid, ok := ppidOf(ctx, pid)
			if !ok || ppid == 0 || ppid == 1 {
				break // root / left the process tree
			}
			if ppid != s.PID && sessionPIDs[ppid] {
				s.ParentPID = ppid // first tracked ancestor wins
				break
			}
			pid = ppid // keep walking through untracked hosts
		}
	}
}

// Processes returns real CPU/mem for every session PID, plus a name-pattern
// fallback scan for Claude processes not tied to any session file (e.g. the
// supervisor daemon). The fallback scan enumerates all processes — accepted
// here since it runs at this adapter's own ~5s cadence, not the collector's
// 2s system tick.
func (a *Adapter) Processes(ctx context.Context) ([]domain.ProcessInfo, error) {
	sessions, _ := a.Sessions(ctx)
	seen := map[int]bool{}
	var out []domain.ProcessInfo

	for _, s := range sessions {
		if s.PID == 0 || !s.Alive {
			continue
		}
		if cpuPct, memMB, startedAt, ok := a.procs.Stat(int32(s.PID)); ok {
			out = append(out, domain.ProcessInfo{PID: s.PID, Tool: Name, Label: "claude", CPUPct: cpuPct, MemMB: memMB, StartedAt: startedAt})
			seen[s.PID] = true
		}
	}

	procs, err := gproc.ProcessesWithContext(ctx)
	if err != nil {
		return out, nil
	}
	for _, p := range procs {
		pid := int(p.Pid)
		if seen[pid] {
			continue
		}
		cmdline, err := p.CmdlineWithContext(ctx)
		if err != nil || !matchesAny(cmdline, namePatterns) {
			continue
		}
		if cpuPct, memMB, startedAt, ok := a.procs.Stat(p.Pid); ok {
			ppid, _ := p.PpidWithContext(ctx)
			out = append(out, domain.ProcessInfo{PID: pid, PPID: int(ppid), Tool: Name, Label: "claude daemon", CPUPct: cpuPct, MemMB: memMB, StartedAt: startedAt})
		}
	}
	return out, nil
}

func matchesAny(s string, patterns []string) bool {
	for _, p := range patterns {
		if strings.Contains(s, p) {
			return true
		}
	}
	return false
}

// processAlive is a package-level var for the same reason ppidOf is: tests
// must be able to state a session's liveness instead of depending on whatever
// PIDs happen to exist on the machine running them.
var processAlive = func(pid int) bool {
	ok, err := gproc.PidExists(int32(pid))
	return err == nil && ok
}

func normalizeStatus(s string) string {
	switch s {
	case "busy", "idle":
		return s
	default:
		return "unknown"
	}
}

func msToTime(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms)
}
