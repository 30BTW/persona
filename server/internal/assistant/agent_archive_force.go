package assistant

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistant/cardanswer"
	"github.com/nwverse/persona/server/internal/assistant/idleclose"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Force archive is an explicit cancellation of a confirmation-blocked Agent, not a general busy override.

func (s *Service) forceArchivePrecheck(ctx context.Context, mid, sid string) (proto.Session, []string, error) {
	row, err := s.agentArchiveTarget(ctx, mid, sid)
	if err != nil {
		return proto.Session{}, nil, err
	}
	raw, listed, err := s.readNodeSession(row.MachineID, sid)
	if err != nil {
		return proto.Session{}, nil, err
	}
	ixIDs, refusalKey := idleclose.EvaluateForceArchivePrecheck(row, raw, listed, sid, s.pendingInteractions())
	if refusalKey != "" {
		return proto.Session{}, nil, archiveRefusal(http.StatusConflict, "agent_busy", i18n.ErrEnglish("hub-agent_archives."+refusalKey))
	}
	return row, ixIDs, nil
}

func (s *Service) forceArchiveConfirmation(ctx context.Context, mid, sid string) error {
	row, ixIDs, err := s.forceArchivePrecheck(ctx, mid, sid)
	if err != nil {
		return err
	}
	// Persist the archive and close fence together before the node can cancel its runtime.
	provisional, err := s.confirmationArchiveFenceAt(ctx, row, true)
	if err != nil {
		return err
	}
	row.ArchiveChangedAt = archiveread.ChangedAt(provisional)
	closeCtx, cancel := context.WithTimeout(ctx, agentArchiveCloseTimeout)
	defer cancel()
	closeParams := idleclose.ForceCloseParams(sid, row.Rev, ixIDs)
	// Closing kills the terminal or closes the provider runtime. Never press Enter or approve the pending request.
	// The node checks blocked again; a failed close leaves the Agent visible and its cards intact.
	if err := s.nodeCall(closeCtx, row.MachineID, "session.close", closeParams, nil); err != nil {
		// The request may already be cancelled. Roll back with a separate bounded context.
		return errors.Join(err, s.confirmationArchiveFence(context.WithoutCancel(ctx), row, false))
	}
	closedAt := time.Now().UTC()
	idleclose.CancelCapturedConfirmations(s.pendingInteractions(), row.MachineID, sid, ixIDs, s.resolve, func(id string, err error) {
		if !errors.Is(err, cardanswer.ErrNotPending) {
			s.logf("force archive %s: cancel confirmation %s after close: %v", short(sid), id, err)
		}
	})
	publishMark, err := s.noteAgentArchiveClosed(ctx, row, closedAt, true)
	if err != nil {
		return err
	}
	if publishMark != 0 {
		s.publishListAtArchiveMark(row.MachineID, publishMark)
		s.refreshDirectionTree(false)
	}
	return nil
}

// confirmationArchiveFence never publishes an archived confirmation with an empty ClosedAt.
// A failed close turns only its own provisional record into a new restored generation; a stale rollback leaves a
// newer restore, archive or close generation untouched.
func (s *Service) confirmationArchiveFence(ctx context.Context, row proto.Session, closing bool) error {
	_, err := s.confirmationArchiveFenceAt(ctx, row, closing)
	return err
}

func (s *Service) confirmationArchiveFenceAt(ctx context.Context, row proto.Session, closing bool) (time.Time, error) {
	ctx, cancel := context.WithTimeout(ctx, agentArchiveTimeout)
	defer cancel()
	b := &s.agentArchives
	if err := b.lock(ctx); err != nil {
		return time.Time{}, err
	}
	defer b.unlock()
	if err := s.loadAgentArchivesLocked(ctx); err != nil {
		return time.Time{}, err
	}
	snapshot := archiveread.Snapshot(row)
	snapshot.SessionID = archiveread.SessionIDOf(row) // where noteAgentArchiveAt keeps it
	key := runtimeListID(row.MachineID, snapshot.SessionID)
	prev, hasPrev := b.records[key]
	rec, changedAt, write := idleclose.ApplyConfirmationFence(prev, hasPrev, snapshot, row.ArchiveChangedAt, closing, time.Now().UTC(), agentArchiveCloseTimeout+agentArchiveTimeout, archiveSourceFrom(ctx))
	if !write {
		return changedAt, nil
	}
	next := maps.Clone(b.records)
	next[key] = rec
	if err := s.saveAgentArchivesLocked(ctx, next); err != nil {
		return time.Time{}, err
	}
	delete(b.pending, key)
	return changedAt, nil
}
