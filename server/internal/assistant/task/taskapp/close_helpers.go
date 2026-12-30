package taskapp

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// RetirementPaneMissing reports whether a guarded stop RPC failed because the pane was already gone.
func RetirementPaneMissing(err error) bool {
	var re *rpc.Error
	if !errors.As(err, &re) {
		return false
	}
	if re.Code != "" {
		return re.Code == "pane_not_found"
	}
	// Older nodes sent herdr.Error as an uncoded RPC error, starting with the engine's exact code.
	return strings.HasPrefix(re.Message, "pane_not_found: ")
}

// IsRPCRefusal reports whether err is a structured RPC refusal (including older peers without guarded stop).
func IsRPCRefusal(err error) bool {
	var re *rpc.Error
	return errors.As(err, &re)
}

// RetireOutcomeLog formats the audit line after StopIfIdle succeeds, or "" when neither stopped nor closed.
func RetireOutcomeLog(who, machine, sessionID string, stopped, closed bool) string {
	switch {
	case closed:
		return who + ": closed agent " + machine + "/" + sessionID + " and its terminal (close_ended_terminals)"
	case stopped:
		return who + ": stopped agent " + machine + "/" + sessionID + " (its terminal stays)"
	default:
		return ""
	}
}

// BriefCriteriaPreview bounds a receipt's brief criteria list and returns the omitted count.
func BriefCriteriaPreview[T any](list []T, limit int) (shown []T, more int) {
	if len(list) > limit {
		return list[:limit], len(list) - limit
	}
	return list, 0
}

// ReceiptReviewState returns the receipt review status ("checking" or "awaiting") for a supervised open task.
func ReceiptReviewState(pending bool) string {
	if pending {
		return "awaiting"
	}
	return "checking"
}

// IndexSessionsByID indexes sessions by SessionID for O(1) lookup during a retirement pass.
func IndexSessionsByID(sessions []proto.Session) map[string]proto.Session {
	out := make(map[string]proto.Session, len(sessions))
	for _, c := range sessions {
		out[c.SessionID] = c
	}
	return out
}

// TaskCloseErrorLog formats the retirement failure log line (or "" if a repeated refusal is suppressed) and reports whether err is a refusal.
func TaskCloseErrorLog(who, machine, sessionID string, err error, prevWhy string, hadPrev bool) (string, bool) {
	if IsRPCRefusal(err) {
		if hadPrev && prevWhy == err.Error() {
			return "", true
		}
		return who + ": agent " + machine + "/" + sessionID + " left open: " + err.Error(), true
	}
	return who + ": close agent " + machine + "/" + sessionID + ": " + err.Error(), false
}

// TaskRetiredArchiveSource constructs the archive provenance metadata for a retired task agent.
func TaskRetiredArchiveSource(todoID string) *proto.ArchiveSource {
	return &proto.ArchiveSource{
		Kind:   proto.ArchiveSourceTaskRetired,
		Action: proto.ArchiveActionTaskRetired,
		TodoID: proto.ArchiveTodoID(todoID),
	}
}

// SameSessionItems returns items only when both (machine, session) pairs identify the same session.
func SameSessionItems(mA, sA, mB, sB string, items []proto.Item) []proto.Item {
	if sA != "" && sA == sB && mA == mB {
		return items
	}
	return nil
}

type agentUnavailableError struct{ error }

func (e *agentUnavailableError) Unwrap() error           { return e.error }
func (e *agentUnavailableError) Text(l i18n.Lang) string { return i18n.Localize(e.error, l) }

// AgentUnavailable wraps a localized i18n error key to mark a routing refusal that no Agent can receive.
func AgentUnavailable(key string) error { return &agentUnavailableError{error: i18n.Err(key)} }

// IsAgentUnavailable reports whether err was produced by AgentUnavailable.
func IsAgentUnavailable(err error) bool {
	var unavailable *agentUnavailableError
	return errors.As(err, &unavailable)
}

type taskDecisionSendKey struct{}

// WithTaskDecisionSend stamps ctx with the decision askedAt timestamp for client_msg_id reconciliation.
func WithTaskDecisionSend(ctx context.Context, askedAt time.Time) context.Context {
	return context.WithValue(ctx, taskDecisionSendKey{}, askedAt)
}

