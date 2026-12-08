package codexq

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// ExistingCard describes a live Codex pending entry already tracked in the manager map.
type ExistingCard struct {
	ID                  string
	Ix                  proto.Interaction
	Codex               bool
	Intent              *db.CodexQuestionIntent
	Delivery            proto.AnswerDelivery
	NativeSourceUnknown bool
	NativeTerminalOnly  bool
}

// ReconcileChange records a native question whose source-unavailable or terminal-only flag changed.
type ReconcileChange struct {
	ID            string
	SourceUnknown bool
	TerminalOnly  bool
	SetTerminal   bool
}

// ReconcileOutcome carries the pure per-machine reconciliation diff between live cards and listed cards.
type ReconcileOutcome struct {
	Completed []struct {
		ID      string
		Outcome Outcome
	}
	Changed  []ReconcileChange
	Gone     []string
	Replaced map[string]bool
}

// ReconcileExisting compares existing Codex cards for machine against the node's newly listed map,
// removing already-tracked occurrences from listed and classifying settled, changed, gone, and replaced entries.
func ReconcileExisting(
	machine string,
	nativeEvidence bool,
	facts []proto.CodexQuestionFact,
	existing []ExistingCard,
	listed map[string]proto.Interaction,
	sameOccurrence func(a, b proto.Interaction) bool,
) ReconcileOutcome {
	out := ReconcileOutcome{Replaced: map[string]bool{}}
	for _, pd := range existing {
		if !pd.Codex || pd.Ix.MachineID != machine {
			continue
		}
		if nativeEvidence && pd.Ix.IsNativeCodexQuestion() {
			next, present := listed[pd.ID]
			same := present && sameOccurrence(pd.Ix, next)
			if res, complete := EvaluateResult(pd.Ix, pd.Intent, facts); complete {
				out.Completed = append(out.Completed, struct {
					ID      string
					Outcome Outcome
				}{ID: pd.ID, Outcome: res})
				if same {
					delete(listed, pd.ID)
				}
				continue
			}
			if !present || same {
				unknown := !present || next.QuestionSourceUnavailable
				if pd.NativeSourceUnknown != unknown || same && !unknown && pd.NativeTerminalOnly != next.TerminalOnly {
					out.Changed = append(out.Changed, ReconcileChange{
						ID:            pd.ID,
						SourceUnknown: unknown,
						TerminalOnly:  next.TerminalOnly,
						SetTerminal:   same && !unknown,
					})
				}
				if same {
					delete(listed, pd.ID)
				}
				continue
			}
		}
		if next, ok := listed[pd.ID]; ok && sameOccurrence(pd.Ix, next) {
			delete(listed, pd.ID)
			continue
		}
		if _, ok := listed[pd.ID]; ok {
			out.Replaced[pd.ID] = true
		} else if pd.Delivery.IsQueued() {
			continue
		}
		out.Gone = append(out.Gone, pd.ID)
	}
	return out
}

// TrackAnnounced prunes history, records gone cards, and computes which added cards stay quiet (no re-ring).
func TrackAnnounced(
	now time.Time,
	ttl, askedAgain time.Duration,
	announced, ended, answered map[string]time.Time,
	goneIDs []string,
	added []proto.Interaction,
	recs map[string]*db.InteractionRecord,
	replaced map[string]bool,
	sameOccurrence func(a, b proto.Interaction) bool,
) map[string]bool {
	quiet := map[string]bool{}
	PruneHistory(now, ttl, announced, ended, answered)
	for _, id := range goneIDs {
		ended[id] = now
	}
	for _, ix := range added {
		_, wasAnnounced := announced[ix.ID]
		endedAt, wasEnded := ended[ix.ID]
		delete(ended, ix.ID)
		if rec := recs[ix.ID]; rec != nil && sameOccurrence(rec.Interaction, ix) {
			quiet[ix.ID] = true
		}
		if wasAnnounced && !replaced[ix.ID] && !(wasEnded && now.Sub(endedAt) >= askedAgain) {
			quiet[ix.ID] = true
		}
		announced[ix.ID] = now
	}
	return quiet
}

// PublishHooks delivers side effects for added interactions after unlocking the manager map.
type PublishHooks struct {
	Record   func(proto.Interaction)
	TellApps func(proto.Interaction)
	Show     func(proto.Interaction)
	AskBack  func(proto.Interaction)
	Announce func(proto.Interaction)
}

