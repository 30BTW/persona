package codexhome

import (
	"cmp"
	"iter"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/procinfo"
)

// ResolvePanePID resolves a Codex pane's foreground PID, OS start mark, and
// real process start time when available.
func ResolvePanePID(
	a host.Agent,
	procMark func(int) string,
	fallback func(string) (int, string),
) (int, string, time.Time) {
	pid, mark := 0, ""
	if a.ForegroundPID > 0 {
		pid, mark = a.ForegroundPID, procMark(a.ForegroundPID)
	} else if fallback != nil {
		pid, mark = fallback(a.PaneID)
	}
	var started time.Time
	if pid > 0 {
		if st, ok := procinfo.StartTime(pid); ok {
			started = st
		} else if st, ok := procinfo.WindowsStartMarkTime(mark); ok {
			started = st
		}
	}
	return pid, mark, started
}

// PrevCodexAgentsByPane maps each pane ID to its previously committed non-wait
// Codex session ID.
func PrevCodexAgentsByPane(agents iter.Seq2[string, host.Agent], isWaitID func(string) bool) map[string]string {
	out := map[string]string{}
	for id, prev := range agents {
		if IsCodexAgent(prev.Agent) && prev.PaneID != "" && !isWaitID(id) {
			out[prev.PaneID] = id
		}
	}
	return out
}

// IsolateRestartedAgent strips prior-generation pane title and hook on the
// restart scan, and strips any stale reported session ID matching excludedID
// for the entire lifetime of the restarted process generation.
func IsolateRestartedAgent(a host.Agent, reported, excludedID, priorHook string, restarted bool) (host.Agent, string, string) {
	ignoreHook := ""
	if restarted {
		a.Title = ""
		ignoreHook = priorHook
	}
	if excludedID != "" && reported == excludedID {
		a.AgentSession = nil
		reported = ""
	}
	return a, reported, ignoreHook
}

// FilterExcludedIdentity clears any identity field matching excludedID so
// stale pane titles or delayed hooks from a replaced Codex generation cannot
// reclaim the closed session on subsequent scans or manual-wait promotions.
func FilterExcludedIdentity(excludedID, id, named, titled string) (string, string, string) {
	if excludedID == "" {
		return id, named, titled
	}
	if id == excludedID {
		id = ""
	}
	if named == excludedID {
		named = ""
	}
	if titled == excludedID {
		titled = ""
	}
	return id, named, titled
}

// PreservedUnknownSession returns the session ID to keep marked unknown when
// pane identity lookup transiently times out or fails on a non-restarted pane.
func PreservedUnknownSession(bound, prev string, restarted bool, isWaitID func(string) bool) string {
	if restarted {
		return ""
	}
	if bound != "" && !isWaitID(bound) {
		return bound
	}
	return prev
}

// PostStartupCwdCounts counts non-starting, post-startup unnamed Codex panes
// per working directory so rollout guessing refuses ambiguous directories.
func PostStartupCwdCounts(unnamed []host.Agent, starting func(string) bool, appearedAt func(string) time.Time) map[string]int {
	counts := map[string]int{}
	for _, a := range unnamed {
		if !starting(a.PaneID) && !appearedAt(a.PaneID).IsZero() {
			if c := cmp.Or(a.ForegroundCwd, a.Cwd); c != "" {
				counts[c]++
			}
		}
	}
	return counts
}

// PruneStaleHooks deletes hook entries for panes that left or restarted only
// when the stored hook value still equals the pre-scan snapshot hookBefore.
func PruneStaleHooks(hooks, hookBefore map[string]string, left []string, restarted map[string]string) {
	for _, p := range left {
		if cur, exists := hooks[p]; exists && cur == hookBefore[p] {
			delete(hooks, p)
		}
	}
	for p := range restarted {
		if cur, exists := hooks[p]; exists && cur == hookBefore[p] {
			delete(hooks, p)
		}
	}
}
