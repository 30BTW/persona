package convswitch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type batchObserver struct {
	ConversationSwitch
	observe func(OperationKey) Receipt
}

func (o batchObserver) Observe(_ context.Context, k OperationKey) (Receipt, error) {
	return o.observe(k), nil
}

// A status request is suspended in session I/O. The same component must be
// able to record a summary, admit another batch and accept the first item.
func TestBatchParallelStatus(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		entered, resume := make(chan struct{}), make(chan struct{})
		observer := batchObserver{observe: func(k OperationKey) Receipt {
			select {
			case <-entered:
				return k.Accepted(proto.SwitchHandoff)
			default:
				close(entered)
				<-resume
				return k.CancelLost()
			}
		}}
		c := New(chatHost{fakeHost{platformtest.NewBase(t)}, observer})
		var state ConversationSwitchState
		original := queuedBatch("original", "one")
		original.Items[0].Outcome = Switching
		submit(t, c, &state, original)
		target := c.SummaryTarget(ctx, "server", "one", "original-one")
		done := make(chan struct{})
		go func() {
			defer close(done)
			got, err := c.conversationSwitchStatus(ctx, "original", nil)
			if err != nil || !got.Settled || got.Items[0].Outcome != Switched ||
				got.Items[0].SummarySource != proto.HandoffSummaryRuntime {
				t.Errorf("late status: %+v %v", got, err)
			}
		}()
		<-entered
		summary := make(chan struct{})
		go func() {
			defer close(summary)
			c.RecordSummary(ctx, target, proto.HandoffSummaryRuntime, "")
		}()
		submit(t, c, &state, queuedBatch("parallel", "two"))
		<-summary
		current, _, err := c.Load(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := c.Advance(ctx, &current); err != nil {
			t.Fatal(err)
		}
		got, err := c.conversationSwitchStatus(ctx, "parallel", nil)
		if err != nil || !got.Settled || got.Items[0].Outcome != Switched {
			t.Fatalf("parallel status: %+v %v", got, err)
		}
		close(resume)
		<-done
		saved, _, err := c.Load(ctx)
		if err != nil || len(saved.Batches) != 2 || saved.batch("original").Items[0].Version != 2 ||
			saved.batch("original").Items[0].Outcome != Switched || saved.batch("parallel").Items[0].Version != 1 {
			t.Fatalf("progress overwritten: %+v %v", saved, err)
		}
	})
}

// A policy synchronously reenters status and admission before its outer
// progress write. Only the fresh decision and the unrelated plan may win.
func TestBatchPolicyReentry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var c *Component
		var reentered bool
		policy := func(ctx context.Context, working *ConversationSwitchState, _ time.Time) bool {
			if reentered {
				return false
			}
			reentered = true
			got, err := c.conversationSwitchStatus(ctx, "first", nil)
			if err != nil || !got.Settled || got.Items[0].Outcome != Switched {
				t.Fatalf("nested status: %+v %v", got, err)
			}
			var fresh ConversationSwitchState
			submit(t, c, &fresh, queuedBatch("other", "two"))
			if working.batch("first").Items[0].Outcome != Refused {
				t.Fatal("policy did not receive a private copy")
			}
			return false
		}
		observer := batchObserver{observe: func(k OperationKey) Receipt {
			if reentered {
				return k.Accepted(proto.SwitchHandoff)
			}
			return k.CancelLost()
		}}
		c = New(chatHost{fakeHost{platformtest.NewBase(t)}, observer}, policy)
		var state ConversationSwitchState
		submit(t, c, &state, queuedBatch("first", "one"))
		if err := c.Advance(t.Context(), &state); err != nil {
			t.Fatal(err)
		}
		saved, _, err := c.Load(t.Context())
		if err != nil || !reentered || len(saved.Batches) != 2 || saved.batch("first").Items[0].Outcome != Switched ||
			saved.batch("other").Items[0].Outcome != Queued || c.BookIdle() {
			t.Fatalf("reentrant progress: %+v %v", saved, err)
		}
	})
}

type delayedCommit struct {
	*platformtest.MemStore
	committed, resume chan struct{}
}

func (s delayedCommit) UpdateSetting(ctx context.Context, key string, edit func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error) {
	raw, err := s.MemStore.UpdateSetting(ctx, key, edit)
	select {
	case <-s.committed:
	default:
		close(s.committed)
		<-s.resume
	}
	return raw, err
}

