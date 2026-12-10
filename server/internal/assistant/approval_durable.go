package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/externalbinding/externalbindingadapt"
	"github.com/nwverse/persona/server/internal/assistant/externalsourcestore"
	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// preparedApprovalStore is the durable storage seam for manager-owned prepared approvals (#21461).
type preparedApprovalStore interface {
	SavePreparedApproval(ctx context.Context, interactionID string, createdAt, expiresAt time.Time, family, toolName, machineID, sessionID, idempotencyToken string, envelope []byte) error
	UpdatePreparedApprovalExpiry(ctx context.Context, interactionID string, createdAt, expiresAt time.Time, envelope []byte) error
	GetPreparedApproval(ctx context.Context, interactionID string) (state string, createdAt, expiresAt time.Time, envelope []byte, found bool, err error)
	ClaimPreparedApprovalExecution(ctx context.Context, interactionID string, createdAt, now time.Time) (claimed bool, state string, err error)
	FinishPreparedApproval(ctx context.Context, interactionID string, createdAt time.Time, state string) error
	ScanPreparedApprovalsByState(ctx context.Context, state string, visit func(interactionID string, createdAt, expiresAt time.Time, envelope []byte) error) error
}

// extDurableExecutor is implemented by extmgr.Manager for extension-owned prepared approval families.
type extDurableExecutor interface {
	ExecuteDurableApproval(ctx context.Context, d approvalops.Durable, r proto.Resolution) (string, error)
}

// hubPreparedBridge is implemented by BusHub to apply or discard hub-retained settings across manager restarts.
type hubPreparedBridge interface {
	applyPreparedHub(ctx context.Context, interactionID string, r proto.Resolution) (string, error)
	discardPreparedHub(ctx context.Context, interactionID, status string)
}

type preparedExecutor func(ctx context.Context, d approvalops.Durable, r proto.Resolution) (string, error)
type preparedDiscarder func(ctx context.Context, d approvalops.Durable, status string)

type preparedExecutorEntry struct {
	execute preparedExecutor
	discard preparedDiscarder
}

type preparedExecutorBook struct {
	mu          sync.RWMutex
	initialized bool
	entries     map[string]preparedExecutorEntry
}

func (s *Service) ensurePreparedExecutorsLocked() {
	b := &s.preparedExec
	if b.initialized {
		return
	}
	b.initialized = true
	if b.entries == nil {
		b.entries = map[string]preparedExecutorEntry{}
	}
	b.entries[approvalops.FamilyAssistantSetting] = preparedExecutorEntry{execute: s.executeDurableAssistantSetting}
	b.entries[approvalops.FamilyExternalSources] = preparedExecutorEntry{execute: s.executeDurableExternalSources}
	b.entries[approvalops.FamilyRepositoryAdd] = preparedExecutorEntry{execute: s.executeDurableRepositoryAdd}
	b.entries[approvalops.FamilyMessageSend] = preparedExecutorEntry{
		execute: s.executeDurableMessageSend,
		discard: s.discardDurableMessageSend,
	}
	if _, ok := s.hub.(hubPreparedBridge); ok {
		b.entries[approvalops.FamilyHubSetting] = preparedExecutorEntry{
			execute: s.executeDurableHubSetting,
			discard: s.discardDurableHubSetting,
		}
	}
}

func (s *Service) setExtensionPreparedExecutor(e ExtensionTools) {
	b := &s.preparedExec
	b.mu.Lock()
	defer b.mu.Unlock()
	s.ensurePreparedExecutorsLocked()
	extFamilies := []string{
		approvalops.FamilyExtConnector,
		approvalops.FamilyExtSetting,
		approvalops.FamilyExtSubscription,
	}
	if exec, ok := e.(extDurableExecutor); ok {
		entry := preparedExecutorEntry{execute: exec.ExecuteDurableApproval}
		for _, family := range extFamilies {
			b.entries[family] = entry
		}
		return
	}
	for _, family := range extFamilies {
		delete(b.entries, family)
	}
}

func (s *Service) preparedExecutorFor(family string) (preparedExecutorEntry, bool) {
	b := &s.preparedExec
	b.mu.RLock()
	initialized := b.initialized
	var entry preparedExecutorEntry
	var ok bool
	if initialized {
		entry, ok = b.entries[family]
	}
	b.mu.RUnlock()
	if initialized {
		return entry, ok && entry.execute != nil
	}
	b.mu.Lock()
	s.ensurePreparedExecutorsLocked()
	entry, ok = b.entries[family]
	b.mu.Unlock()
	return entry, ok && entry.execute != nil
}

func (s *Service) hasPreparedExecutor(family string) bool {
	_, ok := s.preparedExecutorFor(family)
	return ok
}

func sameDurableOccurrence(d approvalops.Durable, ix proto.Interaction) bool {
	if d.InteractionID() != "" && d.InteractionID() != ix.ID {
		return false
	}
	if d.MachineID() != ix.MachineID || d.SessionID() != ix.SessionID {
		return false
	}
	if !d.CreatedAt().IsZero() && !ix.CreatedAt.IsZero() {
		return d.CreatedAt().Equal(ix.CreatedAt)
	}
	return true
}

func sameTimestampMicro(a, b time.Time) bool {
	return a.UTC().Truncate(time.Microsecond).Equal(b.UTC().Truncate(time.Microsecond))
}

func durableTerminalState(status string) string {
	switch status {
	case "resolved":
		return db.PreparedApprovalCompleted
	case "denied":
		return db.PreparedApprovalDenied
	case "expired":
		return db.PreparedApprovalExpired
	case "failed":
		return db.PreparedApprovalFailed
	default:
		return db.PreparedApprovalCancelled
	}
}

// persistPreparedApproval validates and persists a durable descriptor before the
// pending card is recorded in interactions. On failure or unsupported store, it
// returns (nil, false) so the card falls back to non-resumable in-process mode.
func (s *Service) persistPreparedApproval(ctx context.Context, ix proto.Interaction, op approvalops.Operation) (*approvalops.Durable, bool) {
	if op.Durable == nil {
		return nil, false
	}
	st, ok := s.store().(preparedApprovalStore)
	if !ok {
		return nil, false
	}
	d := *op.Durable
	if !s.hasPreparedExecutor(d.Family()) {
		return nil, false
	}
	d = d.WithOrigin(cmp.Or(d.MachineID(), ix.MachineID), cmp.Or(d.SessionID(), ix.SessionID)).
		WithPolicy(cmp.Or(d.DecisionClass(), ix.DecisionClass), d.Private() || ix.Private, d.Redacted()).
		WithOccurrence(ix.ID, ix.CreatedAt, ix.ExpiresAt).
		WithOutcomeText(
			cmp.Or(d.Replacement(), op.Replacement),
			cmp.Or(d.Denied(), op.Denied),
			cmp.Or(d.Unanswered(), op.Unanswered),
		)
	if d.IdempotencyToken() == "" {
		d = d.WithIdempotencyToken("prep:" + ix.ID + ":" + ix.CreatedAt.UTC().Format(time.RFC3339Nano))
	}
	envelope, err := json.Marshal(d)
	if err != nil {
		s.logf("durable approval %s: marshal refused: %v", ix.ID, err)
		return nil, false
	}
	writeCtx, cancel := context.WithTimeout(ctx, historyTimeout)
	defer cancel()
	if err := st.SavePreparedApproval(writeCtx, ix.ID, ix.CreatedAt, ix.ExpiresAt,
		d.Family(), d.ToolName(), d.MachineID(), d.SessionID(), d.IdempotencyToken(), envelope); err != nil {
		s.logf("durable approval %s: save failed: %v", ix.ID, err)
		return nil, false
	}
	return &d, true
}

