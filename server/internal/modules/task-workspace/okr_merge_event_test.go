package taskworkspace

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
	"pgregory.net/rapid"
)

// busyAwareEventPort mirrors the scheduler's occurrence mutual exclusion: a
// second event run for the same owned task while one is live receives
// ErrOwnedRunBusy instead of executing the fake twice. Crash recovery then
// distinguishes a live in-process run (busy, coalesce) from an interrupted
// record left by a previous process (the call runs the stable occurrence).
type busyAwareEventPort struct {
	modapi.SchedulePort
	mu      sync.Mutex
	running bool
}

func (p *busyAwareEventPort) RunOwnedEvent(ctx context.Context, ownerKey, eventKey, eventName string, mergedAt time.Time) (modapi.OwnedEventRun, error) {
	p.mu.Lock()
	if p.running {
		p.mu.Unlock()
		return modapi.OwnedEventRun{RunID: modapi.ScheduleRunID("run-busy")}, modapi.ErrOwnedRunBusy
	}
	p.running = true
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.running = false
		p.mu.Unlock()
	}()
	return p.SchedulePort.RunOwnedEvent(ctx, ownerKey, eventKey, eventName, mergedAt)
}

type fakeMergeDeliveryPort struct {
	modapi.WorkspaceConfigPort
	found        bool
	delivery     modapi.WorkspaceMergeDelivery
	err          error
	confirmCalls int
	// echoProof returns the proof supplied to the confirmation call, letting
	// tests drive distinct delivery identities without reconfiguring the
	// fixed fixture delivery.
	echoProof bool
}

func (f *fakeMergeDeliveryPort) ConfirmWorkspaceMerge(_ context.Context, _ modapi.WorkspaceTaskID, proof modapi.WorkspaceMergeProof) (modapi.WorkspaceMergeDelivery, bool, error) {
	f.confirmCalls++
	if f.err != nil {
		return modapi.WorkspaceMergeDelivery{}, false, f.err
	}
	if !f.found {
		return modapi.WorkspaceMergeDelivery{}, false, nil
	}
	delivery := f.delivery
	if f.echoProof {
		delivery.Proof = proof
	}
	return delivery, true, nil
}

