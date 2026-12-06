package taskapp

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/inboxfollow"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/task/links"
	wire "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// HandoffTaskRef carries the minimal task snapshot needed for deterministic single-task handoff resolution.
// Fields remain unexported so application packages do not declare exported data records.
type HandoffTaskRef struct {
	id         string
	title      string
	open       bool
	eligible   bool
	origin     string
	supervisor string
}

// NewHandoffTaskRef builds a HandoffTaskRef from raw task fields.
func NewHandoffTaskRef(id, title string, open, eligible bool, origin, supervisor string) HandoffTaskRef {
	return HandoffTaskRef{
		id:         strings.TrimSpace(id),
		title:      strings.TrimSpace(title),
		open:       open,
		eligible:   eligible,
		origin:     strings.TrimSpace(origin),
		supervisor: strings.TrimSpace(supervisor),
	}
}

// ResolveHandoffTaskID deterministically resolves the unique open non-personal/non-concern task for a handoff target.
// Shared/multi-task sessions (main, background supervisor, direction leaders, or space conversations) always return
// ("", ""). Assistant conversations matching 0 or >=2 open tasks also return ("", "") — never creating a task.
func ResolveHandoffTaskID(
	hintedTodoID string,
	isAgent bool,
	sessionID string,
	isSharedSession bool,
	lookupTask func(id string) (HandoffTaskRef, bool),
	lookupAgentTask func() (HandoffTaskRef, bool),
	allTasks []HandoffTaskRef,
) (todoID, title string) {
	if isSharedSession {
		return "", ""
	}
	if hinted := strings.TrimSpace(hintedTodoID); hinted != "" {
		if lookupTask != nil {
			if ref, ok := lookupTask(hinted); ok && ref.id != "" && ref.open && ref.eligible {
				return ref.id, ref.title
			}
		}
		return "", ""
	}
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return "", ""
	}
	if isAgent {
		if lookupAgentTask != nil {
			if ref, ok := lookupAgentTask(); ok && ref.id != "" && ref.open && ref.eligible {
				return ref.id, ref.title
			}
		}
		return "", ""
	}
	var matched HandoffTaskRef
	seen := map[string]bool{}
	for _, ref := range allTasks {
		if ref.id == "" || !ref.open || !ref.eligible || seen[ref.id] {
			continue
		}
		if ref.origin != sid && ref.supervisor != sid {
			continue
		}
		seen[ref.id] = true
		if matched.id != "" {
			return "", ""
		}
		matched = ref
	}
	return matched.id, matched.title
}

// ResolveAndPersistHandoffTask resolves the single open eligible task for a handoff target and atomically
// writes a confirmed handoff task_links row (explicit authority, overriding prior tombstones).
func ResolveAndPersistHandoffTask(
	ctx context.Context,
	store platform.Store,
	logf func(string, ...any),
	itemID, hintedTodoID string,
	isAgent bool,
	sessionID string,
	isSharedSession bool,
	lookupTask func(id string) (HandoffTaskRef, bool),
	lookupAgentTask func() (HandoffTaskRef, bool),
	allTasks []HandoffTaskRef,
	checkLiveShared func() bool,
	source, title, rawURL string,
	provider wire.ExternalProvider,
	now time.Time,
) (todoID, taskTitle string) {
	todoID, taskTitle = ResolveHandoffTaskID(hintedTodoID, isAgent, sessionID, isSharedSession, lookupTask, lookupAgentTask, allTasks)
	if todoID == "" {
		return "", ""
	}
	if checkLiveShared != nil && checkLiveShared() {
		return "", ""
	}
	applied, _, _, err := PersistGovernedInboxLink(ctx, store, todoID, itemID, source, title, rawURL, provider,
		links.SourceKindHandoff(), links.AuthorityExplicit(), links.ConfidenceNone(), now)
	if err != nil {
		if logf != nil {
			logf("inbox: persist handoff task link %s -> %s: %v", itemID, todoID, err)
		}
		return "", ""
	}
	if !applied {
		return "", ""
	}
	return todoID, taskTitle
}

