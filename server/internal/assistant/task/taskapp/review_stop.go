package taskapp

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/logicalrow"
	"github.com/nwverse/persona/server/internal/proto"
)

// A stopped transcript can still lack a native turn end. Only an explicit
// review may proceed on this evidence. Never synthesize a judgment or a turn end.
func stoppedForReview(c proto.Session) bool {
	if !NonRunnableStoppedChild(c) || logicalrow.HasPendingInput(&c) {
		return false
	}
	caps := c.Capabilities
	return caps == nil || !caps.Attach && !caps.PluginInput && !caps.A2AWakeOnSend &&
		(caps.Takeover == nil || !caps.Takeover.Running) && (caps.ClaudeTakeover == nil || !caps.ClaudeTakeover.Running)
}

// ReviewStops checks every active link against complete inventories before
// the write locks. A missing row or a live alias defeats the whole proof.
// The caller rechecks the returned predicate under the turn-start lock.
func ReviewStops(ctx context.Context, count int, link func(int) (string, string),
	list func(context.Context, string) ([]proto.Session, map[string]bool, bool, error),
	lookup func(string, string) (proto.Session, bool, error),
	fresh func(string) bool, epoch func(string) (uint64, time.Time), queued func(string) int,
	blocked func(proto.Session) bool,
) func() bool {
	if count == 0 {
		return nil
	}
	connections := ParkConnections{}
	lists := map[string][]proto.Session{}
	archived := map[[2]string]bool{}
	for i := range count {
		m, id := link(i)
		if m == "" || id == "" || !fresh(m) {
			return nil
		}
		if _, ok := lists[m]; !ok {
			connections.Observe(m, epoch)
			rows, _, complete, err := list(ctx, m)
			if err != nil || !complete {
				return nil
			}
			lists[m] = rows
		}
		found := false
		for _, c := range lists[m] {
			if !proto.SessionNamesID(c, id) {
				continue
			}
			if c.MachineID != "" && c.MachineID != m || !stoppedForReview(c) || blocked(c) {
				return nil
			}
			found = true
			archived[[2]string{m, id}], archived[[2]string{m, c.SessionID}] = c.Archived, c.Archived
		}
		if !found {
			return nil
		}
	}
	return func() bool {
		// The local inventory can advance before its turn-start callback.
		// Check for contrary evidence without issuing a node RPC under the lock.
		for key, wasArchived := range archived {
			c, found, err := lookup(key[0], key[1])
			c.Archived = wasArchived
			if err != nil || found && !stoppedForReview(c) || queued(key[1]) > 0 {
				return false
			}
		}
		return ctx.Err() == nil && connections.Current(fresh, epoch)
	}
}

// ReviewNoActiveAgents reports whether an explicit acceptance may proceed past
// a stale resumed_at marker when every previously linked agent has already been
// released or dismissed, leaving no active worker that could ever produce a
// completion judgment. It refuses when no agent was ever linked, any active
// link remains, a start or judgment is in flight, an unconfirmed start is
// pending, the latest resumed round was interrupted, or ctx is done.
func ReviewNoActiveAgents(
	ctx context.Context,
	totalLinks, activeLinks int,
	startInFlight, settling, unconfirmedStart, roundInterrupted bool,
) func() bool {
	if totalLinks == 0 || activeLinks > 0 || startInFlight || settling || unconfirmedStart || roundInterrupted || ctx.Err() != nil {
		return nil
	}
	return func() bool {
		return ctx.Err() == nil
	}
}

// ReviewResumedStops chooses between ReviewNoActiveAgents (when all previously
// linked agents have been released or dismissed) and ReviewStops (when active
// links remain and each must be proven offline and non-runnable).
//
// A round that refuses (RoundStop: interrupted since resumed_at, unfinished, or
// its workers could not be read) never stands on an earlier round's end, whether
// or not agents are still linked and however they stopped: it is run again, or
// the owner decides. A round whose runtime was lost before the agent wrote
// anything stays reviewable on the stop proof (#38776).
func ReviewResumedStops(
	ctx context.Context,
	totalLinks, activeLinks int,
	startInFlight, settling, unconfirmedStart bool, roundRefuses func() bool,
	link func(int) (string, string),
	list func(context.Context, string) ([]proto.Session, map[string]bool, bool, error),
	lookup func(string, string) (proto.Session, bool, error),
	fresh func(string) bool, epoch func(string) (uint64, time.Time), queued func(string) int,
	blocked func(proto.Session) bool,
) func() bool {
	var check func() bool
	if activeLinks == 0 {
		check = ReviewNoActiveAgents(ctx, totalLinks, 0, startInFlight, settling, unconfirmedStart, false)
	} else {
		check = ReviewStops(ctx, activeLinks, link, list, lookup, fresh, epoch, queued, blocked)
	}
	if check == nil || roundRefuses() { // the round's transcripts are read only when the stop proof would let it pass
		return nil
	}
	return check
}