func (s *Service) updatePreparedApprovalExpiry(ctx context.Context, p *pending, deadline time.Time) error {
	s.fleet.mu.Lock()
	if p == nil || p.prepared == nil || p.prepared.durable == nil {
		s.fleet.mu.Unlock()
		return nil
	}
	d := *p.prepared.durable
	ix := p.ix
	s.fleet.mu.Unlock()

	st, ok := s.store().(preparedApprovalStore)
	if !ok {
		return nil
	}
	updated := d.WithExpiresAt(deadline)
	envelope, err := json.Marshal(updated)
	if err != nil {
		return err
	}
	writeCtx, cancel := context.WithTimeout(ctx, historyTimeout)
	defer cancel()
	if err := st.UpdatePreparedApprovalExpiry(writeCtx, ix.ID, ix.CreatedAt, deadline, envelope); err != nil {
		return err
	}
	s.fleet.mu.Lock()
	if p.prepared != nil && p.prepared.durable != nil {
		p.prepared.durable = &updated
	}
	s.fleet.mu.Unlock()
	return nil
}

func (s *Service) claimPreparedApprovalExecution(ctx context.Context, ix proto.Interaction, d *approvalops.Durable) error {
	if d == nil {
		return nil
	}
	st, ok := s.store().(preparedApprovalStore)
	if !ok {
		return nil
	}
	claimCtx, cancel := context.WithTimeout(ctx, historyTimeout)
	defer cancel()
	claimed, state, err := st.ClaimPreparedApprovalExecution(claimCtx, ix.ID, ix.CreatedAt, time.Now().UTC())
	if err != nil {
		return fmt.Errorf("%w: claim durable approval execution: %v", approvalops.ErrNotApplied, err)
	}
	if claimed {
		return nil
	}
	if state == db.PreparedApprovalExecuting || state == db.PreparedApprovalFailed {
		return fmt.Errorf("%w: durable approval state is %s", errApprovalExecutionUncertain, state)
	}
	return fmt.Errorf("%w: durable approval is no longer claimable (%s)", approvalops.ErrNotApplied, cmp.Or(state, "missing"))
}

func (s *Service) finishPreparedApprovalStore(ctx context.Context, ix proto.Interaction, d *approvalops.Durable, state string) {
	if d == nil {
		return
	}
	st, ok := s.store().(preparedApprovalStore)
	if !ok {
		return
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), historyTimeout)
	defer cancel()
	if err := st.FinishPreparedApproval(writeCtx, ix.ID, ix.CreatedAt, state); err != nil {
		s.logf("finish prepared approval %s (%s): %v", ix.ID, state, err)
	}
}

func (s *Service) finishExpiredDurableIfPresent(ctx context.Context, ix proto.Interaction) {
	st, ok := s.store().(preparedApprovalStore)
	if !ok {
		return
	}
	readCtx, cancel := context.WithTimeout(ctx, historyTimeout)
	state, createdAt, expiresAt, envelope, found, err := st.GetPreparedApproval(readCtx, ix.ID)
	cancel()
	if err != nil || !found || state != db.PreparedApprovalPending {
		return
	}
	var d approvalops.Durable
	if json.Unmarshal(envelope, &d) == nil {
		if !ix.CreatedAt.IsZero() && !d.CreatedAt().IsZero() && !d.CreatedAt().Equal(ix.CreatedAt) {
			return
		}
	} else if !ix.CreatedAt.IsZero() && !sameTimestampMicro(createdAt, ix.CreatedAt) {
		return
	}
	targetState := db.PreparedApprovalCancelled
	if !expiresAt.After(time.Now()) {
		targetState = db.PreparedApprovalExpired
	}
	writeCtx, cancel := context.WithTimeout(ctx, historyTimeout)
	_ = st.FinishPreparedApproval(writeCtx, ix.ID, createdAt, targetState)
	cancel()
}

// reconcileInterruptedPreparedApprovals scans prepared_approvals rows left in
// 'executing' by a previous manager crash. It NEVER re-executes them: it marks
// each row and its interaction 'failed' (uncertain outcome), withdraws the card
// from apps, and queues a durable notice to the originating conversation.
func (s *Service) reconcileInterruptedPreparedApprovals(ctx context.Context) {
	st, ok := s.store().(preparedApprovalStore)
	if !ok {
		return
	}
	type interruptedRow struct {
		id        string
		createdAt time.Time
		envelope  []byte
	}
	var rows []interruptedRow
	readCtx, cancel := context.WithTimeout(ctx, historyTimeout)
	err := st.ScanPreparedApprovalsByState(readCtx, db.PreparedApprovalExecuting, func(id string, createdAt, _ time.Time, envelope []byte) error {
		rows = append(rows, interruptedRow{id: id, createdAt: createdAt, envelope: append([]byte(nil), envelope...)})
		return nil
	})
	cancel()
	if err != nil {
		s.logf("scan interrupted prepared approvals: %v", err)
		return
	}
	for _, row := range rows {
		var d approvalops.Durable
		hasDurable := json.Unmarshal(row.envelope, &d) == nil

		// Never touch an execution actively owned by this live manager process.
		s.fleet.mu.Lock()
		p := s.fleet.interactions[row.id]
		ownedByLive := p != nil && p.prepared != nil && p.prepared.durable != nil &&
			(sameTimestampMicro(p.ix.CreatedAt, row.createdAt) || (hasDurable && p.ix.CreatedAt.Equal(d.CreatedAt())))
		s.fleet.mu.Unlock()
		if ownedByLive {
			continue
		}

		writeCtx, cancel := context.WithTimeout(ctx, historyTimeout)
		finErr := st.FinishPreparedApproval(writeCtx, row.id, row.createdAt, db.PreparedApprovalFailed)
		cancel()
		if finErr != nil {
			s.logf("mark interrupted prepared approval %s failed: %v", row.id, finErr)
			continue
		}

		ix := proto.Interaction{
			ID:        row.id,
			Kind:      proto.IxPermission,
			CreatedAt: row.createdAt,
		}
		if hasDurable {
			ix.MachineID = d.MachineID()
			ix.SessionID = d.SessionID()
			ix.ToolName = d.ToolName()
			ix.DecisionClass = d.DecisionClass()
			ix.Private = d.Private()
			if !d.CreatedAt().IsZero() {
				ix.CreatedAt = d.CreatedAt()
			}
		}
		if recStore, ok := s.store().(interactionRecorder); ok {
			rcCtx, rcCancel := context.WithTimeout(ctx, historyTimeout)
			rec, rcErr := recStore.InteractionRecord(rcCtx, row.id)
			rcCancel()
			if rcErr == nil && rec != nil && sameTimestampMicro(rec.Interaction.CreatedAt, row.createdAt) {
				ix = rec.Interaction
			}
		}
		r := proto.Resolution{Dismiss: true, Reason: "assistant_restarted"}
		histErr := s.recordEndOccurrenceStrictBy(ix, "failed", db.EndedByCleared, &r)
		s.tellResolved(assistantwire.FleetResolved{ID: assistantwire.FleetResolvedID(ix.ID), CreatedAt: ix.CreatedAt})
		if ix.MachineID != "" && ix.SessionID != "" {
			s.approvalJournalFinished(ctx, ix, "failed",
				"The assistant restarted while the approved operation was executing. Its execution outcome is uncertain: check current state before retrying; do not assume it applied or that nothing changed.",
				histErr == nil)
		}
	}
}

