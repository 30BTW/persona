package supervisequeue

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/assistant/usagelimit"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Relay failure classes returned by ClassifyRelayFailure.
const (
	FailureInDoubt = iota
	FailureNotNow
	FailureBusy
	FailureSetup
	FailureGone
	FailureLocal
	FailureRefused
	FailureOriginUnavailable
)

// CodedCarrier is the root package's bus-wrapped coded error; the root
// implements RelayCode so code extraction can live in this leaf package.
type CodedCarrier interface{ RelayCode() string }

// ErrorCode returns err's node/hub code: a bus-wrapped coded error, else an
// rpc.Error; coded is false for a manager-local error with neither.
func ErrorCode(err error) (string, bool) {
	var ce CodedCarrier
	if errors.As(err, &ce) {
		return ce.RelayCode(), true
	}
	var re *rpc.Error
	if errors.As(err, &re) {
		return re.Code, true
	}
	return "", false
}

// IsConversationBusy reports whether err is the conversation-busy refusal that
// holds the whole conversation's queue rather than rotating around the gap.
func IsConversationBusy(err error) bool {
	code, _ := ErrorCode(err)
	return code == assistantwire.CodeConversationBusy
}

// IsSteerTimeout reports whether err is the unsettled-interrupt refusal.
func IsSteerTimeout(err error) bool {
	code, _ := ErrorCode(err)
	return code == CodeSteerTimeout
}

// Relay queue ranks returned by RelayRankIn / RelayRankInWith (lower goes first).
const (
	RankAnswer = iota
	RankDecision
	RankUrgentP0 // urgent p0 conversation_send (preempts normal traffic and ordinary supervision)
	RankUrgent   // urgent conversation_send (preempts normal traffic and ordinary supervision)
	RankReport
	RankHandover
	RankOther
)

func isExplicitInDoubtCode(code string) bool {
	return code == assistantwire.CodeAssistantInDoubt ||
		code == assistantwire.CodeChannelSendInDoubt ||
		code == "delivery_unknown"
}

// ReplyInDoubt reports whether a failed send may have landed without a clear answer.
func ReplyInDoubt(err error) bool {
	var re *rpc.Error
	if errors.As(err, &re) && isExplicitInDoubtCode(re.Code) {
		return true
	}
	if callerror.Delivered(err) == "none" {
		return false
	}
	return errors.Is(err, rpc.ErrDropped) || errors.Is(err, context.DeadlineExceeded) ||
		(re != nil && callerror.Delivered(err) == "unknown")
}

// RelayInDoubt reports whether a failed relay send may have landed in its destination conversation.
func RelayInDoubt(err error) bool {
	if errors.Is(err, rpc.ErrNotSent) || errors.Is(err, rpc.ErrNotWritten) {
		return false
	}
	var re *rpc.Error
	return ReplyInDoubt(err) || errors.Is(err, rpc.ErrClosed) ||
		errors.As(err, &re) && callerror.Delivered(err) == "yes" && (retryableStartup(re.Code) || OriginUnavailable(err))
}

// OrdinaryAnswerRows rejects aliases and protected rows on either side of a lookup.
func OrdinaryAnswerRows(to string, listed, current proto.Session, assistant func(proto.Session) bool) bool {
	for _, row := range []proto.Session{listed, current} {
		if row.SessionID != to || row.Assistant || assistant(row) || row.LogicalPlaceholder || row.Origin != "" || row.IsDeleted() || row.Archived {
			return false
		}
	}
	return true
}

// An ordinary Agent can terminate an answer attempt without accepting it.
// Keep the original diagnostic code, but distinguish this local queue decision
// from an assistant refusal or a transport error that still needs a lookup.
type agentAnswerRefusal struct{ code string }

func (e agentAnswerRefusal) Error() string     { return e.code }
func (e agentAnswerRefusal) RelayCode() string { return e.code }

var (
	AnswerExpired     = agentAnswerRefusal{CodeExpired}
	AnswerStopped     = agentAnswerRefusal{proto.CodeAgentStopped}
	AnswerUnconfirmed = agentAnswerRefusal{assistantwire.CodeChannelSendInDoubt}
)

const (
	MoveAnswer = iota
	KeepApproval
	NotifyOwner
	NotifyApprovalUnconfirmed
)

// IsApprovalAnswer also protects restored records that carry only the marker or continuation.
func IsApprovalAnswer[R, C any](msg *db.RelayMessage[R, C], prefix string) bool {
	return strings.HasPrefix(msg.From, prefix) || msg.ApprovalResultMarker != "" || msg.Continuation || msg.ContinuationDigest != ""
}

// AnswerFallback keeps approval results and retry authority in their original conversation.
func AnswerFallback[R, C any](msg *db.RelayMessage[R, C], err error, runtimeRefused bool, approvalPrefix string) int {
	if IsApprovalAnswer(msg, approvalPrefix) {
		if err == AnswerUnconfirmed {
			return NotifyApprovalUnconfirmed
		}
		if runtimeRefused || err == AnswerStopped || err == AnswerExpired {
			return NotifyOwner
		}
		return KeepApproval
	}
	if err == AnswerUnconfirmed ||
		(err == AnswerStopped || err == AnswerExpired) && (!msg.DoubtedAt.IsZero() || !msg.TriedAt.IsZero()) {
		msg.Text = prompts.RenderUnconfirmedAnswer(msg.Text)
	}
	return MoveAnswer
}

