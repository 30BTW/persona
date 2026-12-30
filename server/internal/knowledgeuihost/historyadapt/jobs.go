package historyadapt

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bgjobwire"
	"github.com/nwverse/persona/server/internal/knowledgeuihost"
)

// JobSnapshots reads the same plan and checkpoint facts as the status tool.
// It never refreshes a plan, opens a connector or parses display text.
func (s *controls) JobSnapshots(ctx context.Context, slot knowledgeuihost.Installation) []bgjobwire.JobSnapshot {
	cfg := s.host.HistorySettings(ctx)
	if !cfg.On() {
		return []bgjobwire.JobSnapshot{{State: bgjobwire.StateUnavailable, Expected: true, ReasonCode: "intentional_stop"}}
	}
	e, err := s.host.HistoryAssets(ctx)
	if err != nil {
		return nil
	}
	data := e.DataDir()
	status := readStatus(data)
	lease, _ := readLease(data)
	stop, stopped := e.ReadStop()
	sel := e.Selection()
	archives := s.archives(ctx)
	available := sync.OnceValue(func() bool { return slot != nil && checkVersion(ctx, slot) == nil })
	out := make([]bgjobwire.JobSnapshot, 0, len(cfg.Sources))
	for _, src := range cfg.Sources {
		if ctx.Err() != nil {
			return nil
		}
		st := status[src.Name]
		why, p := listedProgress(src, e, sel, &st, historyArchive(archives, src.Name) != nil)
		now := time.Now()
		j := jobSnapshot(why, st, stopped, lease.Heartbeat, now, stop)
		// A job can outlive a connector capability. Only an existing
		// journal can delay its terminal snapshot.
		if j.State == bgjobwire.StateCompleted && p != nil {
			path := historyAnchorsPath(data, src.Name)
			if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
				defaultAnchorSummaryCache.invalidate(path)
			} else if pending, err := searchOutstanding(e, p); pending || err != nil {
				j = jobSnapshot("", st, stopped, lease.Heartbeat, now, stop)
			}
		}
		if j.State == bgjobwire.StateRunning && !available() {
			j.State = bgjobwire.StateUnavailable
			j.ReasonCode = "unavailable"
		}
		j.JobKey = src.Name
		if p != nil {
			j.ApprovedAt = p.ApprovedAt()
		}
		out = append(out, j)
	}
	return out
}

func jobSnapshot(block string, st lineStatus, stopped bool, heartbeat, now time.Time, stop history.KBHistoryStop) bgjobwire.JobSnapshot {
	if block == "done" {
		switch st.State {
		case "running", "resting", "quiet", "retry_wait", "paused", "stopped":
			block = ""
		}
		if stopped {
			block = ""
		}
	}
	cursor := fmt.Sprintf("calls=%d,read=%d,written=%d,def=%d,err=%d", st.Calls, st.Read, st.Written, st.Deferred, st.ErrorChats)
	j := bgjobwire.JobSnapshot{State: bgjobwire.StateUnknown, ReasonCode: block, Cursor: cursor, Summary: cursor}
	if st.progress.After(heartbeat) {
		heartbeat = st.progress
	}
	if st.LastCall != nil && st.LastCall.At.After(heartbeat) {
		heartbeat = st.LastCall.At
	}
	if !heartbeat.IsZero() {
		j.ProgressAt = &heartbeat
	}
	switch block {
	case "not_approved", "widened":
		j.State = bgjobwire.StateWaitingConfirmation
		j.ActionHint = "Review the current plan and its approval."
	case "unavailable":
		j.State = bgjobwire.StateUnavailable
	case "no_plan", "needs_search_index":
	case "plan_unreadable", "selection_unavailable", "error":
		j.State = bgjobwire.StateFailed
	case "done":
		j.State = bgjobwire.StateCompleted
	case "deferred":
		j.State = bgjobwire.StateResting
		next := st.Until
		if next.IsZero() {
			next = now.Truncate(time.Minute).Add(time.Minute)
		}
		j.ResumeAt = &next
	case "":
		j.ReasonCode = st.State
		switch {
		case stopped || st.State == "stopped":
			j.State = bgjobwire.StatePaused
			if stopped {
				j.ReasonCode = "stop_file"
			}
			switch {
			case stopped && stop.By != "driver":
				// An explicit stop tool or a hand-written STOP file is an
				// intentional owner/administrator action, not a broken chain.
				j.Expected = true
				j.ReasonCode = "intentional_stop"
			case stopped:
				j.ReasonCode = "driver_self_stop"
				if stop.Code != "" {
					j.ReasonCode += ":" + stop.Code
				}
			case st.LastStop != nil && st.LastStop.Code == "asked":
				// The STOP file was removed after an explicit user stop, but
				// the import has not restarted yet.
				j.Expected = true
				j.ReasonCode = "intentional_stop"
			case st.LastStop != nil:
				j.ReasonCode = "driver_self_stop"
				if st.LastStop.Code != "" {
					j.ReasonCode += ":" + st.LastStop.Code
				}
			default:
				j.ReasonCode = "driver_self_stop"
			}
			if !stop.At.IsZero() {
				j.Since = &stop.At
			} else if st.LastStop != nil && !st.LastStop.At.IsZero() {
				j.Since = &st.LastStop.At
			} else if !st.Since.IsZero() {
				j.Since = &st.Since
			}
		case st.State == "resting" || st.State == "quiet" || st.State == "retry_wait" || st.State == "paused" && !st.Until.IsZero():
			j.State = bgjobwire.StateResting
			if !st.Until.IsZero() {
				j.ResumeAt = &st.Until
			}
		case st.State == "running":
			j.State = bgjobwire.StateRunning
		case st.State == "error" || st.State == "unavailable":
			j.State = bgjobwire.StateFailed
		case st.State == "paused":
			j.State = bgjobwire.StatePaused
		case st.State == "" || st.State == "idle":
			// A freshly resumed source can still be idle. The manager counts
			// consecutive observations so a restart does not renew this grace.
			j.ReasonCode = "idle"
		}
	}
	return j
}

