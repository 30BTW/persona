package agentdelivery

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// DecisionReceiptHost is the narrow adapter boundary implemented by the
// assistant service for driving persisted decision answer sweeps and
// reconciliation from agentdelivery.
type DecisionReceiptHost interface {
	CallNode(ctx context.Context, machine, method string, params, out any) error
	Sessions(ctx context.Context, machine string) []proto.Session
	Lang(ctx context.Context) i18n.Lang
	OpenTodo(id string) bool
	ReleaseTempLink(ctx context.Context, id string, r *DecisionAnswerReceipt, persist func(*DecisionAnswerReceipt, *DecisionAnswerReceipt) error)
	Writer(ctx context.Context, id string, askedAt time.Time) func(*DecisionAnswerReceipt, *DecisionAnswerReceipt) error
	WithdrawHandoff(ctx context.Context, id string, askedAt time.Time, choice string) bool
	HandUndelivered(ctx context.Context, id string, askedAt time.Time, choice string, cause error, hasImages bool) bool
	UpdateDelivery(ctx context.Context, id string, askedAt time.Time, r DecisionAnswerReceipt) error
	TellDelivery(id string, askedAt time.Time, delivery string)
	RedrawCards(ctx context.Context, id string)
	ReplacedKeepsLink(id string, r *DecisionAnswerReceipt, over bool) bool
	SettleReplaced(ctx context.Context, id string, was, next DecisionAnswerReceipt) (bool, error)
	Logf(format string, args ...any)
}

// DecisionAskOps binds per-ask receipt transitions to a narrow interface so
// callers in the root assistant package avoid duplicating closure adapters.
type DecisionAskOps[T any] interface {
	DecisionReceiptHost
	Confirm(ctx context.Context, r DecisionAnswerReceipt) (T, error)
	DeliverOnce(ctx context.Context) (T, error)
	RecordFailure(ctx context.Context, r DecisionAnswerReceipt, cause error) (T, error)
	FinishObserved(ctx context.Context, r DecisionAnswerReceipt, cause error) (T, error)
	Submit(ctx context.Context, r DecisionAnswerReceipt) (T, error)
	ResultOf(r DecisionAnswerReceipt) T
	CurrentResult() T
	Reason(ctx context.Context, err error) string
}

// DeliverRecorded runs one scheduled delivery sweep for a stored receipt.
func DeliverRecorded(
	ctx context.Context,
	h DecisionReceiptHost,
	id string,
	askedAt time.Time,
	r *DecisionAnswerReceipt,
	acceptedAt time.Time,
	reconcile func(*DecisionAnswerReceipt) (string, error),
	reload func() (*DecisionAnswerReceipt, time.Time, error),
) error {
	if !r.Sweepable() {
		h.ReleaseTempLink(ctx, id, r, h.Writer(ctx, id, askedAt))
		if cur := *r; cur.Arrived(ctx, h.CallNode) && h.WithdrawHandoff(ctx, id, askedAt, cur.Choice) {
			return h.UpdateDelivery(ctx, id, askedAt, cur)
		}
		return nil
	}
	if cur := *r; cur.HandbackPending() && cur.Ended(acceptedAt) {
		cur.Delivery = "none"
		return h.UpdateDelivery(ctx, id, askedAt, cur)
	}
	delivery, err := reconcile(r)
	if err != nil || delivery != "pending" || !h.OpenTodo(id) {
		return err
	}
	next, nextAccepted, err := reload()
	if err != nil || next == nil || !next.Sweepable() || next.Ended(nextAccepted) {
		return err
	}
	changed, err := next.Overdue(h.Sessions(ctx, next.ProbeMachine), time.Now(), h.Lang(ctx), h.Writer(ctx, id, askedAt))
	if err == nil && next.HandbackPending() {
		_, err = reconcile(next)
	} else if changed {
		h.RedrawCards(ctx, id)
	}
	return err
}