// Keep the node receipt for delivery checks and scope the wait to session.send_once.
type agentAnswerWait struct{ error }

func (e agentAnswerWait) Unwrap() error { return e.error }

// EndRefusal retains the distinction between an expired terminal wait and
// other refusals for which a session-bound approval must stay queued.
func EndRefusal(code string, err error) error {
	if _, waiting := err.(agentAnswerWait); waiting && code == CodeExpired {
		return AnswerExpired
	}
	return &rpc.Error{Code: code, Message: err.Error()}
}

// RelaySendError scopes ordinary refusals to session.send_once. A retry follows the
// transcript checks. The hub cannot dispatch an uncertain identity again.
func RelaySendError(err error, ordinary, retry bool) error {
	if !ordinary {
		return WithWriterRefusal(err)
	}
	code, _ := ErrorCode(err)
	switch {
	case code == "input_draft" || code == "dialog_open":
		// Older nodes report just the pre-write code.
		if delivered := callerror.Delivered(err); delivered == "none" || delivered == "" && !RelayInDoubt(err) {
			return agentAnswerWait{err}
		}
	case code == proto.CodeAgentStopped && !RelayInDoubt(err):
		return AnswerStopped
	case code == assistantwire.CodeChannelSendInDoubt && retry:
		return AnswerUnconfirmed
	}
	return WithWriterRefusal(err)
}

// CardSessionMissing reports err deterministically proves a routed card's reviewer session is gone
// (session_not_found, a deleted conversation): cardpolicy.CardSessionMissing for a failed relay send, which first
// excludes a send in doubt (it may have landed).
func CardSessionMissing(err error) bool {
	if err == nil || RelayInDoubt(err) {
		return false
	}
	code, coded := ErrorCode(err)
	return cardpolicy.CardSessionMissing(code, coded, err.Error())
}

var relayAuthRequiredRe = lazyre.New(`(?i)\bauth(?:entication)?[ _-]required\b`)

// TerminalInputRefusal identifies a receipt that cannot accept this message again.
func TerminalInputRefusal(err error, code string) bool {
	if code == "message_identity_reused" || code == "input_dismissed" || errors.Is(err, db.ErrMessageIdentityReused) {
		return true
	}
	// Older managers may forward only the original store error, possibly wrapped.
	return (code == "" || code == "internal") && strings.HasSuffix(err.Error(), db.ErrMessageIdentityReused.Error())
}

// OriginUnavailable recognizes a pre-write refusal. A legacy node sent only
// the literal message. Never classify a quoted error or override delivery evidence.
func OriginUnavailable(err error) bool {
	var busErr CodedCarrier
	if err == nil || errors.As(err, &busErr) {
		return false
	}
	var re *rpc.Error
	if !errors.As(err, &re) {
		return err.Error() == assistantwire.OriginUnavailableMessage
	}
	switch re.Code {
	case assistantwire.CodeAssistantStartFailed:
		var data struct {
			Reason string `json:"reason"`
		}
		return json.Unmarshal(re.Data, &data) == nil && data.Reason == assistantwire.ReasonOriginUnavailable
	case "", "internal":
		return re.Message == assistantwire.OriginUnavailableMessage
	}
	return false
}

// ClassifyRelayFailure classifies a non-nil relay send error into one of the Failure* classes.
func ClassifyRelayFailure(err error, code string, coded bool, switchingReason, machineOfflineCode, nodeClosedCode string) int {
	if RelayInDoubt(err) {
		return FailureInDoubt
	}
	if OriginUnavailable(err) {
		return FailureOriginUnavailable
	}
	if TerminalInputRefusal(err, code) {
		return FailureRefused
	}
	if _, waiting := err.(agentAnswerWait); waiting || retryableStartup(code) {
		return FailureNotNow
	}
	if strings.Contains(err.Error(), "is gone") {
		return FailureGone
	}
	if errors.Is(err, apierr.ErrOffline) || errors.Is(err, rpc.ErrNotSent) || errors.Is(err, rpc.ErrNotWritten) {
		return FailureNotNow
	}
	var re *rpc.Error
	if errors.As(err, &re) && re.Code == assistantwire.CodeConversationBusy {
		var status struct {
			Reason string `json:"reason"`
		}
		if json.Unmarshal(re.Data, &status) == nil && status.Reason == switchingReason {
			return FailureNotNow
		}
	}
	switch {
	case !coded:
		return FailureLocal
	case code == "not_found":
		return FailureGone
	case proto.IsAgySignInRefusal(code) || (code == "" && relayAuthRequiredRe.MatchString(err.Error())):
		return FailureSetup
	case code == "" || code == "internal":
		if UnavailableSetupCode(err) != "" {
			return FailureSetup
		}
		return FailureNotNow
	case code == machineOfflineCode || code == devicewire.CodeNodeReconnecting || code == nodeClosedCode:
		return FailureNotNow
	case slices.Contains(RelayBusyCodes, code):
		return FailureBusy
	case slices.Contains(RelayWaitCodes, code):
		return FailureNotNow
	case slices.Contains(RelaySetupCodes, code) || ToolSetupCode(code), code == assistantwire.CodeBadRequest && refusalReason(err) == codeSwitchRequired:
		return FailureSetup
	}
	return FailureRefused
}

