package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/mcpdedup"
	"github.com/nwverse/persona/server/internal/assistant/ownercard"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	ownerActionPrepareTool = ownercard.PrepareTool
	ownerActionBatchTool   = ownercard.BatchTool
)

func (s *Service) ownerActions() (*ownerActionBook, error) {
	book, ok := newOwnerActionBook(s.store())
	if !ok {
		return nil, errors.New("exact owner-action approval needs a persistent revision-aware database")
	}
	return book, nil
}

type ownerActionBook = ownercard.ActionBook
type ownerActionBatch = ownercard.ActionBatch
type ownerActionDraft = ownercard.ActionDraft
type ownerActionItem = ownercard.ActionItem
type ownerActionExecution = ownercard.ActionExecution
type ownerReplyProof = ownercard.ReplyProof

const (
	ownerActionBookKey  = ownercard.ActionBookKey
	ownerActionPending  = ownercard.ActionPending
	ownerActionConsumed = ownercard.ActionConsumed
	ownerActionGranted  = ownercard.ActionGranted
	ownerActionDenied   = ownercard.ActionDenied
	ownerActionStopped  = ownercard.ActionStopped
)

var (
	errOwnerActionProof    = ownercard.ErrOwnerActionProof
	errOwnerActionConflict = ownercard.ErrOwnerActionConflict
)

func newOwnerActionBook(store Store) (*ownerActionBook, bool) { return ownercard.NewActionBook(store) }
func ownerActionInteractionID(batchID, itemID string) string {
	return ownercard.ActionInteractionID(batchID, itemID)
}
func ownerBuiltinWrite(tool string) bool { return ownercard.BuiltinWrite(tool) }

func ownerActionProposal(ix proto.Interaction) bool {
	return ownercard.IsProposal(ix)
}

func persistentOwnerProposal(ix proto.Interaction) bool {
	return ownerActionProposal(ix) && ix.Resumable && ix.NoExpiry
}

// registerOwnerAction waits only for registration, not for the proposal's
// decision. Both a joined pending card and an early failure release the caller;
// cancelling the tool context also releases it without abandoning the durable
// proposal's background timeout cleanup.
func (s *Service) registerOwnerAction(ctx context.Context, ix proto.Interaction) error {
	return ownercard.WaitRegistration(ctx, func(ready chan<- error) {
		_, _ = s.waitInteractionReadyResult(context.Background(), ix, nil, ready)
	}, func() bool {
		current, pending := s.pendingIx(ix.ID)
		return pending && sameApprovalOccurrence(ix, current)
	})
}

func ownerActionItemDecisionClass(item ownerActionItem) proto.DecisionClass {
	return ownercard.ItemDecisionClass(item, func(input json.RawMessage) proto.DecisionClass {
		var a personaSettingsInput
		if json.Unmarshal(input, &a) == nil {
			if a.Key == standingAuthorizationsKey {
				var wire struct {
					Authorizations []StandingAuthorization `json:"authorizations"`
				}
				if json.Unmarshal(a.Value, &wire) == nil {
					return standingChangeDecisionClass(nil, wire.Authorizations)
				}
			}
			return proto.SettingDecisionClass(a.Key, a.Action, false)
		}
		return ""
	})
}

func ownerActionItemDisplay(item ownerActionItem) (string, error) { return ownercard.ItemDisplay(item) }

