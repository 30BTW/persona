package taskapp

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todo/state/stateadapt"
	"github.com/nwverse/persona/server/internal/db"
)

// ErrOwnerCancelRecovery reports that a direct App/HTTP owner-cancellation recovery request
// failed fail-closed verification of its explicit owner_cancel_decision_id or source bindings.
var ErrOwnerCancelRecovery = fmt.Errorf("%w: owner_cancel_decision_id requires a current owner cancellation decision on this received investigation follow-up", db.ErrTodoStateConflict)

// ErrOwnerCancelIntent reports that an owner_cancel_intent decision issuance request
// failed fail-closed target, version, idempotency, or source validation.
var ErrOwnerCancelIntent = fmt.Errorf("%w: owner_cancel_intent applies to an eligible received investigation follow-up", db.ErrTodoStateConflict)

type directCancelAsk struct {
	Conclusion   bool      `json:"conclusion"`
	Outcome      string    `json:"outcome"`
	AskedAt      time.Time `json:"asked_at"`
	AcceptedAt   time.Time `json:"accepted_at"`
	ByDefault    bool      `json:"by_default"`
	ByAssistant  bool      `json:"by_assistant"`
	BySupervisor bool      `json:"by_supervisor"`
	Superseded   bool      `json:"superseded"`
	Reason       string    `json:"reason"`
	Recommend    string    `json:"recommend"`
	Chosen       string    `json:"chosen"`
	Response     string    `json:"response"`
	TextDelivery string    `json:"text_delivery"`
	AgentReply   *struct {
		Handled bool `json:"handled"`
	} `json:"agent_reply"`
	Answer *struct {
		DecisionAskedAt time.Time `json:"decision_asked_at"`
		Choice          string    `json:"choice"`
		Response        string    `json:"response"`
		SourceMessage   string    `json:"source_message"`
	} `json:"answer_receipt"`
}

type directCancelReviewTail struct {
	Verdict   string `json:"verdict"`
	WaitingOn string `json:"waiting_on"`
}

type directCancelSourceDoc struct {
	Version   uint64 `json:"version"`
	Confirmed uint64 `json:"confirmed"`
	Items     []struct {
		ID             string    `json:"id"`
		Summary        string    `json:"summary"`
		Next           string    `json:"next"`
		Source         string    `json:"source"`
		ReportedAt     time.Time `json:"reported_at"`
		BindingVersion uint64    `json:"binding_version"`
		Disposition    struct {
			FollowUp  string   `json:"follow_up_todo_id"`
			FollowUps []string `json:"follow_up_todo_ids"`
		} `json:"disposition"`
		OwnerAbandonments   map[string]db.TodoDecisionRow `json:"owner_abandoned_follow_ups"`
		DeletedAbandonments map[string]string             `json:"deleted_abandoned_follow_ups"`
	} `json:"items"`
}

type ownerCancelScopeEntry struct {
	ParentID       string   `json:"parent_id"`
	ReportVersion  uint64   `json:"report_version"`
	Confirmed      uint64   `json:"confirmed"`
	FindingID      string   `json:"finding_id"`
	BindingVersion uint64   `json:"binding_version"`
	ReportedAtUS   int64    `json:"reported_at_us"`
	Summary        string   `json:"summary"`
	Next           string   `json:"next"`
	Source         string   `json:"source"`
	FollowUps      []string `json:"follow_ups"`
}