func stoppedForNoNewWork(c proto.Session, now time.Time) bool {
	if SessionActiveWork(c) || SessionSettleVeto(c, now) || SessionPendingWorkVeto(c) ||
		logicalrow.HasPendingInput(&c) || c.AwaitsReply || c.TurnErrorResumes {
		return false
	}
	return c.Status == proto.StatusDone || c.Status == proto.StatusIdle || ProvenStoppedRow(c)
}

// ReviewResumedNoNewWork checks every active link against complete inventories and readable
// session transcripts when resumed_at still holds on a stopped task, and gates on roundRefuses
// (ResumedRoundStop). Returns a write-boundary recheck closure only when every check passes.
func ReviewResumedNoNewWork(
	ctx context.Context, count int, resumedAt time.Time, taskBlocked bool, roundRefuses func() bool,
	link func(int) (machine, sid string, linkedAt time.Time),
	list func(context.Context, string) ([]proto.Session, map[string]bool, bool, error),
	lookup func(string, string) (proto.Session, bool, error),
	fresh func(string) bool, epoch func(string) (uint64, time.Time), queued func(string) int,
	blocked, recheckBlocked func(proto.Session) bool,
	settledIn func(all []proto.Session, c proto.Session) bool, noNewWork func(proto.Session) bool,
) func() bool {
	if count == 0 || resumedAt.IsZero() || ctx.Err() != nil || taskBlocked {
		return nil
	}
	type obsRow struct {
		rev int64
		at  time.Time
	}
	connections, lists, observed, matched, now := ParkConnections{}, map[string][]proto.Session{}, map[[2]string]obsRow{}, make([]proto.Session, 0, count), time.Now()
	for i := range count {
		m, id, linkedAt := link(i)
		if m == "" || id == "" || linkedAt.After(resumedAt) || !fresh(m) || queued(id) > 0 {
			return nil
		}
		if _, ok := lists[m]; !ok {
			connections.Observe(m, epoch)
			rows, _, complete, err := list(ctx, m)
			if err != nil || !complete {
				return nil
			}
			lists[m] = rows
		}
		found := false
		for _, c := range lists[m] {
			if !proto.SessionNamesID(c, id) {
				continue
			}
			if c.MachineID != "" && c.MachineID != m || queued(c.SessionID) > 0 || !stoppedForNoNewWork(c, now) || blocked(c) {
				return nil
			}
			if c.MachineID == "" {
				c.MachineID = m
			}
			found, matched = true, append(matched, c)
			obs := obsRow{rev: c.Rev, at: c.UpdatedAt}
			observed[[2]string{m, id}], observed[[2]string{m, c.SessionID}] = obs, obs
		}
		if !found {
			return nil
		}
	}
	for _, c := range matched {
		if !settledIn(matched, c) || !noNewWork(c) {
			return nil
		}
	}
	if roundRefuses != nil && roundRefuses() {
		return nil
	}
	return func() bool {
		if ctx.Err() != nil || !connections.Current(fresh, epoch) {
			return false
		}
		now := time.Now()
		for key, obs := range observed {
			c, found, err := lookup(key[0], key[1])
			if queued(key[1]) > 0 || err != nil || found && (!stoppedForNoNewWork(c, now) || recheckBlocked != nil && recheckBlocked(c) || !ReconnectRowUnchanged(c, obs.rev, obs.at)) {
				return false
			}
		}
		return true
	}
}

// ResumedReviewError names the worker still running or awaiting judgment
// even when an offline peer is the only holder of automatic settlement.
func ResumedReviewError(id string, raw, rows []proto.Session, stop func() RoundStop, count int,
	link func(int) (machine, sid, title string, unreachable bool),
	state func(proto.Session) (settled, limited, rateLimited bool),
) error {
	detail := FormatResumedAcceptWaitForRound(count, func(i int) (string, string, string, bool, bool, bool, bool, string, proto.Session) {
		m, sid, title, away := link(i)
		if away {
			return m, sid, title, false, true, false, false, "", proto.Session{}
		}
		c, ok := FindListedMachineSession(rows, m, sid)
		if !ok {
			return m, sid, title, false, false, false, false, "", proto.Session{}
		}
		settled, limited, rate := state(c)
		override := ""
		if limited {
			override = "usage_limit"
		} else if rate {
			override = "rate_limited"
		}
		return m, sid, title, true, false, settled && override == "", SessionActiveWork(c), override, c
	}, stop)
	// A later live link can supersede the offline link, leaving just one
	// worker. Use the original status before proof promotion to idle.
	peers := FormatSettleHolders(count, func(i int) (string, string, string, bool, bool, bool, proto.Session) {
		m, sid, title, away := link(i)
		c, listed := FindListedMachineSession(raw, m, sid)
		show := listed && !away && (SessionActiveWork(c) || detail != "" && (c.Status == proto.StatusIdle || c.Status == proto.StatusDone))
		return m, sid, title, true, false, !show, c
	})
	if peers != "" {
		if detail == "" {
			detail = "work in progress on " + peers
		} else {
			detail += "; latest work on " + peers
		}
	}
	return ResumedWorkErrorWithDetail(id, detail)
}
