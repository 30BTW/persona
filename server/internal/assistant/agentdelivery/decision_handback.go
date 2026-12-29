package agentdelivery

import (
	"cmp"
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

const supervisorHandoff = "supervisor"

// Keep the two pre-execution refusals used before typed delivery receipts.
// Explicit wire evidence, including uncertainty, always takes precedence.
func decisionDelivery(reply proto.SessionSendReceipt, err error) proto.SessionDeliveryState {
	phase := callerror.SessionDelivery(reply, err)
	if phase == proto.SessionDeliveryUnknown {
		switch failure := err.(type) {
		case *i18n.Message:
			if failure.Key == "assistant-tasks.route_offline" {
				return proto.SessionDeliveryNotSent
			}
		case *rpc.Error:
			legacy := (failure.Code == "" || failure.Code == "internal") &&
				strings.EqualFold(strings.TrimSpace(failure.Message), "Authentication required")
			if len(failure.Data) == 0 && (proto.IsAgySignInRefusal(failure.Code) || legacy) {
				return proto.SessionDeliveryNotSent
			}
		}
	}
	return phase
}

func (r decisionAnswerReceipt) FeishuReply() bool {
	return strings.HasPrefix(r.SourceMessage, "feishu-")
}

// MayHandBack uses the same evidence on the first receipt write and when
// handling a route failure. Once a key exists no transport error string
// can substitute for a negative receipt.
func (r decisionAnswerReceipt) MayHandBack(phase proto.SessionDeliveryState, unavailable bool) bool {
	if r.ProbeID == "" {
		return unavailable // routing failed before a recipient was selected
	}
	switch phase {
	case proto.SessionDeliveryNotSent:
		return true
	case proto.SessionDeliveryRejected:
		return r.FeishuReply() // a card still offers an explicit retry
	}
	return false
}

// A later local preflight failure cannot rule out a previously submitted wake.
var ErrDecisionResumePending = errors.New("the original session resume awaits confirmation")

// CanPreflightLocalRefusal reports a never-submitted direct receipt whose
// original entity is already known and can be checked locally for a refusal.
func (r decisionAnswerReceipt) CanPreflightLocalRefusal() bool {
	return !r.Resume.Required && !r.Resume.Submitted && !r.Resume.Ready && !r.GuardedRetry &&
		r.ProbePhase == proto.SessionDeliveryPrepared && r.originalEntity() != ""
}

// PreflightLocalRefusal records a local resume refusal against an unsubmitted
// receipt whose original entity and link generation were already verified.
func PreflightLocalRefusal(ctx context.Context, worker proto.Session, probeSession, probeID string,
	check func(proto.Session) error, canTakeOver func(error) bool, stopped error) error {
	if CanReceiveOwnerAnswer(worker) {
		return nil
	}
	pinned := PinDecisionSession(worker, probeSession)
	cause := check(pinned)
	if cause == nil || !canTakeOver(MarkResumePreflight(cause)) {
		return nil
	}
	if err := RefuseDecisionResume(ctx, pinned.MachineID, pinned.SessionID, DecisionEntity(worker), probeID); err != nil {
		return err
	}
	return stopped
}

// UpgradeDecisionResume promotes an unsubmitted direct prepared receipt whose
// original target is now resumable into the owner-answer resume flow. It keeps
// the exact target, entity, message key and link generation.
func UpgradeDecisionResume(ctx context.Context, machine, session, entity, id string) error {
	p, ok := ctx.Value(probeKey{}).(decisionProbe)
	if !ok {
		return ErrDecisionResumePending
	}
	r := p.receipt
	if !r.CanPreflightLocalRefusal() || r.HandbackPending() || r.OwnershipBlocked ||
		r.Resume.Submitted || r.Resume.Ready || r.ProbeID == "" || r.ProbePhase != proto.SessionDeliveryPrepared ||
		machine != r.ProbeMachine || session != r.ProbeSession || id != r.ProbeID {
		return ErrDecisionResumePending
	}
	want := cmp.Or(entity, r.originalEntity())
	if want == "" || r.originalEntity() != "" && want != r.originalEntity() || !r.checkLink(ctx) {
		return ErrDecisionResumePending
	}
	next := *r
	next.Resume.Required = true
	if next.Resume.Entity == "" {
		next.Resume.Entity = wireids.SessionID(want)
	}
	return p.commit(next)
}

// PrepareDecisionRelink persists the original target and exact planned temporary relink generation
// BEFORE the link row is written to the database, eliminating the crash window between link commit
// and receipt persistence.
func PrepareDecisionRelink(ctx context.Context, machine, session, entity, id string, origLinkedAt, relinkedAt time.Time) (time.Time, error) {
	relinkedAt = relinkedAt.Truncate(time.Microsecond)
	p, ok := ctx.Value(probeKey{}).(decisionProbe)
	if !ok {
		return relinkedAt, nil
	}
	r := p.receipt
	if r.OwnershipBlocked || r.HandbackPending() || r.ProbeID != "" && (r.phase() == proto.SessionDeliveryDelivered || r.phase() == proto.SessionDeliveryQueued) {
		return time.Time{}, ErrDecisionResumePending
	}
	agy := IsAGYDecisionAddress(session)
	if r.ProbeID != "" {
		if machine != r.ProbeMachine || session != r.ProbeSession || id != r.ProbeID {
			return time.Time{}, errors.New("decision relay target changed")
		}
		upgrade := !r.Resume.Required
		if upgrade && !r.CanPreflightLocalRefusal() {
			return time.Time{}, errors.New("decision relay target changed")
		}
		next := *r
		if upgrade {
			want := cmp.Or(entity, next.originalEntity())
			if want == "" || next.originalEntity() != "" && want != next.originalEntity() {
				return time.Time{}, errors.New("decision relay target changed")
			}
			next.Resume.Required = true
			if next.Resume.Entity == "" {
				next.Resume.Entity = wireids.SessionID(want)
			}
		}
		if !next.TemporaryLinkedAt.IsZero() && next.TemporaryLinkedAt.After(origLinkedAt.Truncate(time.Microsecond)) {
			if upgrade {
				if err := p.commit(next); err != nil {
					return time.Time{}, err
				}
			}
			return next.TemporaryLinkedAt, nil
		}
		next.BindingPending = agy || next.BindingPending
		next.TemporaryLinkedAt = relinkedAt
		if err := p.commit(next); err != nil {
			return time.Time{}, err
		}
		return relinkedAt, nil
	}
	next := *r
	next.ProbeMachine, next.ProbeSession, next.ProbeID = machine, session, id
	next.Resume.Required, next.Resume.Entity = true, wireids.SessionID(entity)
	next.ProbePhase, next.NeedsReconcile = proto.SessionDeliveryPrepared, true
	next.BindingPending = agy
	if agy {
		next.ProbeLinkedAt = origLinkedAt.Truncate(time.Microsecond)
	}
	next.TemporaryLinkedAt = relinkedAt
	if err := p.commit(next); err != nil {
		return time.Time{}, err
	}
	return relinkedAt, nil
}

// EnsureOwnerAnswerLink verifies entity ownership (across all known aliases), persists any
// ownership block or pre-relink intent before mutating task links, and commits controlled relink.
func EnsureOwnerAnswerLink(ctx context.Context, todoID, machine, session, entity, msgKey string,
	origLinkedAt time.Time, origReleasedAt *time.Time, addrs []string,
	openOwner func(addr string) (string, bool),
	verifyRelink func() error, verifyOwned func() bool,
	relink func(fixedAt time.Time) (time.Time, error),
	activeElsewhere func(otherID string) error,
) (relinkedAt time.Time, relinked bool, err error) {
	agy := IsAGYDecisionAddress(session)
	block := func() (time.Time, bool, error) {
		return time.Time{}, false, BlockDecisionOwnership(ctx, machine, session, entity, msgKey, true, origLinkedAt)
	}
	if otherID, open := openOwner(session); open && otherID != todoID {
		if agy {
			return block()
		}
		return time.Time{}, false, MarkResumePreflight(activeElsewhere(otherID))
	}
	if agy {
		for _, addr := range addrs {
			if otherID, open := openOwner(addr); open && otherID != todoID {
				return block()
			}
		}
	}
	if _, open := openOwner(session); !open {
		if err := verifyRelink(); err != nil {
			if errors.Is(err, ErrDecisionResumePending) {
				return block()
			}
			return time.Time{}, false, err
		}
		planned, err := PrepareDecisionRelink(ctx, machine, session, entity, msgKey,
			origLinkedAt, NextTemporaryLinkTime(time.Now(), origLinkedAt, origReleasedAt))
		if err != nil {
			return time.Time{}, false, err
		}
		committed, err := relink(planned)
		if err != nil {
			if errors.Is(err, ErrDecisionResumePending) {
				return block()
			}
			return time.Time{}, false, err
		}
		return committed, true, nil
	}
	if agy && !verifyOwned() {
		return block()
	}
	return time.Time{}, false, nil
}

// BlockDecisionOwnership durably records an ownership conflict against the original target,
// generation, and entity so restarts never fall back to generic first-time routing.
func BlockDecisionOwnership(ctx context.Context, machine, session, entity, id string, resume bool, origLinkedAt time.Time) error {
	p, ok := ctx.Value(probeKey{}).(decisionProbe)
	if !ok {
		return ErrDecisionResumePending
	}
	r := p.receipt
	if r.OwnershipBlocked || r.HandbackPending() || r.ProbeID != "" && r.phase() == proto.SessionDeliveryDelivered {
		return ErrDecisionResumePending
	}
	next := *r
	if next.ProbeID == "" {
		next.ProbeMachine, next.ProbeSession, next.ProbeID = machine, session, id
		next.Resume.Required, next.Resume.Entity = resume, wireids.SessionID(entity)
		next.ProbePhase, next.NeedsReconcile = proto.SessionDeliveryPrepared, true
		next.ProbeLinkedAt = origLinkedAt.Truncate(time.Microsecond)
		next.TemporaryLinkedAt = time.Time{}
	}
	next.markOwnershipBlocked()
	if err := p.commit(next); err != nil {
		return err
	}
	return ErrDecisionResumePending
}

// BlockOwnership durably marks a probed receipt as ownership-blocked while preserving
// any previously submitted wake or answer reconciliation credentials.
func (r *decisionAnswerReceipt) BlockOwnership(persist func(*DecisionAnswerReceipt, *DecisionAnswerReceipt) error) error {
	if r.OwnershipBlocked || r.HandbackPending() || r.ProbeID == "" || r.phase() == proto.SessionDeliveryDelivered {
		return nil
	}
	next := *r
	next.markOwnershipBlocked()
	if err := persist(r, &next); err != nil {
		return err
	}
	*r = next
	return nil
}

// ResolveDecisionRecipient checks entity ownership against the current task/inventory snapshot,
// durably persisting OwnershipBlocked on a definitive open-task conflict before returning the target row.
func ResolveDecisionRecipient(r *decisionAnswerReceipt, agents []proto.Session, open, owned bool,
	persist func(*DecisionAnswerReceipt, *DecisionAnswerReceipt) error) (proto.Session, bool, error) {
	if r.NeedsLinkCheck() && !owned {
		if open && persist != nil {
			if err := r.BlockOwnership(persist); err != nil {
				return proto.Session{}, false, err
			}
		}
		return proto.Session{}, false, nil
	}
	row, ok := r.RetryTarget(agents)
	return row, ok, nil
}

// RefuseDecisionResume records the original target and the handoff obligation
// together. In particular there must be no prepared wake for a locally
// forbidden resume, even if admitting the supervisor signal fails next.
func RefuseDecisionResume(ctx context.Context, machine, session, entity, id string) error {
	p, ok := ctx.Value(probeKey{}).(decisionProbe)
	if !ok || p.receipt.HandbackPending() {
		return nil
	}
	next := *p.receipt
	if next.OwnershipBlocked {
		return ErrDecisionResumePending
	}
	link, _ := ctx.Value(decisionLinkKey{}).(decisionLink)
	agy := IsAGYDecisionAddress(session)
	directRefusal := next.CanPreflightLocalRefusal() && entity == next.originalEntity()
	if agy && !link.owned(ctx, cmp.Or(entity, next.originalEntity())) ||
		next.Resume.Submitted || next.Resume.Ready || next.ProbeID != "" && (!next.Resume.Required && !directRefusal ||
		machine != next.ProbeMachine || session != next.ProbeSession || id != next.ProbeID ||
		!next.checkLink(ctx) || next.Resume.Entity != "" && entity != string(next.Resume.Entity)) {
		return ErrDecisionResumePending
	}
	if agy && next.BindingPending && next.Resume.Entity == "" {
		entity = "" // Disposition of the original ask cannot bind it to an unproven replacement.
	}
	next.ProbeMachine, next.ProbeSession, next.ProbeID = machine, session, id
	next.Resume.Required, next.Resume.Entity = true, wireids.SessionID(entity)
	next.BindingPending, next.ProbeLinkedAt = false, link.linkedAt
	if next.TemporaryLinkedAt.IsZero() && !link.temporaryLinkedAt.IsZero() && link.temporaryLinkedAt.Equal(link.linkedAt) {
		next.TemporaryLinkedAt = link.temporaryLinkedAt
	}
	return p.handback(next, "resume_not_allowed")
}

// RequestHandback also covers a route with no recipient and an owner's
// explicit decision to hand a previously blocked answer to the supervisor.
func (r *decisionAnswerReceipt) RequestHandback(reason string, persist func(*DecisionAnswerReceipt, *DecisionAnswerReceipt) error) error {
	if r.HandbackPending() {
		return nil
	}
	next := *r
	next.LastError = reason
	return (decisionProbe{receipt: r, persist: persist}).handback(next, supervisorHandoff)
}

func (p decisionProbe) handback(next decisionAnswerReceipt, reason string) error {
	next.HandbackReason, next.ProbePhase, next.NeedsReconcile = reason, proto.SessionDeliveryRejected, true
	if next.Delivery == "blocked" {
		next.Delivery = "pending"
	}
	return p.commit(next)
}

// CheckDecisionEntityGuard verifies ownership, authoritative inventory match, and todo guard before resume/send.
func CheckDecisionEntityGuard(ctx context.Context, machine, session, entity string,
	owned func() bool, list func(context.Context, string) []proto.Session, todoGuard func() error) error {
	if !owned() {
		if p, ok := ctx.Value(probeKey{}).(decisionProbe); ok {
			if err := p.receipt.BlockOwnership(p.persist); err != nil {
				return err
			}
		}
		return ErrDecisionResumePending
	}
	if _, found := OriginalDecisionSession(list(ctx, machine), machine, session, entity); !found {
		return ErrDecisionResumePending
	}
	return todoGuard()
}

// CanTakeOverResume accepts a definitive refusal before a write, while leaving
// local store/round failures with the original decision.
func CanTakeOverResume(err error, uncertain bool, localFailures ...error) bool {
	if err == nil || uncertain || ResumeFailedAfterStart(err) || errors.Is(err, ErrDecisionResumePending) {
		return false
	}
	for _, e := range localFailures {
		if errors.Is(err, e) {
			return false
		}
	}
	return true
}