// ownerCancelTargetStateError evaluates whether cur's lifecycle permits issuing or applying
// owner cancellation using the same legacy completion adapter as todo/statestore and
// db.lockTodoStateEdit (authored completion such as review/auto/reported takes precedence
// over a leftover start_error).
func ownerCancelTargetStateError(cur db.TodoRow) error {
	if cur.Kind == db.KindConcern {
		if cur.DoneAt == nil {
			return db.ErrConcernUnreported
		}
		return db.ErrTodoStateConflict
	}
	completion := stateadapt.LegacyCompletion(cur.DoneAt != nil, cur.DoneBy, false, cur.StartError)
	activity := stateadapt.LegacyActivity(false, "", cur.ID, "", "", "")
	snap, err := stateadapt.Restore(stateadapt.Record{}, completion, activity)
	if err != nil {
		return db.ErrTodoStateConflict
	}
	switch stateadapt.Store(snap).Lifecycle {
	case "open", "someday":
		return nil
	case "cancelled":
		if cur.DoneBy == db.DoneByCancelled {
			return nil
		}
		return db.ErrTodoStateConflict
	default:
		return db.ErrTodoStateConflict
	}
}

func hasLegacyOwnerPriorityPark(childSup *db.TodoSupervisionRow) bool {
	if childSup == nil || len(childSup.Reviews) == 0 {
		return false
	}
	var reviews []directCancelReviewTail
	if err := json.Unmarshal(childSup.Reviews, &reviews); err != nil || len(reviews) == 0 {
		return false
	}
	last := reviews[len(reviews)-1]
	return last.Verdict == "parked" && last.WaitingOn == "owner_priority"
}

func parseCardAskInstant(value, prefix, layout string) (time.Time, bool) {
	raw, ok := strings.CutPrefix(value, prefix)
	if !ok || raw == "" {
		return time.Time{}, false
	}
	ts, err := time.Parse(layout, raw)
	if err != nil {
		return time.Time{}, false
	}
	return ts, true
}

func ownerCancelIntentKeyHash(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

// OwnerCancelIntentSourceMessage formats the server-minted SourceMessage binding an
// owner_cancel_intent decision ID to its authorized investigation scope hash and optional
// client idempotency key digest.
func OwnerCancelIntentSourceMessage(id, scopeHash, idempotencyKey string) string {
	msg := OwnerCancelIntentPrefix + id + ownerCancelIntentScopeMarker + scopeHash
	if idempotencyKey != "" {
		msg += ownerCancelIntentKeyMarker + ownerCancelIntentKeyHash(idempotencyKey)
	}
	return msg
}

// OwnerCancelIntentScopeHash computes the canonical SHA-256 hex digest of every source parent
// report version and bound finding (including binding_version, reported_at, finding content,
// and bound follow-up IDs) currently referencing childID.
func OwnerCancelIntentScopeHash(childID string, sources []db.TodoSupervisionRow) (string, error) {
	childID = strings.TrimSpace(childID)
	if childID == "" || len(sources) == 0 {
		return "", ErrOwnerCancelIntent
	}
	sorted := slices.Clone(sources)
	slices.SortFunc(sorted, func(a, b db.TodoSupervisionRow) int {
		return strings.Compare(a.TodoID, b.TodoID)
	})
	var entries []ownerCancelScopeEntry
	for i, src := range sorted {
		if src.TodoID == "" || src.TodoID == childID || len(src.InvestigationFindings) == 0 {
			return "", db.ErrTodoSupervisionChanged
		}
		if i > 0 && sorted[i-1].TodoID == src.TodoID {
			return "", db.ErrTodoSupervisionChanged
		}
		var doc directCancelSourceDoc
		if err := json.Unmarshal(src.InvestigationFindings, &doc); err != nil {
			return "", db.ErrTodoSupervisionChanged
		}
		matched := 0
		for _, item := range doc.Items {
			if item.Disposition.FollowUp != childID && !slices.Contains(item.Disposition.FollowUps, childID) {
				continue
			}
			matched++
			var followUps []string
			if len(item.Disposition.FollowUps) > 0 {
				followUps = slices.Clone(item.Disposition.FollowUps)
				slices.Sort(followUps)
			} else if item.Disposition.FollowUp != "" {
				followUps = []string{item.Disposition.FollowUp}
			}
			entries = append(entries, ownerCancelScopeEntry{
				ParentID:       src.TodoID,
				ReportVersion:  doc.Version,
				Confirmed:      doc.Confirmed,
				FindingID:      item.ID,
				BindingVersion: item.BindingVersion,
				ReportedAtUS:   item.ReportedAt.UTC().Truncate(time.Microsecond).UnixMicro(),
				Summary:        item.Summary,
				Next:           item.Next,
				Source:         item.Source,
				FollowUps:      followUps,
			})
		}
		if matched == 0 {
			return "", db.ErrTodoSupervisionChanged
		}
	}
	slices.SortFunc(entries, func(a, b ownerCancelScopeEntry) int {
		if c := cmp.Compare(a.ParentID, b.ParentID); c != 0 {
			return c
		}
		if c := cmp.Compare(a.FindingID, b.FindingID); c != 0 {
			return c
		}
		if c := cmp.Compare(a.BindingVersion, b.BindingVersion); c != 0 {
			return c
		}
		if c := cmp.Compare(a.ReportedAtUS, b.ReportedAtUS); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Summary, b.Summary); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Next, b.Next); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Source, b.Source); c != 0 {
			return c
		}
		return slices.Compare(a.FollowUps, b.FollowUps)
	})
	raw, err := json.Marshal(entries)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// OwnerCancelIntentMatchesScope reports whether active owner_cancel_intent decision d was