// Hold a terminal write after the store commits it. When it returns late its
// idle snapshot must not prevent a wake from finding a newer submission.
func TestBatchWakeAfterDelayedCommit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		base := platformtest.NewBase(t)
		store := delayedCommit{base.MemStore(), make(chan struct{}), make(chan struct{})}
		observer := batchObserver{observe: func(k OperationKey) Receipt { return k.Accepted(proto.SwitchHandoff) }}
		c := New(chatHost{fakeHost{base}, observer})
		var original ConversationSwitchState
		submit(t, c, &original, queuedBatch("first", "one"))
		base.SetStore(store)
		done := make(chan error, 1)
		go func() { done <- c.Advance(t.Context(), &original) }()
		<-store.committed
		var state ConversationSwitchState
		submit(t, c, &state, queuedBatch("new", "two"))
		close(store.resume)
		if err := <-done; err != nil || c.BookIdle() {
			t.Fatalf("late commit suppressed wake: %v", err)
		}
		c.Wake()
		synctest.Wait()
		if !c.BookIdle() {
			t.Fatal("wake did not settle the new batch")
		}
		saved, _, err := c.Load(t.Context())
		if err != nil || saved.batch("new").Items[0].Outcome != Switched {
			t.Fatalf("new batch not run: %+v %v", saved, err)
		}
	})
}

func TestBatchAdvanceWriteFailure(t *testing.T) {
	base := platformtest.NewBase(t)
	observer := batchObserver{observe: func(k OperationKey) Receipt { return k.Accepted(proto.SwitchHandoff) }}
	c := New(chatHost{fakeHost{base}, observer})
	var state ConversationSwitchState
	submit(t, c, &state, queuedBatch("first", "one"))
	injected := errors.New("commit failed")
	base.MemStore().FailPuts(injected)
	if err := c.Advance(t.Context(), &state); !errors.Is(err, injected) || state.Batches[0].Items[0].Outcome != Queued || c.BookIdle() {
		t.Fatalf("published uncommitted progress: %+v %v", state, err)
	}
	base.MemStore().FailPuts(nil)
	got, err := c.conversationSwitchStatus(t.Context(), "first", nil)
	if err != nil || got.Items[0].Outcome != Switched || !c.BookIdle() {
		t.Fatalf("receipt recovery: %+v %v", got, err)
	}
}

type rotationSwitch struct {
	chatSwitches
	started, resume chan struct{}
}

func (r *rotationSwitch) Observe(_ context.Context, k OperationKey) (Receipt, error) {
	if k.id == "other-two" {
		return k.Accepted(proto.SwitchLive), nil
	}
	return Receipt{}, nil
}

func (r *rotationSwitch) Apply(_ context.Context, q ConditionalSwitch) (Receipt, error) {
	select {
	case <-r.started:
		return Receipt{}, db.ErrConversationSwitchBusy
	default:
		close(r.started)
		<-r.resume
		return q.Operation().Accepted(proto.SwitchHandoff), nil
	}
}

// A status read during a rotation must not start the same operation again.
// A second start would see a busy session and reject the successful rotation.
func TestBatchConcurrentRotationStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		base := platformtest.NewBase(t)
		base.SetSessions("server", proto.Session{SessionID: "one", Assistant: true})
		r := &rotationSwitch{started: make(chan struct{}), resume: make(chan struct{})}
		c := New(chatHost{fakeHost{base}, r})
		batch := queuedBatch("rotate", "one")
		batch.AutoFresh = &ConversationSwitchAutoFresh{}
		batch.Items[0].FreshSegment = true
		batch.Items[0].Outcome = Ready
		var state ConversationSwitchState
		submit(t, c, &state, batch)
		done := make(chan error, 1)
		go func() { done <- c.Advance(t.Context(), &state) }()
		<-r.started
		var parallel ConversationSwitchState
		submit(t, c, &parallel, queuedBatch("other", "two"))
		during, err := c.conversationSwitchStatus(t.Context(), batch.ID, nil)
		close(r.resume)
		if advanceErr := <-done; advanceErr != nil {
			t.Fatal(advanceErr)
		}
		after, _, readErr := c.Load(t.Context())
		if err != nil || during.Settled || readErr != nil || len(after.Batches) != 2 ||
			after.batch("rotate").Items[0].Outcome != Switched || after.batch("other").Items[0].Outcome != Switched {
			t.Fatalf("rotation lost to competing start: during=%+v after=%+v errors=%v %v", during, after, err, readErr)
		}
	})
}