func (s *Service) ownsDurableWaiting(entry approvalJournalEntry) bool {
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	p := s.fleet.interactions[entry.ID]
	return p != nil && p.prepared != nil && p.prepared.durable != nil && p.prepared.waiting && entry.matchesStored(p.ix)
}

func (s *Service) retainDurableWaiting(ctx context.Context, entry approvalJournalEntry) (bool, error) {
	if s.ownsDurableWaiting(entry) {
		return true, nil
	}
	st, ok := s.store().(preparedApprovalStore)
	if !ok {
		return false, nil
	}
	recorder, ok := s.store().(interactionRecorder)
	if !ok {
		return false, nil
	}
	readCtx, cancel := context.WithTimeout(ctx, historyTimeout)
	defer cancel()
	state, createdAt, expiresAt, envelope, found, err := st.GetPreparedApproval(readCtx, entry.ID)
	if err != nil {
		return false, err
	}
	if !found || state != db.PreparedApprovalPending {
		return false, nil
	}
	var d approvalops.Durable
	if err := json.Unmarshal(envelope, &d); err != nil {
		return false, nil
	}
	if !entry.CreatedAt.IsZero() && !d.CreatedAt().Equal(entry.CreatedAt) && !sameTimestampMicro(createdAt, entry.CreatedAt) {
		return false, nil
	}
	if !s.hasPreparedExecutor(d.Family()) {
		return false, nil
	}
	now := time.Now()
	if !expiresAt.After(now) {
		return false, nil
	}
	rec, err := recorder.InteractionRecord(readCtx, entry.ID)
	if err != nil {
		return false, err
	}
	if rec != nil && rec.Status == "pending" && rec.Interaction.Resumable && rec.Interaction.ExpiresAt.After(now) &&
		sameDurableOccurrence(d, rec.Interaction) {
		return true, nil
	}
	return s.ownsDurableWaiting(entry), nil
}

type durableRestoreSnapshot struct {
	found        bool
	state        string
	createdAt    time.Time
	expiresAt    time.Time
	durable      approvalops.Durable
	validDurable bool
	hasJournal   bool
}

func (s *Service) readDurableApprovalForRestore(ctx context.Context, store Store, ix proto.Interaction) (durableRestoreSnapshot, error) {
	if ix.Detachable || ix.Kind != proto.IxPermission || !ix.Resumable || outboundSettingsCard(ix) || ownerActionProposal(ix) {
		return durableRestoreSnapshot{}, nil
	}
	st, ok := store.(preparedApprovalStore)
	if !ok {
		return durableRestoreSnapshot{}, nil
	}
	readCtx, cancel := context.WithTimeout(ctx, historyTimeout)
	state, createdAt, expiresAt, envelope, found, err := st.GetPreparedApproval(readCtx, ix.ID)
	cancel()
	if err != nil {
		return durableRestoreSnapshot{}, err
	}
	if !found {
		return durableRestoreSnapshot{}, nil
	}
	snap := durableRestoreSnapshot{
		found:     true,
		state:     state,
		createdAt: createdAt,
		expiresAt: expiresAt,
	}
	if err := json.Unmarshal(envelope, &snap.durable); err == nil {
		snap.validDurable = true
	}
	jCtx, jCancel := context.WithTimeout(ctx, historyTimeout)
	_, hasJournal, jErr := s.approvalJournalRecord(jCtx, ix)
	jCancel()
	if jErr != nil {
		return durableRestoreSnapshot{}, jErr
	}
	snap.hasJournal = hasJournal
	return snap, nil
}