// minted for childID's exact current set of bound source findings and binding versions.
func OwnerCancelIntentMatchesScope(d db.TodoDecisionRow, childID string, sources []db.TodoSupervisionRow) bool {
	if d.SupersededBy != "" {
		return false
	}
	wantScope, _, ok := parseOwnerCancelIntentRecord(d)
	if !ok {
		return false
	}
	curScope, err := OwnerCancelIntentScopeHash(childID, sources)
	if err != nil {
		return false
	}
	return wantScope == curScope
}

// VerifyOwnerCancelIntentScope enforces fail-closed provenance and scope checks for any
// decision claiming the reserved owner-cancel-intent namespace. Decisions outside that
// namespace return nil.
func VerifyOwnerCancelIntentScope(d db.TodoDecisionRow, childID string, sources []db.TodoSupervisionRow) error {
	if !HasOwnerCancelIntentPrefix(d) {
		return nil
	}
	if !OwnerCancelIntentDecision(d) {
		return fmt.Errorf("%w: owner_cancel_decision_id uses an invalid or legacy owner_cancel_intent record; issue a fresh owner cancellation decision", ErrOwnerCancelRecovery)
	}
	if !OwnerCancelIntentMatchesScope(d, childID, sources) {
		return fmt.Errorf("%w: the follow-up's bound investigation findings changed after owner_cancel_intent was issued; issue a fresh owner cancellation decision", ErrOwnerCancelRecovery)
	}
	return nil
}

// OwnerCancelAskMatches reports whether an in-memory acceptance ask matches a manual owner decision.
func OwnerCancelAskMatches(conclusion bool, outcome string, askedAt, acceptedAt time.Time, byDefault, byAssistant, bySupervisor, superseded bool, chosen, response, textDelivery, recommend, reason string, stale bool, d db.TodoDecisionRow) bool {
	if chosen == "" && response == "" && textDelivery == "" {
		chosen = recommend
	}
	return conclusion && outcome == "decide" && !acceptedAt.IsZero() && !byDefault && !byAssistant && !bySupervisor && !superseded &&
		chosen == d.Choice && reason == d.Question && !d.CreatedAt.Before(askedAt.Truncate(time.Microsecond)) && !stale
}

func activeTodoDecisions(curID string, decisions []db.TodoDecisionRow) ([]db.TodoDecisionRow, map[string]bool) {
	superseded := map[string]bool{}
	for _, d := range decisions {
		if d.TodoID != curID {
			continue
		}
		if d.SupersededBy != "" {
			superseded[d.ID] = true
		}
		if d.SupersedesID != "" {
			superseded[d.SupersedesID] = true
		}
	}
	active := make([]db.TodoDecisionRow, 0, len(decisions))
	for _, d := range decisions {
		if d.TodoID == curID && !superseded[d.ID] {
			active = append(active, d)
		}
	}
	return active, superseded
}