// refusalReason is the reason in err's data.
func refusalReason(err error) string {
	var data struct {
		Reason string `json:"reason"`
	}
	if re, ok := errors.AsType[*rpc.Error](err); ok {
		_ = json.Unmarshal(re.Data, &data)
	}
	return data.Reason
}

// SendNotTaken reports whether a failed relay send provably did not reach its conversation.
func SendNotTaken(err error, failure int, code, machineOfflineCode string) bool {
	unwritten := errors.Is(err, rpc.ErrNotSent) || errors.Is(err, rpc.ErrNotWritten)
	if failure == FailureInDoubt {
		return unwritten
	}
	switch callerror.Delivered(err) {
	case "none":
		return true
	case "unknown", "yes":
		return false
	}
	switch failure {
	case FailureSetup, FailureGone, FailureOriginUnavailable:
		return true
	case FailureNotNow:
		return unwritten || errors.Is(err, apierr.ErrOffline) || code == machineOfflineCode || code == devicewire.CodeNodeReconnecting
	case FailureLocal:
		return unwritten || !errors.Is(err, context.Canceled)
	}
	return false
}

// RefusedBodyKey returns the i18n key for a permanent relay refusal notification body.
func RefusedBodyKey(tool, superviseTool, code string, runtimeRefusal bool) string {
	switch {
	case code == CodeExpired:
		return "assistant-conversations.relay_expired"
	case code == proto.CodeAgyChannelRequired:
		return "assistant-conversations.relay_sign_in_changed"
	case code == proto.CodeOrchestratorOverrideUnsupported:
		return "rpc-errors.orchestrator_override_unsupported"
	case code == assistantwire.CodeSupervisionAccount:
		return "rpc-errors.assistant_supervision_account"
	case tool == superviseTool && runtimeRefusal:
		return "assistant-conversations.supervision_delivery_failed"
	case tool == superviseTool:
		return "assistant-conversations.supervision_delivery_refused"
	case runtimeRefusal:
		return "rpc-errors.assistant_supervision_runtime"
	}
	return "assistant-conversations.notice_delivery_refused"
}

// RelayMsgIDText derives the deterministic once_id for a relay delivery.
func RelayMsgIDText(to, from, tool, state string, at time.Time, text string) string {
	h := sha256.New()
	for _, part := range []string{to, from, tool, state, at.UTC().Format(time.RFC3339Nano), text} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	return "relay-" + hex.EncodeToString(h.Sum(nil)[:12])
}

// QueuedReceiptCompletesSupervision requires an explicit handoff to a replayable queue.
// Older nodes and process-local holds must still prove delivery in the transcript.
func QueuedReceiptCompletesSupervision(isSupervise, queued, durable, inDoubt bool) bool {
	return isSupervise && queued && durable && !inDoubt
}

// CheckTranscript checks once immediately. Only an ordinary successful send gets
// short follow-up checks while its transcript catches up.
func CheckTranscript(ctx context.Context, delays []time.Duration, check func() (bool, error)) (bool, error) {
	landed, err := check()
	for _, wait := range delays {
		if landed || err != nil {
			break
		}
		if wait > 0 {
			select {
			case <-ctx.Done():
				return false, ctx.Err()
			case <-time.After(wait):
			}
		}
		landed, err = check()
	}
	return landed, err
}

// TranscriptCutoffSince returns the earliest non-zero attempt timestamp so refreshing TriedAt on retry
// never narrows the transcript scan window past an earlier in-doubt try.
func TranscriptCutoffSince(triedAt, doubtedAt time.Time) time.Time {
	switch {
	case !doubtedAt.IsZero() && (triedAt.IsZero() || doubtedAt.Before(triedAt)):
		return doubtedAt
	default:
		return triedAt
	}
}

// PrepareRetryAttempt advances triedAt to now while preserving the earliest try in doubtedAt.
// It reports whether this call is a retry of a prior attempt.
func PrepareRetryAttempt(triedAt, doubtedAt *time.Time, now time.Time) bool {
	isRetry := !triedAt.IsZero()
	if isRetry && doubtedAt.IsZero() {
		*doubtedAt = *triedAt
	}
	*triedAt = now
	return isRetry
}

