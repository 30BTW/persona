package migrate

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

var (
	ErrInvalidRequest  = errors.New("invalid assistant migration request")
	ErrTargetBlocked   = errors.New("assistant migration preflight has blocking items")
	ErrPlanDigest      = errors.New("assistant migration plan digest does not match the current preview")
	ErrRequestConflict = errors.New("assistant migration request id was already used for a different scope")
	ErrBatchActive     = errors.New("another assistant migration batch is still active")
	ErrNotFound        = errors.New("assistant migration batch not found")
	ErrNotRetryable    = errors.New("assistant migration batch has no retryable step")
	ErrUndoUnavailable = errors.New("assistant migration batch has no applied step to undo")
	ErrConflict        = errors.New("assistant migration current value changed after preflight")
	ErrTargetExists    = errors.New("assistant migration target file already exists")
)

type classifiedError struct {
	err       error
	retryable bool
	uncertain bool
}

func (e *classifiedError) Error() string { return e.err.Error() }
func (e *classifiedError) Unwrap() error { return e.err }

// Temporary marks a failed operation as safe to retry through the step's conditional or native idempotency checks.
func Temporary(err error) error {
	if err == nil {
		return nil
	}
	return &classifiedError{err: err, retryable: true}
}

// Uncertain marks an operation whose commit outcome is unknown. It is not replayed blindly; status reconciliation is
// required before any retry.
func Uncertain(err error) error {
	if err == nil {
		return nil
	}
	return &classifiedError{err: err, retryable: false, uncertain: true}
}

// Service owns no cache: every transition is decoded from and committed to the durable setting.
type Service struct {
	store Store
	ports Ports
	now   func() time.Time
	newID func() string
	async bool

	pollInterval time.Duration

	mu      sync.Mutex
	running map[string]bool
}

// New returns a migration orchestrator. Nil individual ports produce explicit unknown preflight items rather than
// silent success.
func New(store Store, ports Ports) *Service {
	return &Service{
		store: store, ports: ports, now: time.Now, newID: randomBatchID, async: true,
		pollInterval: time.Second,
		running:      make(map[string]bool),
	}
}

func randomBatchID() string {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return fmt.Sprintf("migration-%d", time.Now().UnixNano())
	}
	return "migration-" + hex.EncodeToString(raw[:])
}

func validIdentifier(value string, max int) bool {
	return value != "" && len(value) <= max && strings.TrimSpace(value) == value &&
		!strings.ContainsAny(value, "\x00\r\n")
}

// Create handles both preview and confirmation. A preview never calls UpdateSetting and never invokes a mutation port.
func (s *Service) Create(ctx context.Context, req assistantwire.AssistantMigrationCreateRequest) (
	assistantwire.AssistantMigrationReply, error) {
	if s == nil || s.store == nil {
		return assistantwire.AssistantMigrationReply{}, errors.New("assistant migration store is unavailable")
	}
	if !validIdentifier(string(req.TargetMachineID), 256) {
		return assistantwire.AssistantMigrationReply{}, fmt.Errorf("%w: target machine", ErrInvalidRequest)
	}
	if !req.Preview {
		if !validIdentifier(string(req.RequestID), maxRequestIDBytes) {
			return assistantwire.AssistantMigrationReply{}, fmt.Errorf("%w: request_id", ErrInvalidRequest)
		}
		if !validIdentifier(req.PlanDigest, 128) {
			return assistantwire.AssistantMigrationReply{}, fmt.Errorf("%w: plan_digest", ErrInvalidRequest)
		}
		if previous, found, err := s.findExistingRequest(ctx, req); err != nil {
			return assistantwire.AssistantMigrationReply{}, err
		} else if found {
			return previous, nil
		}
	}
	snapshots := newPlanSnapshots()
	plan, err := s.buildPlan(ctx, req, snapshots)
	if err != nil {
		return assistantwire.AssistantMigrationReply{}, err
	}
	if req.Preview {
		return assistantwire.AssistantMigrationReply{Plan: &plan}, nil
	}
	if req.PlanDigest != plan.PlanDigest {
		return assistantwire.AssistantMigrationReply{Plan: &plan}, ErrPlanDigest
	}
	if !plan.CanExecute {
		return assistantwire.AssistantMigrationReply{Plan: &plan}, ErrTargetBlocked
	}
	now := s.now().UTC()
	b, err := s.newBatch(req, plan, snapshots, now)
	if err != nil {
		return assistantwire.AssistantMigrationReply{Plan: &plan}, err
	}
	created := false
	reply := assistantwire.AssistantMigrationReply{}
	_, err = s.store.UpdateSetting(ctx, SettingKey, func(raw json.RawMessage) (json.RawMessage, error) {
		l, err := decodeLedger(raw)
		if err != nil {
			return nil, err
		}
		if previous, ok := l.findRequest(string(req.RequestID)); ok {
			if previous.PlanDigest != req.PlanDigest || previous.TargetMachineID != string(req.TargetMachineID) ||
				previous.Plan.IncludeFiles != req.IncludeFiles || previous.Plan.MoveInboxTwin != plan.MoveInboxTwin {
				return nil, ErrRequestConflict
			}
			view := previous.wire()
			reply = assistantwire.AssistantMigrationReply{Batch: &view, Duplicate: true}
			return nil, nil
		}
		for _, other := range l.Batches {
			if other.State == assistantwire.AssistantMigrationBatchExecuting || other.State == assistantwire.AssistantMigrationBatchUndoing {
				return nil, ErrBatchActive
			}
		}
		l.Batches = append(l.Batches, b)
		l.prune()
		encoded, err := l.marshal()
		if err != nil {
			return nil, err
		}
		created = true
		view := b.wire()
		reply = assistantwire.AssistantMigrationReply{Batch: &view}
		return encoded, nil
	})
	if err != nil {
		return assistantwire.AssistantMigrationReply{Plan: &plan}, err
	}
	if created && reply.Batch != nil {
		s.kick(string(reply.Batch.ID))
	}
	return reply, nil
}