// PlanOwnerCancelIntent validates target follow-up state, source finding bindings, existing
// abandonment snapshots, idempotency_key reuse, and explicit supersedes_id replacement for a
// full-device owner_cancel_intent request.
// It snapshots the follow-up's current source/finding scope into SourceMessage and returns
// either the server-minted decision row (insert=true) or the existing matching active row
// (insert=false) on idempotent replay.
func PlanOwnerCancelIntent(
	cur db.TodoRow,
	decisions []db.TodoDecisionRow,
	sources []db.TodoSupervisionRow,
	newID, question, choice, reason, supersedesID, idempotencyKey string,
	now time.Time,
) (db.TodoDecisionRow, bool, error) {
	newID = strings.TrimSpace(newID)
	supersedesID = strings.TrimSpace(supersedesID)
	idempotencyKey = strings.TrimSpace(idempotencyKey)
	if newID == "" {
		return db.TodoDecisionRow{}, false, ErrOwnerCancelIntent
	}
	if err := ownerCancelTargetStateError(cur); err != nil {
		return db.TodoDecisionRow{}, false, err
	}
	if len(sources) == 0 {
		return db.TodoDecisionRow{}, false, fmt.Errorf("%w: not a received investigation follow-up", ErrOwnerCancelIntent)
	}
	scopeHash, err := OwnerCancelIntentScopeHash(cur.ID, sources)
	if err != nil {
		return db.TodoDecisionRow{}, false, err
	}
	question = strings.TrimSpace(question)
	if question == "" {
		question = DefaultOwnerCancelIntentQuestion
	}
	choice = strings.TrimSpace(choice)
	if choice == "" {
		choice = DefaultOwnerCancelIntentChoice
	}
	reason = strings.TrimSpace(reason)
	keyHash := ""
	if idempotencyKey != "" {
		keyHash = ownerCancelIntentKeyHash(idempotencyKey)
	}

	activeDecisions, superseded := activeTodoDecisions(cur.ID, decisions)
	minValidAt := cur.CreatedAt.UTC().Truncate(time.Microsecond)
	if cur.ReopenedAt != nil {
		if reopened := cur.ReopenedAt.UTC().Truncate(time.Microsecond); reopened.After(minValidAt) {
			minValidAt = reopened
		}
	}
	var recorded db.TodoDecisionRow
	hasRecorded := false
	boundItemCount := 0
	recordedItemCount := 0
	archivedID := ""
	for _, src := range sources {
		if src.TodoID == "" || src.TodoID == cur.ID || len(src.InvestigationFindings) == 0 {
			return db.TodoDecisionRow{}, false, db.ErrTodoSupervisionChanged
		}
		var doc directCancelSourceDoc
		if err := json.Unmarshal(src.InvestigationFindings, &doc); err != nil {
			return db.TodoDecisionRow{}, false, db.ErrTodoSupervisionChanged
		}
		matchedItems := 0
		for _, item := range doc.Items {
			if item.Disposition.FollowUp != cur.ID && !slices.Contains(item.Disposition.FollowUps, cur.ID) {
				continue
			}
			matchedItems++
			boundItemCount++
			if rep := item.ReportedAt.UTC().Truncate(time.Microsecond); rep.After(minValidAt) {
				minValidAt = rep
			}
			if delID := item.DeletedAbandonments[cur.ID]; delID != "" {
				if archivedID != "" && archivedID != delID {
					return db.TodoDecisionRow{}, false, fmt.Errorf("%w: conflicting archived owner cancellations across sources", ErrOwnerCancelRecovery)
				}
				archivedID = delID
			}
			if cur.DoneAt != nil && cur.DoneBy == db.DoneByCancelled {
				if existing := item.OwnerAbandonments[cur.ID]; existing.ID != "" {
					if !OwnerAbandonedDecisionActive(existing, activeDecisions, item.ReportedAt, cur.ReopenedAt) {
						return db.TodoDecisionRow{}, false, fmt.Errorf("%w: the recorded owner cancellation no longer matches this follow-up", ErrOwnerCancelRecovery)
					}
					if hasRecorded && recorded.ID != existing.ID {
						return db.TodoDecisionRow{}, false, fmt.Errorf("%w: conflicting recorded owner cancellations across sources", ErrOwnerCancelRecovery)
					}
					recorded = existing
					recorded.CreatedAt = recorded.CreatedAt.UTC()
					hasRecorded = true
					recordedItemCount++
				}
			}
		}
		if matchedItems == 0 {
			return db.TodoDecisionRow{}, false, db.ErrTodoSupervisionChanged
		}
	}
	if hasRecorded && archivedID != "" && recorded.ID != archivedID {
		return db.TodoDecisionRow{}, false, fmt.Errorf("%w: the archived owner cancellation no longer matches this follow-up", ErrOwnerCancelRecovery)
	}

	latestID := LatestOwnerDecisionID(activeDecisions)
	allSourcesRecorded := cur.DoneAt != nil && cur.DoneBy == db.DoneByCancelled && hasRecorded && recordedItemCount == boundItemCount

	// Reject stale or conflicting replays of an idempotency_key across both active and superseded rows.
	if keyHash != "" {
		for _, d := range decisions {
			if d.TodoID != cur.ID {
				continue
			}
			dScope, dKey, ok := parseOwnerCancelIntentRecord(d)
			if !ok || dKey != keyHash {
				continue
			}
			d.CreatedAt = d.CreatedAt.UTC()
			if superseded[d.ID] {
				return db.TodoDecisionRow{}, false, fmt.Errorf("%w: idempotency_key was already used by a superseded owner_cancel_intent", ErrOwnerCancelIntent)
			}
			if dScope != scopeHash {
				return db.TodoDecisionRow{}, false, fmt.Errorf("%w: idempotency_key was bound to a different investigation scope", ErrOwnerCancelIntent)
			}
			if d.CreatedAt.Truncate(time.Microsecond).Before(minValidAt) {
				return db.TodoDecisionRow{}, false, fmt.Errorf("%w: idempotency_key predates the current task cycle", ErrOwnerCancelIntent)
			}
			if d.Question != question || d.Choice != choice || d.Reason != reason {
				return db.TodoDecisionRow{}, false, fmt.Errorf("%w: idempotency_key conflicts with existing owner_cancel_intent", ErrOwnerCancelIntent)
			}
			if supersedesID != "" && d.SupersedesID != supersedesID {
				return db.TodoDecisionRow{}, false, fmt.Errorf("%w: idempotency_key conflicts with supersedes_id", ErrOwnerCancelIntent)
			}
			if allSourcesRecorded && recorded.ID == d.ID {
				return recorded, false, nil
			}
			if !hasRecorded && latestID == d.ID {
				if archivedID != "" && archivedID != d.ID {
					return db.TodoDecisionRow{}, false, fmt.Errorf("%w: the archived owner cancellation no longer matches this follow-up", ErrOwnerCancelRecovery)
				}
				return d, false, nil
			}
			return db.TodoDecisionRow{}, false, fmt.Errorf("%w: idempotency_key is no longer the active owner_cancel_intent", ErrOwnerCancelIntent)
		}
	}

	if cur.DoneAt != nil && cur.DoneBy == db.DoneByCancelled && hasRecorded {
		recScope, recKey, recIsIntent := parseOwnerCancelIntentRecord(recorded)
		if recIsIntent &&
			allSourcesRecorded &&
			recScope == scopeHash &&
			!recorded.CreatedAt.Truncate(time.Microsecond).Before(minValidAt) &&
			recorded.Question == question &&
			recorded.Choice == choice &&
			recorded.Reason == reason &&
			((keyHash == "" && recKey == "") || (keyHash != "" && keyHash == recKey)) &&
			(supersedesID == "" || supersedesID == recorded.SupersedesID) {
			return recorded, false, nil
		}
		return db.TodoDecisionRow{}, false, fmt.Errorf("%w: this cancelled follow-up already has a recorded owner cancellation", ErrOwnerCancelRecovery)
	}

	resolvedSupersedes := ""
	matchedActiveIntent := false
	if latestID != "" {
		for _, d := range activeDecisions {
			if d.ID != latestID {
				continue
			}
			d.CreatedAt = d.CreatedAt.UTC()
			dScope, dKey, isIntent := parseOwnerCancelIntentRecord(d)
			if !isIntent || d.CreatedAt.Truncate(time.Microsecond).Before(minValidAt) {
				break
			}
			matchedActiveIntent = true
			if dScope == scopeHash {
				if d.Question == question && d.Choice == choice && d.Reason == reason &&
					((keyHash == "" && dKey == "") || (keyHash != "" && keyHash == dKey)) &&
					(supersedesID == "" || supersedesID == d.SupersedesID) {
					if archivedID != "" && archivedID != d.ID {
						return db.TodoDecisionRow{}, false, fmt.Errorf("%w: the archived owner cancellation no longer matches this follow-up", ErrOwnerCancelRecovery)
					}
					return d, false, nil
				}
				if supersedesID == d.ID {
					resolvedSupersedes = d.ID
					break
				}
				return db.TodoDecisionRow{}, false, fmt.Errorf("%w: an active owner_cancel_intent already exists; pass its id in supersedes_id to replace it", ErrOwnerCancelIntent)
			}
			// Scope changed since d was minted; a fresh confirmation supersedes the scope-stale intent.
			if supersedesID != "" && supersedesID != d.ID {
				return db.TodoDecisionRow{}, false, fmt.Errorf("%w: supersedes_id does not match the active owner_cancel_intent", ErrOwnerCancelIntent)
			}
			resolvedSupersedes = d.ID
			break
		}
	}
	if !matchedActiveIntent && supersedesID != "" {
		return db.TodoDecisionRow{}, false, fmt.Errorf("%w: supersedes_id must name the current active owner_cancel_intent", ErrOwnerCancelIntent)
	}
	if archivedID != "" {
		return db.TodoDecisionRow{}, false, fmt.Errorf("%w: the archived owner cancellation no longer matches this follow-up", ErrOwnerCancelRecovery)
	}

	at := now.UTC().Truncate(time.Microsecond)
	if !minValidAt.IsZero() && at.Before(minValidAt) {
		at = minValidAt
	}
	if updated := cur.UpdatedAt.UTC().Truncate(time.Microsecond); !updated.IsZero() && !at.After(updated) {
		at = updated.Add(time.Microsecond)
	}
	for _, d := range decisions {
		dAt := d.CreatedAt.UTC().Truncate(time.Microsecond)
		if !at.After(dAt) {
			at = dAt.Add(time.Microsecond)
		}
	}
	return db.TodoDecisionRow{
		ID:            newID,
		TodoID:        cur.ID,
		Question:      question,
		Choice:        choice,
		Reason:        reason,
		Source:        db.DecisionManual,
		SourceMessage: OwnerCancelIntentSourceMessage(newID, scopeHash, idempotencyKey),
		SupersedesID:  resolvedSupersedes,
		CreatedAt:     at,
	}, true, nil
}