// FollowReplaced reconciles one receipt from a round replaced by a newer round.
func FollowReplaced(ctx context.Context, h DecisionReceiptHost, id string, r DecisionAnswerReceipt) {
	was := r
	hand, late := r.Follow(ctx, h.CallNode, h.Sessions(ctx, r.ProbeMachine), time.Now(), h.Lang(ctx))
	over := !h.OpenTodo(id)
	if !h.ReplacedKeepsLink(id, &r, over) {
		h.ReleaseTempLink(ctx, id, &r, func(_, next *DecisionAnswerReceipt) error { r = *next; return nil })
	}
	if over {
		r, hand = r.Over(hand), nil
	}
	if (late || was.Unsettled() && r.Delivery == "sent") && !h.WithdrawHandoff(ctx, id, r.DecisionAskedAt, r.Choice) ||
		hand != nil && !h.HandUndelivered(ctx, id, r.DecisionAskedAt, r.Choice, hand, r.ImageCount > 0) {
		return
	}
	if changed, err := h.SettleReplaced(ctx, id, was, r); err != nil {
		h.Logf("task %s: save a replaced round's answer: %v", id, err)
	} else if changed {
		h.TellDelivery(id, r.DecisionAskedAt, r.Delivery)
	}
}

// ReplayReplacedReceipts notifies the hub of recently settled replaced-round receipts.
func ReplayReplacedReceipts(replaced map[string][]DecisionAnswerReceipt, retell time.Duration, tell func(id string, askedAt time.Time, delivery string)) {
	for id, list := range replaced {
		for _, r := range list {
			if time.Since(r.UpdatedAt) < retell {
				tell(id, r.DecisionAskedAt, r.Delivery)
			}
		}
	}
}

// ReplayPendingReceipt runs retell notification, temporary-link cleanup, and
// sweep scheduling for one eligible pending decision receipt.
func ReplayPendingReceipt(ctx context.Context, h DecisionReceiptHost, id string, askedAt time.Time, r *DecisionAnswerReceipt, retell time.Duration, schedule func(string, time.Time)) {
	if time.Since(r.UpdatedAt) < retell {
		h.TellDelivery(id, askedAt, r.Delivery)
	}
	h.ReleaseTempLink(ctx, id, r, h.Writer(ctx, id, askedAt))
	if r.Sweepable() || r.HandedUnconfirmed() {
		schedule(id, askedAt)
	}
}

// ReconcileReceipt selects the next state transition for a stored receipt.
func ReconcileReceipt[T any](
	ctx context.Context,
	ops DecisionAskOps[T],
	id string,
	askedAt time.Time,
	receiptKey string,
	r *DecisionAnswerReceipt,
	todoExists bool,
	staleErr error,
	confirmLegacy func(*DecisionAnswerReceipt) error,
	checkRecipient func(*DecisionAnswerReceipt) (bool, error),
) (T, error) {
	var zero T
	defer func() { ops.ReleaseTempLink(ctx, id, r, ops.Writer(ctx, id, askedAt)) }()
	if !r.MatchesAsk(askedAt) || r.Delivery == Verifying && !r.ValidFor(id, receiptKey) {
		return zero, staleErr
	}
	if local, ok := r.LocalConfirmation(ctx); ok {
		return ops.Confirm(local, *r)
	}
	if r.Delivery != Verifying && !r.NeedsReconcile && r.ProbeID == "" {
		return ops.DeliverOnce(ctx)
	}
	if cause := r.HandbackCause(ops.Lang(ctx)); cause != nil {
		if r.Observed != nil {
			return ops.FinishObserved(ctx, *r, cause)
		}
		return ops.RecordFailure(ctx, *r, cause)
	}
	if todoExists && r.NeedsReconcile && r.ProbeID == "" {
		if err := confirmLegacy(r); err != nil {
			return zero, err
		}
	}
	if r.RequiresRecipientCheck() {
		if found, err := checkRecipient(r); err != nil || !found {
			return ops.CurrentResult(), err
		}
	}
	confirmed, retry := r.Observation(ctx, ops.CallNode)
	if confirmed {
		return ops.Confirm(ctx, *r)
	}
	if retry && todoExists {
		if cause, handled, herr := r.HandbackUnpreparedFeishu(func(e error) string { return ops.Reason(ctx, e) }, ops.Writer(ctx, id, askedAt)); handled {
			if herr != nil {
				return zero, herr
			}
			return ops.RecordFailure(ctx, *r, cause)
		}
		return ops.Submit(ctx, *r)
	}
	return ops.CurrentResult(), nil
}