func (s *Service) findExistingRequest(ctx context.Context, req assistantwire.AssistantMigrationCreateRequest) (
	assistantwire.AssistantMigrationReply, bool, error) {
	var raw json.RawMessage
	found, err := s.store.Setting(ctx, SettingKey, &raw)
	if err != nil {
		return assistantwire.AssistantMigrationReply{}, false, err
	}
	if !found {
		return assistantwire.AssistantMigrationReply{}, false, nil
	}
	l, err := decodeLedger(raw)
	if err != nil {
		return assistantwire.AssistantMigrationReply{}, false, err
	}
	previous, ok := l.findRequest(string(req.RequestID))
	if !ok {
		return assistantwire.AssistantMigrationReply{}, false, nil
	}
	moveTwin := true
	if req.MoveInboxTwin != nil {
		moveTwin = *req.MoveInboxTwin
	}
	if previous.PlanDigest != req.PlanDigest || previous.TargetMachineID != string(req.TargetMachineID) ||
		previous.Plan.IncludeFiles != req.IncludeFiles || previous.Plan.MoveInboxTwin != moveTwin {
		return assistantwire.AssistantMigrationReply{}, true, ErrRequestConflict
	}
	view := previous.wire()
	return assistantwire.AssistantMigrationReply{Batch: &view, Duplicate: true}, true, nil
}

