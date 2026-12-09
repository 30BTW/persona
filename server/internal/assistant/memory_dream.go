package assistant

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/memorydream"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

type (
	memoryDreamProgress   = memorydream.Progress
	memoryDreamRun        = memorydream.Run
	memoryDreamChange     = memorydream.Change
	memoryDreamSource     = assistantwire.MemoryDreamSource
	memoryDreamKind       = assistantwire.MemoryDreamKind
	memoryDreamState      = assistantwire.MemoryDreamState
	memoryDreamReason     = assistantwire.MemoryDreamReason
	memoryDreamWriteState = memorydream.WriteState
)

const (
	memoryDreamKey     = memorydream.ProgressKey
	dreamStyle         = assistantwire.MemoryDreamKindCommunicationStyle
	dreamNoChange      = assistantwire.MemoryDreamStateNoChange
	dreamChanged       = assistantwire.MemoryDreamStateChanged
	dreamFailed        = assistantwire.MemoryDreamStateFailed
	dreamModel         = assistantwire.MemoryDreamReasonModel
	dreamMemory        = assistantwire.MemoryDreamReasonMemory
	dreamInterrupted   = assistantwire.MemoryDreamReasonInterrupted
	dreamWriteUndone   = memorydream.Undone
	dreamWriteConflict = memorydream.Conflict
	dreamWriteMissing  = memorydream.Missing
)

func (s *Service) memoryDreamLoop(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	s.recoverMemoryDreamRuns(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.memoryDreamTick(ctx)
		}
	}
}

func (s *Service) memoryDreamTick(ctx context.Context) {
	s.recoverMemoryDreamRuns(ctx)
	run, cancel := context.WithTimeout(ctx, 90*time.Second)
	s.memoryDream(run)
	cancel()
	if ctx.Err() == nil {
		styleRun, styleCancel := context.WithTimeout(ctx, memoryDreamStyleTimeout)
		defer styleCancel()
		s.memoryDreamStyle(styleRun)
	}
}

// A saved choice wins over the manager's default, which is false unless configured.
func (s *Service) memoryDreamingOn(ctx context.Context, v Settings) bool {
	if v.MemoryDreaming != nil {
		return *v.MemoryDreaming
	}
	return s.hello(ctx).Assistant.MemoryDreaming
}

func (s *Service) memoryDreamCanCommit(ctx context.Context, cfg Settings, machine string) bool {
	current := s.settings(ctx)
	return ctx.Err() == nil && current.Main == cfg.Main && s.sameMachine(current.MachineID, machine) &&
		s.sameMachine(s.confirmedMainMachine(ctx, current), machine) &&
		!s.hello(ctx).Assistant.Standby && s.memoryDreamingOn(ctx, current)
}

func (s *Service) memoryDreaming(ctx context.Context) bool {
	return s.memoryDreamingOn(ctx, s.settings(ctx))
}

func (s *Service) dreamTarget(ctx context.Context, cfg Settings) (string, string, memoryDreamReason) {
	machine := s.confirmedMainMachine(ctx, cfg)
	if cfg.Main == "" || machine == "" || !s.sameMachine(machine, cfg.MachineID) {
		return "", "", assistantwire.MemoryDreamReasonNoConversation
	}
	d, ok := s.device(ctx, machine)
	if !ok || !d.Online && !d.Reachable {
		return "", "", assistantwire.MemoryDreamReasonComputerOffline
	}
	chat, ok := s.session(ctx, machine, cfg.Main)
	if !ok || !chat.Assistant || spaceOf(chat) != "" {
		return "", "", assistantwire.MemoryDreamReasonNoConversation
	}
	if (chat.Status != proto.StatusDone && chat.Status != proto.StatusIdle) || chat.State == proto.StateWorking ||
		chat.State == proto.StateNeedsYou || chat.PendingInteractions > 0 {
		return "", "", assistantwire.MemoryDreamReasonConversationBusy
	}
	cwd := s.spaceCwd(ctx, d, "")
	if cwd == "" {
		return "", "", assistantwire.MemoryDreamReasonComputerOffline
	}
	return machine, cwd, ""
}