// SettleSubmit translates the result of one submitDecision transport attempt
// into the receipt's next durable state.
func SettleSubmit[T any](
	ctx context.Context,
	ops DecisionAskOps[T],
	id string,
	askedAt time.Time,
	r DecisionAnswerReceipt,
	prior *DecisionAnswerReceipt,
	feedItemID string,
	err error,
	unconfirmed bool,
	isFatal bool,
	deliveredYes bool,
	handback func(error, proto.SessionDeliveryState) string,
) (T, error) {
	var zero T
	if unconfirmed {
		ops.ReleaseTempLink(ctx, id, &r, ops.Writer(ctx, id, askedAt))
		return ops.ResultOf(r), nil
	}
	if isFatal {
		return zero, err
	}
	if err == nil || deliveredYes {
		r.FeedItemID = feedItemID
		return ops.Confirm(ctx, r)
	}
	if r.NotSent() && prior != nil && prior.ProbeID != "" {
		return ops.ResultOf(r), nil
	}
	resolved, saveErr := r.ResolveHandback(err, ops.Lang(ctx), handback, ops.Writer(ctx, id, askedAt))
	if saveErr != nil {
		return zero, saveErr
	}
	if r.Observed == nil {
		return ops.RecordFailure(ctx, r, resolved)
	}
	if !r.HandbackPending() {
		return zero, resolved
	}
	return ops.FinishObserved(ctx, r, resolved)
}

// ReplayDecision validates a replay against an already-recorded receipt and
// reconciles any unsettled or blocked round under sends.
func ReplayDecision[T any](
	sends *SendBook,
	id string,
	askedAt time.Time,
	r *DecisionAnswerReceipt,
	recommend, choice, fullText, imgDigest string,
	blocked bool,
	recordedErr, optionErr error,
	checkMode func(string) error,
	markDecided func() error,
	reconcile func() (T, error),
	current func() T,
) (T, error) {
	var zero T
	if err := checkMode(r.ExecutionMode); err != nil {
		return zero, err
	}
	if err := CheckReplayAnswer(choice, fullText, recommend, r.Choice, r.Answer, r.RelayText, imgDigest, r.ImageDigest, blocked, recordedErr, optionErr); err != nil {
		return zero, err
	}
	if r.Unsettled() || blocked {
		key := SendKey(id, askedAt)
		if !sends.Begin(key) {
			return current(), nil
		}
		defer sends.End(key)
		if r.Delivery != Verifying {
			if err := markDecided(); err != nil {
				return zero, err
			}
		}
		return reconcile()
	}
	return current(), nil
}

// ObserveDecision retains an observed owner choice before relaying it or
// recording direct evidence that the Agent already received it.
func ObserveDecision[T any](
	ctx context.Context,
	ops DecisionAskOps[T],
	sends *SendBook,
	id string,
	askedAt time.Time,
	existing *DecisionAnswerReceipt,
	row db.TodoDecisionRow,
	askKey, option, text, block string,
	relay bool,
	staleErr error,
	recordedErr func(string) error,
	requireUnrecorded func() error,
	intend func(*DecisionAnswerReceipt) error,
	reconcile func() (T, error),
) (T, error) {
	var zero T
	key := SendKey(id, askedAt)
	if !sends.Begin(key) {
		return zero, staleErr
	}
	defer sends.End(key)
	if existing != nil {
		if existing.Delivery == Verifying && existing.Choice == row.Choice {
			if !relay && existing.NeedsReconcile {
				return ops.CurrentResult(), nil
			}
			return reconcile()
		}
		return zero, recordedErr(existing.Choice)
	}
	if err := requireUnrecorded(); err != nil {
		return zero, err
	}
	row.AskID = askKey
	r := NewObservedReceipt(&row, option, text, askedAt)
	r.NeedsReconcile = relay
	if relay {
		r.DecisionBlock = block
		return ops.Submit(ctx, r)
	}
	r.DecisionBlock = "none"
	if err := intend(&r); err != nil {
		return zero, err
	}
	return ops.FinishObserved(ctx, r, nil)
}

