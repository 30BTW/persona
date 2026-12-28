package node

import (
	"context"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/usagedir"
	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota/orchestrator"
	"github.com/nwverse/persona/server/internal/proto"
)

// After-use reads of a managed Antigravity profile's quota. The queue/throttle
// state machine lives in agentexec/usagequota/orchestrator.AfterUseQueue; the
// root keeps the *Node probe binding, the shared agyProbes scheduling map and
// the runtime session tracking.

// agyWorkingSession is a profile session this node saw working, on the runtime that lists it.
type agyWorkingSession struct {
	host     *runtimeConn
	launcher string
}

// afterUseQueue lazily builds the orchestrator queue owned by the root state. The runner goroutine starts before the
// first profile-use note or hub disable can arrive, so one-time publication keeps the pointer initialization
// race-free; the queue's own mutex protects its contents afterwards.
func (st *usageWindowsState) afterUseQueue() *orchestrator.AfterUseQueue {
	st.afterUseOnce.Do(func() {
		st.afterUse = orchestrator.NewAfterUseQueue()
	})
	return st.afterUse
}

// noteAgyProfileUse queues an after-use read of launcher's account when launcher is a managed profile.
func (n *Node) noteAgyProfileUse(launcher string) {
	id, ok := strings.CutPrefix(launcher, agyProfilePrefix)
	if !ok || !validAgyProfileID(id) {
		return
	}
	st := &n.usageWin
	st.mu.Lock()
	off := st.off
	st.mu.Unlock()
	if off {
		return
	}
	st.afterUseQueue().QueueUse(launcher, n.usageNow())
}

// noteAgyProfileTurns queues an after-use read for every profile session in h's list that this node saw working and
// that no longer is, or is gone from the list.
func (n *Node) noteAgyProfileTurns(h *runtimeConn, list []proto.Session) {
	if h == nil || h.agent() != agyAgent {
		return
	}
	var ended []string
	st := &n.usageWin
	st.mu.Lock()
	listed := make(map[string]bool, len(list))
	for i := range list {
		row := &list[i]
		if row.SessionID == "" {
			continue
		}
		listed[row.SessionID] = true
		if proto.ActiveAgySession(row) && strings.HasPrefix(row.Launcher, agyProfilePrefix) {
			if st.agyWorking == nil {
				st.agyWorking = map[string]agyWorkingSession{}
			}
			st.agyWorking[row.SessionID] = agyWorkingSession{host: h, launcher: row.Launcher}
			continue
		}
		if was, ok := st.agyWorking[row.SessionID]; ok && was.host == h {
			delete(st.agyWorking, row.SessionID)
			ended = append(ended, was.launcher)
		}
	}
	for id, was := range st.agyWorking {
		if was.host == h && !listed[id] || was.host != h && runtimeConnClosed(was.host) {
			delete(st.agyWorking, id)
			ended = append(ended, was.launcher)
		}
	}
	st.mu.Unlock()
	for _, launcher := range ended {
		n.noteAgyProfileUse(launcher)
	}
}

// runAgyAfterUse runs the queued after-use reads as they fall due, until ctx ends.
func (n *Node) runAgyAfterUse(ctx context.Context) {
	st := &n.usageWin
	wake := st.afterUseQueue().Wake()
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	for ctx.Err() == nil {
		launcher, wait, ok := st.afterUseQueue().TakeDue(n.usageNow())
		if launcher != "" {
			n.readAgyProfileAfterUse(ctx, launcher)
			continue
		}
		if !ok {
			wait = time.Hour
		}
		timer.Reset(wait)
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-timer.C:
		}
	}
}

// readAgyProfileAfterUse reads launcher's account once, when orchestrator.AfterUseDue allows it, and records the result
// as a polling round would: a reading replaces the account's sample and schedules its next read; a failure starts its
// error backoff and keeps the last sample.
func (n *Node) readAgyProfileAfterUse(ctx context.Context, launcher string) {
	id, ok := strings.CutPrefix(launcher, agyProfilePrefix)
	if !ok || !validAgyProfileID(id) {
		return
	}
	st := &n.usageWin
	st.round.Lock() // never alongside a polling round or another after-use read
	defer st.round.Unlock()
	started := n.usageNow()
	st.mu.Lock()
	last := st.agyProbes[launcher]
	if st.off || st.cancel != nil || ctx.Err() != nil || !orchestrator.AfterUseDue(last.next, last.failed, started) {
		st.mu.Unlock()
		return
	}
	probeFn := st.agyAfterUseProbe
	st.mu.Unlock()

	target := agyUsageLauncher{name: launcher, profileID: id}
	if n.dir != "" {
		target.usageRoot = filepath.Join(n.dir, usagedir.Folder)
	}
	probeCtx, cancel := context.WithTimeout(ctx, orchestrator.AgyProbeTimeout)
	var account proto.UsageNodeAccount
	if probeFn != nil {
		account = probeFn(probeCtx, target)
	} else {
		account = n.probeAgyProfileUsage(probeCtx, target)
	}
	timedOut := probeCtx.Err() != nil
	cancel()

	st.mu.Lock()
	if st.off || ctx.Err() != nil {
		st.mu.Unlock()
		return
	}
	if st.agyProbes == nil {
		st.agyProbes = map[string]agyUsageProbe{}
	}
	read := !timedOut && len(account.Windows) > 0
	if read {
		st.agyProbes[launcher] = agyUsageProbe{next: started.Add(orchestrator.AgyMinInterval)}
		source := target.sourceKey()
		account.SourceKey, account.Launchers = source, []string{launcher}
		now := time.Now()
		st.setAccounts(usagequota.MergeUsage(st.accounts, map[string]proto.UsageNodeAccount{source: account}, now), now)
	} else {
		st.agyProbes[launcher] = agyUsageProbe{next: started.Add(orchestrator.AgyErrorBackoff), failed: true}
	}
	st.mu.Unlock()
	if read {
		n.persistUsageWindows()
	}
}