// mergeEventFixture arms the owned task with the separate event grant and a
// manager delivery adapter that confirms the same proof and lineage.
func mergeEventFixture(t *testing.T) (*okrStore, *fakeSchedulePort, *fakeMergeDeliveryPort, collectionBinding, modapi.WorkspaceMergeProof) {
	t.Helper()
	s, port, b := manualFixture(t)
	key := directionCollectionKey(b.Direction)
	cur, err := port.Inspect(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	cur.GrantedEvent = mergeCollectionEvent
	cur.EventSince = s.now().Add(-time.Hour)
	port.tasks[key] = cur

	proof := mergeCandidateForTest(s).proof
	delivery := modapi.WorkspaceMergeDelivery{
		TodoID: modapi.WorkspaceTaskID("todo-1"),
		Proof:  proof,
		Lineage: []modapi.WorkspaceMergeLineage{{
			Direction: modapi.WorkspaceDirectionID(b.Direction),
			Tenure:    modapi.WorkspaceTenureID(testScopeTenure),
		}},
	}
	adapter := &fakeMergeDeliveryPort{found: true, delivery: delivery}
	s.delivery = adapter
	s.owned = &busyAwareEventPort{SchedulePort: port}
	return s, port, adapter, b, proof
}

func mergeEvent(t *testing.T, proof modapi.WorkspaceMergeProof, lineages ...modapi.WorkspaceMergeLineage) modapi.Event {
	t.Helper()
	if len(lineages) == 0 {
		lineages = []modapi.WorkspaceMergeLineage{{
			Direction: modapi.WorkspaceDirectionID("direction"),
			Tenure:    modapi.WorkspaceTenureID("term"),
		}}
	}
	return modapi.Event{
		Name: modapi.WorkspaceDeliveryMergedEvent,
		WorkspaceMerge: &modapi.WorkspaceMergeDelivery{
			TodoID:  "todo-1",
			Proof:   proof,
			Lineage: lineages,
		},
	}
}

func TestMergeEventCommitsOnceAndDedupsSameDelivery(t *testing.T) {
	ctx := t.Context()
	s, port, _, b, proof := mergeEventFixture(t)
	port.runPayload = manualPayload(t, s)

	if err := s.HandleEvent(ctx, mergeEvent(t, proof)); err != nil {
		t.Fatalf("handle event: %v", err)
	}
	if len(port.eventCalls) != 1 {
		t.Fatalf("event runs = %+v", port.eventCalls)
	}
	rows, err := s.loadObservations(ctx, b.Direction, testScopeTenure, "cycle")
	if err != nil || len(rows) != 1 {
		t.Fatalf("observations=%d err=%v", len(rows), err)
	}
	admission, err := s.loadMergeEvent(ctx, b.Direction, testScopeTenure, port.eventCalls[0].eventKey)
	if err != nil || admission == nil || admission.State != modapi.ManualStateCommitted {
		t.Fatalf("admission=%+v err=%v", admission, err)
	}

	// Repeated observation of the same canonical change and landing revision
	// never starts a second node run or ledger batch.
	if err := s.HandleEvent(ctx, mergeEvent(t, proof)); err != nil {
		t.Fatalf("duplicate event: %v", err)
	}
	if len(port.eventCalls) != 1 {
		t.Fatalf("duplicate started %d runs", len(port.eventCalls))
	}
	rows, err = s.loadObservations(ctx, b.Direction, testScopeTenure, "cycle")
	if err != nil || len(rows) != 1 {
		t.Fatalf("after duplicate observations=%d err=%v", len(rows), err)
	}
}

func TestMergeEventUnknownOutcomeNeverReplays(t *testing.T) {
	ctx := t.Context()
	s, port, _, b, proof := mergeEventFixture(t)
	port.runUnknown = true
	port.runErr = errors.New("scheduled script completion unknown")

	if err := s.HandleEvent(ctx, mergeEvent(t, proof)); err != nil {
		t.Fatalf("handle event: %v", err)
	}
	if len(port.eventCalls) != 1 {
		t.Fatalf("event runs = %d", len(port.eventCalls))
	}
	admission, err := s.loadMergeEvent(ctx, b.Direction, testScopeTenure, port.eventCalls[0].eventKey)
	if err != nil || admission == nil || admission.State != modapi.ManualStateUnknown {
		t.Fatalf("admission=%+v err=%v", admission, err)
	}

	if err := s.HandleEvent(ctx, mergeEvent(t, proof)); err != nil {
		t.Fatalf("replay event: %v", err)
	}
	if len(port.eventCalls) != 1 {
		t.Fatalf("unknown admission was replayed: %d runs", len(port.eventCalls))
	}
	rows, err := s.loadObservations(ctx, b.Direction, testScopeTenure, "cycle")
	if err != nil || len(rows) != 0 {
		t.Fatalf("unknown run wrote observations=%d err=%v", len(rows), err)
	}
}

func TestMergeEventConflictAndMissingProofRejectedAtDispatch(t *testing.T) {
	for _, tc := range []struct {
		name string
		mut  func(*fakeMergeDeliveryPort, modapi.WorkspaceMergeProof)
	}{
		{name: "missing proof", mut: func(f *fakeMergeDeliveryPort, _ modapi.WorkspaceMergeProof) { f.found = false }},
		{name: "conflicting landing", mut: func(f *fakeMergeDeliveryPort, proof modapi.WorkspaceMergeProof) {
			f.delivery.Proof = proof
			f.delivery.Proof.ResultOID = "3333333333333333333333333333333333333333"
		}},
		{name: "changed lineage", mut: func(f *fakeMergeDeliveryPort, _ modapi.WorkspaceMergeProof) {
			f.delivery.Lineage = []modapi.WorkspaceMergeLineage{{Direction: "other", Tenure: "other-term"}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			s, port, adapter, b, proof := mergeEventFixture(t)
			tc.mut(adapter, proof)
			if err := s.HandleEvent(ctx, mergeEvent(t, proof)); err != nil {
				t.Fatalf("ineligible event must be silent: %v", err)
			}
			if len(port.eventCalls) != 1 {
				t.Fatalf("dispatch calls = %d, want 1 rejected attempt", len(port.eventCalls))
			}
			admission, loadErr := s.loadMergeEvent(ctx, b.Direction, testScopeTenure, port.eventCalls[0].eventKey)
			if loadErr != nil || admission == nil {
				t.Fatalf("admission missing: %v", loadErr)
			}
			if admission.State != modapi.ManualStateFailed || admission.Reason != "not_eligible" {
				t.Fatalf("admission=%+v", admission)
			}
			rows, err := s.loadObservations(ctx, b.Direction, testScopeTenure, "cycle")
			if err != nil || len(rows) != 0 {
				t.Fatalf("rejected dispatch wrote observations=%d err=%v", len(rows), err)
			}
		})
	}
}

func TestMergeEventAmbiguousLineageNeverInspectsSchedule(t *testing.T) {
	ctx := t.Context()
	s, port, _, _, proof := mergeEventFixture(t)
	before := port.inspects
	ambiguous := mergeEvent(t, proof,
		modapi.WorkspaceMergeLineage{Direction: "direction", Tenure: "term"},
		modapi.WorkspaceMergeLineage{Direction: "other", Tenure: "other-term"})
	if err := s.HandleEvent(ctx, ambiguous); err != nil {
		t.Fatalf("ambiguous event: %v", err)
	}
	if port.inspects != before {
		t.Fatalf("ambiguous lineage inspected schedule %d times", port.inspects-before)
	}
	if len(port.eventCalls) != 0 {
		t.Fatalf("ambiguous lineage started %d runs", len(port.eventCalls))
	}
}

func TestMergeEventManualGrantDoesNotAuthorizeEvent(t *testing.T) {
	ctx := t.Context()
	s, port, _, _, proof := mergeEventFixture(t)
	key := directionCollectionKey("direction")
	cur, err := port.Inspect(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	cur.GrantedEvent = ""
	port.tasks[key] = cur

	if err := s.HandleEvent(ctx, mergeEvent(t, proof)); err != nil {
		t.Fatalf("event without grant: %v", err)
	}
	if len(port.eventCalls) != 0 {
		t.Fatalf("manual-only approval started %d runs", len(port.eventCalls))
	}
}

func TestMergeEventRejectsDeliveryBeforeEnabledPeriod(t *testing.T) {
	ctx := t.Context()
	s, port, _, _, proof := mergeEventFixture(t)
	key := directionCollectionKey("direction")
	cur, _ := port.Inspect(ctx, key)
	cur.EventSince = s.now().Add(time.Hour)
	port.tasks[key] = cur

	if err := s.HandleEvent(ctx, mergeEvent(t, proof)); err != nil {
		t.Fatalf("old delivery: %v", err)
	}
	if len(port.eventCalls) != 0 {
		t.Fatalf("closed-window delivery started %d runs", len(port.eventCalls))
	}
}

func TestMergeEventRevokedPermissionStopsBeforeRun(t *testing.T) {
	ctx := t.Context()
	s, port, _, b, proof := mergeEventFixture(t)
	if _, err := s.setControls(ctx, controlsPatch(b, false)); err != nil {
		t.Fatal(err)
	}
	if err := s.HandleEvent(ctx, mergeEvent(t, proof)); err != nil {
		t.Fatalf("revoked event: %v", err)
	}
	if len(port.eventCalls) != 0 {
		t.Fatalf("revoked permission started %d runs", len(port.eventCalls))
	}
}

func TestMergeEventCoalescesConcurrentDifferentDeliveries(t *testing.T) {
	ctx := t.Context()
	s, port, _, b, proof := mergeEventFixture(t)
	port.runPayload = manualPayload(t, s)

	entered := make(chan struct{})
	release := make(chan struct{})
	port.holdAfterDispatch = entered
	port.releaseArtifact = release

	firstDone := make(chan struct{})
	go func() {
		defer close(firstDone)
		_ = s.HandleEvent(ctx, mergeEvent(t, proof))
	}()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("first event did not reach dispatch")
	}

	other := proof
	other.PRURL = proof.Repository.CanonicalURL + "/pull/43"
	other.ResultOID = "3333333333333333333333333333333333333333"
	other.MergedAt = proof.MergedAt.Add(time.Minute)
	if err := s.HandleEvent(ctx, mergeEvent(t, other)); err != nil {
		t.Fatalf("coalesced event: %v", err)
	}
	if len(port.eventCalls) != 1 {
		t.Fatalf("concurrent delivery started %d runs, want 1", len(port.eventCalls))
	}

	close(release)
	<-firstDone
	rows, err := s.loadObservations(ctx, b.Direction, testScopeTenure, "cycle")
	if err != nil || len(rows) != 1 {
		t.Fatalf("observations=%d err=%v", len(rows), err)
	}
}

func TestMergeEventIgnoresUnknownNamesAndMalformedPayload(t *testing.T) {
	ctx := t.Context()
	s, port, _, _, _ := mergeEventFixture(t)
	if err := s.HandleEvent(ctx, modapi.Event{Name: "other.event"}); err != nil {
		t.Fatalf("unknown name: %v", err)
	}
	if err := s.HandleEvent(ctx, modapi.Event{Name: modapi.WorkspaceDeliveryMergedEvent}); err != nil {
		t.Fatalf("nil delivery: %v", err)
	}
	if len(port.eventCalls) != 0 {
		t.Fatalf("malformed event started %d runs", len(port.eventCalls))
	}
}

func controlsPatch(b collectionBinding, authorized bool) okrwire.ControlsPatch {
	return okrwire.ControlsPatch{
		DirectionID:          okrwire.DirectionID(b.Direction),
		TenureID:             testScopeTenure,
		CollectionAuthorized: &authorized,
	}
}

// mergeEventKeyFor derives the stable admission key for one proof through the
// same preparation path production uses.
func mergeEventKeyFor(t *testing.T, s *okrStore, b collectionBinding, proof modapi.WorkspaceMergeProof) string {
	t.Helper()
	prepared, err := s.prepareMergeCollection(t.Context(), []mergeCollectionCandidate{{
		direction: modapi.WorkspaceDirectionID(b.Direction),
		tenure:    modapi.WorkspaceTenureID(testScopeTenure),
		proof:     proof,
	}})
	if err != nil {
		t.Fatalf("prepare merge key: %v", err)
	}
	return prepared.key
}

// seedMergeAdmission writes a record in the chosen crash-interrupted state
// without running the scheduler, simulating a manager exit after the CAS.
func seedMergeAdmission(t *testing.T, s *okrStore, b collectionBinding, proof modapi.WorkspaceMergeProof, state, runID string) string {
	t.Helper()
	prepared, err := s.prepareMergeCollection(t.Context(), []mergeCollectionCandidate{{
		direction: modapi.WorkspaceDirectionID(b.Direction),
		tenure:    modapi.WorkspaceTenureID(testScopeTenure),
		proof:     proof,
	}})
	if err != nil {
		t.Fatalf("prepare merge key: %v", err)
	}
	admission := mergeEventAdmission{
		DirectionID: b.Direction,
		TenureID:    testScopeTenure,
		CycleID:     prepared.ticket.cycle,
		TodoID:      "todo-1",
		EventKey:    prepared.key,
		Proof:       proof,
		State:       state,
		RunID:       runID,
		UpdatedAt:   s.now().UTC(),
	}
	if err := s.putMergeEvent(t.Context(), admission, 0); err != nil {
		t.Fatalf("seed admission %q: %v", state, err)
	}
	return prepared.key
}

func distinctMergeProof(base modapi.WorkspaceMergeProof, number string, at time.Time) modapi.WorkspaceMergeProof {
	other := base
	other.PRURL = base.Repository.CanonicalURL + "/pull/" + number
	// An untyped constant keeps the commit OID type inside modapi's aliases.
	other.ResultOID = "3333333333333333333333333333333333333333"
	other.MergedAt = at
	return other
}

func loadMergeAdmission(t *testing.T, s *okrStore, b collectionBinding, key string) *mergeEventAdmission {
	t.Helper()
	admission, err := s.loadMergeEvent(t.Context(), b.Direction, testScopeTenure, key)
	if err != nil {
		t.Fatalf("load admission: %v", err)
	}
	return admission
}

func committedObservations(t *testing.T, s *okrStore, b collectionBinding) int {
	t.Helper()
	rows, err := s.loadObservations(t.Context(), b.Direction, testScopeTenure, "cycle")
	if err != nil {
		t.Fatalf("load observations: %v", err)
	}
	return len(rows)
}

// TestMergeEventResumesAcceptedAdmissionAfterInterruption covers the crash
// window after the accepted CAS but before the node run started. A duplicate
// event resumes the same key under its stable run id and commits once.
func TestMergeEventResumesAcceptedAdmissionAfterInterruption(t *testing.T) {
	ctx := t.Context()
	s, port, _, b, proof := mergeEventFixture(t)
	port.runPayload = manualPayload(t, s)
	key := seedMergeAdmission(t, s, b, proof, modapi.ManualStateAccepted, "")

	if err := s.HandleEvent(ctx, mergeEvent(t, proof)); err != nil {
		t.Fatalf("resume accepted event: %v", err)
	}
	if len(port.eventCalls) != 1 || port.eventCalls[0].eventKey != key {
		t.Fatalf("event calls = %+v, want one for %q", port.eventCalls, key)
	}
	admission := loadMergeAdmission(t, s, b, key)
	if admission == nil || admission.State != modapi.ManualStateCommitted {
		t.Fatalf("admission=%+v, want committed", admission)
	}
	if admission.RunID != "run-"+key {
		t.Fatalf("run id = %q, want stable run-%q", admission.RunID, key)
	}
	if n := committedObservations(t, s, b); n != 1 {
		t.Fatalf("observations = %d, want 1", n)
	}

	// Repeated delivery after commit never runs or ingests again.
	if err := s.HandleEvent(ctx, mergeEvent(t, proof)); err != nil {
		t.Fatalf("duplicate after commit: %v", err)
	}
	if len(port.eventCalls) != 1 {
		t.Fatalf("committed key replayed: %+v", port.eventCalls)
	}
	if n := committedObservations(t, s, b); n != 1 {
		t.Fatalf("observations after duplicate = %d, want 1", n)
	}
}

// TestMergeEventResumesExecutionAdmissionAfterArtifactCrash covers the window
// after the accepted->execution CAS but before the ledger batch committed.
func TestMergeEventResumesExecutionAdmissionAfterArtifactCrash(t *testing.T) {
	ctx := t.Context()
	s, port, _, b, proof := mergeEventFixture(t)
	port.runPayload = manualPayload(t, s)
	key := mergeEventKeyFor(t, s, b, proof)
	admission := mergeEventAdmission{
		DirectionID: b.Direction,
		TenureID:    testScopeTenure,
		CycleID:     "cycle",
		TodoID:      "todo-1",
		EventKey:    key,
		Proof:       proof,
		State:       modapi.ManualStateExecution,
		RunID:       "run-" + key,
		UpdatedAt:   s.now().UTC(),
	}
	if err := s.putMergeEvent(ctx, admission, 0); err != nil {
		t.Fatalf("seed execution admission: %v", err)
	}

	if err := s.HandleEvent(ctx, mergeEvent(t, proof)); err != nil {
		t.Fatalf("resume execution event: %v", err)
	}
	if len(port.eventCalls) != 1 {
		t.Fatalf("event calls = %+v, want one resume", port.eventCalls)
	}
	got := loadMergeAdmission(t, s, b, key)
	if got == nil || got.State != modapi.ManualStateCommitted || got.RunID != "run-"+key {
		t.Fatalf("admission=%+v, want committed with stable run id", got)
	}
	if n := committedObservations(t, s, b); n != 1 {
		t.Fatalf("observations = %d, want 1", n)
	}
}

// TestMergeEventRecoversBlockerAndAdmitsLaterDelivery verifies a different
// delivery is not permanently suppressed by an interrupted active row: the
// blocker is resumed first, then the new delivery runs.
func TestMergeEventRecoversBlockerAndAdmitsLaterDelivery(t *testing.T) {
	ctx := t.Context()
	s, port, adapter, b, proof1 := mergeEventFixture(t)
	adapter.echoProof = true
	port.runPayload = manualPayload(t, s)
	key1 := seedMergeAdmission(t, s, b, proof1, modapi.ManualStateAccepted, "")

	proof2 := distinctMergeProof(proof1, "43", proof1.MergedAt.Add(time.Minute))
	key2 := mergeEventKeyFor(t, s, b, proof2)

	if err := s.HandleEvent(ctx, mergeEvent(t, proof2)); err != nil {
		t.Fatalf("later delivery after interrupted blocker: %v", err)
	}
	if len(port.eventCalls) != 2 {
		t.Fatalf("event calls = %+v, want blocker resume and new run", port.eventCalls)
	}
	if port.eventCalls[0].eventKey != key1 || port.eventCalls[1].eventKey != key2 {
		t.Fatalf("call order = %+v", port.eventCalls)
	}
	for _, key := range []string{key1, key2} {
		admission := loadMergeAdmission(t, s, b, key)
		if admission == nil || admission.State != modapi.ManualStateCommitted {
			t.Fatalf("admission %s = %+v, want committed", key, admission)
		}
	}
	if n := committedObservations(t, s, b); n != 2 {
		t.Fatalf("observations = %d, want 2 distinct artifacts", n)
	}
}

// TestMergeEventUnknownResumeUnblocksLaterDelivery closes an interrupted run
// whose outcome is lost as unknown and confirms it no longer blocks others.
func TestMergeEventUnknownResumeUnblocksLaterDelivery(t *testing.T) {
	ctx := t.Context()
	s, port, adapter, b, proof1 := mergeEventFixture(t)
	adapter.echoProof = true
	key1 := seedMergeAdmission(t, s, b, proof1, modapi.ManualStateAccepted, "")

	port.runUnknown = true
	port.runErr = errors.New("scheduled script completion unknown")
	if err := s.HandleEvent(ctx, mergeEvent(t, proof1)); err != nil {
		t.Fatalf("unknown resume: %v", err)
	}
	if got := loadMergeAdmission(t, s, b, key1); got == nil || got.State != modapi.ManualStateUnknown {
		t.Fatalf("admission=%+v, want unknown", got)
	}

	port.runUnknown = false
	port.runErr = nil
	port.runPayload = manualPayload(t, s)
	proof2 := distinctMergeProof(proof1, "43", proof1.MergedAt.Add(time.Minute))
	if err := s.HandleEvent(ctx, mergeEvent(t, proof2)); err != nil {
		t.Fatalf("delivery after unknown blocker: %v", err)
	}
	key2 := mergeEventKeyFor(t, s, b, proof2)
	got := loadMergeAdmission(t, s, b, key2)
	if got == nil || got.State != modapi.ManualStateCommitted {
		t.Fatalf("later admission=%+v, want committed", got)
	}
	if len(port.eventCalls) != 2 {
		t.Fatalf("unknown key was replayed or new key skipped: %+v", port.eventCalls)
	}
	if n := committedObservations(t, s, b); n != 1 {
		t.Fatalf("observations = %d, want only the known delivery", n)
	}
}

// TestMergeEventBusyOccurrenceIsNotTerminalized ensures a live in-process run
// keeps ownership of its admission and a coalesced delivery creates no row.
func TestMergeEventBusyOccurrenceIsNotTerminalized(t *testing.T) {
	ctx := t.Context()
	s, port, adapter, b, proof1 := mergeEventFixture(t)
	adapter.echoProof = true
	key1 := mergeEventKeyFor(t, s, b, proof1)
	admission := mergeEventAdmission{
		DirectionID: b.Direction,
		TenureID:    testScopeTenure,
		CycleID:     "cycle",
		TodoID:      "todo-1",
		EventKey:    key1,
		Proof:       proof1,
		State:       modapi.ManualStateExecution,
		RunID:       "run-" + key1,
		UpdatedAt:   s.now().UTC(),
	}
	if err := s.putMergeEvent(ctx, admission, 0); err != nil {
		t.Fatalf("seed execution admission: %v", err)
	}

	port.busy = true
	proof2 := distinctMergeProof(proof1, "43", proof1.MergedAt.Add(time.Minute))
	key2 := mergeEventKeyFor(t, s, b, proof2)
	if err := s.HandleEvent(ctx, mergeEvent(t, proof2)); err != nil {
		t.Fatalf("busy coalesce: %v", err)
	}
	if len(port.eventCalls) != 0 {
		t.Fatalf("busy run was invoked: %+v", port.eventCalls)
	}
	if got := loadMergeAdmission(t, s, b, key1); got == nil || got.State != modapi.ManualStateExecution {
		t.Fatalf("live admission terminalized: %+v", got)
	}
	if got := loadMergeAdmission(t, s, b, key2); got != nil {
		t.Fatalf("coalesced delivery created admission: %+v", got)
	}

	// Once the occurrence is free, the duplicate resumes and commits.
	port.busy = false
	port.runPayload = manualPayload(t, s)
	if err := s.HandleEvent(ctx, mergeEvent(t, proof1)); err != nil {
		t.Fatalf("resume after busy: %v", err)
	}
	if got := loadMergeAdmission(t, s, b, key1); got == nil || got.State != modapi.ManualStateCommitted {
		t.Fatalf("admission after resume = %+v", got)
	}
	if len(port.eventCalls) != 1 {
		t.Fatalf("event calls = %+v", port.eventCalls)
	}
}

// TestMergeEventFreshAdmissionBusyClosesInsteadOfBlocking preserves the busy
// terminal failure for an admission this observation just created.
func TestMergeEventFreshAdmissionBusyClosesInsteadOfBlocking(t *testing.T) {
	ctx := t.Context()
	s, port, _, b, proof := mergeEventFixture(t)
	port.busy = true

	if err := s.HandleEvent(ctx, mergeEvent(t, proof)); err != nil {
		t.Fatalf("busy event: %v", err)
	}
	key := mergeEventKeyFor(t, s, b, proof)
	got := loadMergeAdmission(t, s, b, key)
	if got == nil || got.State != modapi.ManualStateFailed || got.Reason != mergeEventBusyReason {
		t.Fatalf("admission=%+v, want failed/%s", got, mergeEventBusyReason)
	}
	if len(port.eventCalls) != 0 {
		t.Fatalf("busy scheduler recorded a run: %+v", port.eventCalls)
	}
}

// TestMergeEventTerminalAdmissionsNeverRunAgain seeds every terminal state and
// checks duplicate events leave them untouched.
func TestMergeEventTerminalAdmissionsNeverRunAgain(t *testing.T) {
	ctx := t.Context()
	for _, state := range []string{
		modapi.ManualStateCommitted,
		modapi.ManualStateFailed,
		modapi.ManualStateUnknown,
	} {
		t.Run(state, func(t *testing.T) {
			s, port, _, b, proof := mergeEventFixture(t)
			key := seedMergeAdmission(t, s, b, proof, state, "")
			before := loadMergeAdmission(t, s, b, key)
			if err := s.HandleEvent(ctx, mergeEvent(t, proof)); err != nil {
				t.Fatalf("duplicate %s: %v", state, err)
			}
			if len(port.eventCalls) != 0 {
				t.Fatalf("%s admission was run: %+v", state, port.eventCalls)
			}
			after := loadMergeAdmission(t, s, b, key)
			if after == nil || after.State != before.State || after.UpdatedAt != before.UpdatedAt {
				t.Fatalf("terminal admission changed: before=%+v after=%+v", before, after)
			}
		})
	}
}

// TestRapidMergeEventAdmissionRecovery drives a randomized sequence of
// interrupted-state seeds, duplicate observations and distinct deliveries with
// random run outcomes. It checks the recovery invariants: terminal records are
// never re-run, every run keeps its stable id, no artifact is ingested twice,
// and a non-busy recovery never leaves an active blocker behind.
func TestRapidMergeEventAdmissionRecovery(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		ctx := context.Background()
		s, port, adapter, b, proof1 := mergeEventFixture(t)
		adapter.echoProof = true
		port.runPayload = manualPayload(t, s)

		proof2 := distinctMergeProof(proof1, "43", proof1.MergedAt.Add(time.Minute))
		key1 := mergeEventKeyFor(t, s, b, proof1)
		key2 := mergeEventKeyFor(t, s, b, proof2)

		states := []string{
			"", // absent
			modapi.ManualStateAccepted,
			modapi.ManualStateExecution,
			modapi.ManualStateCommitted,
			modapi.ManualStateFailed,
			modapi.ManualStateUnknown,
		}
		initial := states[rapid.IntRange(0, len(states)-1).Draw(rt, "initial_state")]
		if initial != "" {
			runID := ""
			if initial == modapi.ManualStateExecution {
				runID = "run-" + key1
			}
			seedMergeAdmission(t, s, b, proof1, initial, runID)
		}

		stableRunIDs := map[string]string{}
		arrivals := rapid.IntRange(1, 4).Draw(rt, "arrivals")
		for i := 0; i < arrivals; i++ {
			useSecond := rapid.IntRange(0, 1).Draw(rt, "delivery") == 1
			event := mergeEvent(t, proof1)
			key := key1
			if useSecond {
				event = mergeEvent(t, proof2)
				key = key2
			}

			// 0 success, 1 unknown outcome, 2 ineligible, 3 busy live run.
			mode := rapid.IntRange(0, 3).Draw(rt, "run_mode")
			port.busy = mode == 3
			port.runUnknown = mode == 1
			switch mode {
			case 0:
				port.runErr = nil
			case 1:
				port.runErr = errors.New("completion unknown")
			case 2:
				port.runErr = modapi.ErrScheduleNotEligible
			}

			beforeCalls := len(port.eventCalls)
			before, loadErr := s.loadMergeEvent(ctx, b.Direction, testScopeTenure, key)
			if loadErr != nil {
				rt.Fatalf("load before event: %v", loadErr)
			}
			beforeTerminal := before != nil && !mergeEventActive(before.State)

			if err := s.HandleEvent(ctx, event); err != nil {
				rt.Fatalf("event %d (%s mode=%d): %v", i, key, mode, err)
			}

			if beforeTerminal && len(port.eventCalls) != beforeCalls {
				rt.Fatalf("terminal admission %s was re-run: %+v", key, port.eventCalls)
			}
			for _, call := range port.eventCalls[beforeCalls:] {
				if prev, ok := stableRunIDs[call.eventKey]; ok && prev != call.runID {
					rt.Fatalf("run id changed for %s: %q vs %q", call.eventKey, prev, call.runID)
				}
				stableRunIDs[call.eventKey] = call.runID
			}

			a1, err := s.loadMergeEvent(ctx, b.Direction, testScopeTenure, key1)
			if err != nil {
				rt.Fatalf("load key1: %v", err)
			}
			a2, err := s.loadMergeEvent(ctx, b.Direction, testScopeTenure, key2)
			if err != nil {
				rt.Fatalf("load key2: %v", err)
			}
			if mode != 3 {
				// Every non-busy drive settles the records it touched.
				for _, admission := range []*mergeEventAdmission{a1, a2} {
					if admission != nil && mergeEventActive(admission.State) {
						rt.Fatalf("active admission remained after non-busy mode %d: %+v", mode, admission)
					}
				}
			} else if useSecond && a1 != nil && mergeEventActive(a1.State) {
				// A live blocker coalesces the new delivery without a row.
				if a2 != nil {
					rt.Fatalf("coalesced second delivery created %+v while %+v active", a2, a1)
				}
			}
		}

		rows, err := s.loadObservations(ctx, b.Direction, testScopeTenure, "cycle")
		if err != nil {
			rt.Fatalf("load observations: %v", err)
		}
		seenObservationIDs := map[string]bool{}
		for _, row := range rows {
			if seenObservationIDs[string(row.ID)] {
				rt.Fatalf("duplicate observation %s", row.ID)
			}
			seenObservationIDs[string(row.ID)] = true
		}
		committed := 0
		for _, key := range []string{key1, key2} {
			admission, loadErr := s.loadMergeEvent(ctx, b.Direction, testScopeTenure, key)
			if loadErr != nil {
				rt.Fatalf("final load %s: %v", key, loadErr)
			}
			if admission != nil && admission.State == modapi.ManualStateCommitted {
				committed++
			}
		}
		// A committed record seeded directly simulates a prior process's
		// finished batch; it carries no observation created by this iteration.
		seededCommitted := initial == modapi.ManualStateCommitted
		wantObservations := committed
		if seededCommitted {
			wantObservations--
		}
		if len(rows) != wantObservations {
			rt.Fatalf("observations=%d, run-committed=%d (seeded committed=%v); calls=%+v",
				len(rows), committed, seededCommitted, port.eventCalls)
		}
	})
}