// VerifyDirectOwnerCancelRecovery validates an explicit owner_cancel_decision_id for direct
// App/HTTP cancel, done-as-cancel, or delete recovery of a received investigation follow-up.
// It is pure and strictly fail-closed:
//   - never infers consent from titles, notes, updated_at, agent messages, or plain manual entries;
//   - accepts either a live, non-superseded, scope-verified server-minted owner_cancel_intent
//     decision or a live, non-superseded owner DecisionCard matching the current ask round on the
//     same follow-up after creation, reopen, and every finding's reported_at;
//   - requires the decision to be the latest active owner decision while unconsumed (or partially
//     audited), while preserving an already-recorded active abandonment credential on a cancelled
//     follow-up across ordinary non-superseding decisions;
//   - verifies all source parents and preserves existing matching abandonment snapshots fail-closed.
func VerifyDirectOwnerCancelRecovery(
	cur db.TodoRow,
	childSup *db.TodoSupervisionRow,
	decisions []db.TodoDecisionRow,
	askRaw json.RawMessage,
	sources []db.TodoSupervisionRow,
	decisionID, askPrefix, timeLayout string,
) (db.TodoDecisionRow, map[string][]int, error) {
	decisionID = strings.TrimSpace(decisionID)
	if decisionID == "" {
		return db.TodoDecisionRow{}, nil, ErrOwnerCancelRecovery
	}
	if err := ownerCancelTargetStateError(cur); err != nil {
		return db.TodoDecisionRow{}, nil, err
	}
	if len(sources) == 0 {
		return db.TodoDecisionRow{}, nil, fmt.Errorf("%w: not a received investigation follow-up", ErrOwnerCancelRecovery)
	}
	activeDecisions, _ := activeTodoDecisions(cur.ID, decisions)
	var matched db.TodoDecisionRow
	found := false
	for _, d := range activeDecisions {
		d.CreatedAt = d.CreatedAt.UTC()
		if d.ID != decisionID || d.TodoID != cur.ID {
			continue
		}
		if d.SupersededBy != "" || strings.TrimSpace(d.Choice) == "" {
			return db.TodoDecisionRow{}, nil, ErrOwnerCancelRecovery
		}
		if d.CreatedAt.Before(cur.CreatedAt.Truncate(time.Microsecond)) ||
			cur.ReopenedAt != nil && d.CreatedAt.Before(cur.ReopenedAt.Truncate(time.Microsecond)) {
			return db.TodoDecisionRow{}, nil, ErrOwnerCancelRecovery
		}
		if HasOwnerCancelIntentPrefix(d) {
			if err := VerifyOwnerCancelIntentScope(d, cur.ID, sources); err != nil {
				return db.TodoDecisionRow{}, nil, err
			}
			matched = d
			found = true
			break
		}
		if d.Source != db.DecisionCard {
			return db.TodoDecisionRow{}, nil, ErrOwnerCancelRecovery
		}
		if err := verifyDirectOwnerCancelCard(cur, childSup, d, askRaw, askPrefix, timeLayout); err != nil {
			return db.TodoDecisionRow{}, nil, err
		}
		matched = d
		found = true
		break
	}
	if !found {
		return db.TodoDecisionRow{}, nil, ErrOwnerCancelRecovery
	}
	items := make(map[string][]int, len(sources))
	allRecorded := cur.DoneAt != nil && cur.DoneBy == db.DoneByCancelled
	for _, src := range sources {
		if src.TodoID == "" || src.TodoID == cur.ID || len(src.InvestigationFindings) == 0 {
			return db.TodoDecisionRow{}, nil, db.ErrTodoSupervisionChanged
		}
		var doc directCancelSourceDoc
		if err := json.Unmarshal(src.InvestigationFindings, &doc); err != nil {
			return db.TodoDecisionRow{}, nil, db.ErrTodoSupervisionChanged
		}
		var indexes []int
		for i, item := range doc.Items {
			if item.Disposition.FollowUp != cur.ID && !slices.Contains(item.Disposition.FollowUps, cur.ID) {
				continue
			}
			if matched.CreatedAt.Before(item.ReportedAt.Truncate(time.Microsecond)) {
				return db.TodoDecisionRow{}, nil, fmt.Errorf("%w: the owner decision predates the received finding", ErrOwnerCancelRecovery)
			}
			if cur.DoneAt != nil && cur.DoneBy == db.DoneByCancelled {
				if existing := item.OwnerAbandonments[cur.ID]; existing.ID != "" {
					if existing.ID != matched.ID || !OwnerAbandonedDecisionActive(existing, activeDecisions, item.ReportedAt, cur.ReopenedAt) {
						return db.TodoDecisionRow{}, nil, fmt.Errorf("%w: the recorded owner cancellation no longer matches this follow-up", ErrOwnerCancelRecovery)
					}
				} else {
					allRecorded = false
				}
			} else {
				allRecorded = false
			}
			if delID := item.DeletedAbandonments[cur.ID]; delID != "" && delID != matched.ID {
				return db.TodoDecisionRow{}, nil, fmt.Errorf("%w: the archived owner cancellation no longer matches this follow-up", ErrOwnerCancelRecovery)
			}
			indexes = append(indexes, i)
		}
		if len(indexes) == 0 {
			return db.TodoDecisionRow{}, nil, db.ErrTodoSupervisionChanged
		}
		items[src.TodoID] = indexes
	}
	if !allRecorded && LatestOwnerDecisionID(activeDecisions) != matched.ID {
		return db.TodoDecisionRow{}, nil, ErrOwnerCancelRecovery
	}
	return matched, items, nil
}