// prepareRestoredDurableLocked rehydrates a pending durable prepared card under
// s.fleet.mu. It returns (keep, promotePreDetachDeadline, needsCleanup).
func (s *Service) prepareRestoredDurableLocked(p *pending, stored proto.Interaction, snap durableRestoreSnapshot) (keep bool, promoteDeadline time.Time, cleanupState string) {
	if !snap.found {
		return true, time.Time{}, ""
	}
	// If the durable row belongs to an older occurrence under a reused ID, ignore it.
	if snap.validDurable && !snap.durable.CreatedAt().IsZero() && !snap.durable.CreatedAt().Equal(stored.CreatedAt) {
		return true, time.Time{}, ""
	}
	if !snap.validDurable && !sameTimestampMicro(snap.createdAt, stored.CreatedAt) {
		return true, time.Time{}, ""
	}
	if snap.state != db.PreparedApprovalPending {
		// Interrupted 'executing' or already-terminal row: never restore as pending.
		return false, time.Time{}, snap.state
	}
	now := time.Now()
	if !snap.validDurable || !sameDurableOccurrence(snap.durable, stored) {
		return false, time.Time{}, db.PreparedApprovalCancelled
	}
	execEntry, hasExec := s.preparedExecutorFor(snap.durable.Family())
	if !hasExec {
		return false, time.Time{}, db.PreparedApprovalCancelled
	}
	if !snap.expiresAt.After(now) || !stored.ExpiresAt.After(now) {
		return false, time.Time{}, db.PreparedApprovalExpired
	}

	effectiveDeadline := stored.ExpiresAt.UTC()
	durableExpires := snap.expiresAt.UTC()
	if !snap.durable.ExpiresAt().IsZero() && sameTimestampMicro(snap.durable.ExpiresAt(), snap.expiresAt) {
		durableExpires = snap.durable.ExpiresAt().UTC()
	}
	if durableExpires.Before(effectiveDeadline) {
		effectiveDeadline = durableExpires
	}
	// If the manager restarted during the initial 75s wait (before detach wrote a
	// journal entry), promote to the remaining 24h window from original creation
	// so the card still lasts 24h total without resetting after subsequent restarts.
	if !snap.hasJournal && approvalWaitingWindow > 0 && !stored.CreatedAt.IsZero() {
		target := stored.CreatedAt.Add(approvalWaitingWindow).UTC()
		if target.After(effectiveDeadline) && target.After(now) {
			effectiveDeadline = target
			promoteDeadline = target
		}
	}

	durableCopy := snap.durable.WithExpiresAt(effectiveDeadline)
	runCtx := s.runCtx()
	op := approvalops.Operation{
		Replacement: durableCopy.Replacement(),
		Denied:      durableCopy.Denied(),
		Unanswered:  durableCopy.Unanswered(),
		Durable:     &durableCopy,
		Apply: func(applyCtx context.Context, r proto.Resolution) (string, error) {
			return execEntry.execute(applyCtx, durableCopy, r)
		},
	}
	if execEntry.discard != nil {
		op.Discard = func(discardCtx context.Context, status string) {
			execEntry.discard(discardCtx, durableCopy, status)
		}
	}

	p.ix.CanClarify = true
	p.ix.ExpiresAt = effectiveDeadline
	p.ix.Private = p.ix.Private || durableCopy.Private()
	a := &preparedApproval{
		op:               op,
		durable:          &durableCopy,
		caller:           runCtx,
		release:          make(chan struct{}),
		deliveries:       map[string]clarifyDelivery{},
		clarified:        true,
		waiting:          true,
		decisionDeadline: effectiveDeadline,
	}
	close(a.release)
	p.prepared = a
	a.decisionTimer = time.AfterFunc(max(0, time.Until(effectiveDeadline)), func() {
		if runCtx.Err() == nil {
			s.expirePreparedGen(p, 0)
		}
	})
	s.armPreparedStaleTimerLocked(p)
	return true, promoteDeadline, ""
}

// finalizeUnrestoredDurable reconciles a durable card that could not be restored
// (expired while down, unsupported version, or already terminal in prepared_approvals).
func (s *Service) finalizeUnrestoredDurable(ctx context.Context, ix proto.Interaction, snap durableRestoreSnapshot, state string) {
	if state == db.PreparedApprovalExecuting {
		s.reconcileInterruptedPreparedApprovals(ctx)
		return
	}
	if st, ok := s.store().(preparedApprovalStore); ok && snap.state == db.PreparedApprovalPending {
		writeCtx, cancel := context.WithTimeout(ctx, historyTimeout)
		_ = st.FinishPreparedApproval(writeCtx, ix.ID, snap.createdAt, state)
		cancel()
	}
	historyStatus := "cancelled"
	journalStatus := "cancelled"
	res := proto.Resolution{Dismiss: true, Reason: "assistant_restarted"}
	notice := approvalRestartCancelledText
	switch state {
	case db.PreparedApprovalExpired:
		historyStatus = "expired"
		journalStatus = "expired"
		res = proto.Resolution{Dismiss: true, Reason: proto.DismissedExpired}
		notice = "The approval window ended before the owner answered; nothing was executed."
	case db.PreparedApprovalFailed:
		historyStatus = "failed"
		journalStatus = "failed"
		notice = "The assistant restarted while the approved operation was executing. Its execution outcome is uncertain: check current state before retrying; do not assume it applied or that nothing changed."
	case db.PreparedApprovalCompleted:
		historyStatus = "resolved"
		journalStatus = "resolved"
		allow := true
		res = proto.Resolution{Allow: &allow}
	case db.PreparedApprovalDenied:
		historyStatus = "resolved"
		journalStatus = "denied"
		allow := false
		res = proto.Resolution{Allow: &allow}
	}
	histErr := s.recordEndOccurrenceStrictBy(ix, historyStatus, endedByOf(historyStatus, &res), &res)
	s.tellResolved(assistantwire.FleetResolved{ID: assistantwire.FleetResolvedID(ix.ID), CreatedAt: ix.CreatedAt})
	if snap.hasJournal && ix.MachineID != "" && ix.SessionID != "" &&
		(state == db.PreparedApprovalExpired || state == db.PreparedApprovalCancelled || state == db.PreparedApprovalFailed) {
		s.approvalJournalFinished(ctx, ix, journalStatus, notice, histErr == nil)
	}
}

// ---- Assistant durable builders and deterministic executors ----

type assistantSettingDurableArgs struct {
	Action string          `json:"action"`
	Key    string          `json:"key"`
	Value  json.RawMessage `json:"value,omitempty"`
}

type assistantSettingDurableMeta struct {
	Lang                string `json:"lang"`
	Proposal            string `json:"proposal"`
	ExpectedDigest      string `json:"expected_digest"`
	ApplyChecksProposal bool   `json:"apply_checks_proposal,omitempty"`
}

func (s *Service) buildAssistantSettingDurable(
	call ToolCall,
	toolName, action, key string,
	value json.RawMessage,
	lang i18n.Lang,
	proposal, expectedDigest string,
	sensitive, applyChecksProposal bool,
	card proto.Interaction,
	replacement, denied, unanswered string,
) *approvalops.Durable {
	if sensitive {
		return nil
	}
	rawArgs, err := json.Marshal(assistantSettingDurableArgs{Action: action, Key: key, Value: value})
	if err != nil {
		return nil
	}
	d, err := approvalops.NewDurable(approvalops.FamilyAssistantSetting, toolName, rawArgs)
	if err != nil {
		return nil
	}
	d, err = d.WithMeta(assistantSettingDurableMeta{
		Lang:                string(lang),
		Proposal:            proposal,
		ExpectedDigest:      expectedDigest,
		ApplyChecksProposal: applyChecksProposal,
	})
	if err != nil {
		return nil
	}
	d = d.WithOrigin(call.MachineID, call.SessionID).
		WithPolicy(card.DecisionClass, card.Private, false).
		WithOccurrence(card.ID, card.CreatedAt, card.ExpiresAt).
		WithOutcomeText(replacement, denied, unanswered)
	return &d
}