// rolloverCycleForTest moves the active cycle pointer to a new active cycle
// while retaining the previous cycle record, mirroring a period rollover. The
// collection proof is re-stamped for the new cycle exactly as the production
// reconcile sweep does after rollover.
func rolloverCycleForTest(t *testing.T, s *okrStore, b collectionBinding, id string, start, end time.Time) {
	t.Helper()
	ctx := t.Context()
	old, _, err := s.cycle(ctx, b.Direction, testScopeTenure, "cycle")
	if err != nil {
		t.Fatalf("load original cycle: %v", err)
	}
	next := old
	next.Cycle.ID = okrwire.CycleID(id)
	next.Cycle.Status = okrwire.CycleStatusActive
	next.Cycle.PeriodStart = start
	next.Cycle.PeriodEnd = end
	next.Revision = 1
	cycleOp, err := okrPut(okrStateCollection, okrCycleKey(b.Direction, testScopeTenure, id), 0,
		okrCycleSortKey(b.Direction, testScopeTenure, next), next)
	if err != nil {
		t.Fatalf("encode next cycle: %v", err)
	}
	pointerRecord, err := s.get(ctx, okrStateCollection, okrActiveKey(b.Direction, testScopeTenure))
	if err != nil || pointerRecord == nil {
		t.Fatalf("active pointer missing: record=%v err=%v", pointerRecord, err)
	}
	pointer := okrActivePointer{
		DirectionID: okrwire.DirectionID(b.Direction),
		TenureID:    testScopeTenure,
		CycleID:     okrwire.CycleID(id),
		UpdatedAt:   s.now().UTC(),
	}
	pointerOp, err := okrPut(okrStateCollection, okrActiveKey(b.Direction, testScopeTenure),
		revisionOf(pointerRecord), okrActiveSortKey(b.Direction, testScopeTenure), pointer)
	if err != nil {
		t.Fatalf("encode pointer: %v", err)
	}
	if err := s.commit(ctx, []modapi.RecordOperation{cycleOp, pointerOp}); err != nil {
		t.Fatalf("activate next cycle: %v", err)
	}
	view, err := s.activeCollectionCycle(ctx, b.Direction, testScopeTenure)
	if err != nil {
		t.Fatalf("active cycle after rollover: %v", err)
	}
	// Re-stamp with the binding reconcile actually stored (its task identity
	// may differ from the fixture seed), as the production authorization path
	// does after a cycle change.
	bindingRecord, err := s.get(ctx, okrStateCollection, directionCollectionKey(b.Direction))
	if err != nil || bindingRecord == nil {
		t.Fatalf("binding missing after rollover: record=%v err=%v", bindingRecord, err)
	}
	currentBinding, err := okrDecode[collectionBinding](bindingRecord)
	if err != nil {
		t.Fatalf("decode binding: %v", err)
	}
	manifest := testApprovedManifestFor(t, view.snapshot.Measurement)
	if err := s.stampCollectionProof(ctx, currentBinding, view, manifest); err != nil {
		t.Fatalf("restamp collection proof: %v", err)
	}
}