func (s *Service) memoryDream(ctx context.Context) {
	cfg, st := s.settings(ctx), s.store()
	if st == nil || s.hello(ctx).Assistant.Standby || !s.memoryDreamingOn(ctx, cfg) {
		return
	}
	journal := memorydream.At(st)
	machine, cwd, reason := s.dreamTarget(ctx, cfg)
	if reason != "" {
		if err := journal.Wait(ctx, reason, time.Time{}); err != nil {
			s.logf("memory dreaming: save waiting state: %v", err)
		}
		return
	}
	memorydream.PreferencesOn(st, dreamHost{s, cfg}).Run(ctx, machine, cfg.Main, cwd, s.id)
}

type dreamHost struct {
	s   *Service
	cfg Settings
}

func (h dreamHost) Recent(ctx context.Context, machine, session string) (memorydream.Page, error) {
	var page memorydream.Page
	err := h.s.call(ctx, machine, DeviceSessionItems, map[string]any{"session_id": session, "turns": 8, "lazy_images": true}, &page)
	return page, err
}

func (h dreamHost) Memory(ctx context.Context, machine, cwd string) (memorydream.Snapshot, error) {
	var snapshot memorydream.Snapshot
	err := h.s.call(ctx, machine, DeviceAssistantMemory, map[string]any{"op": "dream-read", "cwd": cwd}, &snapshot)
	return snapshot, err
}

func (h dreamHost) Generate(ctx context.Context, input string) (string, error) {
	var result struct {
		Body string `json:"body"`
	}
	err := h.s.models().PurposeModel("kb").JSONMax(ctx, prompts.RenderMemoryDream(), input, 1800, &result)
	return result.Body, err
}

func (h dreamHost) CanWrite(ctx context.Context, machine, session string) bool {
	return h.s.memoryDreamCanCommit(ctx, h.cfg, machine) && !h.s.schedule().SessionBusy(ctx, machine, session)
}

func (h dreamHost) Apply(ctx context.Context, run memoryDreamRun, change memoryDreamChange, resumeOnly bool) (memoryDreamWriteState, error) {
	return h.s.applyMemoryDream(ctx, run, change, resumeOnly)
}

func (h dreamHost) Message(it proto.Item) (string, bool) { return memoryDreamUserText(it) }
func (h dreamHost) Log(line string, args ...any)         { h.s.logf(line, args...) }
func (h dreamHost) Nonce() string                        { return randomHex(12) }

func (s *Service) applyMemoryDream(ctx context.Context, run memoryDreamRun, change memoryDreamChange, resumeOnly bool) (memoryDreamWriteState, error) {
	var out memorydream.WriteResult
	err := s.call(ctx, change.Progress.Machine, DeviceAssistantMemory, map[string]any{
		"op": "dream-apply", "cwd": change.Cwd, "revision": change.Revision,
		"operation_id": run.ID, "content": change.After, "resume_only": resumeOnly,
	}, &out)
	return out.State, err
}

func memoryDreamUserText(it proto.Item) (string, bool) {
	msg, ok := extensionMessage(it)
	return msg.Text, ok
}

func (s *Service) prepareMemoryDreamChange(ctx context.Context, run memoryDreamRun, change memoryDreamChange) error {
	return memorydream.At(s.store()).Prepare(ctx, run, change)
}

func (s *Service) finishMemoryDreamRun(ctx context.Context, run memoryDreamRun, state memoryDreamState, reason memoryDreamReason) error {
	now := time.Now()
	var err error
	if run.Kind == dreamStyle {
		err = memorydream.At(s.store()).FinishWithStyleCheckpoint(ctx, run, state, reason, now, memoryDreamStyleKey)
	} else {
		var checkpoint memorydream.Checkpoint
		if state != dreamFailed {
			checkpoint = memorydream.PreferenceCheckpoint
		}
		err = memorydream.At(s.store()).Finish(ctx, run, state, reason, now, checkpoint)
	}
	if err != nil {
		return err
	}
	if run.Change != nil && run.Change.ProposalID != "" {
		ps := memorydream.ProposalsAt(s.store())
		if state == dreamChanged {
			_, _ = ps.SettleFromRun(ctx, run.Change.ProposalID, run.ID, now)
		} else {
			_ = ps.ReleaseApplying(ctx, run.Change.ProposalID, run.ID)
		}
	}
	return nil
}

