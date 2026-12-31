package orchestrator

import (
	"context"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/profile"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/usagedir"
	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/proto"
)

// afterUseQueue lazily builds the queue owned by the quota state. The runner goroutine starts before the first
// profile-use note or hub disable can arrive, so one-time publication keeps the pointer initialization race-free;
// the queue's own mutex protects its contents afterwards.
func (w *Windows) afterUseQueue() *AfterUseQueue {
	w.afterUseOnce.Do(func() {
		w.afterUse = NewAfterUseQueue()
	})
	return w.afterUse
}

// NoteProfileUse queues an after-use read of launcher's account when launcher is a managed profile.
func (w *Windows) NoteProfileUse(launcher string) {
	id, ok := strings.CutPrefix(launcher, profile.Prefix)
	if !ok || !profile.ValidID(id) {
		return
	}
	w.mu.Lock()
	off := w.off
	w.mu.Unlock()
	if off {
		return
	}
	w.afterUseQueue().QueueUse(launcher, w.nowTime())
}

// NoteProfileTurns queues an after-use read for every profile session in list that host saw working and that no longer
// is, or is gone from the list.
func (w *Windows) NoteProfileTurns(host any, list []proto.Session) {
	var ended []string
	w.mu.Lock()
	listed := make(map[string]bool, len(list))
	for i := range list {
		row := &list[i]
		if row.SessionID == "" {
			continue
		}
		listed[row.SessionID] = true
		if proto.ActiveAgySession(row) && strings.HasPrefix(row.Launcher, profile.Prefix) {
			if w.agyWorking == nil {
				w.agyWorking = map[string]agyWorkingSession{}
			}
			w.agyWorking[row.SessionID] = agyWorkingSession{host: host, launcher: row.Launcher}
			continue
		}
		if was, ok := w.agyWorking[row.SessionID]; ok && was.host == host {
			delete(w.agyWorking, row.SessionID)
			ended = append(ended, was.launcher)
		}
	}
	for id, was := range w.agyWorking {
		if (was.host == host && !listed[id]) || (was.host != host && w.hostClosed(was.host)) {
			delete(w.agyWorking, id)
			ended = append(ended, was.launcher)
		}
	}
	w.mu.Unlock()
	for _, launcher := range ended {
		w.NoteProfileUse(launcher)
	}
}

func (w *Windows) hostClosed(token any) bool {
	if w.sources.hostClosed == nil {
		return false
	}
	return w.sources.hostClosed(token)
}

// RunAgyAfterUse runs the queued after-use reads as they fall due, until ctx ends.
func (w *Windows) RunAgyAfterUse(ctx context.Context) {
	q := w.afterUseQueue()
	wake := q.Wake()
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	for ctx.Err() == nil {
		launcher, wait, ok := q.TakeDue(w.nowTime())
		if launcher != "" {
			w.readProfileAfterUse(ctx, launcher)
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

// readProfileAfterUse reads launcher's account once when AfterUseDue allows it, and records the result as a polling
// round would: a reading replaces the account's sample and schedules its next read; a failure starts its error
// backoff and keeps the last sample.
func (w *Windows) readProfileAfterUse(ctx context.Context, launcher string) {
	id, ok := strings.CutPrefix(launcher, profile.Prefix)
	if !ok || !profile.ValidID(id) {
		return
	}
	w.round.Lock() // never alongside a polling round or another after-use read
	defer w.round.Unlock()
	started := w.nowTime()
	w.mu.Lock()
	last := w.agyProbes[launcher]
	if w.off || w.cancel != nil || ctx.Err() != nil || !AfterUseDue(last.next, last.failed, started) {
		w.mu.Unlock()
		return
	}
	probeFn := w.agyAfterUseProbe
	w.mu.Unlock()

	target := agyLauncher{name: launcher, profileID: id}
	if w.Dir() != "" {
		target.usageRoot = filepath.Join(w.Dir(), usagedir.Folder)
	}
	probeCtx, cancel := context.WithTimeout(ctx, AgyProbeTimeout)
	var account proto.UsageNodeAccount
	if probeFn != nil {
		account = probeFn(probeCtx, target)
	} else {
		account = w.probeAgyProfileUsage(probeCtx, target)
	}
	timedOut := probeCtx.Err() != nil
	cancel()

	w.mu.Lock()
	if w.off || ctx.Err() != nil {
		w.mu.Unlock()
		return
	}
	if w.agyProbes == nil {
		w.agyProbes = map[string]agyProbeState{}
	}
	read := !timedOut && len(account.Windows) > 0
	if read {
		w.agyProbes[launcher] = agyProbeState{next: started.Add(AgyMinInterval)}
		source := target.sourceKey()
		account.SourceKey, account.Launchers = source, []string{launcher}
		now := time.Now()
		w.setAccounts(usagequota.MergeUsage(w.accounts, map[string]proto.UsageNodeAccount{source: account}, now), now)
	} else {
		w.agyProbes[launcher] = agyProbeState{next: started.Add(AgyErrorBackoff), failed: true}
	}
	w.mu.Unlock()
	if read {
		w.persist()
	}
}