// TestMergeEventRolledCycleSettlesBlockerAndAdmitsLaterDelivery verifies an
// admission interrupted in the old cycle is settled without dispatching into
// the new period, and the new period's delivery still runs.
func TestMergeEventRolledCycleSettlesBlockerAndAdmitsLaterDelivery(t *testing.T) {
	ctx := t.Context()
	s, port, adapter, b, proof1 := mergeEventFixture(t)
	adapter.echoProof = true
	port.runPayload = manualPayload(t, s)
	key1 := seedMergeAdmission(t, s, b, proof1, modapi.ManualStateAccepted, "")

	proof2 := distinctMergeProof(proof1, "43", proof1.MergedAt.Add(time.Minute))
	key2 := mergeEventKeyFor(t, s, b, proof2)
	rolloverCycleForTest(t, s, b, "cycle-2",
		proof1.MergedAt.Add(30*time.Second), proof1.MergedAt.Add(7*24*time.Hour))

	if err := s.HandleEvent(ctx, mergeEvent(t, proof2)); err != nil {
		t.Fatalf("new-cycle delivery after rollover: %v", err)
	}
	if len(port.eventCalls) != 1 || port.eventCalls[0].eventKey != key2 {
		t.Fatalf("event calls = %+v, want only the new-cycle run %q", port.eventCalls, key2)
	}
	old := loadMergeAdmission(t, s, b, key1)
	if old == nil || old.State != modapi.ManualStateFailed || old.Reason != mergeEventCycleClosedReason {
		t.Fatalf("old admission = %+v, want failed/%s", old, mergeEventCycleClosedReason)
	}
	newAdmission := loadMergeAdmission(t, s, b, key2)
	if newAdmission == nil || newAdmission.State != modapi.ManualStateCommitted || newAdmission.CycleID != "cycle-2" {
		t.Fatalf("new admission = %+v, want committed in cycle-2", newAdmission)
	}
	if n := committedObservations(t, s, b); n != 0 {
		t.Fatalf("old cycle observations = %d, want 0", n)
	}
	rows, err := s.loadObservations(ctx, b.Direction, testScopeTenure, "cycle-2")
	if err != nil || len(rows) != 1 {
		t.Fatalf("new cycle observations=%d err=%v", len(rows), err)
	}
}