func (s *Service) executeDurableAssistantSetting(ctx context.Context, d approvalops.Durable, r proto.Resolution) (string, error) {
	if !r.UserAllowed() || (d.Private() && r.Remembered) {
		return "", fmt.Errorf("%w: owner confirmation is required", approvalops.ErrNotApplied)
	}
	var a assistantSettingDurableArgs
	if err := json.Unmarshal(d.CanonicalArgs(), &a); err != nil {
		return "", fmt.Errorf("%w: invalid durable setting arguments: %v", approvalops.ErrNotApplied, err)
	}
	var meta assistantSettingDurableMeta
	if err := json.Unmarshal(d.Meta(), &meta); err != nil || meta.Proposal == "" {
		return "", fmt.Errorf("%w: invalid durable setting metadata", approvalops.ErrNotApplied)
	}
	call := ToolCall{MachineID: d.MachineID(), SessionID: d.SessionID(), Name: d.ToolName()}
	if a.Action == settings.BatchAction && len(a.Value) > 0 {
		req, err := settings.ParseBatchDurable(a.Value)
		if err != nil {
			return "", fmt.Errorf("%w: invalid durable batch setting arguments", approvalops.ErrNotApplied)
		}
		l := i18n.Lang(meta.Lang)
		if l == "" {
			l = s.lang(ctx)
		}
		return settings.ApplyBatch(ctx, req, l, s.batchSettingsHooks(call), nil, meta.Proposal, meta.ExpectedDigest)
	}
	if err := s.checkPersonaSettingLocation(ctx, call, personaSettingsInput{Action: a.Action, Key: a.Key, Value: a.Value}); err != nil {
		return "", fmt.Errorf("%w: %v", approvalops.ErrNotApplied, err)
	}
	o, found, err := s.lookupManagedOwnSetting(ctx, a.Key)
	if err != nil {
		return "", fmt.Errorf("%w: %v", approvalops.ErrNotApplied, err)
	}
	if !found {
		return "", approvalops.ErrStale
	}
	fresh, err := s.prepareOwnSettingAction(ctx, o, a.Action, a.Value)
	if err != nil {
		return "", fmt.Errorf("%w: validate the approved operation against current state: %v", approvalops.ErrNotApplied, err)
	}
	if fresh == nil || fresh.apply == nil {
		return "", approvalops.ErrStale
	}
	l := i18n.Lang(meta.Lang)
	if l == "" {
		l = s.lang(ctx)
	}
	freshProposal := fresh.card(l)
	if freshProposal != meta.Proposal || fresh.effectiveDigest(o.Key, a.Action, freshProposal) != meta.ExpectedDigest {
		return "", approvalops.ErrStale
	}
	return fresh.apply(ctx)
}

type externalSourcesDurableMeta struct {
	BeforePolicy  *assistantwire.ExternalScopedPolicy `json:"before_policy,omitempty"`
	BeforeBinding *assistantwire.ExternalBinding      `json:"before_binding,omitempty"`
}

func buildExternalSourcesDurable(
	call ToolCall,
	in *externalSourcesWriteInput,
	before any,
	card proto.Interaction,
	denied string,
) *approvalops.Durable {
	rawArgs, err := json.Marshal(in)
	if err != nil {
		return nil
	}
	var meta externalSourcesDurableMeta
	switch b := before.(type) {
	case assistantwire.ExternalScopedPolicy:
		meta.BeforePolicy = &b
	case *assistantwire.ExternalBinding:
		meta.BeforeBinding = b
	}
	d, err := approvalops.NewDurable(approvalops.FamilyExternalSources, externalSourcesWriteTool, rawArgs)
	if err != nil {
		return nil
	}
	d, err = d.WithMeta(meta)
	if err != nil {
		return nil
	}
	d = d.WithOrigin(call.MachineID, call.SessionID).
		WithPolicy(card.DecisionClass, card.Private, false).
		WithOccurrence(card.ID, card.CreatedAt, card.ExpiresAt).
		WithOutcomeText("", denied, "")
	return &d
}

func (s *Service) executeDurableExternalSources(ctx context.Context, d approvalops.Durable, r proto.Resolution) (string, error) {
	if !r.UserAllowed() || (d.Private() && r.Remembered) {
		return "", fmt.Errorf("%w: owner confirmation is required", approvalops.ErrNotApplied)
	}
	if !s.externalSourceToolCaller(ctx, d.MachineID(), d.SessionID()) {
		return "", approvalops.ErrStale
	}
	store, ok := s.store().(externalSourceChangeStore)
	if !ok {
		return "", fmt.Errorf("%w: external source routing is unavailable", approvalops.ErrNotApplied)
	}
	var in externalSourcesWriteInput
	if err := json.Unmarshal(d.CanonicalArgs(), &in); err != nil {
		return "", fmt.Errorf("%w: invalid external source arguments: %v", approvalops.ErrNotApplied, err)
	}
	var meta externalSourcesDurableMeta
	if err := json.Unmarshal(d.Meta(), &meta); err != nil {
		return "", fmt.Errorf("%w: invalid external source metadata: %v", approvalops.ErrNotApplied, err)
	}
	if in.TargetID != "" {
		if err := s.checkExternalTarget(ctx, in.TargetKind, in.TargetID); err != nil {
			return "", fmt.Errorf("%w: %v", approvalops.ErrNotApplied, err)
		}
	}
	var (
		saved  any
		before any
		err    error
	)
	switch in.Action {
	case "set_policy":
		if in.Ref == nil || in.Policy == nil || meta.BeforePolicy == nil {
			return "", fmt.Errorf("%w: incomplete external policy proposal", approvalops.ErrNotApplied)
		}
		path, pErr := externalbindingadapt.Path(*in.Ref)
		if pErr != nil {
			return "", fmt.Errorf("%w: %v", approvalops.ErrNotApplied, pErr)
		}
		pol, pErr := externalbindingadapt.Policy(*in.Policy)
		if pErr != nil {
			return "", fmt.Errorf("%w: %v", approvalops.ErrNotApplied, pErr)
		}
		row := assistantwire.ExternalScopedPolicy{ExternalRef: path[0], Policy: pol}
		before = *meta.BeforePolicy
		saved, err = row, store.ChangeExternalSourcePolicy(ctx, row, meta.BeforePolicy.Policy)
	case "create_binding":
		if in.Ref == nil {
			return "", fmt.Errorf("%w: incomplete external binding proposal", approvalops.ErrNotApplied)
		}
		binding := assistantwire.ExternalBindingInput{ExternalRef: *in.Ref, TargetKind: in.TargetKind, TargetID: in.TargetID}
		if in.Policy != nil {
			binding.Policy = *in.Policy
		}
		normalized, nErr := externalbindingadapt.Binding(binding)
		if nErr != nil {
			return "", fmt.Errorf("%w: %v", approvalops.ErrNotApplied, nErr)
		}
		saved, err = store.CreateExternalBinding(ctx, normalized)
	case "update_binding":
		if in.Ref == nil || in.ID == "" || meta.BeforeBinding == nil {
			return "", fmt.Errorf("%w: incomplete external binding update proposal", approvalops.ErrNotApplied)
		}
		binding := assistantwire.ExternalBindingInput{ExternalRef: *in.Ref, TargetKind: in.TargetKind, TargetID: in.TargetID}
		if in.Policy != nil {
			binding.Policy = *in.Policy
		}
		normalized, nErr := externalbindingadapt.Binding(binding)
		if nErr != nil {
			return "", fmt.Errorf("%w: %v", approvalops.ErrNotApplied, nErr)
		}
		before = meta.BeforeBinding
		saved, err = assistantwire.ExternalBinding{ID: in.ID, ExternalBindingInput: normalized},
			store.ChangeExternalBinding(ctx, *meta.BeforeBinding, &normalized)
	case "delete_binding":
		if in.ID == "" || meta.BeforeBinding == nil {
			return "", fmt.Errorf("%w: incomplete external binding delete proposal", approvalops.ErrNotApplied)
		}
		before = meta.BeforeBinding
		saved, err = nil, store.ChangeExternalBinding(ctx, *meta.BeforeBinding, nil)
	default:
		return "", fmt.Errorf("%w: unknown external source action %q", approvalops.ErrNotApplied, in.Action)
	}
	switch {
	case errors.Is(err, externalsourcestore.ErrChangeStale):
		return "", approvalops.ErrStale
	case errors.Is(err, externalsourcestore.ErrBindingExists), errors.Is(err, db.ErrTodoNotFound):
		return "", fmt.Errorf("%w: %v", approvalops.ErrNotApplied, err)
	case err != nil:
		return "", err
	}
	text, err := json.Marshal(map[string]any{"saved": saved, "previous": before})
	return string(text), err
}

