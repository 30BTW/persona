package agentdelivery

import (
	"cmp"
	"context"
	"slices"
	"sort"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/turnrecovery"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/closeout"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// LimitStillDue re-checks a usage-limit continuation immediately before sending: drops the wake
// if the CLI now resumes itself, or postpones it when the reset time moved later.
func LimitStillDue(
	e *db.SessionWork,
	c proto.Session,
	now time.Time,
	lang i18n.Lang,
	loc *time.Location,
	usageReset func(proto.Session) (time.Time, bool),
	continueAt func(time.Time, time.Time) time.Time,
	logf func(string, ...any),
) bool {
	if c.TurnErrorResumes {
		logf("work %s/%s: not continued: it goes on by itself after the usage limit", e.MachineID, textfmt.Short(e.SessionID))
		e.WakeAt, e.Work.WakeAt = nil, time.Time{}
		return false
	}
	if reset, ok := usageReset(c); ok && reset.After(now) {
		at := continueAt(reset, now)
		e.WakeAt, e.Work.WakeAt, e.Work.ResetsAt = &at, at, reset
		e.Work.Line = turnrecovery.LimitLine(lang, reset, false, now, loc)
		logf("work %s/%s: the usage limit resets at %s now: continued then", e.MachineID, textfmt.Short(e.SessionID), reset.UTC().Format(time.RFC3339))
		return false
	}
	return true
}

// CardsUp lists the manager's live work cards currently registered on the hub, keyed by ID.
func CardsUp(
	ctx context.Context,
	call func(context.Context, string, string, any, any) error,
	deviceAll, listMethod, workCardTool string,
	logf func(string, ...any),
) map[string]proto.Interaction {
	var res struct {
		Interactions []proto.Interaction `json:"interactions"`
	}
	out := map[string]proto.Interaction{}
	if err := call(ctx, deviceAll, listMethod, map[string]any{}, &res); err != nil {
		logf("work: the hub's cards: %v", err)
		return out
	}
	for _, ix := range res.Interactions {
		if ix.ToolName == workCardTool {
			out[ix.ID] = ix
		}
	}
	return out
}

// CardBack decides whether e's persisted card should be restored now, kept for a later tick, or dropped.
func CardBack(
	e db.SessionWork,
	now time.Time,
	ttl time.Duration,
	byConvReply, byModel string,
	guard func() (proto.Session, string),
	sessionGone func(string) bool,
	makeCard func(proto.Session) proto.Interaction,
) (*proto.Interaction, bool) {
	if e.Work.By == byConvReply || e.Work.By == byModel || now.After(e.TurnAt.Add(ttl)) || len(e.Work.Questions) == 0 {
		return nil, false
	}
	c, why := guard()
	if sessionGone(why) {
		return nil, false
	}
	switch why {
	case "", "looked at in herdr":
		ix := makeCard(c)
		return &ix, true
	case "task done":
		return nil, false
	case "moved on":
		if turnrecovery.WentOn(c, e.TurnAt) {
			return nil, false
		}
	}
	return nil, true
}

// SampleWorkCounts tallies visible non-assistant online sessions by state for telemetry sampling.
func SampleWorkCounts(sessions []proto.Session) map[string]any {
	counts := map[string]any{}
	for _, c := range sessions {
		if c.HiddenByDirectory() || c.Assistant || c.State == proto.StateOffline {
			continue
		}
		n, _ := counts[c.State].(int)
		counts[c.State] = n + 1
	}
	return counts
}

func cloneWorkState(w proto.WorkState) proto.WorkState {
	if w.Agent != nil {
		cp := *w.Agent
		w.Agent = &cp
	}
	if w.Link != nil {
		cp := *w.Link
		w.Link = &cp
	}
	if w.Artifacts != nil {
		w.Artifacts = slices.Clone(w.Artifacts)
	}
	if w.Closeout != nil {
		cp := *w.Closeout
		if cp.Did != nil {
			cp.Did = slices.Clone(cp.Did)
		}
		if cp.Checked != nil {
			chk := *cp.Checked
			cp.Checked = &chk
		}
		w.Closeout = &cp
	}
	if w.CI != nil {
		cp := *w.CI
		w.CI = &cp
	}
	if w.Questions != nil {
		qs := slices.Clone(w.Questions)
		for i := range qs {
			if qs[i].Options != nil {
				qs[i].Options = slices.Clone(qs[i].Options)
			}
		}
		w.Questions = qs
	}
	return w
}

func cloneSessionWork(e db.SessionWork) db.SessionWork {
	if e.WakeAt != nil {
		t := *e.WakeAt
		e.WakeAt = &t
	}
	e.Work = cloneWorkState(e.Work)
	return e
}

// PruneStaleTriageEntries withdraws cards and wakes disabled by updated triage switches.
func PruneStaleTriageEntries(
	entries map[[2]string]*db.SessionWork,
	cards map[string]proto.Interaction,
	enabled, decide bool,
	wakes func(proto.WorkState) bool,
	continues func(proto.WorkState) bool,
	closeoutAskPending string,
) []db.SessionWork {
	var stale []db.SessionWork
	for _, e := range entries {
		off := !wakes(e.Work) && (!enabled || continues(e.Work) || e.Work.On == proto.WaitExternal || e.Work.On == proto.WaitAgent ||
			e.Work.CloseoutAsk == closeoutAskPending)
		changed := false
		if e.InteractionID != "" && (!enabled || !decide) {
			delete(cards, e.InteractionID)
			e.InteractionID, e.Work.InteractionID = "", ""
			changed = true
		}
		if e.WakeAt != nil && off {
			ClearWakeOrRuntimeWait(e)
			changed = true
		}
		if changed {
			stale = append(stale, cloneSessionWork(*e))
		}
	}
	slices.SortFunc(stale, func(a, b db.SessionWork) int {
		return cmp.Or(cmp.Compare(a.MachineID, b.MachineID), cmp.Compare(a.SessionID, b.SessionID))
	})
	return stale
}

// SortedWorkCards returns live work cards sorted oldest-first, tie-breaking deterministically by ID.
func SortedWorkCards(cards map[string]proto.Interaction) []proto.Interaction {
	out := make([]proto.Interaction, 0, len(cards))
	for _, ix := range cards {
		out = append(out, ix)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// CollectWorkReportSessions filters and normalizes loaded work entries for the snapshot report.
func CollectWorkReportSessions(
	entries map[[2]string]*db.SessionWork,
	on bool,
	shown func(*proto.WorkState) bool,
	transientReported func(proto.WorkState) bool,
) []assistantwire.SessionWork {
	out := []assistantwire.SessionWork{}
	for _, e := range entries {
		if !shown(&e.Work) {
			continue
		}
		if !on && !transientReported(e.Work) {
			continue
		}
		w := cloneWorkState(e.Work)
		w.CI, w.RetiredAt, w.RetiredTurnAt, w.CloseoutAsk = nil, time.Time{}, time.Time{}, ""
		w.TurnAt = e.TurnAt
		out = append(out, assistantwire.SessionWork{MachineID: e.MachineID, SessionID: e.SessionID, Work: w})
	}
	return out
}

// FinalizeWorkReportSessions drops stale runtime-external entries and sorts deterministically.
func FinalizeWorkReportSessions(sessions []assistantwire.SessionWork, isStale func(assistantwire.SessionWork) bool) []assistantwire.SessionWork {
	if isStale != nil {
		sessions = slices.DeleteFunc(sessions, isStale)
	}
	slices.SortFunc(sessions, func(a, b assistantwire.SessionWork) int {
		return cmp.Or(cmp.Compare(a.MachineID, b.MachineID), cmp.Compare(a.SessionID, b.SessionID))
	})
	return sessions
}

// RetireDetachedRetryEntry clears a transient/external retry or legacy retry decision on k
// and marks the work entry retired under the caller's work lock.
func RetireDetachedRetryEntry(
	k [2]string,
	now time.Time,
	entries map[[2]string]*db.SessionWork,
	cards map[string]proto.Interaction,
	gone map[string]time.Time,
	triaging map[[2]string]bool,
	generation map[[2]string]uint64,
) (*db.SessionWork, string) {
	retired := db.SessionWork{MachineID: k[0], SessionID: k[1]}
	var hiddenCard string
	if current := entries[k]; current != nil {
		retired = cloneSessionWork(*current)
		switch {
		case current.Work.On == proto.WaitTransient,
			current.Work.On == proto.WaitUser && current.Retries > 0 && current.Work.ResetsAt.IsZero(),
			IsRuntimeExternalWait(current.Work) || current.Work.CI != nil:
			if _, out := cards[current.InteractionID]; !out {
				hiddenCard = current.InteractionID
			}
			delete(cards, current.InteractionID)
			delete(gone, current.InteractionID)
			retired.Work = proto.WorkState{TurnAt: current.TurnAt}
			retired.WakeAt, retired.InteractionID, retired.Retries = nil, "", 0
			retired.RateLimitRetries, retired.RateLimitLauncher, retired.OwnerContinued = 0, "", false
		case current.WakeAt != nil || current.InteractionID != "" || !current.Work.RetiredAt.IsZero():
			return nil, ""
		}
	}
	if triaging[k] {
		generation[k]++
	}
	retired.Work.RetiredAt, retired.Work.RetiredTurnAt = now, time.Time{}
	retired.UpdatedAt = now
	saved := cloneSessionWork(retired)
	entries[k] = &saved
	return &retired, hiddenCard
}

// ObserveWorkStartedEntry updates in-memory work state for a session that started working again.
// Returns ok=false when no persisted work entry needs updating.
func ObserveWorkStartedEntry(
	k [2]string,
	now time.Time,
	newTurn bool,
	sentWindow time.Duration,
	started map[[2]string]time.Time,
	viewed map[[2]string]bool,
	generation map[[2]string]uint64,
	entries map[[2]string]*db.SessionWork,
	sent map[[2]string]time.Time,
	told map[[2]string]time.Time,
	wouldMap map[[2]string]string,
	cards map[string]proto.Interaction,
	clearApproved func(),
) (saved, prev db.SessionWork, card, by, would string, managed, changed, ok bool) {
	started[k] = now
	delete(viewed, k)
	generation[k]++
	e, exists := entries[k]
	if !exists || e.Work.Phase == proto.WorkWorking && e.Work.RetiredAt.IsZero() || !e.Work.RetiredAt.IsZero() && !newTurn {
		return db.SessionWork{}, db.SessionWork{}, "", "", "", false, false, false
	}
	prev = cloneSessionWork(*e)
	e.Work.RetiredAt, e.Work.RetiredTurnAt = time.Time{}, time.Time{}
	by = "user"
	if sAt := sent[k]; !sAt.IsZero() && now.Sub(sAt) < sentWindow {
		by = "hub"
	}
	if by == "user" && clearApproved != nil {
		clearApproved()
	}
	card = e.InteractionID
	would = wouldMap[k]
	if tAt := told[k]; !tAt.IsZero() && now.Sub(tAt) < sentWindow {
		managed = true
	}
	delete(wouldMap, k)
	if card != "" {
		delete(cards, card)
	}
	changed = e.WakeAt != nil || e.Work.CI != nil || IsRuntimeExternalWait(e.Work) || card != ""
	ClearWakeOrRuntimeWait(e)
	e.InteractionID, e.Work.InteractionID = "", ""
	e.UpdatedAt = now.UTC()
	return cloneSessionWork(*e), prev, card, by, would, managed, changed, true
}

// ObserveWorkSeenEntry updates in-memory view tracking when the user inspects (machine, sid) at
// timestamp at, cancelling any pending CI watch for the current view and returning telemetry fields.
func ObserveWorkSeenEntry(
	k [2]string,
	at, now time.Time,
	seen map[[2]string]time.Time,
	started map[[2]string]time.Time,
	viewed map[[2]string]bool,
	triaging map[[2]string]bool,
	generation map[[2]string]uint64,
	entries map[[2]string]*db.SessionWork,
) (cancelled *db.SessionWork, first bool, phase, on string, turn time.Time) {
	previousSeen := seen[k]
	if at.After(previousSeen) {
		seen[k] = at
	}
	st := started[k]
	currentView := st.IsZero() || !at.Before(st)
	if currentView {
		viewed[k] = true
		if triaging[k] {
			generation[k]++
		}
	}
	e, ok := entries[k]
	if !ok || e.Work.Phase == "" {
		return nil, false, "", "", time.Time{}
	}
	first = previousSeen.Before(e.TurnAt) && !at.Before(e.TurnAt)
	phase, on, turn = string(e.Work.Phase), e.Work.On, e.TurnAt
	if currentView && e.Work.CI != nil && e.WakeAt != nil {
		CancelCIWatch(e)
		e.UpdatedAt = now.UTC()
		saved := cloneSessionWork(*e)
		cancelled = &saved
	}
	return cancelled, first, phase, on, turn
}

// ApplyRetireTodoWork retires a session's in-memory work entry, card, and triage generation for a ended todo.
func ApplyRetireTodoWork(
	k [2]string,
	settle bool,
	now time.Time,
	triaging map[[2]string]bool,
	generation map[[2]string]uint64,
	entries map[[2]string]*db.SessionWork,
	cards map[string]proto.Interaction,
) db.SessionWork {
	if triaging[k] {
		generation[k]++
	}
	e, ok := entries[k]
	if !ok {
		e = &db.SessionWork{MachineID: k[0], SessionID: k[1]}
		entries[k] = e
	}
	if e.InteractionID != "" {
		delete(cards, e.InteractionID)
	}
	RetireTodoWorkEntry(e, settle, now)
	return cloneSessionWork(*e)
}

// BindRetiredTurnEntry attaches a stopped turn timestamp to a durable retirement when its retiredAt still matches.
func BindRetiredTurnEntry(
	entries map[[2]string]*db.SessionWork,
	k [2]string,
	retiredAt, turn, now time.Time,
	settle bool,
) (db.SessionWork, bool) {
	current := entries[k]
	if current == nil || current.Work.RetiredAt.IsZero() || !current.Work.RetiredAt.Equal(retiredAt) {
		return db.SessionWork{}, false
	}
	current.Work.RetiredTurnAt = turn
	if settle {
		current.SettledTurnAt = turn
	}
	current.UpdatedAt = now.UTC()
	return cloneSessionWork(*current), true
}

// ApplyApprovalToWork applies a prior user approval for a risky wait when the turn still matches,
// returning keep=false when the stored approval should be cleared.
func ApplyApprovalToWork(w *proto.WorkState, same, covers, riskyThen bool) (keep bool) {
	if !same || !covers || len(w.Questions) > 1 {
		return false
	}
	if w.On == proto.WaitUser && riskyThen {
		w.On, w.Questions = proto.WaitExternal, nil
	}
	return true
}

// BeginTriageTurnLocked evaluates whether (machine, sid) at turn c should enter triage now,
// updating triaging/tried maps when proceeding or returning a recovered retired entry to save.
func BeginTriageTurnLocked(
	k [2]string,
	c proto.Session,
	quotaWait, transient, invalidArg, retired bool,
	entries map[[2]string]*db.SessionWork,
	triaging map[[2]string]bool,
	generation map[[2]string]uint64,
	retireRetry func(proto.Session, db.SessionWork) (db.SessionWork, bool),
	recordTried func(),
) (proceed bool, gen uint64, last db.SessionWork, had bool, recoveredRow *db.SessionWork) {
	prev, exists := entries[k]
	if c.Assistant && !quotaWait && (!exists || prev.Work.On != proto.WaitTransient) && !transient && !invalidArg {
		return false, 0, db.SessionWork{}, false, nil
	}
	if retired || triaging[k] {
		return false, 0, db.SessionWork{}, false, nil
	}
	recordTried()
	if exists && SameTurn(c.UpdatedAt, prev.TurnAt) && (prev.Work.Phase != "" || prev.Work.By != "") && prev.Work.By != "report" &&
		!turnrecovery.PrematureDoneForLateTransient(c, &prev.Work, transient) {
		if ret, rec := retireRetry(c, cloneSessionWork(*prev)); rec {
			return false, 0, db.SessionWork{}, false, &ret
		}
		return false, 0, db.SessionWork{}, false, nil
	}
	triaging[k] = true
	if exists {
		last = cloneSessionWork(*prev)
	}
	return true, generation[k], last, exists, nil
}

// ScanWorkTickEntries partitions persisted work entries into due wakes, protected-quota candidates,
// waiting-agent entries, and open cards, and advances periodic sample/prune/backfill watermarks.
func ScanWorkTickEntries(
	entries map[[2]string]*db.SessionWork,
	now time.Time,
	full bool,
	sampleAt, pruneAt, backfillAt *time.Time,
	sampleGap, backfillEvery time.Duration,
) (due, quotaDue, waits, cards [][2]string, agents map[[2]string]proto.WorkAgent, sample, prune, backfill bool) {
	agents = map[[2]string]proto.WorkAgent{}
	for k, e := range entries {
		switch {
		case !full:
			if e.WakeAt != nil && !e.WakeAt.After(now) && e.Work.CI == nil {
				if e.Work.On == proto.WaitTransient {
					due = append(due, k)
				} else if !e.Work.ResetsAt.IsZero() {
					quotaDue = append(quotaDue, k) // classify outside work.mu; ordinary workers remain untouched
				}
			}
		case e.WakeAt != nil && !e.WakeAt.After(now):
			due = append(due, k)
		case e.WakeAt != nil && e.Work.On == proto.WaitAgent && e.Work.Agent != nil:
			waits, agents[k] = append(waits, k), *e.Work.Agent
		case e.InteractionID != "":
			cards = append(cards, k)
		}
	}
	if sample = full && now.Sub(*sampleAt) >= sampleGap; sample {
		*sampleAt = now
	}
	if prune = now.Sub(*pruneAt) >= 24*time.Hour; prune {
		*pruneAt = now
	}
	if backfill = now.Sub(*backfillAt) >= backfillEvery; backfill {
		*backfillAt = now
	}
	return due, quotaDue, waits, cards, agents, sample, prune, backfill
}

// CurrentTurnSupervisorWork returns a deep copy of an active, unsettled supervisor-report
// work state for (canon, session) or (machine, session) covering the current turn.
func CurrentTurnSupervisorWork(
	entries map[[2]string]*db.SessionWork,
	started map[[2]string]time.Time,
	canon, machine, session string,
) (proto.WorkState, bool) {
	if session == "" {
		return proto.WorkState{}, false
	}
	keys := [][2]string{{canon, session}}
	if machine != canon {
		keys = append(keys, [2]string{machine, session})
	}
	for _, k := range keys {
		if e := entries[k]; e != nil && closeout.HasCurrentTurnSupervisorReport(e.Work, started[k]) {
			return closeout.CloneWorkState(e.Work), true
		}
	}
	return proto.WorkState{}, false
}

// ClearSupervisorReportWork clears an active, unsettled supervisor-report work state when
// subsequent ordinary progress supersedes it in the same turn. Returns an empty row with
// ok=false when no unsettled supervisor report exists so callers avoid touching open cards.
func ClearSupervisorReportWork(cur db.SessionWork, has bool, turnStartedAt time.Time) (db.SessionWork, bool) {
	if !has || !closeout.HasCurrentTurnSupervisorReport(cur.Work, turnStartedAt) {
		return db.SessionWork{}, false
	}
	cur.Work = proto.WorkState{}
	return cur, true
}

// SupervisorReportWorkRow builds the durable SessionWork record for an accepted supervisor report.
func SupervisorReportWorkRow(canon, session string, w proto.WorkState, now time.Time, stopped bool, sessionUpdatedAt time.Time) db.SessionWork {
	at := now.UTC()
	if at.IsZero() {
		at = time.Now().UTC()
	}
	turnAt := at
	if stopped && !sessionUpdatedAt.IsZero() {
		turnAt = sessionUpdatedAt
	}
	w.TurnAt, w.At = turnAt, at
	return db.SessionWork{MachineID: canon, SessionID: session, TurnAt: turnAt, Work: w}
}