// TestMergeEventLegacyAdmissionCycleRecovery verifies records written before
// cycle binding are recovered against the active cycle when their proof time is
// still in its window, and conservatively closed when it is not.
func TestMergeEventLegacyAdmissionCycleRecovery(t *testing.T) {
	for _, tc := range []struct {
		name       string
		proof      func(modapi.WorkspaceMergeProof) modapi.WorkspaceMergeProof
		wantRun    bool
		wantState  string
		wantReason string
	}{
		{
			name:      "proof fits active cycle",
			proof:     func(proof modapi.WorkspaceMergeProof) modapi.WorkspaceMergeProof { return proof },
			wantRun:   true,
			wantState: modapi.ManualStateCommitted,
		},
		{
			name: "proof outside active window",
			proof: func(proof modapi.WorkspaceMergeProof) modapi.WorkspaceMergeProof {
				proof.MergedAt = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
				return proof
			},
			wantState:  modapi.ManualStateFailed,
			wantReason: mergeEventCycleClosedReason,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			s, port, _, b, proof := mergeEventFixture(t)
			port.runPayload = manualPayload(t, s)
			admissionProof := tc.proof(proof)
			key := mergeEventKeyFor(t, s, b, proof)
			legacy := mergeEventAdmission{
				DirectionID: b.Direction,
				TenureID:    testScopeTenure,
				TodoID:      "todo-1",
				EventKey:    key,
				Proof:       admissionProof,
				State:       modapi.ManualStateAccepted,
				UpdatedAt:   s.now().UTC(),
			}
			if err := s.putMergeEvent(ctx, legacy, 0); err != nil {
				t.Fatalf("seed legacy admission: %v", err)
			}

			if err := s.HandleEvent(ctx, mergeEvent(t, proof)); err != nil {
				t.Fatalf("legacy event: %v", err)
			}
			if tc.wantRun {
				if len(port.eventCalls) != 1 {
					t.Fatalf("event calls = %+v, want one recovery run", port.eventCalls)
				}
			} else if len(port.eventCalls) != 0 {
				t.Fatalf("legacy admission was run: %+v", port.eventCalls)
			}

			got := loadMergeAdmission(t, s, b, key)
			if got == nil || got.State != tc.wantState || got.Reason != tc.wantReason {
				t.Fatalf("legacy admission=%+v, want state=%q reason=%q", got, tc.wantState, tc.wantReason)
			}
			if tc.wantRun && got.CycleID != "cycle" {
				t.Fatalf("legacy admission cycle=%q, want cycle", got.CycleID)
			}
			if !tc.wantRun {
				if n := committedObservations(t, s, b); n != 0 {
					t.Fatalf("observations=%d, want 0", n)
				}
			} else {
				rows, err := s.loadObservations(ctx, b.Direction, testScopeTenure, "cycle")
				if err != nil || len(rows) != 1 {
					t.Fatalf("observations=%d err=%v, want 1", len(rows), err)
				}
			}
		})
	}
}