type repositoryAddDurableMeta struct {
	Binding RepositoryBinding `json:"binding"`
}

func buildRepositoryAddDurable(
	machine, session, tool string,
	in repositorySaveRequest,
	binding RepositoryBinding,
	card proto.Interaction,
	replacement, denied, unanswered string,
) *approvalops.Durable {
	rawArgs, err := json.Marshal(in)
	if err != nil {
		return nil
	}
	d, err := approvalops.NewDurable(approvalops.FamilyRepositoryAdd, tool, rawArgs)
	if err != nil {
		return nil
	}
	d, err = d.WithMeta(repositoryAddDurableMeta{Binding: binding})
	if err != nil {
		return nil
	}
	d = d.WithOrigin(machine, session).
		WithPolicy(card.DecisionClass, card.Private, false).
		WithOccurrence(card.ID, card.CreatedAt, card.ExpiresAt).
		WithOutcomeText(replacement, denied, unanswered)
	return &d
}

func (s *Service) executeDurableRepositoryAdd(ctx context.Context, d approvalops.Durable, r proto.Resolution) (string, error) {
	if !r.UserAllowed() || (d.Private() && r.Remembered) {
		return "", fmt.Errorf("%w: owner confirmation is required", approvalops.ErrNotApplied)
	}
	var meta repositoryAddDurableMeta
	if err := json.Unmarshal(d.Meta(), &meta); err != nil {
		return "", fmt.Errorf("%w: invalid repository durable metadata: %v", approvalops.ErrNotApplied, err)
	}
	saved, err := s.saveRepository(ctx, "", meta.Binding)
	if errors.Is(err, repositoryProblem("duplicate")) {
		return "", approvalops.ErrStale
	}
	if err != nil {
		return "", s.repositoryToolError(ctx, err)
	}
	out, err := json.Marshal(struct {
		repositoryBindingView
		RepoID repository.RepositoryID `json:"repo_id"`
	}{saved.view(), repository.RepositoryID(saved.ID)})
	return string(out), err
}

type messageSendInput struct {
	Channel        string                 `json:"channel"`
	Target         string                 `json:"target"`
	Text           string                 `json:"text"`
	Mentions       []outboundtext.Mention `json:"mentions,omitempty"`
	ReplyTo        string                 `json:"reply_to,omitempty"`
	ReplyInThread  bool                   `json:"reply_in_thread,omitempty"`
	SourceAccount  string                 `json:"source_account,omitempty"`
	Key            string                 `json:"idempotency_key"`
	MsgType        string                 `json:"msg_type,omitempty"`
	SingleAsk      string                 `json:"single_ask,omitempty"`
	SourceFacts    []string               `json:"source_facts,omitempty"`
	PriorThreadRef string                 `json:"prior_thread_ref,omitempty"`
	AllowLong      bool                   `json:"allow_long,omitempty"`
}

type messageSendDurableMeta struct {
	SendID               string                              `json:"send_id"`
	Identity             string                              `json:"identity"`
	Scenario             string                              `json:"scenario"`
	PlainBotGroupRequest bool                                `json:"plain_bot_group_request,omitempty"`
	NeedsPrivacyReview   bool                                `json:"needs_privacy_review,omitempty"`
	PrepHasCapOutbound   bool                                `json:"prep_has_cap_outbound,omitempty"`
	PrepErr              bool                                `json:"prep_err,omitempty"`
	DefaultSender        proto.SenderKey                     `json:"default_sender,omitempty"`
	PrepOptions          []assistantwire.InboxOutboundOption `json:"prep_options,omitempty"`
	PrepCanonicalTargets []string                            `json:"prep_canonical_targets,omitempty"`
	LintReport           *proto.VoiceLintReport              `json:"lint_report,omitempty"`
	TelemetryLintReport  *proto.VoiceLintReport              `json:"telemetry_lint_report,omitempty"`
	DraftSHA256          string                              `json:"draft_sha256,omitempty"`
	SourceFacts          string                              `json:"source_facts,omitempty"`
}

func buildMessageSendDurable(
	machine, session string,
	in messageSendInput,
	meta messageSendDurableMeta,
	ix proto.Interaction,
	replacement, denied, unanswered string,
) *approvalops.Durable {
	rawArgs, err := json.Marshal(in)
	if err != nil {
		return nil
	}
	d, err := approvalops.NewDurable(approvalops.FamilyMessageSend, "message_send", rawArgs)
	if err != nil {
		return nil
	}
	d, err = d.WithMeta(meta)
	if err != nil {
		return nil
	}
	d = d.WithOrigin(machine, session).
		WithPolicy(ix.DecisionClass, ix.Private || meta.NeedsPrivacyReview, false).
		WithOccurrence(ix.ID, ix.CreatedAt, ix.ExpiresAt).
		WithIdempotencyToken(meta.SendID+":"+ix.ID).
		WithOutcomeText(replacement, denied, unanswered)
	return &d
}

func (s *Service) recordMessageSendDecline(ctx context.Context, machine, session, cardID string, in messageSendInput, meta messageSendDurableMeta) {
	if !meta.PlainBotGroupRequest || meta.NeedsPrivacyReview {
		return
	}
	reset := map[string]bool{in.Target: true}
	for _, opt := range meta.PrepOptions {
		if opt.Connector == "larkcli" && validMessageChat(opt.DispatchTarget) && opt.DispatchTarget == in.Target {
			reset[opt.DispatchTarget] = true
		}
	}
	for target := range reset {
		s.ownerMessageSendDecided(ctx, machine, session, "larkcli", target, meta.Scenario, "bot", false, cardID)
	}
}

