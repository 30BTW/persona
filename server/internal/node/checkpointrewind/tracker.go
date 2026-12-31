package checkpointrewind

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// maxConcurrent bounds background turn-end checkpoint captures so startup does not spawn
// dozens of concurrent Git and working-tree walks across large repositories.
const maxConcurrent = 2

// Tracker follows the turns of a node's sessions and captures the working tree at the end of each (#12533): which turns
// ended, which captures run or wait, who waits for them, and why the last one was skipped. The zero Tracker is ready.
type Tracker struct {
	mu      sync.Mutex
	status  map[string]string
	running map[string]bool
	pending map[string][]string
	waiters map[string][]chan struct{}
	sem     chan struct{}
	skips   SkipTracker
}

// NoteEnds follows the rows a session list just built. A turn that went from working or blocked to idle or
// done gets one asynchronous capture; the caller never waits on Git.
func (t *Tracker) NoteEnds(p Port, logf func(string, ...any), rows []proto.Session) {
	if len(rows) == 0 {
		return
	}
	type start struct {
		id, cwd string
	}
	var starts []start
	seen := make(map[string]bool, len(rows))
	t.mu.Lock()
	if t.status == nil {
		t.status = map[string]string{}
	}
	if t.running == nil {
		t.running = map[string]bool{}
	}
	if t.pending == nil {
		t.pending = map[string][]string{}
	}
	// The status update and the running/pending reservation are one critical section: Wait never observes a
	// turn as ended before its capture reservation exists.
	for _, row := range rows {
		if row.SessionID == "" || seen[row.SessionID] {
			continue
		}
		seen[row.SessionID] = true
		prev, had := t.status[row.SessionID]
		t.status[row.SessionID] = row.Status
		ended := had && turnEnded(prev, row.Status)
		if !had {
			// A node that starts after the turn ended sees only done/idle. Capture that first observation too: it
			// establishes the base for the next turn instead of losing the turn entirely.
			ended = row.Status == proto.StatusDone || row.Status == proto.StatusIdle
		}
		cwd := row.Cwd
		if cwd == "" {
			cwd = p.SessionCwd(row.SessionID)
		}
		if !ended || cwd == "" || !inRepo(cwd) {
			continue
		}
		if t.running[row.SessionID] {
			t.pending[row.SessionID] = append(t.pending[row.SessionID], cwd)
			continue
		}
		t.running[row.SessionID] = true
		starts = append(starts, start{id: row.SessionID, cwd: cwd})
	}
	t.mu.Unlock()

	for _, s := range starts {
		go t.captureTurns(p, logf, s.id, s.cwd)
	}
}

func turnEnded(prev, status string) bool {
	return (prev == proto.StatusWorking || prev == proto.StatusBlocked) &&
		(status == proto.StatusIdle || status == proto.StatusDone)
}

// inRepo avoids spawning Git for the many sessions whose folder is not a repository. A linked worktree has a
// .git file, and a session started in a subdirectory finds the repository above it.
func inRepo(cwd string) bool {
	cwd = filepath.Clean(cwd)
	for {
		if _, err := os.Stat(filepath.Join(cwd, ".git")); err == nil {
			return true
		}
		parent := filepath.Dir(cwd)
		if parent == cwd {
			return false
		}
		cwd = parent
	}
}

// captureTurns captures the turn that ended in cwd, then the turns of session queued behind it, and lets the waiters go.
func (t *Tracker) captureTurns(p Port, logf func(string, ...any), session, cwd string) {
	for {
		t.mu.Lock()
		if t.sem == nil {
			t.sem = make(chan struct{}, maxConcurrent)
		}
		sem := t.sem
		t.mu.Unlock()
		sem <- struct{}{}
		_, err := take(context.Background(), p, logf, snapshot{cwd: cwd, session: session})
		<-sem
		if err == nil {
			t.skips.Clear(session)
		} else if se, ok := errors.AsType[*skipError](err); ok {
			if count, shouldLog := t.skips.RecordSkip(session, se.reason, time.Now().UTC()); shouldLog {
				if count > 1 {
					logf("checkpoint %s: %v [%dx consecutively]", sessionLabel(session), err, count)
				} else {
					logf("checkpoint %s: %v", sessionLabel(session), err)
				}
			}
		} else {
			logf("checkpoint %s: %v", sessionLabel(session), err)
		}
		t.mu.Lock()
		if queue := t.pending[session]; len(queue) > 0 {
			next := queue[0]
			if len(queue) == 1 {
				delete(t.pending, session)
			} else {
				t.pending[session] = queue[1:]
			}
			t.mu.Unlock()
			cwd = next
			continue
		}
		delete(t.running, session)
		waiters := t.waiters[session]
		delete(t.waiters, session)
		for _, ch := range waiters {
			close(ch)
		}
		t.mu.Unlock()
		return
	}
}

// Wait keeps the next turn from starting while the previous turn's capture is still reading the working tree.
func (t *Tracker) Wait(ctx context.Context, session string) error {
	t.mu.Lock()
	if !t.running[session] {
		t.mu.Unlock()
		return nil
	}
	if t.waiters == nil {
		t.waiters = map[string][]chan struct{}{}
	}
	ch := make(chan struct{})
	t.waiters[session] = append(t.waiters[session], ch)
	t.mu.Unlock()
	select {
	case <-ch:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// LastSkip is why session's latest capture was skipped, if it was.
func (t *Tracker) LastSkip(session string) (assistantwire.CheckpointSkip, bool) {
	return t.skips.Last(session)
}