type statefulSingleSwitch struct {
	mu      sync.Mutex
	epoch   int64
	active  *db.ConversationSwitch
	history map[string]Receipt
	begins  []LogicalSwitchRequest
}

func newStatefulSingleSwitch() *statefulSingleSwitch {
	return &statefulSingleSwitch{epoch: 1, history: map[string]Receipt{}}
}

func (s *statefulSingleSwitch) Inspect(_ context.Context, k OperationKey, row proto.Session) (SwitchSnapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var c *db.LogicalConversation
	if s.active != nil || s.epoch > 1 {
		opCopy := s.active
		if opCopy != nil {
			cp := *opCopy
			opCopy = &cp
		}
		c = &db.LogicalConversation{
			MachineID: k.ref.MachineID,
			SessionID: k.ref.SessionID,
			Epoch:     s.epoch,
			Switch:    opCopy,
		}
	}
	snap, err := NewSnapshot(k.ref, row, nil, models.ConversationExecution{Machine: k.ref.MachineID, Launcher: "claude"}, time.Time{})
	if err != nil {
		return SwitchSnapshot{}, err
	}
	snap.epoch = s.epoch
	if c != nil && c.Switch != nil {
		snap.pending = HandoffReceipt(c.Switch, nil, nil)
	}
	return snap, nil
}

func (s *statefulSingleSwitch) Begin(_ context.Context, _, _ string, req LogicalSwitchRequest) (Receipt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.begins = append(s.begins, req)
	if old, ok := s.history[req.OperationID]; ok {
		return Started(old.id, old.phase, 0), nil
	}
	if s.active != nil {
		return Receipt{}, db.ErrConversationSwitchBusy
	}
	if req.ExpectedEpoch != s.epoch {
		return Receipt{}, db.ErrConversationEpoch
	}
	s.active = &db.ConversationSwitch{
		OperationID:   req.OperationID,
		ExpectedEpoch: req.ExpectedEpoch,
		Phase:         "preparing",
	}
	r := Started(req.OperationID, "preparing", s.epoch)
	s.history[req.OperationID] = r
	return r, nil
}

func (s *statefulSingleSwitch) Apply(ctx context.Context, q ConditionalSwitch) (Receipt, error) {
	m, id, _, _ := q.Operation().Address()
	return s.Begin(ctx, m, id, q.Handoff())
}

func (s *statefulSingleSwitch) Observe(_ context.Context, k OperationKey) (Receipt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.history[k.id], nil
}

func (s *statefulSingleSwitch) CancelBeforeActivation(_ context.Context, k OperationKey, reason string) (Receipt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active != nil && s.active.OperationID == k.id && s.active.Phase == "preparing" && s.epoch == k.epoch {
		s.active = nil
		r := Receipt{id: k.id, epoch: k.epoch, phase: "rejected", reason: reason, level: models.SwitchHandoff}
		s.history[k.id] = r
		return k.Accepted(""), nil
	}
	if prev, ok := s.history[k.id]; ok && prev.phase == "rejected" && prev.reason == reason {
		return k.Accepted(""), nil
	}
	return k.CancelLost(), nil
}

func (s *statefulSingleSwitch) AcceptIdle(_ context.Context, k OperationKey) (Receipt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active != nil && s.active.OperationID == k.id && s.active.Phase == "active" {
		s.active = nil
		r := k.Accepted(models.SwitchHandoff)
		s.history[k.id] = r
		return r, nil
	}
	return Receipt{}, nil
}

func (s *statefulSingleSwitch) activate(opID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active == nil || s.active.OperationID != opID || s.active.Phase != "preparing" {
		return false
	}
	s.epoch++
	s.active.Phase = "active"
	s.history[opID] = Receipt{id: opID, epoch: s.active.ExpectedEpoch, phase: "active", level: models.SwitchHandoff}
	return true
}