// FinishObserved persists an observed decision row and settles its ask round.
func FinishObserved[T any](
	ctx context.Context,
	store interface {
		InsertTodoDecision(context.Context, db.TodoDecisionRow) (bool, error)
		ListTodoDecisions(context.Context, string, bool) ([]db.TodoDecisionRow, error)
	},
	r DecisionAnswerReceipt,
	recommend, textAgent, textRecorded string,
	sendErr error,
	onInserted func(db.TodoDecisionRow),
	notDelivered func(choice string, cause error) (T, string, error),
	userDecided func() error,
	endAsk func(chosen, delivery string, rec *DecisionAnswerReceipt) error,
	succeeded func() T,
) (T, error) {
	var zero T
	row := *r.Observed
	if first, err := RecordObservation(ctx, store, row); err != nil {
		return zero, err
	} else if first {
		onInserted(row)
	}
	result := succeeded()
	r.Delivery = "sent"
	if sendErr != nil {
		var reason string
		var err error
		if result, reason, err = notDelivered(r.Choice, sendErr); err != nil {
			return zero, err
		}
		r.Delivery, r.LastError = "none", reason
	} else if err := userDecided(); err != nil {
		return zero, err
	}
	chosen, delivery := ObservedChoice(r, recommend, textAgent, textRecorded)
	if err := endAsk(chosen, delivery, &r); err != nil {
		return zero, err
	}
	return result, nil
}

// HandBlockedStep moves a blocked decision receipt into supervisor handback.
func HandBlockedStep[T any](
	ctx context.Context,
	h DecisionReceiptHost,
	sends *SendBook,
	id, asked, layout string,
	staleErr error,
	load func() (*DecisionAnswerReceipt, error),
	fail func(time.Time, DecisionAnswerReceipt) (T, error),
) (T, error) {
	var zero T
	at, err := time.Parse(layout, asked)
	if err != nil || !sends.Begin(SendKey(id, at)) {
		return zero, staleErr
	}
	defer sends.End(SendKey(id, at))
	r, err := load()
	if err != nil || r == nil {
		if err == nil {
			err = staleErr
		}
		return zero, err
	}
	receipt := *r
	if err := receipt.RequestHandback(receipt.LastError, h.Writer(ctx, id, at)); err != nil {
		return zero, err
	}
	return fail(at, receipt)
}

// ConfirmReceipt confirms a delivered receipt or completes an observed answer.
func ConfirmReceipt[T any](ctx context.Context, ops DecisionAskOps[T], id string, askedAt time.Time, r DecisionAnswerReceipt, succeeded func() T) (T, error) {
	var zero T
	if err := r.Confirm(ops.Writer(ctx, id, askedAt)); err != nil {
		return zero, err
	}
	if r.Observed != nil {
		return ops.FinishObserved(ctx, r, nil)
	}
	r.Delivery, r.NeedsReconcile, r.LastError, r.TemporaryLinkedAt = "sent", false, "", time.Time{}
	if err := ops.UpdateDelivery(ctx, id, askedAt, r); err != nil {
		return zero, err
	}
	return succeeded(), nil
}