// CheckHandoffSessionReason validates a resolved session against handoff target eligibility rules,
// returning a user-facing rejection message (without the fallback suffix) or "" when valid.
func CheckHandoffSessionReason(machineID, sessionID, selfSid string, found, deleted, archived, eligible bool) string {
	switch {
	case !found:
		return fmt.Sprintf("conversation %s on %s was not found on this manager: choose an eligible conversation listed in the prompt", sessionID, machineID)
	case deleted:
		return fmt.Sprintf("conversation %s on %s is deleted: choose another eligible conversation", sessionID, machineID)
	case archived:
		return fmt.Sprintf("conversation %s on %s is archived: choose an active eligible conversation", sessionID, machineID)
	case selfSid != "" && sessionID == selfSid:
		return "cannot hand off an item to its own Inbox processing conversation: choose main, a leader, or the linked task's conversation,"
	case !eligible:
		return fmt.Sprintf("conversation %s on %s is not an eligible assistant conversation on this manager: choose main, a leader, or the linked task's conversation,", sessionID, machineID)
	default:
		return ""
	}
}

// SupervisionProgressKind classifies a task supervision state into a non-terminal progress signal kind.
// High-frequency states (pending_review, rework, empty) and terminal states return ok=false.
func SupervisionProgressKind(state string) (inboxfollow.TaskProgressKind, bool) {
	switch strings.TrimSpace(state) {
	case "parked", "timed_out", "timeout_closing":
		return inboxfollow.TaskProgressKindBlocked(), true
	case "needs_user", "user_check":
		return inboxfollow.TaskProgressKindNeedsOwner(), true
	default:
		var zero inboxfollow.TaskProgressKind
		return zero, false
	}
}

// SupervisionProgressSummary picks the cleanest single-line summary for a supervision progress state.
func SupervisionProgressSummary(state, parkedReason, reviewHeadline, reviewReason, reviewNote, reviewLink string) string {
	switch strings.TrimSpace(state) {
	case "parked":
		return textfmt.FirstNonEmpty(parkedReason, reviewReason, reviewNote)
	case "needs_user":
		return textfmt.FirstNonEmpty(reviewHeadline, reviewReason, reviewNote)
	case "user_check":
		return textfmt.FirstNonEmpty(reviewNote, reviewReason, reviewLink)
	default:
		return textfmt.FirstNonEmpty(reviewReason, reviewNote)
	}
}

// SupervisionProgressEvent constructs an edge-triggered non-terminal progress event when a task enters
// a blocked/parked/timed-out or needs_user/user_check supervision state from a different progress class.
func SupervisionProgressEvent(
	taskID, title, legacyInboxItem string,
	beforeState, afterState, summary string,
	updatedAt time.Time,
) TerminalEvent {
	afterKind, afterOK := SupervisionProgressKind(afterState)
	if !afterOK {
		return TerminalEvent{}
	}
	beforeKind, beforeOK := SupervisionProgressKind(beforeState)
	if beforeOK && beforeKind == afterKind {
		return TerminalEvent{}
	}
	at := updatedAt.UTC()
	if at.IsZero() {
		at = time.Now().UTC()
	}
	key := "sup:" + strings.TrimSpace(afterState) + ":" + strconv.FormatInt(at.UnixNano(), 10)
	return NewProgressEvent(taskID, title, summary, legacyInboxItem, key, at, afterKind)
}

