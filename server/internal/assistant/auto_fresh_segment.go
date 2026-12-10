package assistant

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/maincompact"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/segmentrotate"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// conversationSwitchAutoFresh marks a batch opened by automatic idle fresh_segment rotation.
type conversationSwitchAutoFresh struct {
	Reason  string `json:"reason,omitempty"`
	Settled bool   `json:"settled,omitempty"`
}

func readAutoFreshSegmentConfig(file string) (segmentrotate.Config, error) {
	if file == "" {
		return segmentrotate.Config{}, nil
	}
	c, err := readOwnConfig(file)
	if err != nil {
		return segmentrotate.Config{}, err
	}
	if c.Assistant == nil || c.Assistant.AutoFreshSegment == nil {
		return segmentrotate.Config{}, nil
	}
	return *c.Assistant.AutoFreshSegment, nil
}

func (s *Service) autoFreshSegmentPolicy() segmentrotate.Policy {
	book := &s.conversationSwitches.autoFresh
	if override, ok := book.OverridePolicy(); ok {
		return override
	}
	v, ok := s.savedSettings(s.runCtx())
	if !ok {
		return segmentrotate.Policy{}
	}
	policy, err := s.autoFreshSegmentPolicyFor(v.AutoFreshSegment)
	if err != nil {
		if book.NoteConfigWarning(err.Error()) {
			s.logf("assistant: auto_fresh_segment disabled due to invalid config: %v", err)
		}
		return segmentrotate.Policy{}
	}
	book.NoteConfigWarning("")
	return policy
}

func (s *Service) autoFreshSegmentLoop(ctx context.Context) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			s.sweepAutoFreshSegments(ctx, now)
		}
	}
}

func (s *Service) sweepAutoFreshSegments(ctx context.Context, now time.Time) {
	s.conversationSwitches.autoFresh.Sweep(ctx, autoFreshHost{s: s}, now)
}

type autoFreshHost struct{ s *Service }

func (h autoFreshHost) Ready(ctx context.Context) bool {
	if h.s.store() == nil || h.s.stopping.Load() || h.s.hello(ctx).Assistant.Standby {
		return false
	}
	if _, ok := h.s.store().(logicalSwitchStore); !ok {
		return false
	}
	return h.s.segmentsEnabled(ctx)
}

func (h autoFreshHost) Policy() segmentrotate.Policy {
	return h.s.autoFreshSegmentPolicy()
}

func (h autoFreshHost) Targets(ctx context.Context, policy segmentrotate.Policy) []segmentrotate.Ref {
	cfg := h.s.settings(ctx)
	sids := segmentrotate.SelectTargetSessions(policy, cfg.Main, cfg.Leaders, func(sid string) bool {
		d := h.s.directionOf(sid)
		return d != nil && (d.Outside != nil || d.EndedAt != nil)
	})
	out := make([]segmentrotate.Ref, 0, len(sids))
	for _, sid := range sids {
		machine := h.s.directionMachine(ctx, cfg, sid)
		if sid == cfg.Main {
			machine = cfg.mainRouteMachine()
		}
		if machine != "" {
			ref := segmentrotate.NewRef(machine, sid)
			if !slices.Contains(out, ref) {
				out = append(out, ref)
			}
		}
	}
	return out
}

func (h autoFreshHost) Eligible(ctx context.Context, logical segmentrotate.Ref, now time.Time, policy segmentrotate.Policy) (segmentrotate.ActiveSegment, bool) {
	st, ok := h.s.store().(logicalSwitchStore)
	if !ok {
		return segmentrotate.ActiveSegment{}, false
	}
	row, _, _, phys, taskBoundaryOnly, eligible := h.s.autoFreshEligibleSession(ctx, st, logical.Machine(), logical.Session(), now, policy)
	if !eligible {
		return segmentrotate.ActiveSegment{}, false
	}
	tokens := int64(row.ContextTokens) + int64(row.OutputTokensValue())
	return segmentrotate.NewActiveSegment(phys, row.Rev, row.UpdatedAt).WithTaskBoundaryOnly(taskBoundaryOnly).WithTokens(tokens), true
}