func (s *Service) recoverMemoryDreamRuns(parent context.Context) {
	ctx, cancel := context.WithTimeout(parent, 45*time.Second)
	defer cancel()
	if s.store() == nil || s.hello(ctx).Assistant.Standby {
		return
	}
	memorydream.At(s.store()).Recover(ctx, s.memoryDreamOutcome, s.finishMemoryDreamRun, s.finishMemoryDreamUndo, s.logf)
	if err := memorydream.ReconcileClaimedProposals(ctx, s.store(), time.Now().UTC(), 30*time.Second); err != nil {
		s.logf("memory dreaming: reconcile proposals: %v", err)
	}
}

func (s *Service) memoryDreamOutcome(ctx context.Context, run memoryDreamRun) (memoryDreamState, memoryDreamReason, error) {
	if run.Change == nil {
		return dreamFailed, dreamInterrupted, nil
	}
	if run.Kind == dreamStyle {
		return s.recoverMemoryDreamStyle(ctx, run, *run.Change)
	}
	change := *run.Change
	if change.After == "" {
		return dreamNoChange, "", nil
	}
	cfg := s.settings(ctx)
	progress := change.Progress
	resumeOnly := time.Since(run.StartedAt) >= 5*time.Minute || cfg.Main != progress.Session ||
		!s.memoryDreamCanCommit(ctx, cfg, progress.Machine) || s.schedule().SessionBusy(ctx, progress.Machine, progress.Session)
	state, err := s.applyMemoryDream(ctx, run, change, resumeOnly)
	result, reason := memorydream.Outcome(state)
	return result, reason, err
}

func (s *Service) memoryDreamRoutes() {
	memorydream.Serve(s.handle, fullRole, s.writeMemoryDreamStatus, func(ctx context.Context, id string) (assistantwire.MemoryDreamUndo, error) {
		if s.hello(ctx).Assistant.Standby {
			return "", memorydream.ErrUnavailable
		}
		entry, err := memorydream.At(s.store()).RequestUndo(ctx, id, time.Now())
		if err != nil || entry.Undo != assistantwire.MemoryDreamUndoPending {
			return entry.Undo, err
		}
		return s.finishMemoryDreamUndo(ctx, entry)
	})
	memorydream.ServeProposals(
		s.handle,
		fullRole,
		func(ctx context.Context) (assistantwire.MemoryDreamProposalsResponse, error) {
			return listMemoryDreamProposals(ctx, s)
		},
		func(ctx context.Context, id assistantwire.MemoryDreamProposalID) (assistantwire.MemoryDreamProposalDecisionResponse, error) {
			return approveMemoryDreamProposal(ctx, s, id)
		},
		func(ctx context.Context, id assistantwire.MemoryDreamProposalID) (assistantwire.MemoryDreamProposalDecisionResponse, error) {
			return rejectMemoryDreamProposal(ctx, s, id)
		},
	)
}

func (s *Service) writeMemoryDreamStatus(w http.ResponseWriter, r *http.Request, code int) {
	ctx := r.Context()
	cfg := s.settings(ctx)
	var reason memoryDreamReason
	if cfg.Main == "" {
		reason = assistantwire.MemoryDreamReasonNoConversation
	}
	status, err := memorydream.At(s.store()).Status(ctx, s.memoryDreamingOn(ctx, cfg), reason, time.Now())
	if err != nil {
		memorydream.WriteStatus(w, code, status, err)
		return
	}
	references := s.filterMemoryDreamSources(ctx, cfg, &status)
	// A deletion can commit while visibility is being checked. Serialize the final
	// tombstone check and response with deletion without holding the lock over node reads.
	s.conversationWrites.RLock()
	defer s.conversationWrites.RUnlock()
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	err = memorydream.ProtectDeletedSources(&status, s.id, references, func(id string) (bool, error) {
		err := s.conversationIDAvailable(ctx, id)
		if isConversationDeletedErr(err) {
			return true, nil
		}
		return false, err
	})
	memorydream.WriteStatus(w, code, status, err)
}