// RecordFailure settles a failed decision delivery into handback, blocked, or pending state.
func RecordFailure[T any](
	ctx context.Context,
	ops DecisionAskOps[T],
	id string,
	askedAt time.Time,
	receipt DecisionAnswerReceipt,
	sendErr error,
	refused bool,
	delivered, localized string,
	onHandback func(),
	notDelivered func(choice string, cause error) (T, error, error),
	blockedResult func(error) T,
) (T, error) {
	var zero T
	ops.Logf("task %s: conclusion to agent after recorded answer: %v", id, sendErr)
	if receipt.HandbackPending() {
		if onHandback != nil {
			onHandback()
		}
		result, cause, err := notDelivered(receipt.Choice, sendErr)
		if err != nil {
			return zero, err
		}
		receipt.Delivery, receipt.NeedsReconcile = "none", false
		receipt.LastError = ops.Reason(ctx, cause)
		return result, ops.UpdateDelivery(ctx, id, askedAt, receipt)
	}
	blocked := ApplyDeliveryFailure(&receipt, refused, delivered, ops.Reason(ctx, sendErr), localized)
	if err := ops.UpdateDelivery(ctx, id, askedAt, receipt); err != nil {
		return zero, err
	}
	if blocked {
		return blockedResult(sendErr), nil
	}
	return ops.ResultOf(receipt), nil
}

// DeliverExecuteGated coordinates one grants_execute decision delivery through gate.
func DeliverExecuteGated[T any](
	ctx context.Context,
	ops DecisionAskOps[T],
	gate *ExecuteWakeGate,
	now time.Time,
	id string,
	askedAt time.Time,
	receiptKey, supervisor string,
	targets []string,
	siblingOverlap, readonlyHandoff bool,
	receipt DecisionAnswerReceipt,
	schedule func(string, time.Time),
	readonlyDetail func() (string, error),
	signalCoord func(sigKey, detail string),
	shouldRelease func(T, error) bool,
	queuedResult, coordResult T,
) (T, error) {
	var zero T
	action, holder := gate.Admit(now, id, askedAt, supervisor, targets, siblingOverlap, readonlyHandoff, schedule)
	switch action {
	case ExecWakeQueue:
		return queuedResult, nil
	case ExecWakeRouteCoordinator:
		choice := receipt.Answer
		if choice == "" {
			choice = receipt.Choice
		}
		coord := holder
		if coord == "" {
			coord = supervisor
		}
		detail, sigKey := CoordinatedExecuteDetail(choice, targets, coord), "execute_coord|"+receiptKey
		if readonlyHandoff {
			var err error
			if detail, err = readonlyDetail(); err != nil {
				gate.ReleaseTodo(now, id, schedule)
				return zero, err
			}
			sigKey = "execute|" + receiptKey
		}
		receipt.Delivery, receipt.LastError, receipt.NeedsReconcile = "none", "", false
		if err := ops.UpdateDelivery(ctx, id, askedAt, receipt); err != nil {
			gate.ReleaseTodo(now, id, schedule)
			return zero, err
		}
		signalCoord(sigKey, detail)
		return coordResult, nil
	}
	res, err := ops.Submit(ctx, receipt)
	if shouldRelease(res, err) {
		gate.ReleaseTodo(now, id, schedule)
	}
	return res, err
}

// RouteDecisionSend dispatches one prepared or fresh decision receipt along the
// direct, resume, or live-worker route until a transport outcome or early stop.
func RouteDecisionSend[T any](
	r *DecisionAnswerReceipt,
	routeDirect func() (string, error),
	routeResume func() (string, bool, error),
	routeLive func() (string, bool, bool, error),
	currentResult func() T,
) (feedItemID string, early T, hasEarly bool, err error) {
	for {
		switch {
		case r.OwnershipBlocked:
			return "", currentResult(), true, nil
		case r.ProbeID == "":
			feedItemID, err = routeDirect()
		case r.Resume.Required:
			var stop bool
			feedItemID, stop, err = routeResume()
			if stop {
				return "", currentResult(), true, err
			}
		default:
			var stop, retry bool
			feedItemID, stop, retry, err = routeLive()
			if retry {
				continue
			}
			if stop {
				return "", currentResult(), true, err
			}
		}
		return feedItemID, early, false, err
	}
}