func (s *Service) applyPreparedMessageSend(
	applyCtx context.Context,
	machine, session, cardID string,
	in messageSendInput,
	meta messageSendDurableMeta,
	prepared outboundtext.Message,
	res proto.Resolution,
	recordFailure func(error),
) (string, error) {
	fail := func(err error) {
		if recordFailure != nil {
			recordFailure(err)
		}
	}
	if s.outboundSendBlocked(applyCtx, machine, session) {
		err := errors.New("this conversation cannot send outward messages")
		fail(err)
		return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, err)
	}
	autonomousSend := !meta.NeedsPrivacyReview && proto.AutonomousAllowed(proto.Interaction{Kind: proto.IxPermission, ToolName: "message_send", Private: meta.NeedsPrivacyReview}, res, time.Now())
	if (!res.UserAllowed() && !autonomousSend) || (meta.NeedsPrivacyReview && res.Remembered) {
		err := errors.New("the owner did not approve: nothing was sent.")
		fail(err)
		return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, err)
	}
	if err := outboundvoice.ValidateVoiceGateResolution(proto.Interaction{
		Kind:         proto.IxPermission,
		ToolName:     "message_send",
		EditableText: prepared.EditableText,
		LintReport:   meta.LintReport,
		DraftSHA256:  meta.DraftSHA256,
	}, res, meta.SourceFacts); err != nil {
		fail(err)
		return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, err)
	}
	var chosen *assistantwire.InboxOutboundOption
	if len(meta.PrepOptions) == 0 {
		if res.SelectedSender != "" {
			fail(errInvalidSenderSelection)
			return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, errInvalidSenderSelection)
		}
	} else {
		selectedKey := res.SelectedSender
		if selectedKey == "" {
			selectedKey = meta.DefaultSender
		}
		for i := range meta.PrepOptions {
			if meta.PrepOptions[i].Key == selectedKey {
				chosen = &meta.PrepOptions[i]
				break
			}
		}
		if chosen == nil || chosen.Disabled {
			fail(errInvalidSenderSelection)
			return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, errInvalidSenderSelection)
		}
	}
	freshCfg, freshErr := s.inboxConfigFresh(applyCtx)
	if freshErr != nil {
		err := i18n.Err("assistant-outbound.prepare_failed")
		fail(err)
		return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, err)
	}
	excludedNow := outboundAnyAliasExcludedByChats(freshCfg.Visibility, in.Channel, in.Target, meta.PrepCanonicalTargets, meta.PrepOptions) ||
		outboundAnyOptionReportsDM(freshCfg.Visibility, in.Channel, meta.PrepOptions)
	if !excludedNow {
		if chosen != nil {
			excludedNow = outboundTargetExcludedByVisibility(freshCfg.Visibility, in.Channel, chosen.Connector, in.Target, chosen.DispatchTarget, chosen.ResolvedTarget, chosen.ChatScope)
		} else {
			excludedNow = outboundTargetExcludedByVisibility(freshCfg.Visibility, in.Channel, in.Channel, in.Target, in.Target, "", connectorwire.OutboundChatScopeUnknown)
		}
	}
	if excludedNow {
		err := i18n.Err("assistant-outbound.larkcli_chat_excluded")
		fail(err)
		return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, err)
	}

	finalWireText := prepared.WireText
	finalEditableText := prepared.EditableText
	survivingMentions := outboundtext.PreparedMentions(prepared.Bindings)
	edited := false
	if res.EditedText != "" {
		if res.Remembered || !res.PlainAllowWithEditedText() {
			fail(errInvalidEditedAnswer)
			return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, errInvalidEditedAnswer)
		}
		if chosen != nil && chosen.Connector != "larkcli" {
			if !utf8.ValidString(res.EditedText) {
				fail(outboundtext.ErrEditedUTF8)
				return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, outboundtext.ErrEditedUTF8)
			}
			if strings.TrimSpace(res.EditedText) == "" {
				fail(outboundtext.ErrEditedEmpty)
				return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, outboundtext.ErrEditedEmpty)
			}
			if len(res.EditedText) > outboundtext.MaxMessageBytes {
				fail(outboundtext.ErrEditedLimit)
				return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, outboundtext.ErrEditedLimit)
			}
			finalEditableText = res.EditedText
			edited = finalEditableText != prepared.EditableText
			if edited {
				survivingMentions = outboundtext.SurvivingMentions(res.EditedText, prepared.Bindings)
			}
		} else {
			wire, changed, editErr := outboundtext.ApplyEdit(prepared, res.EditedText)
			if editErr != nil {
				fail(editErr)
				return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, editErr)
			}
			finalWireText = wire
			finalEditableText = res.EditedText
			if res.EditedText != prepared.EditableText {
				survivingMentions = outboundtext.SurvivingMentions(res.EditedText, prepared.Bindings)
			}
			edited = changed
		}
	}

	approvalKind := "card"
	if autonomousSend {
		approvalKind = "autonomous"
	}
	a := outboundApproval{
		ID:         cardID,
		Kind:       approvalKind,
		Scenario:   meta.Scenario,
		Identity:   meta.Identity,
		Machine:    machine,
		Session:    session,
		LintReport: outboundvoice.TelemetryLintReport(meta.TelemetryLintReport, meta.LintReport),
	}
	if edited && res.EditReason.Valid() {
		a.EditReason = res.EditReason
	}
	var (
		already        bool
		sendErr        error
		actualChannel  = in.Channel
		actualTarget   = in.Target
		actualIdentity = meta.Identity
	)
	if len(meta.PrepOptions) == 0 {
		sendApproval := a
		if edited {
			sendApproval.EditedFrom = prepared.WireText
		}
		s.standingMu.Lock()
		sendCtx := context.WithValue(applyCtx, outboundApprovalKey{}, sendApproval)
		already, sendErr = s.connectorReply(sendCtx, in.Channel, connectorMessage(in.Target, finalWireText), meta.SendID)
		s.standingMu.Unlock()
	} else {
		if res.SelectedSender == "" {
			s.standingMu.Lock()
			curIdentity, idErr := s.outboundIdentity(applyCtx)
			s.standingMu.Unlock()
			if idErr != nil {
				if edited {
					idErr = wrapEditedExecutionError(idErr, finalEditableText)
				}
				fail(idErr)
				return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, idErr)
			}
			if curIdentity != meta.Identity {
				staleErr := i18n.Err("assistant-outbound.scope_changed")
				if edited {
					staleErr = wrapEditedExecutionError(staleErr, finalEditableText)
				}
				fail(staleErr)
				return "", fmt.Errorf("%w: %w", approvalops.ErrStale, staleErr)
			}
		}
		sendReplyTo := ""
		sendReplyInThread := false
		if in.ReplyTo != "" {
			if outboundvoice.OptionSupportsNativeReply(*chosen, in.Target, in.ReplyTo) {
				sendReplyTo = in.ReplyTo
				sendReplyInThread = in.ReplyInThread
			} else if in.ReplyInThread {
				err := i18n.Err("assistant-outbound.larkcli_cross_channel_thread_unsupported")
				fail(err)
				return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, err)
			}
		}
		sendText := finalEditableText
		auditText := finalEditableText
		editedFrom := prepared.EditableText
		sendMentions := survivingMentions
		if chosen.Connector == "larkcli" {
			sendText = finalWireText
			auditText = finalWireText
			editedFrom = prepared.WireText
		}
		sendApproval := a
		sendApproval.Identity = string(chosen.Identity)
		sendApproval.SelectedSender = string(chosen.Key)
		sendApproval.ReplyTo = sendReplyTo
		sendApproval.ReplyInThread = sendReplyInThread
		if edited {
			sendApproval.EditedFrom = editedFrom
		}
		dispatchTarget := chosen.DispatchTarget
		if dispatchTarget == "" {
			dispatchTarget = in.Target
		}
		actualChannel = chosen.Connector
		actualTarget = dispatchTarget
		actualIdentity = string(chosen.Identity)
		already, sendErr = s.sendPreparedOutbound(applyCtx, chosen, in.Channel, dispatchTarget, sendText, auditText, meta.SendID, sendMentions, sendReplyTo, sendReplyInThread, sendApproval)
	}
	if sendErr != nil {
		if edited {
			sendErr = wrapEditedExecutionError(sendErr, finalEditableText)
		}
		fail(sendErr)
		if isOutboundScopeChanged(sendErr) {
			return "", fmt.Errorf("%w: %w", approvalops.ErrStale, sendErr)
		}
		if isOutboundPreTransportError(sendErr) {
			return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, sendErr)
		}
		return "", sendErr
	}
	if already {
		dupErr := i18n.Err("assistant-outbound.already_delivered")
		fail(dupErr)
		return "", fmt.Errorf("%w: %w", approvalops.ErrNotApplied, dupErr)
	}
	if res.UserAllowed() && meta.PlainBotGroupRequest && !meta.PrepErr && !meta.NeedsPrivacyReview && !edited && res.EditedText == "" &&
		actualChannel == "larkcli" && actualIdentity == "bot" && actualTarget == in.Target &&
		((!meta.PrepHasCapOutbound && chosen == nil) || (chosen != nil && chosen.ChatScope == connectorwire.OutboundChatScopeGroup)) {
		s.ownerMessageSendDecided(applyCtx, machine, session, actualChannel, actualTarget, meta.Scenario, actualIdentity, true, cardID)
	}
	if edited {
		out, _ := json.Marshal(struct {
			Sent   bool   `json:"sent"`
			Edited bool   `json:"edited"`
			Text   string `json:"text"`
		}{Sent: true, Edited: true, Text: res.EditedText})
		return string(out), nil
	}
	return `{"sent":true}`, nil
}