// RuntimeProgressEvent constructs an edge-triggered non-terminal progress event from a task runtime transition:
//   - WaitUser edge -> needs_owner
//   - Unobserved BlockedReport first appearance or reason change -> blocked
//   - Unobserved WaitExternal / WaitDependency edge -> blocked
//
// Observed PR CI / deployment waits and repeated identical reports emit nothing.
func RuntimeProgressEvent(
	taskID, title, legacyInboxItem string,
	beforeHasBlock bool, beforeBlockReason string, beforeWaitOn wire.WaitKind, beforeWaitReason string, beforeObserved bool,
	afterHasBlock bool, afterBlockReason string, afterBlockSince time.Time,
	afterWaitOn wire.WaitKind, afterWaitReason string, afterObserved bool,
	afterAt time.Time,
) TerminalEvent {
	at := afterAt.UTC()
	if at.IsZero() {
		at = time.Now().UTC()
	}
	if afterWaitOn == wire.WaitUser {
		if beforeWaitOn == wire.WaitUser {
			return TerminalEvent{}
		}
		summary := textfmt.FirstNonEmpty(strings.TrimSpace(afterWaitReason), strings.TrimSpace(afterBlockReason))
		key := "wait:user:" + runtimeStamp(at) + ":" + shortSummaryHash(summary)
		return NewProgressEvent(taskID, title, summary, legacyInboxItem, key, at, inboxfollow.TaskProgressKindNeedsOwner())
	}
	if afterHasBlock && !afterObserved {
		beforeSummary := textfmt.FirstNonEmpty(strings.TrimSpace(beforeBlockReason), strings.TrimSpace(beforeWaitReason))
		beforeNorm := textfmt.OneLine(beforeSummary)
		afterSummary := textfmt.FirstNonEmpty(strings.TrimSpace(afterBlockReason), strings.TrimSpace(afterWaitReason))
		afterNorm := textfmt.OneLine(afterSummary)
		if beforeHasBlock && !beforeObserved && beforeNorm == afterNorm {
			return TerminalEvent{}
		}
		stampAt := afterBlockSince.UTC()
		if stampAt.IsZero() {
			stampAt = at
		}
		key := "block:" + runtimeStamp(stampAt) + ":" + shortSummaryHash(afterNorm)
		return NewProgressEvent(taskID, title, afterSummary, legacyInboxItem, key, at, inboxfollow.TaskProgressKindBlocked())
	}
	if !afterObserved && (afterWaitOn == wire.WaitExternal || afterWaitOn == wire.WaitDependency) {
		beforeBlocked := !beforeObserved && (beforeHasBlock || beforeWaitOn == wire.WaitExternal || beforeWaitOn == wire.WaitDependency)
		if beforeBlocked {
			return TerminalEvent{}
		}
		summary := strings.TrimSpace(afterWaitReason)
		key := "wait:" + string(afterWaitOn) + ":" + runtimeStamp(at) + ":" + shortSummaryHash(summary)
		return NewProgressEvent(taskID, title, summary, legacyInboxItem, key, at, inboxfollow.TaskProgressKindBlocked())
	}
	return TerminalEvent{}
}

// TaskStillMatchesProgress verifies before asynchronous progress reconciliation that the live task is still
// open, eligible, and in a state matching kind (preventing stale wakes after quick recovery or closure).
func TaskStillMatchesProgress(
	kind inboxfollow.TaskProgressKind,
	open, eligible bool,
	supState string,
	hasBlock bool,
	waitOn wire.WaitKind,
	observed bool,
) bool {
	var zero inboxfollow.TaskProgressKind
	if !open || !eligible || kind == zero {
		return false
	}
	if supKind, ok := SupervisionProgressKind(supState); ok && supKind == kind {
		return true
	}
	if kind.IsNeedsOwner() {
		return waitOn == wire.WaitUser
	}
	if !observed && hasBlock && waitOn != wire.WaitUser {
		return true
	}
	return !observed && (waitOn == wire.WaitExternal || waitOn == wire.WaitDependency)
}

// KeepUndeliveredNotes removes delivered non-deferred notes in order from pending while preserving all
// deferred notes, concurrent duplicate arrivals, and queues head-trimmed under capacity.
func KeepUndeliveredNotes[T comparable](pending, delivered []T, isDeferred func(T) bool) []T {
	kept := pending[:0]
	next := 0
	for _, n := range pending {
		if isDeferred(n) {
			kept = append(kept, n)
			continue
		}
		if idx := slices.Index(delivered[next:], n); idx >= 0 {
			next += idx + 1
			continue
		}
		kept = append(kept, n)
	}
	return kept
}

func runtimeStamp(t time.Time) string {
	if t.IsZero() {
		return "0"
	}
	return strconv.FormatInt(t.UTC().UnixNano(), 10)
}