func TestLogicalRoutesBeginThroughConversationSwitch(t *testing.T) {
	base := platformtest.NewBase(t)
	nilComp := New(fakeHost{base})
	nilComp.LogicalRoutes()
	muxNil := http.NewServeMux()
	for _, pattern := range base.Patterns() {
		muxNil.HandleFunc(pattern, base.Route(pattern))
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations/side/switch",
		bytes.NewBufferString(`{"source_machine_id":"server","operation_id":"op-1","expected_epoch":1,"machine_id":"server","launcher":"codex"}`))
	rec := httptest.NewRecorder()
	muxNil.ServeHTTP(rec, req)
	if rec.Code == http.StatusOK {
		t.Fatalf("expected unavailable refusal when ConversationSwitch is nil, got %d %s", rec.Code, rec.Body.String())
	}

	base2 := platformtest.NewBase(t)
	sw := newStatefulSingleSwitch()
	comp := New(chatHost{fakeHost: fakeHost{base2}, switches: sw})
	comp.LogicalRoutes()
	mux := http.NewServeMux()
	for _, pattern := range base2.Patterns() {
		mux.HandleFunc(pattern, base2.Route(pattern))
	}

	postSwitch := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations/side/switch",
		bytes.NewBufferString(`{"source_machine_id":"server","operation_id":"op-1","expected_epoch":1,"machine_id":"server","launcher":"codex"}`))
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, postSwitch)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /switch status = %d body = %s", rec.Code, rec.Body.String())
	}
	var started struct {
		OperationID string `json:"operation_id"`
		Phase       string `json:"phase"`
		Epoch       int64  `json:"epoch"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &started); err != nil {
		t.Fatal(err)
	}
	if started.OperationID != "op-1" || started.Phase != "preparing" || started.Epoch != 1 {
		t.Fatalf("POST /switch reply = %+v, want op-1 preparing epoch 1", started)
	}

	getOp := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/conversations/side/switch/op-1?machine_id=server", nil)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, getOp)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /switch/op-1 status = %d body = %s", rec.Code, rec.Body.String())
	}
	var observed struct {
		OperationID string `json:"operation_id"`
		Phase       string `json:"phase"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &observed); err != nil || observed.OperationID != "op-1" || observed.Phase != "preparing" {
		t.Fatalf("GET /switch/op-1 = %+v %v", observed, err)
	}

	// Cancel op-1 so POST /new-segment can begin a fresh segment through the same ConversationSwitch.Begin boundary.
	if r, err := sw.CancelBeforeActivation(t.Context(), OperationKey{ref: assistantwire.SessionRef{MachineID: "server", SessionID: "side"}, id: "op-1", epoch: 1}, "reset"); err != nil || r.phase != "accepted" {
		t.Fatalf("cancel op-1: %+v %v", r, err)
	}
	postNewSeg := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations/side/new-segment",
		bytes.NewBufferString(`{"machine_id":"server","operation_id":"op-2","expected_epoch":1,"carry":"reference"}`))
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, postNewSeg)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /new-segment status = %d body = %s", rec.Code, rec.Body.String())
	}
	sw.mu.Lock()
	gotBegins := len(sw.begins)
	sw.mu.Unlock()
	if gotBegins != 2 {
		t.Fatalf("ConversationSwitch.Begin calls = %d, want 2", gotBegins)
	}
}