// DispatchLiveWorker picks a live bound worker for r or runs preflightUnlisted
// when no live session matches the recorded recipient.
func DispatchLiveWorker(
	r *DecisionAnswerReceipt,
	live []proto.Session,
	bind func() bool,
	send func(proto.Session) (string, error),
	preflight func() (bool, error),
) (feedItemID string, stop, retry bool, err error) {
	if worker, ok := SelectLiveDecisionWorker(r, live); ok {
		if !bind() {
			return "", true, false, nil
		}
		feedItemID, err = send(worker)
		return feedItemID, false, false, err
	}
	promoted, perr := preflight()
	if perr != nil {
		return "", false, false, perr
	}
	if promoted {
		return "", false, true, nil
	}
	return "", true, false, nil
}

// DispatchResumeWorker dispatches a decision receipt that requires session
// resume, choosing between a live bound session and an owner-answer wake.
func DispatchResumeWorker(
	r *DecisionAnswerReceipt,
	worker proto.Session,
	found, linked bool,
	linkSession string,
	released, stopped bool,
	bind func() bool,
	liveSend func(proto.Session) (string, error),
	wakeSend func(proto.Session) (string, error),
	canTakeOver func(error) bool,
	stoppedErr error,
) (feedItemID string, stop bool, err error) {
	pinned := PinDecisionSession(worker, r.ProbeSession)
	if !found || !linked || linkSession != r.ProbeSession || !bind() {
		return "", true, nil
	}
	if !released && !stopped && CanReceiveOwnerAnswer(worker) {
		feedItemID, err = liveSend(pinned)
		return feedItemID, false, err
	}
	if !r.Resume.CanWake() {
		return "", true, nil
	}
	feedItemID, err = wakeSend(pinned)
	if canTakeOver(err) {
		err = stoppedErr
	}
	return feedItemID, false, err
}

// CommitRecordedAnswer initializes the decision row and receipt, reserves the
// send key, commits via record, notifies observers, and runs the first delivery attempt.
func CommitRecordedAnswer[T any](
	sends *SendBook,
	id string,
	askedAt time.Time,
	receiptKey string,
	row db.TodoDecisionRow,
	relayText, answer, successor string,
	grantsExecute bool,
	imgCount int,
	imgDigest string,
	at time.Time,
	newID func() string,
	attest func(rowID string) *assistantwire.TodoOwnerAttestation,
	staleErr, storeErr error,
	recordedErr func(string) error,
	logf func(string, ...any),
	record func(db.TodoDecisionRow, *DecisionAnswerReceipt) (db.TodoDecisionRow, bool, error),
	afterRecord func(row db.TodoDecisionRow, first bool) error,
	deliverOnce func() (T, string, error),
	redraw func(),
) (T, string, error) {
	var zero T
	InitDecisionRow(&row, id, receiptKey, at, newID)
	var att *assistantwire.TodoOwnerAttestation
	if attest != nil {
		att = attest(row.ID)
	}
	receipt := NewPendingReceipt(row, relayText, answer, successor, "none", askedAt, att)
	receipt.GrantsExecute = row.GrantsExecute || grantsExecute
	if imgCount > 0 {
		receipt.ImageCount, receipt.ImageDigest = imgCount, imgDigest
	}
	key := SendKey(id, askedAt)
	if !sends.Begin(key) {
		return zero, "", staleErr
	}
	defer sends.End(key)
	committed, first, err := record(row, receipt)
	if err != nil {
		if !errors.Is(err, staleErr) && !errors.Is(err, storeErr) {
			err = MapCommitError(err, id, row.Choice, recordedErr, staleErr, storeErr, logf)
		}
		return zero, "", err
	}
	if err := afterRecord(committed, first); err != nil {
		return zero, "", err
	}
	result, delivery, err := deliverOnce()
	if delivery == "pending" {
		redraw()
	}
	return result, committed.ID, err
}