func verifyDirectOwnerCancelCard(
	cur db.TodoRow,
	childSup *db.TodoSupervisionRow,
	d db.TodoDecisionRow,
	askRaw json.RawMessage,
	askPrefix, timeLayout string,
) error {
	if len(askRaw) == 0 {
		return ErrOwnerCancelRecovery
	}
	var ask directCancelAsk
	if err := json.Unmarshal(askRaw, &ask); err != nil {
		return ErrOwnerCancelRecovery
	}
	if !ask.Conclusion || ask.Outcome != "decide" || ask.AskedAt.IsZero() || ask.AcceptedAt.IsZero() ||
		ask.ByDefault || ask.ByAssistant || ask.BySupervisor || ask.Superseded ||
		ask.Response != "" || (ask.AgentReply != nil && ask.AgentReply.Handled) || hasLegacyOwnerPriorityPark(childSup) {
		return ErrOwnerCancelRecovery
	}
	if cur.ReopenedAt != nil && ask.AskedAt.Before(*cur.ReopenedAt) {
		return ErrOwnerCancelRecovery
	}
	chosen := ask.Chosen
	if chosen == "" && ask.Response == "" && ask.TextDelivery == "" {
		chosen = ask.Recommend
	}
	if strings.TrimSpace(chosen) == "" {
		return ErrOwnerCancelRecovery
	}
	if ask.Answer != nil {
		if ask.Answer.Response != "" {
			return ErrOwnerCancelRecovery
		}
		if !ask.Answer.DecisionAskedAt.IsZero() && !ask.Answer.DecisionAskedAt.Equal(ask.AskedAt) {
			return ErrOwnerCancelRecovery
		}
		if ask.Answer.Choice != "" && ask.Answer.Choice != chosen {
			return ErrOwnerCancelRecovery
		}
	}
	if !OwnerCancellationCard(d, askPrefix, timeLayout) {
		return ErrOwnerCancelRecovery
	}
	askRound, askOK := parseCardAskInstant(d.AskID, askPrefix, timeLayout)
	msgRound, msgOK := parseCardAskInstant(d.SourceMessage, askPrefix, timeLayout)
	if !askOK || !msgOK || !askRound.Equal(msgRound) || !askRound.Equal(ask.AskedAt) {
		return ErrOwnerCancelRecovery
	}
	if ask.Answer != nil && ask.Answer.SourceMessage != "" {
		ansRound, ansOK := parseCardAskInstant(ask.Answer.SourceMessage, askPrefix, timeLayout)
		if !ansOK || !ansRound.Equal(ask.AskedAt) {
			return ErrOwnerCancelRecovery
		}
	}
	if d.Choice != chosen || d.Question != ask.Reason {
		return ErrOwnerCancelRecovery
	}
	if d.CreatedAt.Before(ask.AskedAt.Truncate(time.Microsecond)) {
		return ErrOwnerCancelRecovery
	}
	return nil
}