// Exercises single-conversation concurrent switching, pre-activation cancellation racing with activation,
// and crash-restart Observe recovery under -race.
func TestSingleConversationConcurrentSwitchCancelAndObserveRecovery(t *testing.T) {
	ctx := t.Context()
	for iter := range 12 {
		base := platformtest.NewBase(t)
		base.SetSessions("server", proto.Session{SessionID: "one", Assistant: true, Launcher: "claude", Status: proto.StatusIdle})
		sw := newStatefulSingleSwitch()
		c := New(chatHost{fakeHost: fakeHost{base}, switches: sw})

		forward := ConversationSwitchBatch{
			ID: "fwd",
			Items: []ConversationSwitchItem{{
				Machine:        "server",
				ConversationID: "one",
				ExpectedEpoch:  1,
				Before:         models.ConversationExecution{Machine: "server", Launcher: "claude"},
				Target:         models.ConversationExecution{Machine: "server", Launcher: "codex"},
				OperationID:    "op-fwd",
				Outcome:        Queued,
			}},
		}
		var state ConversationSwitchState
		submit(t, c, &state, forward)
		if err := c.Advance(ctx, &state); err != nil {
			t.Fatalf("iter %d: initial advance: %v", iter, err)
		}
		if got := state.batch("fwd").Items[0]; got.Outcome != Switching || got.Phase != "preparing" {
			t.Fatalf("iter %d: expected preparing switch, got %+v", iter, got)
		}

		// Queue a pre-activation cancel batch referencing the same operation ID.
		cancelBatch := ConversationSwitchBatch{
			ID:        "cancel",
			RestoreOf: "fwd",
			Items: []ConversationSwitchItem{{
				Machine:        "server",
				ConversationID: "one",
				ExpectedEpoch:  1,
				Before:         models.ConversationExecution{Machine: "server", Launcher: "claude"},
				Target:         models.ConversationExecution{Machine: "server", Launcher: "claude"},
				OperationID:    "op-fwd",
				Outcome:        Queued,
				Cancel:         true,
			}},
		}
		submit(t, c, &state, cancelBatch)

		// Race: (1) cancel Advance, (2) activation + idle accept, (3) competing Begin on same conversation, (4) status Observe.
		var wg sync.WaitGroup
		wg.Add(4)
		go func() {
			defer wg.Done()
			_, _ = c.Refresh(ctx)
		}()
		go func() {
			defer wg.Done()
			if sw.activate("op-fwd") {
				_, _ = c.Refresh(ctx)
			}
		}()
		go func() {
			defer wg.Done()
			_, _ = sw.Begin(ctx, "server", "one", LogicalSwitchRequest{
				OperationID: "op-competing", ExpectedEpoch: 1, MachineID: "server", Launcher: "codex",
			})
		}()
		go func() {
			defer wg.Done()
			_, _ = c.conversationSwitchStatus(ctx, "fwd", nil)
		}()
		wg.Wait()

		// Simulate crash-restart: a brand-new Component on the same store and ConversationSwitch recovers via Observe.
		restarted := New(chatHost{fakeHost: fakeHost{base}, switches: sw})
		recovered, err := restarted.Refresh(ctx)
		if err != nil {
			t.Fatalf("iter %d: restarted refresh: %v", iter, err)
		}
		fwdItem := recovered.batch("fwd").Items[0]
		cancelItem := recovered.batch("cancel").Items[0]
		if !ItemsSettled([]ConversationSwitchItem{fwdItem, cancelItem}) {
			t.Fatalf("iter %d: expected settled outcomes after recovery, got fwd=%+v cancel=%+v", iter, fwdItem, cancelItem)
		}
		// Invariant: either pre-activation cancel won (fwd=Refused, cancel=Switched) OR activation won (fwd=Switched, cancel=Refused).
		cancelWon := fwdItem.Outcome == Refused && cancelItem.Outcome == Switched
		activateWon := fwdItem.Outcome == Switched && cancelItem.Outcome == Refused
		if cancelWon == activateWon {
			t.Fatalf("iter %d: invariant violated: fwd=%+v cancel=%+v", iter, fwdItem, cancelItem)
		}
	}
}

func TestBatchOwnsOperationAndFollowHandoffsRace(t *testing.T) {
	ctx := t.Context()
	base := platformtest.NewBase(t)
	c := New(fakeHost{base})
	var state ConversationSwitchState
	submit(t, c, &state, queuedBatch("b1", "one"))

	owned, err := c.BatchOwnsOperation(ctx, "server", "one", "b1-one")
	if err != nil || !owned {
		t.Fatalf("BatchOwnsOperation(b1-one) = (%v, %v), want (true, nil)", owned, err)
	}
	owned, err = c.BatchOwnsOperation(ctx, "server", "one", "other-op")
	if err != nil || owned {
		t.Fatalf("BatchOwnsOperation(other-op) = (%v, %v), want (false, nil)", owned, err)
	}
	owned, err = c.BatchOwnsOperation(ctx, "server", "one", "")
	if err != nil || owned {
		t.Fatalf("BatchOwnsOperation('') = (%v, %v), want (false, nil)", owned, err)
	}

	now := time.Now()
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			c.FollowHandoffs().Note("one", "codex", now, i%2 == 0)
			_ = c.FollowHandoffs().Held("one", "codex", now.Add(time.Minute))
		}(i)
	}
	wg.Wait()
}