func (h autoFreshHost) ProbeMetrics(ctx context.Context, seg segmentrotate.ActiveSegment, policy segmentrotate.Policy) (compactions, itemCount int, ok bool) {
	phys := seg.Physical()
	if hs, hasHistory := h.s.store().(conversationHistoryStore); hasHistory {
		hist, err := hs.ConversationHistory(ctx, phys.Machine(), phys.Session())
		if err == nil && hist != nil && hist.TailSeq != nil && (seg.Rev() == 0 || hist.Revision == seg.Rev()) {
			itemCount = *hist.TailSeq
			if policy.MaxItems() > 0 && itemCount >= policy.MaxItems() {
				return 0, itemCount, true
			}
			if policy.MinCompactions() <= 0 || itemCount == 0 {
				return 0, itemCount, true
			}
			readCtx, cancel := context.WithTimeout(ctx, historyTimeout)
			rows, readErr := hs.ConversationItems(readCtx, phys.Machine(), phys.Session(), hist.History, 0, *hist.TailSeq, segmentrotate.ProbeItemsLimit, true)
			cancel()
			if readErr == nil {
				for _, row := range rows {
					if segmentrotate.IsCompactionItem(row.Item) {
						compactions++
					}
				}
				return compactions, itemCount, true
			}
		}
	}

	readCtx, cancel := context.WithTimeout(ctx, historyTimeout)
	defer cancel()
	var page historyPage
	if err := h.s.logicalHistory().PhysicalCall(readCtx, phys.Machine(), DeviceSessionItems, map[string]any{
		"session_id": phys.Session(), "limit": segmentrotate.ProbeItemsLimit, "lazy_images": true,
	}, &page); err != nil {
		return 0, 0, false
	}
	itemCount = len(page.Items)
	if page.ToSeq != nil && *page.ToSeq > itemCount {
		itemCount = *page.ToSeq
	}
	for _, it := range page.Items {
		if segmentrotate.IsCompactionItem(it) {
			compactions++
		}
	}
	return compactions, itemCount, true
}

func (h autoFreshHost) StartRotation(ctx context.Context, logical segmentrotate.Ref, now time.Time, policy segmentrotate.Policy, reason string) bool {
	st, ok := h.s.store().(logicalSwitchStore)
	if !ok {
		return false
	}
	return h.s.startAutoFreshSegment(ctx, st, policy, logical.Machine(), logical.Session(), now, reason)
}

func (s *Service) autoFreshEligibleSession(ctx context.Context, st logicalSwitchStore, logicalMachine, sid string, now time.Time, policy segmentrotate.Policy) (proto.Session, *db.LogicalConversation, models.ConversationExecution, segmentrotate.Ref, bool, bool) {
	row, known := s.session(ctx, logicalMachine, sid)
	if !known || !row.Assistant || row.PaneID != "" || row.IsDeleted() || row.Archived || row.LogicalPlaceholder || row.Starting ||
		(row.Status != proto.StatusIdle && row.Status != proto.StatusDone) || row.Compaction.Running() ||
		row.State == proto.StateWorking || row.State == proto.StateNeedsYou || row.State == proto.StateOffline || row.State == proto.StateUnknown ||
		row.PendingInteractions > 0 || row.BackgroundWorking || row.BackgroundWaiting || backgroundRunning(row) || len(row.Queued) > 0 ||
		(row.Undelivered != nil && len(*row.Undelivered) > 0) || s.conversationSwitchBusy(logicalMachine, sid, row) {
		return row, nil, models.ConversationExecution{}, segmentrotate.Ref{}, false, false
	}
	if s.isGuest(ctx, logicalMachine, sid) || s.queuedFor(sid) > 0 || s.meetingTurnNow(logicalMachine, sid) || s.hasPendingMainInteraction(logicalMachine, sid) {
		return row, nil, models.ConversationExecution{}, segmentrotate.Ref{}, false, false
	}
	last := row.UpdatedAt
	if started := row.StartedAt(); started.After(last) {
		last = started
	}
	cfg := s.settings(ctx)
	if isMainSession(cfg, logicalMachine, sid) {
		compacting, lastIn, lastEnd := s.mainAutoCompact.Activity(maincompact.NewRef(logicalMachine, sid))
		if lastIn.After(last) {
			last = lastIn
		}
		if lastEnd.After(last) {
			last = lastEnd
		}
		if compacting {
			return row, nil, models.ConversationExecution{}, segmentrotate.Ref{}, false, false
		}
	}
	if last.IsZero() {
		return row, nil, models.ConversationExecution{}, segmentrotate.Ref{}, false, false
	}
	idle := now.Sub(last)
	fullIdle := idle >= policy.IdleDuration()
	taskBoundaryIdle := !fullIdle && policy.TaskBoundaryIdleDuration() > 0 && idle >= policy.TaskBoundaryIdleDuration() &&
		(policy.MinCompactions() > 0 || policy.MaxTokens() > 0)
	if !fullIdle && !taskBoundaryIdle {
		return row, nil, models.ConversationExecution{}, segmentrotate.Ref{}, false, false
	}
	c, err := st.LogicalConversation(ctx, logicalMachine, sid)
	if err != nil {
		return row, nil, models.ConversationExecution{}, segmentrotate.Ref{}, false, false
	}
	phys := segmentrotate.NewRef(logicalMachine, sid)
	if c != nil {
		if c.Deleted || c.MachineID != logicalMachine || c.SessionID != sid || c.Switch != nil {
			return row, nil, models.ConversationExecution{}, segmentrotate.Ref{}, false, false
		}
		active, ok := c.Active()
		if !ok || s.isZeroTurnPreparedSegment(ctx, c, active) {
			return row, nil, models.ConversationExecution{}, segmentrotate.Ref{}, false, false
		}
		phys = segmentrotate.NewRef(active.MachineID, active.SessionID)
		if phys.Machine() != logicalMachine || phys.Session() != sid {
			if s.hasPendingMainInteraction(phys.Machine(), phys.Session()) || s.conversationSwitchBusy(phys.Machine(), phys.Session(), row) {
				return row, nil, models.ConversationExecution{}, segmentrotate.Ref{}, false, false
			}
		}
	}
	if pending, err := st.ConversationInputPending(ctx, logicalMachine, sid); err != nil || pending {
		return row, nil, models.ConversationExecution{}, segmentrotate.Ref{}, false, false
	}
	if unresolved, err := st.ConversationUnresolvedInput(ctx, logicalMachine, sid); err != nil || unresolved != nil {
		return row, nil, models.ConversationExecution{}, segmentrotate.Ref{}, false, false
	}
	current := conversationExecutionNow(logicalMachine, row, c)
	if current.Machine == "" || current.Launcher == "" {
		return row, nil, models.ConversationExecution{}, segmentrotate.Ref{}, false, false
	}
	if _, bad := s.models().LauncherUnusable(ctx, current.Machine, current.Launcher); bad {
		return row, nil, models.ConversationExecution{}, segmentrotate.Ref{}, false, false
	}
	return row, c, current, phys, taskBoundaryIdle, true
}