// AdvanceRelayLook advances a relay's poll schedule after an unconfirmed transcript check.
// When an accepted DeliveryQueued wait exceeds maxWait, it clears DeliveryQueued and returns released=true.
func AdvanceRelayLook(
	deliveryQueued *bool,
	looks *int,
	lookAfter *time.Time,
	triedAt, doubtedAt, queuedAt, at, now time.Time,
	lookGap, maxWait time.Duration,
	lookLimit int,
) (wait time.Duration, releasedElapsed time.Duration, released bool) {
	if *deliveryQueued {
		since := DeliveryQueuedSince(triedAt, doubtedAt, queuedAt, at)
		elapsed := DeliveryQueuedElapsed(since, now, maxWait)
		if !DeliveryQueuedExpired(since, now, maxWait) {
			wait = DeliveryQueuedGap(elapsed, lookGap, maxWait)
			*lookAfter = now.Add(wait)
			return wait, 0, false
		}
		*deliveryQueued = false
		released = true
		releasedElapsed = elapsed
	}
	*looks = min(*looks+1, lookLimit)
	*lookAfter = now.Add(lookGap)
	return lookGap, releasedElapsed, released
}

// DeliveryQueuedSince returns the earliest relevant timestamp for a queued delivery wait.
func DeliveryQueuedSince(triedAt, doubtedAt, queuedAt, at time.Time) time.Time {
	switch {
	case !triedAt.IsZero():
		return triedAt
	case !doubtedAt.IsZero():
		return doubtedAt
	case !queuedAt.IsZero():
		return queuedAt
	default:
		return at
	}
}

// DeliveryQueuedElapsed returns how long a queued delivery has waited since since.
func DeliveryQueuedElapsed(since, now time.Time, maxWait time.Duration) time.Duration {
	if since.IsZero() {
		return max(maxWait, 0)
	}
	if elapsed := now.Sub(since); elapsed > 0 {
		return elapsed
	}
	return 0
}

// DeliveryQueuedExpired reports whether a queued delivery wait exceeded maxWait.
func DeliveryQueuedExpired(since, now time.Time, maxWait time.Duration) bool {
	if maxWait <= 0 {
		return true
	}
	return since.IsZero() || now.Sub(since) >= maxWait
}

// DeliveryQueuedGap returns the bounded poll gap for a downstream queued delivery.
func DeliveryQueuedGap(elapsed, lookGap, maxWait time.Duration) time.Duration {
	gap := lookGap
	switch {
	case elapsed >= 5*time.Minute:
		gap = max(lookGap, time.Minute)
	case elapsed >= time.Minute:
		gap = max(lookGap, 30*time.Second)
	}
	if maxWait > 0 {
		if remaining := maxWait - elapsed; remaining > 0 && remaining < gap {
			gap = max(remaining, lookGap)
		}
	}
	return gap
}

// HoldForSessionAt keeps supervision out of a stalled context or a conversation stopped on an
// active usage limit, and avoids continuing a request the runtime may still be holding.
func HoldForSessionAt(row *proto.Session, supervision, continuation bool, now time.Time) bool {
	if supervision && row != nil {
		if row.TurnErrorCode == proto.TurnErrorContextStalled {
			return true
		}
		if row.Status != proto.StatusWorking && row.TurnErrorKind == proto.TurnErrorUsageLimit && row.TurnError != "" {
			if reset, ok := usagelimit.Reset(*row); ok {
				return now.Before(reset.Add(usagelimit.ResumeGrace))
			}
			return true
		}
	}
	return continuation && row != nil && row.Status == proto.StatusBlocked
}

// HoldForSession keeps supervision out of a stalled context or an active usage limit and avoids
// continuing a request the runtime may still be holding. Recheck on the next session update.
func HoldForSession(row *proto.Session, supervision, continuation bool) bool {
	return HoldForSessionAt(row, supervision, continuation, time.Now())
}

// HoldForSessionInto calls HoldForSessionAt and records any known usage-limit recovery delay in held[id].
// UsageLimitUnknownRecheck bounds how long held supervision waits before re-checking a session stopped on
// TurnErrorUsageLimit whose reset timestamp is absent or unparseable.
const UsageLimitUnknownRecheck = 5 * time.Minute

// HoldForSessionInto applies HoldForSessionAt and records the earliest retry wait in held when bounded by a usage
// limit reset (or UsageLimitUnknownRecheck when the reset timestamp is absent/unparseable).
func HoldForSessionInto(held map[string]time.Duration, id string, row *proto.Session, supervision, continuation bool, now time.Time) bool {
	if !HoldForSessionAt(row, supervision, continuation, now) {
		return false
	}
	if supervision && row != nil && row.TurnErrorKind == proto.TurnErrorUsageLimit {
		wait := UsageLimitUnknownRecheck
		if reset, ok := usagelimit.Reset(*row); ok {
			wait = reset.Add(usagelimit.ResumeGrace).Sub(now)
		}
		if wait > 0 {
			if prev := held[id]; prev == 0 || wait < prev {
				held[id] = wait
			}
		}
	}
	return true
}