// Get returns one durable batch after a page reload or manager restart.
func (s *Service) Get(ctx context.Context, id string) (assistantwire.AssistantMigrationReply, error) {
	if !validIdentifier(id, maxBatchIDBytes) {
		return assistantwire.AssistantMigrationReply{}, ErrNotFound
	}
	var raw json.RawMessage
	found, err := s.store.Setting(ctx, SettingKey, &raw)
	if err != nil {
		return assistantwire.AssistantMigrationReply{}, fmt.Errorf("read assistant migration state: %w", err)
	}
	if !found {
		return assistantwire.AssistantMigrationReply{}, ErrNotFound
	}
	l, err := decodeLedger(raw)
	if err != nil {
		return assistantwire.AssistantMigrationReply{}, err
	}
	b, ok := l.find(id)
	if !ok {
		return assistantwire.AssistantMigrationReply{}, ErrNotFound
	}
	if (b.State == assistantwire.AssistantMigrationBatchExecuting ||
		b.State == assistantwire.AssistantMigrationBatchUndoing ||
		b.UndoRequested && !b.UndoReady) && !s.isRunning(id) {
		hasRunning, hasPending, hasPolling := false, false, b.UndoRequested && !b.UndoReady
		for _, st := range b.Steps {
			hasRunning = hasRunning || st.Status == assistantwire.AssistantMigrationRunning ||
				st.UndoStatus == assistantwire.AssistantMigrationRunning
			hasPending = hasPending || st.Status == assistantwire.AssistantMigrationPending ||
				st.UndoStatus == assistantwire.AssistantMigrationPending
			hasPolling = hasPolling || st.Kind == assistantwire.AssistantMigrationConversation &&
				((st.Status == assistantwire.AssistantMigrationRunning || st.Status == assistantwire.AssistantMigrationInDoubt) && len(st.NativeBatches) > 0 ||
					st.UndoStatus == assistantwire.AssistantMigrationRunning && len(st.UndoBatches) > 0)
		}
		if hasRunning {
			if err := s.interruptRunning(ctx, id); err != nil {
				return assistantwire.AssistantMigrationReply{}, err
			}
			b, err = s.loadBatch(ctx, id)
			if err != nil {
				return assistantwire.AssistantMigrationReply{}, err
			}
			for _, st := range b.Steps {
				hasPending = hasPending || st.Status == assistantwire.AssistantMigrationPending ||
					st.UndoStatus == assistantwire.AssistantMigrationPending
			}
		}
		if hasPending || hasPolling {
			s.kick(id)
		}
	}
	view := b.wire()
	return assistantwire.AssistantMigrationReply{Batch: &view}, nil
}

// List returns recent batches newest first, including terminal batches retained for refresh recovery.
func (s *Service) List(ctx context.Context) (assistantwire.AssistantMigrationListReply, error) {
	var raw json.RawMessage
	found, err := s.store.Setting(ctx, SettingKey, &raw)
	if err != nil {
		return assistantwire.AssistantMigrationListReply{}, fmt.Errorf("read assistant migration state: %w", err)
	}
	if !found {
		return assistantwire.AssistantMigrationListReply{Batches: []assistantwire.AssistantMigrationBatch{}}, nil
	}
	l, err := decodeLedger(raw)
	if err != nil {
		return assistantwire.AssistantMigrationListReply{}, err
	}
	sortBatchesNewest(l.Batches)
	out := assistantwire.AssistantMigrationListReply{Batches: make([]assistantwire.AssistantMigrationBatch, 0, len(l.Batches))}
	for _, b := range l.Batches {
		out.Batches = append(out.Batches, b.wire())
	}
	return out, nil
}

// Retry requeues only failed steps explicitly marked retryable. Successful steps keep their snapshots and native
// batch ids, and an uncertain conversation start is never replayed without status reconciliation.
func (s *Service) Retry(ctx context.Context, id string) (assistantwire.AssistantMigrationReply, error) {
	now := s.now().UTC()
	reply := assistantwire.AssistantMigrationReply{}
	changed := false
	_, err := s.store.UpdateSetting(ctx, SettingKey, func(raw json.RawMessage) (json.RawMessage, error) {
		l, err := decodeLedger(raw)
		if err != nil {
			return nil, err
		}
		b, ok := l.find(id)
		if !ok {
			return nil, ErrNotFound
		}
		if b.UndoRequested && !b.UndoReady {
			return nil, ErrBatchActive
		}
		if b.UndoRequested {
			for _, st := range b.Steps {
				if stepHasApplied(st) && st.UndoStatus == assistantwire.AssistantMigrationRestoreFailed {
					if st.Kind == assistantwire.AssistantMigrationConversation && len(st.UndoBatches) > 0 {
						st.UndoStatus = assistantwire.AssistantMigrationRunning
					} else {
						st.UndoStatus = assistantwire.AssistantMigrationPending
					}
					st.UndoError = ""
					changed = true
				}
			}
			if !changed && b.State != assistantwire.AssistantMigrationBatchUndoPartial {
				view := b.wire()
				reply = assistantwire.AssistantMigrationReply{Batch: &view, Duplicate: true}
				return nil, nil
			}
			b.State = assistantwire.AssistantMigrationBatchUndoing
		} else {
			for _, st := range b.Steps {
				if (st.Status == assistantwire.AssistantMigrationFailed ||
					st.Status == assistantwire.AssistantMigrationInDoubt) && st.Retryable {
					st.Status = assistantwire.AssistantMigrationPending
					st.ReasonCode = ""
					st.Error = ""
					st.Retryable = false
					changed = true
				}
				if st.Kind == assistantwire.AssistantMigrationDefaultMachine &&
					st.Status == assistantwire.AssistantMigrationBlocked && st.ReasonCode == "dependent_conversation_failed" {
					st.Status = assistantwire.AssistantMigrationPending
					st.ReasonCode = ""
					st.Error = ""
					changed = true
				}
			}
			if !changed {
				return nil, ErrNotRetryable
			}
			b.State = assistantwire.AssistantMigrationBatchExecuting
			b.CompletedAt = time.Time{}
		}
		b.UpdatedAt = now
		encoded, err := l.marshal()
		if err != nil {
			return nil, err
		}
		view := b.wire()
		reply = assistantwire.AssistantMigrationReply{Batch: &view}
		return encoded, nil
	})
	if err != nil {
		return assistantwire.AssistantMigrationReply{}, err
	}
	if changed {
		s.kick(id)
	}
	return reply, nil
}