func (s *Service) executeDurableMessageSend(ctx context.Context, d approvalops.Durable, r proto.Resolution) (string, error) {
	if !r.UserAllowed() || (d.Private() && r.Remembered) {
		return "", fmt.Errorf("%w: owner confirmation is required", approvalops.ErrNotApplied)
	}
	var in messageSendInput
	if err := json.Unmarshal(d.CanonicalArgs(), &in); err != nil {
		return "", fmt.Errorf("%w: invalid durable message_send args: %v", approvalops.ErrNotApplied, err)
	}
	var meta messageSendDurableMeta
	if err := json.Unmarshal(d.Meta(), &meta); err != nil || meta.SendID == "" {
		return "", fmt.Errorf("%w: invalid durable message_send metadata", approvalops.ErrNotApplied)
	}
	prepared, err := outboundtext.Prepare(in.Text, in.Mentions)
	if err != nil {
		return "", fmt.Errorf("%w: %v", approvalops.ErrNotApplied, err)
	}
	return s.applyPreparedMessageSend(ctx, d.MachineID(), d.SessionID(), d.InteractionID(), in, meta, prepared, r, nil)
}

func (s *Service) discardDurableMessageSend(ctx context.Context, d approvalops.Durable, status string) {
	if status != "denied" {
		return
	}
	var in messageSendInput
	var meta messageSendDurableMeta
	if json.Unmarshal(d.CanonicalArgs(), &in) != nil || json.Unmarshal(d.Meta(), &meta) != nil {
		return
	}
	s.recordMessageSendDecline(ctx, d.MachineID(), d.SessionID(), d.InteractionID(), in, meta)
}

func buildHubSettingDurable(ix proto.Interaction, replacement, denied, unanswered string) *approvalops.Durable {
	d, err := approvalops.NewDurable(approvalops.FamilyHubSetting, cmp.Or(ix.ToolName, "persona_settings"), json.RawMessage(`{}`))
	if err != nil {
		return nil
	}
	d = d.WithOrigin(ix.MachineID, ix.SessionID).
		WithPolicy(ix.DecisionClass, ix.Private, ix.Secret).
		WithOccurrence(ix.ID, ix.CreatedAt, ix.ExpiresAt).
		WithOutcomeText(replacement, denied, unanswered)
	return &d
}

func (s *Service) executeDurableHubSetting(ctx context.Context, d approvalops.Durable, r proto.Resolution) (string, error) {
	if !r.UserAllowed() || (d.Private() && r.Remembered) {
		return "", fmt.Errorf("%w: owner confirmation is required", approvalops.ErrNotApplied)
	}
	bridge, ok := s.hub.(hubPreparedBridge)
	if !ok {
		return "", fmt.Errorf("%w: hub prepared approval bridge is unavailable", approvalops.ErrNotApplied)
	}
	return bridge.applyPreparedHub(ctx, d.InteractionID(), r)
}

func (s *Service) discardDurableHubSetting(ctx context.Context, d approvalops.Durable, status string) {
	bridge, ok := s.hub.(hubPreparedBridge)
	if !ok {
		return
	}
	bridge.discardPreparedHub(ctx, d.InteractionID(), status)
}

func messageSendReplacementScope(machine, session string, in messageSendInput) string {
	replacement := machine + "\x00" + session + "\x00message_send\x00" + in.Channel + "\x00" + in.Target + "\x00" + in.Key
	if in.ReplyTo != "" || in.ReplyInThread || in.SourceAccount != "" {
		replacement += "\x00" + in.ReplyTo + "\x00" + strconv.FormatBool(in.ReplyInThread) + "\x00" + in.SourceAccount
	}
	return replacement
}