func (s *Service) toolOwnerActionPrepare(ctx context.Context, machine, self string, args json.RawMessage) (string, error) {
	cfg := s.settings(ctx)
	script := mcpdedup.CodeWriteHash(ctx)
	persistent := script == "" && persistentOwnerActionCardsOn(cfg)
	if script == "" && !ownerReplyApprovalOn(cfg) {
		return "", errors.New("exact owner-reply approval is disabled in Settings")
	}
	book, err := s.ownerActions()
	if err != nil {
		return "", err
	}
	drafts, summary, id, err := ownercard.PrepareInput(args, script != "", s.ownerActionDrafts(ctx, machine, self, script != ""), ownerActionItemDecisionClass)
	if err != nil {
		return "", err
	}
	if id != "" {
		return book.PlanStatus(ctx, machine, self, id)
	}
	phrases, err := ownerApprovalPhrases(cfg)
	if err != nil {
		return "", err
	}
	batch, err := book.CreatePlan(ctx, machine, self, drafts, persistent, script)
	if err != nil {
		return "", err
	}
	items, batchIX, err := ownercard.BuildCards(batch, summary, phrases, s.lang(ctx), ownerActionItemDecisionClass)
	if err != nil {
		_ = book.CancelPending(context.Background(), batch.ID)
		return "", err
	}
	decided := false
	defer func() {
		if !decided && !persistent {
			_ = book.CancelPending(context.Background(), batch.ID)
			_ = s.syncOwnerActionBatch(context.Background(), batch.ID)
		}
	}()
	for _, ix := range items {
		if err := s.registerOwnerAction(ctx, ix); err != nil {
			return "", err
		}
	}
	syncCtx := context.WithoutCancel(ctx)
	resolution, err := s.waitOwnerActionBatch(ctx, batchIX)
	if err == nil && !resolution.Dismiss {
		if err := s.syncOwnerActionBatch(syncCtx, batch.ID); err != nil && !errors.Is(err, errNotPending) {
			return "", err
		}
	}
	if err != nil {
		return "", err
	}
	if resolution.Dismiss {
		if script != "" {
			return "", errors.New("the write plan closed without approval")
		}
		if persistent {
			return "The exact approval batch is still pending in the original conversation and channels. Do not execute any item until its approval arrives.", nil
		}
		return "The exact approval batch closed unanswered. Nothing was approved or executed.", nil
	}
	if resolution.Allow == nil {
		return "", errors.New("exact owner-action proposals accept only Allow or Deny")
	}
	if script != "" {
		allow, settled, err := book.ProposalOutcome(ctx, batch.ID, "")
		if err != nil || !settled {
			return "", errOwnerActionProof
		}
		decided = true
		return s.runCodePlan(ctx, book, batch, allow)
	}
	decided = true
	current, found, err := book.Batch(ctx, batch.ID)
	if err != nil || !found {
		return "", errors.New("the approved batch could not be read back")
	}
	if !*resolution.Allow {
		return ownercard.DenyInstruction(resolution.Message), nil
	}
	return ownercard.ApprovedInstructions(current), nil
}

// Both waiters observe the same published card. A quick reply can retire it
// before the original tool caller resumes; publishing its ID again would lose that reply.
func (s *Service) waitOwnerActionBatch(ctx context.Context, ix proto.Interaction) (proto.Resolution, error) {
	if mcpdedup.CodeWriteHash(ctx) != "" {
		return s.waitInteraction(ctx, ix)
	}
	type result struct {
		resolution proto.Resolution
		err        error
	}
	registered := make(chan *pending, 1)
	finished := make(chan result, 1)
	go func() {
		r, err := s.waitRegisteredInteraction(context.Background(), ix, nil, func(p *pending) { registered <- p })
		finished <- result{r, err}
	}()
	select {
	case outcome := <-finished:
		return outcome.resolution, outcome.err
	case p := <-registered:
		// An item decision may already be durable when the batch card is first published.
		err := s.syncOwnerActionBatch(context.WithoutCancel(ctx), ix.ApprovalBatchID)
		if err != nil && !errors.Is(err, errNotPending) {
			return proto.Resolution{}, err
		}
		return s.await(ctx, p)
	}
}

func ownerActionCardProof(ix proto.Interaction, source string) ownerReplyProof {
	return ownercard.CardProof(ix, source)
}

// claimOwnerProposal arbitrates the live card against timeout before the
// durable decision can commit. The persisting marker makes a timeout wait for
// the decision rather than recording a competing expiry.
func (s *Service) claimOwnerProposal(ix proto.Interaction, r proto.Resolution, expected *interactionExpectation) (*pending, error) {
	return s.claimOwnerProposalBy(ix, r, expected, "")
}

func (s *Service) claimOwnerProposalBy(ix proto.Interaction, r proto.Resolution, expected *interactionExpectation, by string) (*pending, error) {
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	p := s.fleet.interactions[ix.ID]
	occurrence := &interactionExpectation{occurrence: &ix}
	if p == nil || !ownerActionProposal(p.ix) || !occurrence.matches(p.ix) || !expected.matches(p.ix) || p.claimed || p.persisting != nil {
		return nil, errNotPending
	}
	p.claimed = true
	p.resolution = &r
	p.endedBy = by
	p.persisting = &questionPersistence{done: make(chan struct{})}
	p.persistenceErr = nil
	if p.resolved == nil {
		p.resolved = make(chan struct{})
	}
	p.answeredBy, p.answeredReason = r.AnsweredBy, r.Reason
	if r.AnsweredBy != "" {
		p.answeredWith = r.Answers
	}
	signalPersistenceWakeLocked(p)
	return p, nil
}