func TestHasPendingBatchTracksOnlyExplicitNonFreshSwitches(t *testing.T) {
	base := platformtest.NewBase(t)
	c := New(fakeHost{base})
	var state ConversationSwitchState

	// Explicit queued model switch sets HasPendingBatch.
	submit(t, c, &state, queuedBatch("b-explicit", "chat-1"))
	if !c.HasPendingBatch("chat-1") {
		t.Fatal("HasPendingBatch(chat-1) = false after explicit submit, want true")
	}
	if c.HasPendingBatch("chat-other") {
		t.Fatal("HasPendingBatch(chat-other) = true, want false")
	}

	// Automatic fallback, first-turn restore, auto-fresh rotation, and fresh-segment switches must NOT set HasPendingBatch.
	fbBatch := queuedBatch("b-fb", "chat-fb")
	fbBatch.FirstTurn = true
	fbBatch.Fallback = &ConversationSwitchFallback{}
	submit(t, c, &state, fbBatch)
	if c.HasPendingBatch("chat-fb") {
		t.Fatal("limit fallback batch must not mark HasPendingBatch")
	}

	afBatch := queuedBatch("b-af", "chat-af")
	afBatch.AutoFresh = &ConversationSwitchAutoFresh{}
	submit(t, c, &state, afBatch)
	if c.HasPendingBatch("chat-af") {
		t.Fatal("auto-fresh batch must not mark HasPendingBatch")
	}

	freshBatch := queuedBatch("b-fresh", "chat-fresh")
	freshBatch.Items[0].FreshSegment = true
	submit(t, c, &state, freshBatch)
	if c.HasPendingBatch("chat-fresh") {
		t.Fatal("fresh-segment batch must not mark HasPendingBatch")
	}

	// Once settled, HasPendingBatch clears on remember and notifies cleared IDs.
	settled := state.workingCopy()
	for i := range settled.Batches {
		for j := range settled.Batches[i].Items {
			if settled.Batches[i].Items[j].ConversationID == "chat-1" {
				settled.Batches[i].Items[j].Outcome = Switched
			}
		}
	}
	cleared, resync := c.conversationSwitches.remember(c.conversationSwitches.revision(), 0, settled, false)
	if resync || len(cleared) != 1 || cleared[0] != "chat-1" || c.HasPendingBatch("chat-1") {
		t.Fatalf("remember after settle: cleared=%v resync=%v pending=%v", cleared, resync, c.HasPendingBatch("chat-1"))
	}

	// Out-of-order stale commit (lower commitSeq) must NEVER resurrect a settled ID and requests resync.
	staleSeq := c.conversationSwitches.nextCommitSeq()
	newerSeq := c.conversationSwitches.nextCommitSeq()
	c.conversationSwitches.remember(c.conversationSwitches.revision(), newerSeq, settled, true)
	_, resyncStale := c.conversationSwitches.remember(c.conversationSwitches.revision(), staleSeq, state, true)
	if !resyncStale || c.HasPendingBatch("chat-1") {
		t.Fatalf("stale commit resurrected chat-1: resync=%v pending=%v", resyncStale, c.HasPendingBatch("chat-1"))
	}

	// Cold-start Warm loads durable queued explicit batches into b.pending before any Refresh/Advance.
	var coldState ConversationSwitchState
	coldBatch := queuedBatch("b-warm", "chat-warm")
	coldBase := platformtest.NewBase(t)
	coldWriter := New(fakeHost{coldBase})
	submit(t, coldWriter, &coldState, coldBatch)
	restarted := New(fakeHost{coldBase})
	if restarted.HasPendingBatch("chat-warm") {
		t.Fatal("fresh component before Warm unexpectedly had chat-warm pending")
	}
	restarted.Warm(t.Context())
	if !restarted.HasPendingBatch("chat-warm") {
		t.Fatal("Warm did not populate HasPendingBatch(chat-warm) from durable store")
	}

	// Cold-start Refresh syncs pending BEFORE Advance runs.
	restarted2 := New(fakeHost{coldBase})
	if _, err := restarted2.Refresh(t.Context()); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if !restarted2.HasPendingBatch("chat-warm") {
		t.Fatal("Refresh did not sync HasPendingBatch(chat-warm) from durable store")
	}
}