func (s *controls) archives(ctx context.Context) []history.ArchiveSource {
	list, err := s.host.Archives(ctx)
	if err != nil {
		s.host.Logf("history status: %v", err)
		return nil
	}
	return list
}

func historyArchive(archives []history.ArchiveSource, id string) *history.ArchiveSource {
	for i, a := range archives {
		if a.ID == id && a.History {
			return &archives[i]
		}
	}
	return nil
}

func historyBlock(src history.KBHistorySource, e assistantwire.KBHistoryAssets, sel assistantwire.KBHistoryRules, st *lineStatus, archive *history.ArchiveSource) (string, assistantwire.KBHistoryPlan) {
	state, p := listedProgress(src, e, sel, st, archive != nil)
	if state == "done" && archive.HistoryAnchors {
		if missing, err := searchOutstanding(e, p); err != nil {
			return "error", p
		} else if missing {
			return "", p
		}
	}
	return state, p
}

func listedProgress(src history.KBHistorySource, e assistantwire.KBHistoryAssets, sel assistantwire.KBHistoryRules, st *lineStatus, available bool) (string, assistantwire.KBHistoryPlan) {
	if src.SearchIndexNeeded() && !e.Indexed() {
		return "needs_search_index", nil
	}
	p, ok, err := e.LoadPlan(src.Name)
	switch {
	case err != nil:
		return "plan_unreadable", nil
	case !ok:
		return "no_plan", nil
	}
	w, _, err := p.Check()
	switch {
	case errors.Is(err, history.ErrHistoryNotApproved):
		return "not_approved", p
	case errors.Is(err, history.ErrHistorySelectionUnavailable):
		return "selection_unavailable", p
	case err != nil:
		return "plan_unreadable", nil
	}
	if w.Changed {
		return "widened", p
	}
	// Only a terminal listing needs the journal check for a missed chat.
	state := "done"
	var latest time.Time
	for _, r := range planReading(p, sel) {
		hs, ok, err := chatCheckpoint(e, src.Name, r.chat)
		if err != nil {
			return "error", p
		}
		if !ok || !covers(hs.Plan, r.need) {
			state = ""
			continue
		}
		st.Read += hs.Read
		st.Written += hs.Written
		st.Deferred += hs.Deferred
		if hs.UpdatedAt.After(latest) {
			latest = hs.UpdatedAt
		}
		switch {
		case hs.State == history.HistoryDeferred:
			if state != "" {
				state = "deferred"
			}
		case !hs.Finished():
			state = ""
		case hs.State == history.HistoryError:
			st.ErrorChats++
			if state == "done" {
				state = "error"
			}
		}
	}
	if !available {
		return "unavailable", p
	}
	st.progress = latest
	return state, p
}

func covers(plan *history.ReadPlan, need history.ReadPlan) bool {
	return plan != nil && !need.Wider(*plan)
}