func (s *Service) startAutoFreshSegment(ctx context.Context, st logicalSwitchStore, policy segmentrotate.Policy, logicalMachine, sid string, now time.Time, reason string) bool {
	ref := segmentrotate.NewRef(logicalMachine, sid)
	book := &s.conversationSwitches
	book.mu.Lock()
	defer book.mu.Unlock()
	state, _, err := s.loadConversationSwitches(ctx)
	if err != nil {
		s.logf("assistant: auto fresh_segment %s/%s: switch state: %v", logicalMachine, short(sid), err)
		return false
	}
	if s.runConversationSwitchesLocked(ctx, &state) {
		if err := s.saveConversationSwitches(ctx, state); err != nil {
			s.logf("assistant: auto fresh_segment %s/%s: switch state save: %v", logicalMachine, short(sid), err)
			return false
		}
	}
	defer func() { book.settle(state) }()

	if conversationSwitchPending(state, logicalMachine, sid) || book.autoFresh.CoolingDown(ref, now) || autoFreshPersistedCoolingDown(state, logicalMachine, sid, now, policy) {
		return false
	}
	_, c, current, _, _, ok := s.autoFreshEligibleSession(ctx, st, logicalMachine, sid, now, policy)
	if !ok {
		return false
	}
	epoch := int64(1)
	if c != nil {
		epoch = c.Epoch
	}
	target := current
	target.PermissionMode = cmp.Or(target.PermissionMode, "default")
	item := conversationSwitchItem{
		Machine:        logicalMachine,
		ConversationID: sid,
		ExpectedEpoch:  epoch,
		Before:         current,
		Target:         target,
		FreshSegment:   true,
		OperationID:    randomHex(16),
		Outcome:        conversationSwitchReady,
	}
	batch := conversationSwitchBatch{
		ID:        randomHex(16),
		CreatedAt: now.UTC(),
		Items:     []conversationSwitchItem{item},
		FirstTurn: false,
		AutoFresh: &conversationSwitchAutoFresh{Reason: reason},
	}
	state.Batches = append(state.Batches, batch)
	if err := s.saveConversationSwitches(ctx, state); err != nil {
		s.logf("assistant: auto fresh_segment %s/%s: save batch: %v", logicalMachine, short(sid), err)
		return false
	}
	book.idle = false
	book.autoFresh.NoteAttempt(ref, now, policy.FailureCooldown())
	s.logf("assistant: auto fresh_segment started for %s/%s (epoch=%d, reason=%s, batch=%s)",
		logicalMachine, short(sid), epoch, reason, batch.ID)
	if s.runConversationSwitchesLocked(ctx, &state) {
		if err := s.saveConversationSwitches(ctx, state); err != nil {
			s.logf("assistant: auto fresh_segment %s/%s: save progress: %v", logicalMachine, short(sid), err)
		}
	}
	return true
}