// Undo starts conditional reverse recovery. Copied files deliberately have no undo step and remain on the target.
func (s *Service) Undo(ctx context.Context, id, requestID string) (assistantwire.AssistantMigrationReply, error) {
	if requestID != "" && !validIdentifier(requestID, maxRequestIDBytes) {
		return assistantwire.AssistantMigrationReply{}, fmt.Errorf("%w: request_id", ErrInvalidRequest)
	}
	now := s.now().UTC()
	reply := assistantwire.AssistantMigrationReply{}
	changed := false
	_, err := s.store.UpdateSetting(ctx, SettingKey, func(raw json.RawMessage) (json.RawMessage, error) {
		l, err := decodeLedger(raw)
		if err != nil {
			return nil, err
		}
		b, ok := l.find(id)
		if !ok {
			return nil, ErrNotFound
		}
		if b.UndoRequested {
			if requestID != "" && b.UndoRequestID != "" && requestID != b.UndoRequestID {
				return nil, ErrRequestConflict
			}
			view := b.wire()
			reply = assistantwire.AssistantMigrationReply{Batch: &view, Duplicate: true}
			return nil, nil
		}
		hasApplied, inFlight := false, b.State == assistantwire.AssistantMigrationBatchExecuting
		for _, st := range b.Steps {
			hasApplied = hasApplied || stepHasApplied(st)
			inFlight = inFlight || st.Status == assistantwire.AssistantMigrationRunning
		}
		if !hasApplied && !inFlight {
			return nil, ErrUndoUnavailable
		}
		b.UndoRequested = true
		b.UndoRequestID = requestID
		b.UndoneAt = time.Time{}
		if inFlight {
			// Keep the forward lifecycle until the running call has committed its outcome. Run performs the
			// transition in prepareUndo after re-reading the ledger and seeing no running forward step.
			b.State = assistantwire.AssistantMigrationBatchExecuting
		} else {
			b.UndoReady = true
			b.State = assistantwire.AssistantMigrationBatchUndoing
			for _, st := range b.Steps {
				if stepHasApplied(st) && !st.UndoDone {
					st.UndoStatus = assistantwire.AssistantMigrationPending
				}
			}
		}
		b.UpdatedAt = now
		changed = true
		encoded, err := l.marshal()
		if err != nil {
			return nil, err
		}
		view := b.wire()
		reply = assistantwire.AssistantMigrationReply{Batch: &view}
		return encoded, nil
	})
	if err != nil {
		return assistantwire.AssistantMigrationReply{}, err
	}
	if changed {
		s.kick(id)
	}
	return reply, nil
}

func (s *Service) isRunning(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running[id]
}

func (s *Service) kick(id string) {
	if !s.async {
		return
	}
	s.mu.Lock()
	if s.running[id] {
		s.mu.Unlock()
		return
	}
	s.running[id] = true
	s.mu.Unlock()
	go func() {
		defer func() {
			s.mu.Lock()
			delete(s.running, id)
			s.mu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		_ = s.Run(ctx, id)
	}()
}

func sortBatchesNewest(batches []*batch) {
	sort.SliceStable(batches, func(i, j int) bool {
		a, b := batches[i], batches[j]
		if a.CreatedAt.Equal(b.CreatedAt) {
			return a.ID > b.ID
		}
		return a.CreatedAt.After(b.CreatedAt)
	})
}