// releaseOwnerProposalClaim wakes timeout and duplicate answers after the
// durable decision. A rejected decision restores the unclaimed pending state;
// awaitOnce turns retry into a fresh arbitration instead of a false answer.
func (s *Service) releaseOwnerProposalClaim(p *pending, decisionErr error, retry bool) {
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	attempt := p.persisting
	if attempt == nil {
		return
	}
	if retry {
		p.claimed, p.resolution = false, nil
		p.answeredBy, p.answeredReason, p.answeredWith = "", "", nil
		p.endedBy = ""
		attempt.retry = true
	}
	attempt.err = decisionErr
	p.persisting = nil
	close(attempt.done)
	signalPersistenceWakeLocked(p)
}

// failOwnerProposalClaim wakes local waiters on service shutdown without
// exposing the provisional answer or allowing expiry to rewrite an uncertain
// durable outcome. The claimed card remains for restart reconciliation.
func (s *Service) failOwnerProposalClaim(p *pending, claimErr error) {
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	attempt := p.persisting
	if attempt == nil {
		return
	}
	p.resolution = nil
	p.answeredBy, p.answeredReason, p.answeredWith = "", "", nil
	p.persistenceErr = claimErr
	attempt.err = claimErr
	p.persisting = nil
	close(attempt.done)
	signalPersistenceWakeLocked(p)
}

func (s *Service) completeOwnerProposalClaim(p *pending, r proto.Resolution) {
	s.fleet.mu.Lock()
	p.resolution = &r
	p.answeredBy, p.answeredReason = r.AnsweredBy, r.Reason
	p.answeredWith = r.Answers
	by := p.endedBy
	s.fleet.mu.Unlock()
	status := endStatus(r)
	told := redacted(p.ix, r)
	if err := s.recordEndOccurrenceStrictBy(p.ix, status, by, &told); err != nil {
		s.logf("record owner-action proposal outcome: %v", err)
	}
	s.channelsEnded(p.ix, &told)
	go s.InteractionResolved(context.Background(), InteractionResolved{Interaction: p.ix, Resolution: told, Status: status})
	s.releaseOwnerProposalClaim(p, nil, false)
	close(p.resolved)
	select {
	case p.done <- r:
	default:
	}
	s.finishPending(p)
}

func ownerProposalDefinitiveError(err error) bool {
	return errors.Is(err, errOwnerActionProof) || errors.Is(err, errOwnerActionConflict)
}

// decideOwnerProposal reads the effective target state after every decision, including success. Another manager's
// first decision may have won, and a storage error does not prove that its write was not applied. The deny reason
// follows the event that won (ownercard.DenyMessage); a loser's reason is not attached.
func (s *Service) decideOwnerProposal(ctx context.Context, book *ownerActionBook, ix proto.Interaction, proof ownerReplyProof, allow bool, message string) (proto.Resolution, bool, error) {
	_, decisionErr := book.Decide(ctx, proof, allow)
	effective, settled, won, outcomeErr := book.DecisionOutcome(ctx, ix.ApprovalBatchID, ix.ApprovalItemID, proof.EventID)
	if outcomeErr == nil && settled {
		r := proto.Resolution{Allow: &effective, Reason: "exact owner-action decision " + ix.ApprovalBatchID, Message: ownercard.DenyMessage(effective, won, message)}
		return honest(ix, r), true, nil
	}
	if decisionErr != nil {
		return proto.Resolution{}, false, decisionErr
	}
	if outcomeErr != nil {
		return proto.Resolution{}, false, outcomeErr
	}
	return proto.Resolution{}, false, errors.New("owner-action decision left its target pending")
}