// TestMergeEventCycleWindowRejectsStaleProof checks the period window even
// when the active cycle id is unchanged.
func TestMergeEventCycleWindowRejectsStaleProof(t *testing.T) {
	ctx := t.Context()
	s, port, _, b, proof := mergeEventFixture(t)
	key := mergeEventKeyFor(t, s, b, proof)
	staleProof := proof
	staleProof.MergedAt = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	admission := mergeEventAdmission{
		DirectionID: b.Direction,
		TenureID:    testScopeTenure,
		CycleID:     "cycle",
		TodoID:      "todo-1",
		EventKey:    key,
		Proof:       staleProof,
		State:       modapi.ManualStateAccepted,
		UpdatedAt:   s.now().UTC(),
	}
	if err := s.putMergeEvent(ctx, admission, 0); err != nil {
		t.Fatalf("seed stale admission: %v", err)
	}

	busy, err := s.driveMergeEvent(ctx, admission)
	if err != nil || busy {
		t.Fatalf("driveMergeEvent = busy=%v err=%v, want settled without run", busy, err)
	}
	if len(port.eventCalls) != 0 {
		t.Fatalf("stale-window admission was run: %+v", port.eventCalls)
	}
	got := loadMergeAdmission(t, s, b, key)
	if got == nil || got.State != modapi.ManualStateFailed || got.Reason != mergeEventCycleClosedReason {
		t.Fatalf("admission=%+v, want failed/%s", got, mergeEventCycleClosedReason)
	}
}