// DecisionWaiting reports whether a queued relay waits on a decision.
func DecisionWaiting(tool, state, askAnswerTool, superviseTool, noticeTool string, urgent, standalonePermission bool) bool {
	switch tool {
	case askAnswerTool:
		return true
	case superviseTool:
		return urgent
	case noticeTool:
		return state == "needs" || state == "interrupted" || state == "failed"
	}
	return standalonePermission
}

// RelayRankIn computes the queue rank of a relay message for a lead or non-lead conversation.
func RelayRankIn(tool, askAnswerTool, noticeTool, handover string, decisionWaiting, lead bool) int {
	return RelayRankInWith(tool, askAnswerTool, noticeTool, handover, decisionWaiting, lead, "", false)
}

// RelayRankInWith computes the queue rank of a relay message. Explicit urgent/p0
// conversation_send messages use their priority ranks only when urgentRelay is enabled.
func RelayRankInWith(tool, askAnswerTool, noticeTool, handover string, decisionWaiting, lead bool, priority string, urgentRelay bool) int {
	switch {
	case tool == askAnswerTool:
		return RankAnswer
	case decisionWaiting:
		return RankDecision
	case urgentRelay && relaypriority.QueueTier(tool, priority) == 0:
		return RankUrgentP0
	case urgentRelay && relaypriority.QueueTier(tool, priority) == 1:
		return RankUrgent
	case tool == noticeTool:
		return RankReport
	case lead && handover != "":
		return RankHandover
	}
	return RankOther
}

// DecisionSince returns when a decision-waiting message began waiting.
func DecisionSince(decisionAt, queuedAt, at time.Time) time.Time {
	switch {
	case !decisionAt.IsZero():
		return decisionAt
	case !queuedAt.IsZero():
		return queuedAt
	}
	return at
}

// QueuedSince returns when a message entered the relay queue.
func QueuedSince(queuedAt, at time.Time) time.Time {
	if !queuedAt.IsZero() {
		return queuedAt
	}
	return at
}

// RunHold computes how long a scheduled run still waits while the owner is present.
func RunHold(spoke time.Time, hasSpoke bool, due, now time.Time, presentFor, decisionMax time.Duration) time.Duration {
	if !hasSpoke {
		return 0
	}
	until := spoke.Add(presentFor)
	if latest := due.Add(decisionMax); latest.Before(until) {
		until = latest
	}
	return max(until.Sub(now), 0)
}

// RelayHold computes the turn-gate / rate hold duration for a queued relay.
// expiredTurn is true when an active owner turn gate exceeded its safety cap and should be deleted.
func RelayHold(
	due, now time.Time,
	owner, turnActive, turnWorking, agyUnknown, failedStartWake, isExtEvent, hasSpoke bool,
	turnAt, spoke time.Time,
	turnStartWait, turnMax, presentFor time.Duration,
	decisionWaiting bool,
	decisionSince time.Time,
	decisionMax time.Duration,
	isSupervise bool,
	queuedSince time.Time,
	supervisionMax time.Duration,
) (wait time.Duration, expiredTurn bool) {
	return RelayHoldWith(
		due, now, owner, turnActive, turnWorking, agyUnknown, failedStartWake, isExtEvent, hasSpoke,
		turnAt, spoke, turnStartWait, turnMax, presentFor,
		decisionWaiting, decisionSince, decisionMax,
		isSupervise, queuedSince, supervisionMax, false, false,
	)
}

// RelayHoldWith computes the turn-gate / rate hold for a queued relay. All relay sources
// are eligible after the turn without waiting for owner silence. Existing urgent owner-turn
// protection remains in relaypriority; presence parameters remain for caller compatibility.
func RelayHoldWith(
	due, now time.Time,
	owner, turnActive, turnWorking, agyUnknown, failedStartWake, isExtEvent, hasSpoke bool,
	turnAt, spoke time.Time,
	turnStartWait, turnMax, presentFor time.Duration,
	decisionWaiting bool,
	decisionSince time.Time,
	decisionMax time.Duration,
	isSupervise bool,
	queuedSince time.Time,
	supervisionMax time.Duration,
	urgentSkips, hasOwnerQuote bool,
) (wait time.Duration, expiredTurn bool) {
	if w := due.Sub(now); !due.IsZero() && w > 0 {
		return w, false
	}
	if owner {
		return 0, false
	}
	if turnActive {
		limit := turnAt.Add(turnStartWait)
		if turnWorking {
			limit = turnAt.Add(turnMax)
		}
		if w := limit.Sub(now); w > 0 {
			if agyUnknown && failedStartWake {
				return 0, false
			}
			if urgentSkips && relaypriority.CanPreemptOwnerTurn(hasOwnerQuote) {
				return 0, false
			}
			return w, false
		}
		return 0, true
	}
	return 0, false
}

