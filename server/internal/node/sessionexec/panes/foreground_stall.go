package panes

import (
	"cmp"
	"crypto/sha256"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	foregroundStallAfter = 10 * time.Minute
	foregroundStallEvery = 30 * time.Second
	foregroundStallGap   = 3 * foregroundStallEvery
)

// ForegroundStallWatch is driven by the session list and keeps one observation per eligible session. Only a quiet
// transcript earns a pane read, and only one read runs at a time, off the list path. Resumed sessions start with fresh
// evidence.
type ForegroundStallWatch struct {
	mu       sync.Mutex
	rows     map[string]*ForegroundStallObservation
	listedAt time.Time
	pass     uint64
	reading  bool
	after    time.Duration // zero uses foregroundStallAfter
}

type ForegroundStallObservation struct {
	session, pane, agent  string
	updatedAt, activityAt time.Time
	rev                   int64
	seen                  uint64
	triedAt, readAt       time.Time
	quietSince            time.Time
	fingerprint           [sha256.Size]byte
}

// Pane is the terminal pane the observation reads.
func (o *ForegroundStallObservation) Pane() string { return o.pane }

// Agent is the CLI running in the pane.
func (o *ForegroundStallObservation) Agent() string { return o.agent }

// Observe projects the alert from the last successful read and reserves the least recently tried pane for a new
// sample. A changed transcript or pane replaces the observation, invalidating any in-flight sample. exclude reports
// rows that are not eligible for a foreground sample (a live prompt, or a host whose pane is not a readable terminal);
// nil excludes nothing.
func (w *ForegroundStallWatch) Observe(list []proto.Session, now time.Time, exclude func(*proto.Session) bool) *ForegroundStallObservation {
	w.mu.Lock()
	defer w.mu.Unlock()
	if now.Before(w.listedAt) {
		return nil
	}
	w.listedAt = now
	w.pass++

	activeChildren := workingChildren(list)
	var next *ForegroundStallObservation
	for i := range list {
		s := &list[i]
		s.ForegroundStalledSince = 0
		if !foregroundStallCandidate(s) || activeChildren[s.SessionID] || exclude != nil && exclude(s) {
			continue
		}
		var activityAt time.Time
		if s.ActivityAt != nil {
			activityAt = *s.ActivityAt
		}
		o := w.rows[s.SessionID]
		if o == nil || o.pane != s.PaneID || o.agent != s.Agent || o.rev != s.Rev ||
			!o.updatedAt.Equal(s.UpdatedAt) || !o.activityAt.Equal(activityAt) {
			o = &ForegroundStallObservation{session: s.SessionID, pane: s.PaneID, agent: s.Agent,
				updatedAt: s.UpdatedAt, activityAt: activityAt, rev: s.Rev, triedAt: now}
			if w.rows == nil {
				w.rows = make(map[string]*ForegroundStallObservation)
			}
			w.rows[s.SessionID] = o
		}
		o.seen = w.pass
		if now.Sub(o.readAt) > foregroundStallGap {
			o.quietSince = time.Time{}
		}
		if !o.quietSince.IsZero() && o.readAt.Sub(o.quietSince) >= cmp.Or(w.after, foregroundStallAfter) {
			s.ForegroundStalledSince = proto.UnixTime32Of(o.quietSince)
		}
		if !w.reading && now.Sub(o.triedAt) >= foregroundStallEvery && (next == nil || o.triedAt.Before(next.triedAt)) {
			next = o
		}
	}
	for id, o := range w.rows {
		if o.seen != w.pass {
			delete(w.rows, id)
		}
	}
	if next != nil {
		w.reading, next.triedAt = true, now
	}
	return next
}

func foregroundStallCandidate(s *proto.Session) bool {
	return s.Status == proto.StatusWorking && !s.Starting && !s.Assistant && !s.IsSubagent &&
		s.SessionID != "" && s.PaneID != "" && s.SourceKind != proto.SourceRuntime &&
		s.PendingInteractions == 0 &&
		(s.Rev > 0 || !s.UpdatedAt.IsZero() || s.ActivityAt != nil) && !foregroundBackgroundWork(s)
}

func foregroundBackgroundWork(s *proto.Session) bool {
	return s.BackgroundWorking || len(s.Background) != 0 ||
		slices.ContainsFunc(s.Subagents, func(a proto.Subagent) bool { return a.Running }) ||
		slices.ContainsFunc(s.Workflows, func(w proto.Workflow) bool { return w.Running || w.Status == proto.WorkflowRunning })
}

func workingChildren(list []proto.Session) map[string]bool {
	var active map[string]bool
	for i := range list {
		s := &list[i]
		if s.Status != proto.StatusWorking && s.Status != proto.StatusBlocked && !foregroundBackgroundWork(s) {
			continue
		}
		parent := cmp.Or(s.ParentSessionID, s.AskingParentSessionID(), s.ParentAgentID())
		if parent != "" && s.ParentMachineID() == "" {
			if active == nil {
				active = make(map[string]bool)
			}
			active[parent] = true
		}
	}
	return active
}

// Finish records a pane read. usable says the screen was a readable, progressing screen (computed by the caller for
// the concrete CLI); fingerprint is its progress fingerprint. A failed or unusable read clears the quiet evidence.
func (w *ForegroundStallWatch) Finish(o *ForegroundStallObservation, now time.Time, usable bool, fingerprint [sha256.Size]byte) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.reading = false
	if w.rows[o.session] != o {
		return
	}
	if !usable {
		o.quietSince, o.readAt = time.Time{}, time.Time{}
		return
	}
	if o.quietSince.IsZero() || now.Sub(o.readAt) > foregroundStallGap || o.fingerprint != fingerprint {
		o.quietSince = now
	}
	o.readAt, o.fingerprint = now, fingerprint
}
