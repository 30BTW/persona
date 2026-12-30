package node

import (
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
)

// activity is what this connection knows of its threads now.
func (c *codexRemote) activity() codexdaemon.RemoteState {
	c.mu.Lock()
	defer c.mu.Unlock()
	seen := make([]codexdaemon.SeenState, 0, len(c.seen))
	for id, s := range c.seen {
		_, known := c.threads[id]
		seen = append(seen, codexdaemon.NewSeenState(s.ephemeral, known, s.cut, s.read))
	}
	threads := make([]codexdaemon.ThreadState, 0, len(c.threads))
	for _, t := range c.threads {
		threads = append(threads, codexdaemon.NewThreadState(t.status, t.turn, t.startingPersonaTurn))
	}
	return codexdaemon.NewRemoteState(c.ready, c.wire != nil, len(c.slow), len(c.asks), seen, threads)
}

// codexHomeHasActiveTurn reports whether anything says that a turn still runs in home. A restart is safe only when
// nothing does, so what cannot be read counts as one.
func (n *Node) codexHomeHasActiveTurn(home string) bool {
	r := n.codices
	if r == nil {
		return true
	}
	home = canonicalCodexHome(home, n.home)
	var remotes []*codexRemote
	r.mu.Lock()
	checked := r.checked
	for _, c := range r.remotes {
		if c.spec.Home == home {
			remotes = append(remotes, c)
		}
	}
	r.mu.Unlock()
	verified := false
	for _, c := range remotes {
		active, idle := c.activity().Classify()
		if active {
			return true
		}
		verified = verified || idle
	}
	if n.codexHookTurnIn(home) || !verified && codexWriterIn(home, checked) {
		return true
	}
	type rollout struct {
		path, thread string
		live         bool
	}
	var indexed []rollout // as they are after the look at the processes
	r.mu.Lock()
	for id, src := range r.threads {
		if src.home == home {
			indexed = append(indexed, rollout{src.path, src.thread, r.liveRollouts[id] != ""})
		}
	}
	r.mu.Unlock()
	for _, src := range indexed {
		path := src.path
		if path == "" {
			path = rolloutPath(home, src.thread)
		}
		if n.codexRolloutActive(path, src.live) {
			return true
		}
	}
	// A CLI that just started may not be in the registry yet.
	recent, readable := rolloutsIn(home, nil)
	for _, src := range recent {
		if codexdesktop.PathWithin(src.path, filepath.Join(home, "sessions")) && n.codexRolloutActive(src.path, false) {
			return true
		}
	}
	return !readable
}

// codexHookTurnIn: a hook reported a turn in home that has not ended. A hook that names no home is
// its session's, by the sessions registered at this moment.
func (n *Node) codexHookTurnIn(home string) bool {
	sources := map[string]bool{}
	n.codices.mu.Lock()
	for id, src := range n.codices.threads {
		if src.home == home {
			sources[id] = true
		}
	}
	n.codices.mu.Unlock()
	var here []codexHookState
	n.mu.Lock()
	for id, hook := range n.codexHooks {
		hookHome := firstNonEmpty(hook.Home, codexHomeOf(hook.TranscriptPath))
		if hookHome == "" && sources[id] || hookHome != "" && canonicalCodexHome(hookHome, n.home) == home {
			here = append(here, hook)
		}
	}
	n.mu.Unlock()
	return slices.ContainsFunc(here, codexHookState.activeTurn)
}

// codexWriterIn: a process has one of home's rollouts open, or the processes cannot be told.
func codexWriterIn(home string, checked func() ([]codexProcess, bool)) bool {
	if checked == nil {
		return true
	}
	hostproc.InvalidateProcSnapshot() // discovery may be using an earlier one
	procs, listed := checked()
	writers, read := scanOpenRollouts(procs)
	if !listed || !read {
		return true
	}
	for _, paths := range writers {
		for _, path := range paths {
			if codexdesktop.PathWithin(realPath(path), home) {
				return true
			}
		}
	}
	return false
}

// codexRolloutActive: the rollout has an open turn. live: a process holds it, so one that cannot be read has.
func (n *Node) codexRolloutActive(path string, live bool) bool {
	st, err := os.Stat(path)
	if err != nil {
		return live
	}
	if !live && time.Since(st.ModTime()) >= codexFreshWorking {
		return false
	}
	if m := n.meta(path, st); m.turnOpen && !m.turnClosed {
		return true
	}
	status := n.codexDesktopTurn(path)
	return status == proto.StatusWorking || status == proto.StatusUnknown
}

func (hook codexHookState) activeTurn() bool {
	return codexdaemon.NewHookState(hook.status, hook.Event, hook.subagent, hook.At, hook.ParentPID).
		Active(time.Now(), codexFreshWorking, osproc.AliveMine)
}