// RenderRelayQueueTimeout renders the one-shot localized queue-wait timeout reminder for a queued conversation_send.
func RenderRelayQueueTimeout(
	lang i18n.Lang, promptLang string, loc *time.Location,
	to, name, excerpt string, queuedAt time.Time, waited time.Duration,
	running, starting, ownerTurn, rateLimit, offline bool, pos, total int, attemptWait string,
) string {
	reason := relaypriority.DescribeRelayWait(lang, running, starting, ownerTurn, rateLimit, offline, pos, total)
	if attemptWait != "" {
		reason = i18n.T(lang, attemptWait)
	}
	return prompts.RenderRelayQueueTimeout(prompts.RelayQueueTimeout{
		Language: promptLang, To: to, ToTitle: name,
		At: queuedAt.In(loc).Format("15:04"), Waited: relaypriority.FormatWait(waited, lang),
		Reason: reason, Excerpt: excerpt,
	})
}

// Origin refusals share the local retry limit and never consume a permanent failure.
const relayRetryLimit = 30 * time.Minute

// RelayRetryDelay is how long a message waits after an error that came after a wait of previous. finals is how many errors in
// a row no retry mends, this one, when permanent, among them; mended: this one ends such a row. Local errors never use up
// those tries or retire a recoverable message.
func RelayRetryDelay(finals int, permanent, mended bool, failure int, gap, previous time.Duration) time.Duration {
	if permanent {
		return SetupDelay(gap, math.MaxInt64, finals)
	}
	if (failure != FailureLocal && failure != FailureOriginUnavailable) || gap <= 0 {
		return 0
	}
	if mended {
		previous = 0
	}
	return max(gap, 2*min(previous, relayRetryLimit/2))
}

// CountRelayTurns counts direction reversals between forward and backward sends after since, including a new forward send at now.
func CountRelayTurns(forward, backward []time.Time, since, now time.Time) int {
	type sent struct {
		at   time.Time
		back bool
	}
	all := make([]sent, 0, len(forward)+len(backward)+1)
	for _, t := range forward {
		if t.After(since) {
			all = append(all, sent{t, false})
		}
	}
	for _, t := range backward {
		if t.After(since) {
			all = append(all, sent{t, true})
		}
	}
	slices.SortStableFunc(all, func(x, y sent) int { return x.at.Compare(y.at) })
	all = append(all, sent{now, false})
	turns := 0
	for i := 1; i < len(all); i++ {
		if all[i].back != all[i-1].back {
			turns++
		}
	}
	return turns
}

// RelayMessageSource derives the proto.MessageSource label for a queued or direct relay message. ownerQuoted marks
// the relays that carry the owner's own words: only a conversation_send / conversation_new whose quote the hub
// verified against a message in the sending conversation, so it is read only where that source is built. Every other
// source quoted nobody and leaves that flag false. An owner card answer is a notice with owner-visible provenance.
func RelayMessageSource(
	tool, from, fromTitle, state, approvalResultFrom, approvalMarker string,
	superviseTool, noticeTool, askAnswerTool, extensionEventTool, externalQuietTool string,
	noticeTools []string,
	standalonePermission, ownerAnswer, injectedNil, ownerQuoted bool,
) *proto.MessageSource {
	if standalonePermission {
		return &proto.MessageSource{Kind: proto.SourceSupervision}
	}
	switch tool {
	case "conversation_send", "conversation_new":
		return &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: from, Title: fromTitle, OwnerQuoted: ownerQuoted}
	case superviseTool:
		return &proto.MessageSource{Kind: proto.SourceSupervision}
	case noticeTool:
		return &proto.MessageSource{Kind: proto.SourceNotice, Title: cmp.Or(strings.TrimSpace(fromTitle), "Persona")}
	case askAnswerTool:
		if ownerAnswer {
			return &proto.MessageSource{Kind: proto.SourceNotice, Title: "Persona", OwnerSubscribed: true}
		}
		if approvalMarker == "" && !strings.HasPrefix(from, approvalResultFrom) && injectedNil {
			return &proto.MessageSource{Kind: proto.SourceNotice, Title: "Persona"}
		}
	case extensionEventTool:
		return &proto.MessageSource{Kind: proto.SourceExtension, Title: fromTitle}
	case assistantwire.DaemonAlertTool:
		return &proto.MessageSource{Kind: proto.SourceExtension, Title: cmp.Or(strings.TrimSpace(fromTitle), "local-daemon"), Origin: proto.MessageOriginAlert}
	case externalQuietTool:
		if state == "extension" || strings.HasPrefix(from, "external:ext:") {
			return &proto.MessageSource{Kind: proto.SourceExtension, Title: fromTitle}
		}
		return &proto.MessageSource{Kind: proto.SourceNotice, Title: fromTitle}
	default:
		if slices.Contains(noticeTools, tool) {
			return &proto.MessageSource{Kind: proto.SourceNotice, Title: "Persona"}
		}
	}
	return nil
}

// LegacyTodoIDs extracts task IDs from FindAllStringSubmatch output on a pre-signals legacy supervision message.
func LegacyTodoIDs(matches [][]string) []string {
	if len(matches) == 0 {
		return nil
	}
	ids := make([]string, 0, len(matches))
	for _, m := range matches {
		if len(m) > 1 && m[1] != "" {
			ids = append(ids, m[1])
		}
	}
	return ids
}