// autoFreshSegmentsLocked records cooldown/backoff once an automatic fresh_segment batch settles,
// and prunes old settled batches. Called under s.conversationSwitches.mu.
func (s *Service) autoFreshSegmentsLocked(state *conversationSwitchState, now time.Time) bool {
	afBook := &s.conversationSwitches.autoFresh
	if afBook.HasCustomClock() {
		now = afBook.Now()
	}
	changed := false
	policy := s.autoFreshSegmentPolicy()
	cooldown := policy.Cooldown()
	failureCooldown := policy.FailureCooldown()
	for i := range state.Batches {
		b := &state.Batches[i]
		af := b.AutoFresh
		if af == nil || af.Settled {
			continue
		}
		if !conversationSwitchItemsSettled(b.Items) {
			continue
		}
		for _, item := range b.Items {
			ref := segmentrotate.NewRef(item.Machine, item.ConversationID)
			switch item.Outcome {
			case conversationSwitchSwitched:
				afBook.NoteSuccess(ref, now, cooldown)
				s.logf("assistant: auto fresh_segment completed for %s/%s (batch=%s, reason=%s, summary_source=%s)",
					item.Machine, short(item.ConversationID), b.ID, af.Reason, cmp.Or(string(item.SummarySource), "none"))
			case conversationSwitchRefused:
				backoff := afBook.NoteFailure(ref, now, failureCooldown)
				s.logf("assistant: auto fresh_segment deferred for %s/%s (batch=%s, reason=%s, code=%s, detail=%s); backing off %s",
					item.Machine, short(item.ConversationID), b.ID, af.Reason, cmp.Or(item.Code, "refused"), cmp.Or(item.Reason, "unavailable"), backoff)
			}
		}
		af.Settled = true
		changed = true
	}
	if pruneAutoFreshSegments(state, now) {
		changed = true
	}
	return changed
}

func autoFreshPersistedCoolingDown(state conversationSwitchState, machine, sid string, now time.Time, policy segmentrotate.Policy) bool {
	var settled []segmentrotate.SettledRecord
	for _, b := range state.Batches {
		if b.AutoFresh == nil || !b.AutoFresh.Settled {
			continue
		}
		for _, it := range b.Items {
			if it.Machine == machine && it.ConversationID == sid {
				settled = append(settled, segmentrotate.NewSettledRecord(b.CreatedAt, it.Outcome == conversationSwitchSwitched))
			}
		}
	}
	return segmentrotate.PersistedCooldownActive(settled, now, policy.Cooldown(), policy.FailureCooldown())
}

type autoFreshSegmentReceiptStore interface {
	LastAutoFreshSegment(context.Context, string, string, int, int, []string) (int, error)
}

func (s *Service) lastAutoFreshSegment(ctx context.Context, c *db.LogicalConversation) int {
	st, ok := s.store().(autoFreshSegmentReceiptStore)
	a, active := c.Active()
	if !ok || !active || a.Ordinal <= max(1, c.ClearFloorOrdinal) {
		return 0
	}
	v := s.settings(ctx)
	policy, err := s.autoFreshSegmentPolicyFor(v.AutoFreshSegment)
	if err != nil || !policy.Enabled() || !policy.AllowsSession(c.SessionID, isMainSession(v, c.MachineID, c.SessionID), slices.Contains(v.Leaders, c.SessionID)) {
		return 0
	}
	ordinal, err := st.LastAutoFreshSegment(ctx, c.MachineID, c.SessionID, c.ClearFloorOrdinal, a.Ordinal, nil)
	if err != nil || ordinal > 0 {
		return ordinal
	}
	state, _, err := s.loadConversationSwitches(ctx)
	if err != nil {
		return 0
	}
	var legacy []string
	for _, batch := range state.Batches {
		if batch.AutoFresh == nil {
			continue
		}
		for _, item := range batch.Items {
			if item.Machine == c.MachineID && item.ConversationID == c.SessionID && item.Outcome == conversationSwitchSwitched && item.OperationID != "" {
				legacy = append(legacy, item.OperationID)
			}
		}
	}
	if len(legacy) == 0 {
		return 0
	}
	ordinal, _ = st.LastAutoFreshSegment(ctx, c.MachineID, c.SessionID, c.ClearFloorOrdinal, a.Ordinal, legacy)
	return ordinal
}

func pruneAutoFreshSegments(state *conversationSwitchState, now time.Time) bool {
	before := len(state.Batches)
	state.Batches = slices.DeleteFunc(state.Batches, func(b conversationSwitchBatch) bool {
		if b.AutoFresh == nil || !b.AutoFresh.Settled || now.Sub(b.CreatedAt) <= segmentrotate.BatchKeep {
			return false
		}
		return conversationSwitchItemsSettled(b.Items)
	})
	return len(state.Batches) != before
}