// TestMergeEventCommitRejectsCycleRollover simulates the cycle rolling while
// an execution occurrence is in flight: the artifact must not be stamped with
// the new cycle and the admission is settled.
func TestMergeEventCommitRejectsCycleRollover(t *testing.T) {
	ctx := t.Context()
	s, port, _, b, proof := mergeEventFixture(t)
	port.runPayload = manualPayload(t, s)
	key := mergeEventKeyFor(t, s, b, proof)
	admission := mergeEventAdmission{
		DirectionID: b.Direction,
		TenureID:    testScopeTenure,
		CycleID:     "cycle",
		TodoID:      "todo-1",
		EventKey:    key,
		Proof:       proof,
		State:       modapi.ManualStateExecution,
		RunID:       "run-" + key,
		UpdatedAt:   s.now().UTC(),
	}
	if err := s.putMergeEvent(ctx, admission, 0); err != nil {
		t.Fatalf("seed execution admission: %v", err)
	}
	rolloverCycleForTest(t, s, b, "cycle-2",
		proof.MergedAt.Add(30*time.Second), proof.MergedAt.Add(7*24*time.Hour))

	occurrence := modapi.ScheduleOccurrence{
		OwnerKey: directionCollectionKey(b.Direction),
		TaskID:   modapi.OwnedScheduleID(b.Task),
		RunID:    modapi.ScheduleRunID("run-" + key),
		EventKey: key,
	}
	err := s.DispatchArtifact(ctx, occurrence, port.runPayload)
	if !errors.Is(err, modapi.ErrScheduleNotEligible) {
		t.Fatalf("DispatchArtifact err=%v, want ErrScheduleNotEligible", err)
	}
	got := loadMergeAdmission(t, s, b, key)
	if got == nil || got.State != modapi.ManualStateFailed || got.Reason != mergeEventCycleClosedReason {
		t.Fatalf("admission=%+v, want failed/%s", got, mergeEventCycleClosedReason)
	}
	for _, cycle := range []string{"cycle", "cycle-2"} {
		rows, loadErr := s.loadObservations(ctx, b.Direction, testScopeTenure, cycle)
		if loadErr != nil || len(rows) != 0 {
			t.Fatalf("cycle %s observations=%d err=%v, want 0", cycle, len(rows), loadErr)
		}
	}
}

// TestRapidMergeEventCycleRecovery randomizes interrupted-state seeds, legacy
// records and deliveries across a cycle rollover. It asserts no stale-cycle
// admission is ever dispatched, every run keeps its stable id, artifacts land
// only in the active cycle, and no observation id is duplicated.
func TestRapidMergeEventCycleRecovery(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		ctx := context.Background()
		s, port, adapter, b, proof1 := mergeEventFixture(t)
		adapter.echoProof = true
		port.runPayload = manualPayload(t, s)

		proof2 := distinctMergeProof(proof1, "43", proof1.MergedAt.Add(time.Minute))
		key1 := mergeEventKeyFor(t, s, b, proof1)
		key2 := mergeEventKeyFor(t, s, b, proof2)

		states := []string{
			"",
			modapi.ManualStateAccepted,
			modapi.ManualStateExecution,
			modapi.ManualStateCommitted,
			modapi.ManualStateFailed,
			modapi.ManualStateUnknown,
		}
		initial := states[rapid.IntRange(0, len(states)-1).Draw(rt, "initial_state")]
		legacy := rapid.Bool().Draw(rt, "legacy_cycle_id")
		if initial != "" {
			runID := ""
			if initial == modapi.ManualStateExecution {
				runID = "run-" + key1
			}
			prepared, err := s.prepareMergeCollection(ctx, []mergeCollectionCandidate{{
				direction: modapi.WorkspaceDirectionID(b.Direction),
				tenure:    modapi.WorkspaceTenureID(testScopeTenure),
				proof:     proof1,
			}})
			if err != nil {
				rt.Fatalf("prepare seed: %v", err)
			}
			cycleID := prepared.ticket.cycle
			if legacy {
				cycleID = ""
			}
			admission := mergeEventAdmission{
				DirectionID: b.Direction,
				TenureID:    testScopeTenure,
				CycleID:     cycleID,
				TodoID:      "todo-1",
				EventKey:    key1,
				Proof:       proof1,
				State:       initial,
				RunID:       runID,
				UpdatedAt:   s.now().UTC(),
			}
			if err := s.putMergeEvent(ctx, admission, 0); err != nil {
				rt.Fatalf("seed admission: %v", err)
			}
		}

		// Rollover before any arrival: the old cycle window excludes proof1.
		rolloverCycleForTest(t, s, b, "cycle-2",
			proof1.MergedAt.Add(30*time.Second), proof1.MergedAt.Add(7*24*time.Hour))

		stableRunIDs := map[string]string{}
		arrivals := rapid.IntRange(1, 4).Draw(rt, "arrivals")
		for i := 0; i < arrivals; i++ {
			useSecond := rapid.IntRange(0, 1).Draw(rt, "delivery") == 1
			proof, key := proof1, key1
			if useSecond {
				proof, key = proof2, key2
			}

			// 0 success, 1 unknown outcome, 2 ineligible, 3 busy live run.
			mode := rapid.IntRange(0, 3).Draw(rt, "run_mode")
			port.busy = mode == 3
			port.runUnknown = mode == 1
			switch mode {
			case 0:
				port.runErr = nil
			case 1:
				port.runErr = errors.New("completion unknown")
			case 2:
				port.runErr = modapi.ErrScheduleNotEligible
			}

			beforeCalls := len(port.eventCalls)
			before, loadErr := s.loadMergeEvent(ctx, b.Direction, testScopeTenure, key)
			if loadErr != nil {
				rt.Fatalf("load before event: %v", loadErr)
			}
			beforeTerminal := before != nil && !mergeEventActive(before.State)

			if err := s.HandleEvent(ctx, mergeEvent(t, proof)); err != nil {
				rt.Fatalf("event %d key=%s mode=%d: %v", i, key, mode, err)
			}

			// No run may dispatch an admission bound to the rolled-over cycle.
			for _, call := range port.eventCalls[beforeCalls:] {
				if call.eventKey == key1 {
					rt.Fatalf("stale-cycle admission %s was run: %+v", key1, call)
				}
				if prev, ok := stableRunIDs[call.eventKey]; ok && prev != call.runID {
					rt.Fatalf("run id changed for %s: %q vs %q", call.eventKey, prev, call.runID)
				}
				stableRunIDs[call.eventKey] = call.runID
			}

			if beforeTerminal && len(port.eventCalls) != beforeCalls {
				rt.Fatalf("terminal admission %s was re-run", key)
			}

			a1, err := s.loadMergeEvent(ctx, b.Direction, testScopeTenure, key1)
			if err != nil {
				rt.Fatalf("load key1: %v", err)
			}
			a2, err := s.loadMergeEvent(ctx, b.Direction, testScopeTenure, key2)
			if err != nil {
				rt.Fatalf("load key2: %v", err)
			}
			if mode != 3 {
				for _, admission := range []*mergeEventAdmission{a1, a2} {
					if admission != nil && mergeEventActive(admission.State) {
						rt.Fatalf("active admission remained after non-busy mode %d: %+v", mode, admission)
					}
				}
			}
		}

		// The old cycle must never receive a write after the rollover.
		oldRows, err := s.loadObservations(ctx, b.Direction, testScopeTenure, "cycle")
		if err != nil {
			rt.Fatalf("load old observations: %v", err)
		}
		if len(oldRows) != 0 {
			rt.Fatalf("old cycle received %d observations after rollover", len(oldRows))
		}
		newRows, err := s.loadObservations(ctx, b.Direction, testScopeTenure, "cycle-2")
		if err != nil {
			rt.Fatalf("load new observations: %v", err)
		}
		seenIDs := map[string]bool{}
		for _, row := range newRows {
			if seenIDs[string(row.ID)] {
				rt.Fatalf("duplicate observation %s", row.ID)
			}
			seenIDs[string(row.ID)] = true
		}
		committed := 0
		a2, err := s.loadMergeEvent(ctx, b.Direction, testScopeTenure, key2)
		if err != nil {
			rt.Fatalf("final load key2: %v", err)
		}
		if a2 != nil && a2.State == modapi.ManualStateCommitted {
			committed++
		}
		if len(newRows) != committed {
			rt.Fatalf("cycle-2 observations=%d, committed=%d", len(newRows), committed)
		}
	})
}