// A link from personal memory must still reach a conversation visible in that space.
func (s *Service) filterMemoryDreamSources(ctx context.Context, cfg Settings, status *assistantwire.MemoryDreamStatus) [][]string {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	visibility := sync.OnceValues(func() (*assistantwire.InboxVisibilityConfig, error) {
		inbox, err := s.queryInboxConfig(ctx)
		return inbox.Visibility, err
	})
	devices := sync.OnceValue(func() []Device { return s.devices(ctx) })
	return memorydream.FilterSources(status, s.id, func(kind memoryDreamKind, machine, id string) bool {
		if ctx.Err() != nil || !validSessionID(id) || s.conversationIDAvailable(ctx, id) != nil ||
			s.conversationAvailable(ctx, machine, id) != nil || s.isShadowedAssistant(cfg, machine, id) ||
			s.justMeNow(machine, id) {
			return false
		}
		row, ok := s.historySession(ctx, machine, id)
		if !ok || !s.isAssistantRow(row) || row.IsDeleted() || runSpace(row) != "" {
			return false
		}
		space, known := s.conversationRowSpace(ctx, row)
		if !known || space != "" {
			return false
		}
		noted, err := s.readNotedSpaces(ctx, []string{id})
		if err != nil || noted[id] != "" {
			return false
		}
		if kind == dreamStyle {
			vis, err := visibility()
			return err == nil && !s.checkDreamStyleOriginBlocked(ctx, cfg, machine, id, vis, devices())
		}
		return kind == assistantwire.MemoryDreamKindPreferences
	}, s.visibleMemoryDreamMessage(ctx))
}

// Verify a logical message through the same reader as the conversation page. This also
// withholds anchors into retired segments that the user cleared from the visible history.
func (s *Service) visibleMemoryDreamMessage(ctx context.Context) func(string, string, string) bool {
	index := sync.OnceValues(func() (map[[2]string]*db.LogicalConversation, error) {
		_, rows, err := s.readLogicalIndex(false)
		return rows, err
	})
	return func(machine, session, item string) bool {
		rows, err := index()
		if err != nil || ctx.Err() != nil {
			return false
		}
		logical, err := s.physicalLogicalIndex(rows, machine, session)
		if err != nil {
			return false
		}
		if logical == nil {
			_, _, scoped := proto.ParseSegmentItemID(item)
			return !scoped
		}
		var message proto.Item
		if err := s.call(ctx, machine, "session.item", map[string]any{"session_id": session, "item_id": item}, &message); err != nil {
			return false
		}
		return message.ID == item && (logical.ClearFloorSeq == nil || message.Seq > *logical.ClearFloorSeq)
	}
}

func (s *Service) finishMemoryDreamUndo(ctx context.Context, entry memorydream.Entry) (assistantwire.MemoryDreamUndo, error) {
	var state memoryDreamWriteState
	var err error
	change := *entry.Change
	if entry.Kind == dreamStyle {
		state, err = s.undoMemoryDreamStyle(ctx, entry.MemoryDreamRunIntent, change)
	} else if change.Progress != nil {
		var out memorydream.WriteResult
		err = s.call(ctx, change.Progress.Machine, DeviceAssistantMemory, map[string]any{
			"op": "dream-undo", "cwd": change.Cwd, "operation_id": entry.ID,
		}, &out)
		state = out.State
	}
	if err != nil {
		return assistantwire.MemoryDreamUndoPending, nil
	}
	undo := assistantwire.MemoryDreamUndoConflict
	if state == dreamWriteUndone {
		undo = assistantwire.MemoryDreamUndoUndone
	} else if state == dreamWriteMissing {
		undo = assistantwire.MemoryDreamUndoExpired
	} else if state != dreamWriteConflict {
		return assistantwire.MemoryDreamUndoPending, errors.New("unknown memory organization undo receipt")
	}
	return undo, memorydream.At(s.store()).FinishUndo(ctx, entry.ID, undo)
}