// TaskDecisionSend extracts the decision askedAt timestamp attached by WithTaskDecisionSend.
func TaskDecisionSend(ctx context.Context) (time.Time, bool) {
	askedAt, ok := ctx.Value(taskDecisionSendKey{}).(time.Time)
	return askedAt, ok
}

// DecisionSendClientMsgID builds a deterministic client_msg_id for one decision answer delivery.
func DecisionSendClientMsgID(todoID string, askedAt time.Time, sessionID, text string) string {
	return fmt.Sprintf("task-decision:%s:%s:%s:%x", todoID, askedAt.UTC().Format(time.RFC3339Nano), sessionID, sha256.Sum256([]byte(text)))
}

// AnswerPoll is how often a closed task's answer is read again while it is awaited: often while an answer usually lands
// (usual), then less often for background work that can run up to channel.HeldMost.
func AnswerPoll(sinceDone, usual time.Duration) time.Duration {
	if sinceDone < usual {
		return 5 * time.Second
	}
	return 30 * time.Second
}

// Unsupervised recovery modes returned by ClassifyUnsupervisedRecovery.
const (
	// UnsupervisedRecoveryNone means the task needs no recovery on this sweep.
	UnsupervisedRecoveryNone = iota
	// UnsupervisedRecoveryReporting means a reporting conversation's task should watch/recover its turn
	// without attaching a supervisor ledger (preserving quiet completion).
	UnsupervisedRecoveryReporting
	// UnsupervisedRecoveryAttachSupervisor means a non-reporting task with a completed or settled agent turn
	// should attach the resolved supervisor (direction lead or main) and run watchTurn.
	UnsupervisedRecoveryAttachSupervisor
)

// ClassifyUnsupervisedRecovery decides whether an open unsupervised task should be recovered in superviseWatch
// and which supervisor to attach when applicable.
//
// Rules:
//   - Cancelled tasks, tasks without an origin, or tasks with no active linked agent are never touched.
//   - When ledgerReadable is false (a transient turn-ledger read error), no-entry recovery is skipped so an
//     already judged or settled task cannot have its ownership changed on a failed read; the next sweep retries.
//   - Reporting-conversation tasks keep no supervision ledger; they recover when a turn is unsettled on the
//     ledger OR when ledgerReadable is true, no ledger entry exists, and every active linked agent is cleanly
//     stopped (e.g. a restart missed the turn-end edge).
//   - Non-reporting tasks with a configured fallback supervisor (the task's direction when it is a current
//     leader, else main) attach that supervisor and watch their turn when:
//     (a) the turn ledger has an unjudged done turn, OR
//     (b) ledgerReadable is true, no ledger entry exists yet, and every active linked agent is cleanly stopped.
func ClassifyUnsupervisedRecovery(
	origin, directionID string,
	cancelled, reporting, directionIsLeader, directionRuntimeUnsupported bool,
	mainID string,
	activeAgentCount int,
	listedAgents []proto.Session,
	ledgerReadable, hasLedger, ledgerDone, ledgerJudged, ledgerSettled bool,
) (mode int, supervisor string) {
	if cancelled || origin == "" || activeAgentCount == 0 {
		return UnsupervisedRecoveryNone, ""
	}
	allCleanlyStopped := len(listedAgents) >= activeAgentCount && len(listedAgents) > 0
	if allCleanlyStopped {
		for _, c := range listedAgents {
			if !CleanlyStoppedAgent(c) {
				allCleanlyStopped = false
				break
			}
		}
	}
	if !ledgerReadable {
		return UnsupervisedRecoveryNone, ""
	}
	noLedgerEntry := !hasLedger
	if reporting {
		if (hasLedger && ledgerDone && !ledgerSettled) || (noLedgerEntry && allCleanlyStopped) {
			return UnsupervisedRecoveryReporting, ""
		}
		return UnsupervisedRecoveryNone, ""
	}
	if directionID != "" && directionIsLeader && !directionRuntimeUnsupported {
		supervisor = directionID
	} else {
		supervisor = mainID
	}
	if supervisor == "" {
		return UnsupervisedRecoveryNone, ""
	}
	if hasLedger && ledgerDone && !ledgerJudged {
		return UnsupervisedRecoveryAttachSupervisor, supervisor
	}
	if noLedgerEntry && allCleanlyStopped {
		return UnsupervisedRecoveryAttachSupervisor, supervisor
	}
	return UnsupervisedRecoveryNone, ""
}

