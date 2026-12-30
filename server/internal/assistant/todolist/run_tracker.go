package todolist

import (
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

type runTrackerKey struct {
	source  string
	machine string
}

type watchedRunDigest struct {
	present       bool
	session       sessionDigest
	seenCount     int
	unseenCrossed int
}

// RunTracker filters per-machine session list updates down to changes that can affect
// open task views or Core task summaries. Unrelated sessions and working-agent output
// jitter (Activity, LastText, Rev, token counts, and UpdatedAt once past any SeenAt
// boundary) leave the tracked digest unchanged so viewBook.MarkMachine and background
// ViewRecheckBatch are not triggered unnecessarily.
type RunTracker struct {
	mu      sync.Mutex
	byScope map[runTrackerKey]map[string]watchedRunDigest
}

// Changed reports whether any session in watched (session ID -> non-nil SeenAt
// timestamps of the linked task and its ancestors) appeared, disappeared, changed a
// task-relevant field, or crossed a SeenAt boundary since the last call for (source, machine).
// Distinct source labels (such as raw node updates vs decorated fleet publishes) keep
// independent baselines so the two pipelines never oscillate against each other.
func (t *RunTracker) Changed(source, machine string, watched map[string][]time.Time, sessions []proto.Session) bool {
	key := runTrackerKey{source: source, machine: machine}
	if len(watched) == 0 {
		t.mu.Lock()
		delete(t.byScope, key)
		t.mu.Unlock()
		return false
	}

	t.mu.Lock()
	defer t.mu.Unlock()

	prev := t.byScope[key]
	// Fast path: when every watched session matches its previous digest and no stale keys
	// need pruning, return false with zero allocations.
	if prev != nil && len(prev) == len(watched) {
		matched := 0
		same := true
		for i := range sessions {
			s := &sessions[i]
			seenAts, ok := watched[s.SessionID]
			if !ok {
				continue
			}
			old, existed := prev[s.SessionID]
			if !existed || old != digestWatchedRun(s, seenAts) {
				same = false
				break
			}
			matched++
		}
		if same {
			// Verify any watched sessions absent from sessions were also absent in prev.
			if matched < len(watched) {
				for sid, seenAts := range watched {
					old, existed := prev[sid]
					if !existed || (!old.present && old.seenCount != len(seenAts)) {
						same = false
						break
					}
					if old.present {
						// Confirm this session was actually seen in sessions above.
						found := false
						for i := range sessions {
							if sessions[i].SessionID == sid {
								found = true
								break
							}
						}
						if !found {
							same = false
							break
						}
					}
				}
			}
			if same {
				return false
			}
		}
	}

	next := make(map[string]watchedRunDigest, len(watched))
	for sid, seenAts := range watched {
		next[sid] = watchedRunDigest{seenCount: len(seenAts)}
	}
	for i := range sessions {
		s := &sessions[i]
		seenAts, ok := watched[s.SessionID]
		if !ok {
			continue
		}
		next[s.SessionID] = digestWatchedRun(s, seenAts)
	}

	changed := false
	for sid, cur := range next {
		if old, ok := prev[sid]; !ok || old != cur {
			changed = true
			break
		}
	}
	if t.byScope == nil {
		t.byScope = make(map[runTrackerKey]map[string]watchedRunDigest)
	}
	t.byScope[key] = next
	return changed
}

func digestWatchedRun(s *proto.Session, seenAts []time.Time) watchedRunDigest {
	crossed := 0
	for _, at := range seenAts {
		if s.UpdatedAt.After(at) {
			crossed++
		}
	}
	return watchedRunDigest{
		present:       true,
		session:       digestSession(*s, true),
		seenCount:     len(seenAts),
		unseenCrossed: crossed,
	}
}

// WatchedRunsOn collects session IDs linked to open tasks on machine along with all non-nil
// SeenAt timestamps on each task and its ancestor chain (bounded to 32 levels).
func WatchedRunsOn[T any](
	machine string,
	activeBySession map[[2]string]string,
	todos map[string]*T,
	seenAndParent func(*T) (*time.Time, string),
) map[string][]time.Time {
	var watched map[string][]time.Time
	for k, id := range activeBySession {
		if k[0] != machine {
			continue
		}
		if watched == nil {
			watched = make(map[string][]time.Time)
		}
		var seenAts []time.Time
		for cur, depth := todos[id], 0; cur != nil && depth < 32; depth++ {
			seenAt, parent := seenAndParent(cur)
			if seenAt != nil {
				seenAts = append(seenAts, *seenAt)
			}
			if parent == "" {
				break
			}
			cur = todos[parent]
		}
		if existing := watched[k[1]]; len(existing) > 0 {
			seenAts = append(existing, seenAts...)
		}
		watched[k[1]] = seenAts
	}
	return watched
}

// CardLinkedToRun reports whether a pending interaction on machine touches an active task run
// (directly, via foldedSide, or via a parked task's evidence interaction ID).
func CardLinkedToRun[T any](
	machine, sessionID, foldedSide, interactionID string,
	activeBySession map[[2]string]string,
	todos map[string]*T,
	parkedInteraction func(*T) string,
) bool {
	if sessionID != "" && activeBySession[[2]string{machine, sessionID}] != "" {
		return true
	}
	if foldedSide != "" && activeBySession[[2]string{machine, foldedSide}] != "" {
		return true
	}
	if interactionID != "" {
		for _, t := range todos {
			if t != nil && parkedInteraction(t) == interactionID {
				return true
			}
		}
	}
	return false
}

// CardNotifyMachines returns which machines need a task-run recheck for a card state change.
func CardNotifyMachines(
	mid, parentMid, sessionID, under, foldedSide, interactionID string,
	linked func(machine, sid, side, ixID string) bool,
) (notifyMid, notifyParent bool) {
	notifyMid = mid != "" && (linked(mid, sessionID, foldedSide, interactionID) ||
		(under != "" && parentMid == mid && linked(mid, under, "", interactionID)))
	notifyParent = parentMid != "" && parentMid != mid && linked(parentMid, under, "", interactionID)
	return notifyMid, notifyParent
}

// HasActiveRunOn reports whether any open task has an active run on machine.
func HasActiveRunOn(machine string, activeBySession map[[2]string]string) bool {
	for k := range activeBySession {
		if k[0] == machine {
			return true
		}
	}
	return false
}

// ActiveRunTodoIDs collects the open task IDs that have an active run on any machine in machines.
func ActiveRunTodoIDs(machines map[string]bool, activeBySession map[[2]string]string) map[string]bool {
	heads := make(map[string]bool)
	for k, id := range activeBySession {
		if machines[k[0]] {
			heads[id] = true
		}
	}
	return heads
}

// RunEvents adapts the host's task index and notification hooks for run/card change filtering.
type RunEvents[T any] struct {
	tracker           *RunTracker
	canonical         func(string) string
	foldPlacement     func(mid, sid string) (underMid, under, as, side string, via []string)
	readRuns          func(func(activeBySession map[[2]string]string, todos map[string]*T))
	meta              func(*T) (*time.Time, string)
	parkedInteraction func(*T) string
	mark              func(machine string, refreshTree bool)
	isTreeMachine     func(machine string) bool
	refreshTree       func()
}

// NewRunEvents builds a RunEvents router from host callbacks.
func NewRunEvents[T any](
	tracker *RunTracker,
	canonical func(string) string,
	foldPlacement func(mid, sid string) (underMid, under, as, side string, via []string),
	readRuns func(func(activeBySession map[[2]string]string, todos map[string]*T)),
	meta func(*T) (*time.Time, string),
	parkedInteraction func(*T) string,
	mark func(machine string, refreshTree bool),
	isTreeMachine func(machine string) bool,
	refreshTree func(),
) RunEvents[T] {
	return RunEvents[T]{
		tracker:           tracker,
		canonical:         canonical,
		foldPlacement:     foldPlacement,
		readRuns:          readRuns,
		meta:              meta,
		parkedInteraction: parkedInteraction,
		mark:              mark,
		isTreeMachine:     isTreeMachine,
		refreshTree:       refreshTree,
	}
}

// SessionsChanged marks machine only when a linked task run changed in a task-list-visible way.
func (r RunEvents[T]) SessionsChanged(source, machine string, sessions []proto.Session, refreshTree bool) bool {
	machine = r.canonical(machine)
	var watched map[string][]time.Time
	r.readRuns(func(active map[[2]string]string, todos map[string]*T) {
		watched = WatchedRunsOn(machine, active, todos, r.meta)
	})
	if !r.tracker.Changed(source, machine, watched, sessions) {
		return false
	}
	r.mark(machine, refreshTree)
	return true
}

// CardStateChanged marks linked task machines and refreshes the direction tree as needed for ix.
func (r RunEvents[T]) CardStateChanged(ix proto.Interaction) {
	mid := r.canonical(ix.MachineID)
	underMid, under, _, side, via := r.foldPlacement(mid, ix.SessionID)
	foldedUnder, foldedUnderMid, foldedSide := ix.FoldedUnder, ix.FoldedUnderMachineID, ix.FoldedSide
	if foldedUnder == "" && under != "" {
		foldedUnder, foldedUnderMid, foldedSide = under, underMid, side
	}
	parentMid := ""
	if foldedUnder != "" {
		if foldedUnderMid != "" {
			parentMid = r.canonical(foldedUnderMid)
		} else {
			parentMid = mid
		}
	}
	linked := func(machine, sid, side, ixID string) (ok bool) {
		r.readRuns(func(active map[[2]string]string, todos map[string]*T) {
			ok = CardLinkedToRun(machine, sid, side, ixID, active, todos, r.parkedInteraction)
		})
		return ok
	}
	notifyMid, notifyParent := CardNotifyMachines(mid, parentMid, ix.SessionID, foldedUnder, foldedSide, ix.ID, linked)
	// Match fleetinventory.FileCards: folded cards are also filed under every intermediate via ancestor on mid.
	if !notifyMid && mid != "" && under != "" && foldedUnder == under {
		for _, row := range via {
			if linked(mid, row, "", "") {
				notifyMid = true
				break
			}
		}
	}
	if notifyMid {
		r.mark(mid, true)
	}
	if notifyParent {
		r.mark(parentMid, true)
	}
	if !notifyMid && !notifyParent && (r.isTreeMachine(mid) || (parentMid != "" && r.isTreeMachine(parentMid))) {
		r.refreshTree()
	}
}