// PruneSentWindow removes expired timestamps from sent older than keep relative to now.
func PruneSentWindow(sent map[[2]string][]time.Time, now time.Time, keep time.Duration) {
	for k, ts := range sent {
		kept := ts[:0]
		for _, t := range ts {
			if now.Sub(t) < keep {
				kept = append(kept, t)
			}
		}
		if len(kept) == 0 {
			delete(sent, k)
		} else {
			sent[k] = kept
		}
	}
}

// CollectSentWindow gathers sends by from within window for the pair (from, to) and all non-exempt targets.
func CollectSentWindow(sent map[[2]string][]time.Time, from, to string, now time.Time, window time.Duration, fromMain bool, leaders []string) (pairTs, fromTs []time.Time) {
	for k, ts := range sent {
		if k[0] != from {
			continue
		}
		for _, t := range ts {
			if now.Sub(t) >= window {
				continue
			}
			if !fromMain || !slices.Contains(leaders, k[1]) {
				fromTs = append(fromTs, t)
			}
			if k[1] == to {
				pairTs = append(pairTs, t)
			}
		}
	}
	return pairTs, fromTs
}

// RelayRateDue returns when the rate window has room again (zero if immediately eligible) along with the limiting count, limit, and description.
func RelayRateDue(pairTs, fromTs []time.Time, window time.Duration, pairMax, fromMax int, exemptFrom bool) (due time.Time, count, limit int, what string) {
	over := func(ts []time.Time, lim int) time.Time {
		if lim <= 0 || len(ts) < lim {
			return time.Time{}
		}
		sorted := slices.Clone(ts)
		slices.SortFunc(sorted, time.Time.Compare)
		return sorted[len(sorted)-lim].Add(window)
	}
	due, count, limit, what = over(pairTs, pairMax), len(pairTs), pairMax, "messages to that conversation"
	if !exemptFrom {
		if d := over(fromTs, fromMax); d.After(due) {
			due, count, limit, what = d, len(fromTs), fromMax, "messages to other conversations"
		}
	}
	return due, count, limit, what
}

// RenderWorkerSupervise keeps task leader diagnostics within the legacy field limits.
// Spend any remaining inline space on report text after reserving delivery evidence and instructions.
func RenderWorkerSupervise(entries []prompts.SuperviseEntry, maxBytes int) string {
	bounded := legacyEvidencePreviews(entries)
	text := prompts.RenderWorkerSupervise(bounded)
	if maxBytes <= 0 || len(text) <= maxBytes {
		return text
	}
	const reportHeaderBytes = len("\n   It said:\n")
	out, reports := slices.Clone(bounded), 0
	for i, e := range bounded {
		if e.Said != "" {
			out[i].Said = ""
			reports++
		}
	}
	if reports == 0 {
		return text
	}
	remaining := maxBytes - len(prompts.RenderWorkerSupervise(out))
	if remaining <= 0 {
		return text // Keep the bounded reports when protected content alone needs the relay's overflow handling.
	}
	for i, e := range bounded {
		if e.Said == "" {
			continue
		}
		room := remaining/reports - reportHeaderBytes
		reports--
		if evidenceBytes(e.Said) <= room {
			out[i].Said = e.Said
		} else {
			out[i].Said = workerReportExcerpt(entries[i].Said, min(len(e.Said), room), room)
		}
		if out[i].Said == "" {
			return text // Let the relay handle overflow with every report present.
		}
		remaining -= evidenceBytes(out[i].Said) + reportHeaderBytes
	}
	if preview := prompts.RenderWorkerSupervise(out); len(preview) <= maxBytes {
		return preview
	}
	return text
}

func workerReportExcerpt(report string, maxBytes, room int) string {
	var best string
	for lo, hi := 1, maxBytes; lo <= hi; {
		mid := lo + (hi-lo)/2
		excerpt := legacyDiagnosticExcerpt(report, "agent report", mid)
		if evidenceBytes(excerpt) > room {
			hi = mid - 1
			continue
		}
		lo = mid + 1
		body := strings.TrimSpace(excerpt)
		if body != "" && body != "…" &&
			!(strings.HasPrefix(body, "… [agent report truncated: ") && !strings.Contains(body, "\n")) {
			best = excerpt
		}
	}
	return best
}