// QuietNoticeTarget resolves where a quiet task's notice should be delivered: to its active reporting conversation
// (unless stopped) or to the current main conversation. Returns ok=false when no receiver is available or the
// reporting conversation was stopped.
func QuietNoticeTarget(
	origin, reportMachine string, reporting, reporterStopped bool,
	mainMachine, mainID string,
) (machine, to string, isReporting, ok bool) {
	if reporting {
		if reporterStopped {
			return "", "", false, false
		}
		return reportMachine, origin, true, true
	}
	if mainID != "" && mainMachine != "" {
		return mainMachine, mainID, false, true
	}
	return "", "", false, false
}

// ShouldSuperviseClaimedDirectionTask reports whether an open unsupervised task claimed by a promoted
// direction should receive that direction as its supervisor so finished/in-flight worker turns are watched
// and reviewed instead of stranding open. Plain checklist to-dos without active linked Agents stay
// unsupervised, and active reporting-conversation tasks keep their quiet-notice topology.
func ShouldSuperviseClaimedDirectionTask(
	hasSupervision, closed, cancelled, hasActiveAgent, reporting, runtimeUnsupported bool,
) bool {
	return !hasSupervision && !closed && !cancelled && hasActiveAgent && !reporting && !runtimeUnsupported
}

// AppendUniqueString appends s to list when s is non-empty and not already present.
func AppendUniqueString(list []string, s string) []string {
	if s == "" || slices.Contains(list, s) {
		return list
	}
	return append(list, s)
}

// DrainPendingMap clears *pending and disarms every timer in *timers, returning the drained entries.
func DrainPendingMap[V any](pending *map[string]V, timers map[string]*time.Timer, onStopped func()) map[string]V {
	if len(*pending) == 0 {
		return nil
	}
	out := *pending
	*pending = nil
	for id, timer := range timers {
		delete(timers, id)
		if timer.Stop() && onStopped != nil {
			onStopped()
		}
	}
	return out
}

// ReplaceTimer disarms any existing timer for id in *timers and arms a new one firing fn after delay.
func ReplaceTimer(timers *map[string]*time.Timer, id string, delay time.Duration, onAdd, onDone func(), fn func()) {
	if *timers == nil {
		*timers = map[string]*time.Timer{}
	}
	if prev := (*timers)[id]; prev != nil {
		delete(*timers, id)
		if prev.Stop() {
			onDone()
		}
	}
	onAdd()
	(*timers)[id] = time.AfterFunc(delay, func() {
		defer onDone()
		fn()
	})
}

// CountActiveItems returns the number of elements in items for which active returns true.
func CountActiveItems[T any](items []T, active func(T) bool) int {
	n := 0
	for _, item := range items {
		if active(item) {
			n++
		}
	}
	return n
}

// MarshalOptionalJSON marshals ptr when non-nil; returns nil otherwise.
func MarshalOptionalJSON[T any](ptr *T) json.RawMessage {
	if ptr == nil {
		return nil
	}
	raw, _ := json.Marshal(ptr)
	return raw
}

// RecoverUnsupervisedTask orchestrates superviseWatch recovery for an open unsupervised task, delegating
// classification to ClassifyUnsupervisedRecovery. When ledgerReadable is false, no-entry recovery is skipped
// without even fetching machine agent inventories.
func RecoverUnsupervisedTask(
	ctx context.Context,
	origin, directionID string,
	cancelled, reporting, directionIsLeader, directionRuntimeUnsupported bool,
	mainID string,
	activeAgentCount int,
	fetchAgents func() []proto.Session,
	ledgerReadable, hasLedger, ledgerDone, ledgerJudged, ledgerSettled bool,
	watchOnly func([]proto.Session),
	attachAndWatch func(string, []proto.Session),
) {
	if !ledgerReadable {
		return
	}
	var agents []proto.Session
	if activeAgentCount > 0 {
		agents = fetchAgents()
	}
	mode, sup := ClassifyUnsupervisedRecovery(origin, directionID, cancelled, reporting,
		directionIsLeader, directionRuntimeUnsupported, mainID, activeAgentCount, agents,
		ledgerReadable, hasLedger, ledgerDone, ledgerJudged, ledgerSettled)
	switch mode {
	case UnsupervisedRecoveryReporting:
		watchOnly(agents)
	case UnsupervisedRecoveryAttachSupervisor:
		attachAndWatch(sup, agents)
	}
}