func TestMergeEventCASTOCTOUPreventsDowngradeAndResurrection(t *testing.T) {
	t.Run("terminalize cannot downgrade concurrently committed merge event", func(t *testing.T) {
		ctx := t.Context()
		s, _, _, b, proof := mergeEventFixture(t)
		eventKey := seedMergeAdmission(t, s, b, proof, modapi.ManualStateExecution, "run-1")
		base := s.records
		key := okrMergeEventKey(b.Direction, testScopeTenure, eventKey)
		s.records = &afterGetKeyHook{
			RecordsPort: base,
			targetKey:   key,
			once: func() {
				direct := *s
				direct.records = base
				rec, err := direct.get(ctx, okrStateCollection, key)
				if err != nil || rec == nil {
					t.Errorf("concurrent load: rec=%v err=%v", rec, err)
					return
				}
				adm, err := okrDecode[mergeEventAdmission](rec)
				if err != nil {
					t.Errorf("concurrent decode: %v", err)
					return
				}
				adm.State = modapi.ManualStateCommitted
				adm.UpdatedAt = s.now().UTC().Add(time.Second)
				if err := direct.putMergeEvent(ctx, adm, revisionOf(rec)); err != nil {
					t.Errorf("concurrent commit: %v", err)
				}
			},
		}

		if err := s.terminalizeMergeEvent(ctx, b.Direction, testScopeTenure, eventKey, modapi.ManualStateFailed, "execution_failed"); err != nil {
			t.Fatalf("terminalizeMergeEvent: %v", err)
		}
		s.records = base
		got := loadMergeAdmission(t, s, b, eventKey)
		if got.State != modapi.ManualStateCommitted {
			t.Fatalf("committed merge event downgraded to %q (reason=%q)", got.State, got.Reason)
		}
	})

	t.Run("markEventExecution cannot resurrect concurrently failed merge event", func(t *testing.T) {
		ctx := t.Context()
		s, _, _, b, proof := mergeEventFixture(t)
		eventKey := seedMergeAdmission(t, s, b, proof, modapi.ManualStateAccepted, "")
		base := s.records
		key := okrMergeEventKey(b.Direction, testScopeTenure, eventKey)
		s.records = &afterGetKeyHook{
			RecordsPort: base,
			targetKey:   key,
			once: func() {
				direct := *s
				direct.records = base
				if err := direct.terminalizeMergeEvent(ctx, b.Direction, testScopeTenure, eventKey, modapi.ManualStateFailed, "not_eligible"); err != nil {
					t.Errorf("concurrent terminalize: %v", err)
				}
			},
		}

		occ := modapi.ScheduleOccurrence{
			OwnerKey: directionCollectionKey(b.Direction),
			RunID:    "run-event-1",
			EventKey: eventKey,
		}
		err := s.markEventExecution(ctx, b, testScopeTenure, occ)
		if !errors.Is(err, modapi.ErrScheduleNotEligible) {
			t.Fatalf("markEventExecution err = %v, want ErrScheduleNotEligible", err)
		}
		s.records = base
		got := loadMergeAdmission(t, s, b, eventKey)
		if got.State != modapi.ManualStateFailed {
			t.Fatalf("terminal merge event resurrected to %q (run=%q)", got.State, got.RunID)
		}
	})

	t.Run("DispatchArtifact cannot commit concurrently failed merge event", func(t *testing.T) {
		ctx := t.Context()
		s, _, _, b, proof := mergeEventFixture(t)
		eventKey := seedMergeAdmission(t, s, b, proof, modapi.ManualStateExecution, "run-event-2")
		base := s.records
		key := okrMergeEventKey(b.Direction, testScopeTenure, eventKey)
		gets := 0
		s.records = &afterGetKeyHook{
			RecordsPort: base,
			targetKey:   key,
			onGet:       func() { gets++ },
			once: func() {
				direct := *s
				direct.records = base
				if err := direct.terminalizeMergeEvent(ctx, b.Direction, testScopeTenure, eventKey, modapi.ManualStateFailed, "execution_failed"); err != nil {
					t.Errorf("concurrent terminalize: %v", err)
				}
			},
		}

		occ := modapi.ScheduleOccurrence{
			OwnerKey: directionCollectionKey(b.Direction),
			RunID:    "run-event-2",
			EventKey: eventKey,
		}
		err := s.DispatchArtifact(ctx, occ, manualPayload(t, s))
		if !errors.Is(err, errOKRConflict) && !errors.Is(err, modapi.ErrScheduleNotEligible) {
			t.Fatalf("DispatchArtifact err = %v, want conflict or ErrScheduleNotEligible", err)
		}
		if gets != 1 {
			t.Fatalf("DispatchArtifact read merge event %d times, want 1 single-read CAS", gets)
		}
		s.records = base
		got := loadMergeAdmission(t, s, b, eventKey)
		if got.State != modapi.ManualStateFailed {
			t.Fatalf("failed merge event overwritten to %q by DispatchArtifact", got.State)
		}
		if rows, err := s.loadObservations(ctx, b.Direction, testScopeTenure, "cycle"); err != nil || len(rows) != 0 {
			t.Fatalf("conflicting DispatchArtifact wrote %d observations: %v", len(rows), err)
		}
	})
}