// PublishAdded persists and publishes newly added Codex interactions according to quiet/status flags.
func PublishAdded(added []proto.Interaction, quiet map[string]bool, h PublishHooks) {
	for _, ix := range added {
		h.Record(ix)
		if ix.TerminalOnly || ix.QuestionSourceUnavailable || ix.AnswerState.IsUnconfirmed() {
			h.TellApps(ix)
		} else if quiet[ix.ID] {
			h.Show(ix)
			h.AskBack(ix)
		} else {
			h.Announce(ix)
		}
	}
}

// PersistIntent saves or clears a native question intent with timeout bounds.
type IntentStore interface {
	SaveCodexQuestionIntent(context.Context, proto.Interaction, *db.CodexQuestionIntent) error
}

// PersistIntent saves intent via store using timeout.
func PersistIntent(ctx context.Context, timeout time.Duration, store IntentStore, ix proto.Interaction, intent *db.CodexQuestionIntent) error {
	c, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return store.SaveCodexQuestionIntent(c, ix, intent)
}

// BuildListed normalizes node-reported cards into a keyed map before taking the fleet lock.
func BuildListed(
	machine string,
	items []proto.Interaction,
	isReserved func(proto.Interaction) bool,
	onReserved func(proto.Interaction),
	enrich func(proto.Interaction, bool) proto.Interaction,
) map[string]proto.Interaction {
	listed := map[string]proto.Interaction{}
	for _, ix := range items {
		ix = StripNodeOwnedFields(ix)
		input := proto.IsCommandInputCard(ix)
		if isReserved(ix) && !input {
			onReserved(ix)
			continue
		}
		ix.MachineID, ix.NodeQuestionID = machine, ""
		listed[ix.ID] = enrich(ix, input)
	}
	return listed
}

// SettleAfterUnlock runs the post-lock side effects of syncCodexInteractions in order.
type SyncFinishHooks struct {
	SettleNative func(id string, out Outcome)
	ShowChanged  func(id string)
	ClearScreen  func(id string)
	EndGone      func(id string, replaced bool)
	Publish      PublishHooks
}

// RecordMapEnd initializes nil maps and stores the ended occurrence timestamp.
func RecordMapEnd(answered, ended map[string]time.Time, ix proto.Interaction, at time.Time) (map[string]time.Time, map[string]time.Time) {
	if answered == nil {
		answered = make(map[string]time.Time)
	}
	if ended == nil {
		ended = make(map[string]time.Time)
	}
	answered[ix.ID], ended[ix.ID] = ix.CreatedAt, at
	return answered, ended
}

// RestoreIntent extracts a pending occurrence's saved intent or returns skip=true when a native occurrence already settled.
func RestoreIntent(rec *db.InteractionRecord, ix proto.Interaction, sameOccurrence func(a, b proto.Interaction) bool) (intent *db.CodexQuestionIntent, skip bool) {
	if rec == nil || !sameOccurrence(rec.Interaction, ix) {
		return nil, false
	}
	if rec.Status != "pending" && rec.Interaction.IsNativeCodexQuestion() {
		return nil, true
	}
	return rec.CodexIntent, false
}

// ShouldSkipListed reports whether ix is already tracked, already answered, or shadowed by an in-flight native intent.
func ShouldSkipListed(ix proto.Interaction, alreadyLive bool, answeredAt time.Time, hasOwned func() bool) bool {
	return alreadyLive || !ix.CreatedAt.IsZero() && answeredAt.Equal(ix.CreatedAt) || ix.IsNativeCodexQuestion() && hasOwned()
}

// GoneReason returns the durable end attribution for a dropped or replaced Codex card.
func GoneReason(replaced bool) string {
	if replaced {
		return db.EndedByCleared
	}
	return db.EndedByWithdrawn
}

// CopyResolution returns a redacted resolution pointer and updates failure-free fields for finishCodexAnswer.
func FinishState(failure string, statusFn func() string, redactFn func() proto.Resolution) (status string, kept *proto.Resolution) {
	if failure != "" {
		return "failed", nil
	}
	told := redactFn()
	return statusFn(), &told
}