// reconcileOwnerProposalClaim keeps an uncertain storage outcome fail-closed.
// Only a definitive rejection with a still-pending durable target releases the
// claim for normal expiry/cancellation arbitration.
func (s *Service) reconcileOwnerProposalClaim(ix proto.Interaction, p *pending, proof ownerReplyProof, allow bool, message string) {
	unlockAdmission := s.lockInteractionAdmission(ix.ID)
	defer unlockAdmission()
	runCtx := s.runCtx()
	defer func() {
		if runCtx.Err() != nil {
			s.failOwnerProposalClaim(p, runCtx.Err())
		}
	}()
	for {
		s.fleet.mu.Lock()
		current := s.fleet.interactions[ix.ID] == p && p.claimed
		s.fleet.mu.Unlock()
		if !current {
			return
		}
		book, reconcileErr := s.ownerActions()
		var r proto.Resolution
		settled := false
		if reconcileErr == nil {
			ctx, cancel := context.WithTimeout(runCtx, historyTimeout)
			r, settled, reconcileErr = s.decideOwnerProposal(ctx, book, ix, proof, allow, message)
			cancel()
		}
		if settled {
			s.completeOwnerProposalClaim(p, r)
			if err := s.syncOwnerActionBatch(runCtx, ix.ApprovalBatchID); err != nil && runCtx.Err() == nil {
				s.logf("project reconciled owner-action decision: %v", err)
			}
			return
		}
		if ownerProposalDefinitiveError(reconcileErr) {
			s.releaseOwnerProposalClaim(p, reconcileErr, true)
			return
		}
		select {
		case <-runCtx.Done():
			return
		case <-time.After(cmp.Or(s.fleet.proposalRetry, 200*time.Millisecond)):
		}
	}
}

// resolveOwnerProposalAt binds the durable decision to the exact live
// occurrence. Admission excludes a replacement while the captured card is
// claimed and the book decides; projection then uses its own occurrence fence.
func (s *Service) resolveOwnerProposalAt(ctx context.Context, ix proto.Interaction, r proto.Resolution, proof ownerReplyProof, expected *interactionExpectation) error {
	if r.SelectedSender != "" {
		return errInvalidSenderSelection
	}
	if !ownerActionProposal(ix) || r.Allow == nil || r.Always || r.EditedText != "" || len(r.Values) > 0 {
		return errOwnerActionProof
	}
	proof.BatchID, proof.ItemID = ix.ApprovalBatchID, ix.ApprovalItemID
	book, err := s.ownerActions()
	if err != nil {
		return err
	}
	unlockAdmission := s.lockInteractionAdmission(ix.ID)
	admissionHeld := true
	defer func() {
		if admissionHeld {
			unlockAdmission()
		}
	}()
	r.ModeActor = nil // provenance is never taken from an answer body
	r = honest(ix, r)
	if r.Reason == "" {
		r.Reason = "exact owner-action decision " + ix.ApprovalBatchID
	}
	p, err := s.claimOwnerProposalBy(ix, r, expected, cmpOr(endedByOf("", &r), db.EndedBy(ctx)))
	if err != nil {
		return err
	}
	effective, settled, decisionErr := s.decideOwnerProposal(ctx, book, ix, proof, *r.Allow, r.Message)
	if !settled && !ownerProposalDefinitiveError(decisionErr) {
		// One immediate idempotent retry normally resolves a transient store
		// error without making the owner wait for background reconciliation.
		retryCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), historyTimeout)
		effective, settled, decisionErr = s.decideOwnerProposal(retryCtx, book, ix, proof, *r.Allow, r.Message)
		cancel()
	}
	if settled {
		s.completeOwnerProposalClaim(p, effective)
		admissionHeld = false
		unlockAdmission()
		return s.syncOwnerActionBatch(context.WithoutCancel(ctx), ix.ApprovalBatchID)
	}
	if ownerProposalDefinitiveError(decisionErr) {
		s.releaseOwnerProposalClaim(p, decisionErr, true)
		return decisionErr
	}
	go s.reconcileOwnerProposalClaim(ix, p, proof, *r.Allow, r.Message)
	return decisionErr
}

// syncOwnerActionBatch projects durable item decisions onto the original
// cards. It never executes an operation and is safe to call after a restart or
// a duplicate reply.
func (s *Service) syncOwnerActionBatch(ctx context.Context, batchID string) error {
	book, err := s.ownerActions()
	if err != nil {
		return err
	}
	batch, found, err := book.Batch(ctx, batchID)
	if err != nil {
		return err
	}
	if !found {
		return errOwnerActionProof
	}
	return ownercard.ProjectDecisions(batch, func(ix proto.Interaction, r proto.Resolution) error {
		expectation := &interactionExpectation{occurrence: &ix}
		current, pending := s.pendingIx(ix.ID)
		if !pending || !ownerActionProposal(current) || !expectation.matches(current) {
			return nil // a replacement is not the durable proposal's card
		}
		if err := s.resolveAnswerAt(ctx, ix.ID, r, true, nil, nil, expectation); err != nil && !errors.Is(err, errNotPending) {
			return err
		}
		return nil
	})
}