func shortSummaryHash(s string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(textfmt.OneLine(s))))
	return hex.EncodeToString(sum[:4])
}

// ValidateHandoffRouteInput checks the HTTP body invariants for POST /api/v1/inbox/{id}/handoff.
func ValidateHandoffRouteInput(hasSession bool, machineID, sessionID, kind, text string) error {
	if hasSession {
		switch {
		case strings.TrimSpace(machineID) == "" || strings.TrimSpace(sessionID) == "":
			return i18n.ErrEnglish("inbox-errors.session_ref_required")
		case kind != "agent" && kind != "conversation":
			return i18n.ErrEnglish("inbox-errors.handoff_kind")
		case strings.TrimSpace(text) != "":
			return i18n.ErrEnglish("inbox-errors.handoff_record_text")
		}
		return nil
	}
	if strings.TrimSpace(text) == "" {
		return i18n.ErrEnglish("inbox-errors.text_required")
	}
	return nil
}

// HandoffRecordChainCopy formats the chain copy for recordHandoff and reports whether kind is an Agent target.
func HandoffRecordChainCopy(lang i18n.Lang, kind, rawTitle string) (isAgent bool, text string) {
	namedKey, genericKey := "assistant-inbox_chain.handed_conversation", "assistant-inbox_chain.handed_conversation_generic"
	if kind == "agent" {
		isAgent = true
		namedKey, genericKey = "assistant-inbox_chain.handed_agent", "assistant-inbox_chain.handed_agent_generic"
	}
	if title := textfmt.Clip(textfmt.OneLine(rawTitle), 40); title != "" {
		return isAgent, i18n.T(lang, namedKey, i18n.Args{"title": title})
	}
	return isAgent, i18n.T(lang, genericKey)
}

// HandoffTargetChainText formats the chain copy for noteHandoffTarget.
func HandoffTargetChainText(lang i18n.Lang, isMain bool, rawTitle string) string {
	if isMain {
		return i18n.T(lang, "assistant-inbox_chain.handed_main")
	}
	if title := textfmt.Clip(textfmt.OneLine(rawTitle), 40); title != "" {
		return i18n.T(lang, "assistant-inbox_chain.handed_conversation", i18n.Args{"title": title})
	}
	return i18n.T(lang, "assistant-inbox_chain.handed_conversation_generic")
}

// HandoffTargetTitle selects and clips the display title for a handoff candidate conversation.
func HandoffTargetTitle(isTask bool, candTitle, sessionTitle, shownTitle string) string {
	title := strings.TrimSpace(candTitle)
	if isTask {
		title = cmp.Or(sessionTitle, shownTitle, title)
	} else {
		title = cmp.Or(title, sessionTitle, shownTitle)
	}
	return textfmt.Clip(textfmt.OneLine(title), 80)
}

// HandoffTaskSessions extracts deduplicated eligible task conversation IDs (non-agent-leader supervisor, then origin).
func HandoffTaskSessions(supervisor string, isAgentLeader bool, origin string) []string {
	var out []string
	if supervisor != "" && !isAgentLeader {
		out = append(out, supervisor)
	}
	if origin != "" && !slices.Contains(out, origin) {
		out = append(out, origin)
	}
	return out
}

// HandoffTargetGone reports whether err proves the handoff destination conversation no longer exists.
func HandoffTargetGone(err error, code string, coded bool) bool {
	if errors.Is(err, db.ErrConversationDeleted) {
		return true
	}
	return coded && (code == proto.CodeNotFound || code == "conversation_deleted")
}

// HandoffRecoverableNotTaken reports whether a failed handoff send definitely did not deliver and can safely retry.
func HandoffRecoverableNotTaken(err error, logicalNotTaken, isNoDevice, gone bool, code string, coded bool, delivered string) bool {
	if err == nil || gone {
		return false
	}
	if logicalNotTaken || errors.Is(err, rpc.ErrSuspended) || isNoDevice {
		return true
	}
	return coded && apierr.IsNodeBusyRefusal(code) && delivered != "unknown" && delivered != "yes"
}
