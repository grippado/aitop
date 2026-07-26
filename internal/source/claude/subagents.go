package claude

import (
	"encoding/json"
	"path/filepath"
	"sort"
	"strings"

	"github.com/grippado/aitop/internal/domain"
)

// This file implements RFC 0004's Layer 1: the in-conversation Task
// subagents a session delegated to, each of which lives in its own file
// under the session's own subtree:
//
//	<configDir>/projects/<encoded-cwd>/<sessionID>/subagents/
//	    agent-<id>.jsonl        the subagent's transcript (same line shape
//	                            transcript.go already parses)
//	    agent-<id>.meta.json    {"agentType":..., "description":...}
//
// Everything here is a real read of one of those two files or it stays
// empty. In particular SubagentInfo.State is NEVER set on this path: a
// plain subagent has no journal, and the only honest answer to "is it
// still running?" without one is silence (mtime freshness would be a
// guess, and RFC 0004 explicitly rejects it).
//
// The workflows/ subdirectory that can sit alongside the agent-*.jsonl
// files belongs to Layer 2 (workflows.go) and is deliberately skipped
// here, so a workflow's subagent is never reported twice.
//
// The subtree root is built by sessionSubtree (activity.go), which refuses
// any sessionId/cwd that isn't a plain path segment — the readers below can
// never be steered out of projects/. Transcripts are read through the
// package's activityTracker, which tails them by byte offset instead of
// re-reading them whole on every tick.

// subagentMeta mirrors agent-<id>.meta.json — the sidecar the harness
// writes next to each subagent transcript. Confirmed on-disk shape:
// {"agentType":"Explore","description":"Explore admin app",
//
//	"toolUseId":"toolu_...","spawnDepth":1}
//
// Only the two fields aitop can honestly display are read; the rest are
// left alone rather than half-surfaced.
type subagentMeta struct {
	AgentType   string `json:"agentType"`
	Description string `json:"description"`
}

// subagentsFor returns the subagents delegated by sessionID, read from
// <configDir>/projects/<encoded-cwd>/<sessionID>/subagents/.
//
// It returns a nil (empty) slice and no error for the overwhelmingly
// common case of a session that has no subagents dir at all — an absent
// directory is not a failure, it is the answer. Ordering is by agent id
// so the UI and the tests are deterministic.
//
// Callers: Sessions() in claude.go, once per session, with that
// session's own cwd and sessionId.
func (t *activityTracker) subagentsFor(configDir, cwd, sessionID string) []domain.SubagentInfo {
	root, ok := sessionSubtree(configDir, cwd, sessionID)
	if !ok {
		return nil
	}
	dir := filepath.Join(root, "subagents")
	entries, err := reader.ReadDir(dir)
	if err != nil {
		return nil
	}

	regular := regularFileNames(entries)

	var out []domain.SubagentInfo
	for _, e := range entries {
		// Skips the workflows/ subdir (Layer 2 owns it) and anything else
		// that isn't an ordinary agent transcript. IsRegular rather than
		// !IsDir: a symlink is neither, and following one would read a file
		// from outside this session's subtree with the segment guard none
		// the wiser (see regularFileNames).
		if !e.Type().IsRegular() {
			continue
		}
		id, ok := agentIDFromTranscriptName(e.Name())
		if !ok {
			continue
		}
		if info, ok := t.readSubagent(dir, id, regular); ok {
			out = append(out, info)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// agentIDFromTranscriptName extracts <id> from "agent-<id>.jsonl". It
// deliberately rejects "agent-<id>.meta.json" and any other sibling: the
// transcript is what proves a subagent exists, the meta file only
// decorates it. ok=false means "not a subagent transcript".
//
// The id is also required to be a plain path segment, because it is spliced
// straight back into a path to find the .meta.json sibling: a ReadDir can
// only ever hand back single segments, but the check keeps that assumption
// local and checkable rather than inherited.
func agentIDFromTranscriptName(name string) (string, bool) {
	if !strings.HasPrefix(name, "agent-") || !strings.HasSuffix(name, ".jsonl") {
		return "", false
	}
	id := strings.TrimSuffix(strings.TrimPrefix(name, "agent-"), ".jsonl")
	if !safePathSegment(id) {
		return "", false
	}
	return id, true
}

// readSubagent builds one SubagentInfo from the agent-<id>.jsonl in dir
// plus its agent-<id>.meta.json sibling. ok=false only when the
// transcript itself can't be read (it vanished between listing and
// reading) — an empty or unparseable transcript still yields a real
// subagent, just one whose every derived field is honestly empty.
//
// State is intentionally never set here. workflows.go is the only place
// allowed to set it, and only from a journal.
func (t *activityTracker) readSubagent(dir, id string, regular map[string]bool) (domain.SubagentInfo, bool) {
	r, ok := t.agentReadingFor(filepath.Join(dir, "agent-"+id+".jsonl"))
	if !ok {
		return domain.SubagentInfo{}, false
	}

	info := domain.SubagentInfo{ID: id}
	applyReading(&info, r)

	// Type/Title come from the sidecar and nowhere else: a missing meta
	// file means "the harness didn't record what this agent is", which
	// renders as "—". Never inferred from the transcript's contents.
	//
	// Only read when the listing showed it as an ordinary FILE: this path is
	// built from a name, not taken from a dirent, so without that check a
	// symlink planted here would be followed straight out of the subtree
	// (regularFileNames documents the case).
	if meta := "agent-" + id + ".meta.json"; regular[meta] {
		if metaRaw, err := reader.ReadFile(filepath.Join(dir, meta)); err == nil {
			var m subagentMeta
			if json.Unmarshal(metaRaw, &m) == nil {
				info.Type = sanitizeText(m.AgentType)
				info.Title = sanitizeText(m.Description)
			}
		}
	}
	return info, true
}