// RenderSuperviseDigest renders a sorted, coalesced supervision entry list with all kind-derived header flags populated.
func RenderSuperviseDigest(
	level string,
	entries []prompts.SuperviseEntry,
	leader, background, promptContextDedup, fresh, side, escalated, asked, quietMode bool,
	askMinutes int,
	sigEscalated, sigLeaderStuck, sigOverdue, sigParkedDue, sigParkDecided,
	sigRecheck, sigUndecidable, sigOwnerCannot, sigCardlessWait, sigInbox string,
) string {
	spec := prompts.Supervise{
		Level: level, Entries: entries, Leader: leader, Background: background,
		PromptContextDedup: promptContextDedup, Fresh: fresh, Side: side, Escalated: escalated,
		BackgroundEscalated: slices.ContainsFunc(entries, func(e prompts.SuperviseEntry) bool { return e.Kind == sigEscalated && e.Background }),
		LeaderStuck:         slices.ContainsFunc(entries, func(e prompts.SuperviseEntry) bool { return e.Kind == sigLeaderStuck }),
		Overdue:             slices.ContainsFunc(entries, func(e prompts.SuperviseEntry) bool { return e.Kind == sigOverdue }),
		ParkedDue:           slices.ContainsFunc(entries, func(e prompts.SuperviseEntry) bool { return e.Kind == sigParkedDue }),
		ParkDecided:         slices.ContainsFunc(entries, func(e prompts.SuperviseEntry) bool { return e.Kind == sigParkDecided }),
		Decisions: slices.ContainsFunc(entries, func(e prompts.SuperviseEntry) bool {
			return e.Kind == sigRecheck || e.Kind == sigUndecidable || e.Kind == sigOwnerCannot || e.Kind == sigCardlessWait
		}),
		Inbox:       slices.ContainsFunc(entries, func(e prompts.SuperviseEntry) bool { return e.Kind == sigInbox }),
		Asked:       asked,
		AskMinutes:  askMinutes,
		PushGrading: asked && quietMode,
	}
	spec.Entries = legacyEvidencePreviews(entries)
	base := prompts.RenderSupervise(spec)
	if !side {
		if preview := compactEvidencePreview(entries, promptContextDedup); preview != nil {
			spec.Entries = preview
			if text := prompts.RenderSupervise(spec); len(text) <= len(base) {
				return text
			}
		}
	}
	return base
}

// MissingSupervisors distinguishes an absent conversation from a failed inventory read.
// A logical conversation may move between its home and its current execution node.
func MissingSupervisors(ctx context.Context, primary string, machines, ids []string, sessions func(context.Context, string) ([]proto.Session, error), canonical func(string) string, resolve func(string) (string, string)) ([]proto.Session, map[string]bool) {
	list, missing, _ := SupervisorRows(ctx, primary, machines, ids, sessions, canonical, resolve)
	return list, missing
}

// SupervisorRows resolves missing status and the authoritative proto.Session row for each id
// by matching both canonical machine identity and session ID. It prefers the resolved execution
// machine over the home machine and never lets an unrelated machine's same-ID row shadow it.
func SupervisorRows(ctx context.Context, primary string, machines, ids []string, sessions func(context.Context, string) ([]proto.Session, error), canonical func(string) string, resolve func(string) (string, string)) ([]proto.Session, map[string]bool, map[string]proto.Session) {
	list, err := sessions(ctx, primary)
	if err != nil {
		return nil, nil, nil
	}
	primaryKey := canonical(primary)
	byMachine := map[string][]proto.Session{primaryKey: list}
	listed := map[string]bool{}
	for _, row := range list {
		listed[row.SessionID] = listed[row.SessionID] || row.Status != proto.StatusOffline
	}
	machines = slices.Clone(machines)
	homes := map[string][2]string{}
	for _, id := range ids {
		if _, ok := homes[id]; ok {
			continue
		}
		home, execution := resolve(id)
		homes[id] = [2]string{canonical(home), canonical(execution)}
		machines = append(machines, home)
		if home != execution {
			machines = append(machines, execution)
		}
	}
	seen := map[string]bool{primaryKey: true}
	unknown := map[string]bool{}
	for _, mid := range machines {
		key := canonical(mid)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		rows, err := sessions(ctx, mid)
		if err != nil {
			unknown[key] = !errors.Is(err, apierr.ErrOffline)
			continue
		}
		byMachine[key] = rows
		for _, row := range rows {
			listed[row.SessionID] = listed[row.SessionID] || row.Status != proto.StatusOffline
		}
	}
	findOnline := func(machineKey, id string) (proto.Session, bool) {
		for _, row := range byMachine[machineKey] {
			if row.SessionID == id && row.Status != proto.StatusOffline && (row.MachineID == "" || canonical(row.MachineID) == machineKey) {
				return row, true
			}
		}
		return proto.Session{}, false
	}
	missing := map[string]bool{}
	authRows := map[string]proto.Session{}
	for id, pair := range homes {
		homeKey, execKey := pair[0], pair[1]
		missing[id] = !listed[id] && !unknown[homeKey] && !unknown[execKey]
		homeRow, hasHome := findOnline(homeKey, id)
		if execKey != homeKey && hasHome && canonical(string(homeRow.ExecutionMachineID())) == execKey {
			authRows[id] = homeRow
		} else if row, ok := findOnline(execKey, id); ok {
			authRows[id] = row
		} else if hasHome {
			authRows[id] = homeRow
		}
	}
	return list, missing, authRows
}

// ReviewRefusalRetryable requires evidence about all attempts, including a
// logical queue acceptance that outlives the latest RPC. Older model refusal
// codes without a delivery receipt cannot prove the supervisor saw nothing.
func ReviewRefusalRetryable(code string, tried, doubted, queued, notTaken bool) bool {
	return !tried && !doubted && !queued && (code != proto.CodeOrchestratorOverrideUnsupported || notTaken)
}
