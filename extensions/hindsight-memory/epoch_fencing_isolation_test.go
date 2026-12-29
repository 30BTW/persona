package main

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
)

func TestForgetReadbackDetectsLingeringProviderDocumentAndNilContext(t *testing.T) {
	f, e := newFake(t)
	seed := fixtureGlobalRetain("forget-seed", "FORGET-SEED", "shared_with_workers")
	seedReceipt := retainComplete(t, e, seed)

	// Place an orphaned document directly in the provider bank that is absent
	// from the local ledger. Previously forgetScoped passed b.path+"/documents/"+id
	// to b.absent, doubling the bank prefix and always receiving HTTP 404.
	orphanSrc := sourceRef{ID: "orphan-lingering", Revision: 1}
	orphanID := orphanSrc.documentID()
	f.mu.Lock()
	f.banks[seedReceipt.BankID].docs[orphanID] = providerDocument{
		ID:          orphanID,
		BankID:      seedReceipt.BankID,
		ContentHash: "orphan-hash",
	}
	f.mu.Unlock()

	forgetReq := ext.MemoryForgetParams{
		OwnerID:    seed.OwnerID,
		SpaceID:    seed.SpaceID,
		DatasetID:  seed.DatasetID,
		PurgeID:    "forget-orphan-readback",
		Source:     ext.MemoryRetainSourceRef(orphanSrc),
		Scope:      ext.MemoryRetainScope{Kind: "global", ID: "main"},
		Visibility: "shared_with_workers",
		Readback:   true,
	}

	// Nil context must be bounded by e.deadline instead of panicking.
	//nolint:staticcheck // intentionally exercising nil context handling
	got, err := e.forget(nil, forgetReq)
	if err != nil {
		t.Fatalf("forget with nil context failed: %v", err)
	}
	if got.Remaining == nil || *got.Remaining != 1 {
		t.Fatalf("forget missed lingering provider document: %+v", got)
	}

	// Verify the exact single-prefix provider path was queried.
	wantPath := "GET /v1/default/banks/" + seedReceipt.BankID + "/documents/" + orphanID
	f.mu.Lock()
	queriedSinglePrefix := slices.Contains(f.calls, wantPath)
	doublePrefixHit := slices.ContainsFunc(f.calls, func(call string) bool {
		return strings.Contains(call, "/v1/default/banks/"+seedReceipt.BankID+"/v1/default/banks/")
	})
	f.mu.Unlock()
	if !queriedSinglePrefix || doublePrefixHit {
		t.Fatalf("unexpected provider document check calls: single=%v double=%v", queriedSinglePrefix, doublePrefixHit)
	}

	// Also verify a locally tombstoned document that still exists in provider
	// reports Remaining=1 until actually removed from the provider.
	purgedDoc := fixtureGlobalRetain("forget-tombstone", "FORGET-TOMB", "shared_with_workers")
	purgedReceipt := retainComplete(t, e, purgedDoc)
	purgedRes, err := e.purge(t.Context(), purgeRequest{
		partition:  purgedDoc.partition,
		PurgeID:    "purge-tomb",
		Source:     purgedDoc.Source,
		Scope:      purgedDoc.Scope,
		Visibility: purgedDoc.Visibility,
	})
	mustComplete(t, purgedRes, err)
	f.mu.Lock()
	f.banks[purgedReceipt.BankID].docs[purgedReceipt.DocumentID] = providerDocument{
		ID:     purgedReceipt.DocumentID,
		BankID: purgedReceipt.BankID,
	}
	f.mu.Unlock()

	tombReq := ext.MemoryForgetParams{
		OwnerID:    purgedDoc.OwnerID,
		SpaceID:    purgedDoc.SpaceID,
		DatasetID:  purgedDoc.DatasetID,
		PurgeID:    "forget-tomb-check",
		Source:     ext.MemoryRetainSourceRef(purgedDoc.Source),
		Scope:      ext.MemoryRetainScope(purgedDoc.Scope),
		Visibility: purgedDoc.Visibility,
		Readback:   true,
	}
	tombGot, err := e.forget(t.Context(), tombReq)
	if err != nil || tombGot.Remaining == nil || *tombGot.Remaining != 1 {
		t.Fatalf("tombstoned lingering provider document = %+v, %v; want Remaining=1", tombGot, err)
	}

	// Removing the lingering provider document makes readback report Remaining=0.
	f.mu.Lock()
	delete(f.banks[purgedReceipt.BankID].docs, purgedReceipt.DocumentID)
	f.mu.Unlock()
	tombGot, err = e.forget(t.Context(), tombReq)
	if err != nil || tombGot.Remaining == nil || *tombGot.Remaining != 0 {
		t.Fatalf("absent provider document = %+v, %v; want Remaining=0", tombGot, err)
	}

	// Invalid project/topic coordinates on forgetRPC must fail closed.
	for _, bad := range []forgetEnvelope{
		{MemoryForgetParams: tombReq, Project: "bad\nproj"},
		{MemoryForgetParams: tombReq, Topic: " padded"},
	} {
		if _, err := e.forgetRPC(t.Context(), bad); err != errDenied {
			t.Fatalf("invalid forgetRPC coordinate %+v = %v, want errDenied", bad, err)
		}
	}

	// Nil context on answerEntries must also not panic.
	//nolint:staticcheck // intentionally exercising nil context handling
	if _, err := e.answerEntries(nil, entriesV2Params("", nil, "FORGET")); err != nil {
		t.Fatalf("answerEntries with nil context failed: %v", err)
	}
}

func TestRetiredEpochFenceSurvivesPurgeAndBlocksDelayedRevisions(t *testing.T) {
	f, e := newFake(t)

	oldSeg := fixtureGlobalRetain("chat:epoch-fence", "OLD-EPOCH-DAY1", "private")
	oldSeg.Source.Segment = "day-1"
	oldSeg.Source.Revision = 1
	oldSeg.Epoch = "epoch-1"
	oldSeg.EpochSegments = []string{"day-1"}
	oldSeg.OperationID = "op-e1-day1"
	retainComplete(t, e, oldSeg)

	newSeg := fixtureGlobalRetain("chat:epoch-fence", "NEW-EPOCH-DAY2", "private")
	newSeg.Source.Segment = "day-2"
	newSeg.Source.Revision = 2
	newSeg.Epoch = "epoch-2"
	newSeg.EpochSegments = []string{"day-2"}
	newSeg.OperationID = "op-e2-day2"
	retainComplete(t, e, newSeg)

	// Confirm epoch-1 is retired and persisted in epochProgress.Retired.
	state := loadStateFor(t, e, oldSeg.partition)
	if !state.Documents[oldSeg.Source.documentID()].Superseded {
		t.Fatal("old epoch segment was not superseded")
	}
	if !slices.Contains(state.Epochs[oldSeg.Source.ID].Retired, "epoch-1") {
		t.Fatalf("retired epoch fence missing: %+v", state.Epochs[oldSeg.Source.ID])
	}

	// Purge the superseded old epoch segment so no superseded document of
	// epoch-1 remains in Documents.
	purged, err := e.purge(t.Context(), purgeRequest{
		partition:  oldSeg.partition,
		PurgeID:    "purge-old-epoch-day1",
		Source:     oldSeg.Source,
		Scope:      oldSeg.Scope,
		Visibility: oldSeg.Visibility,
	})
	mustComplete(t, purged, err)

	// Simulate a restart (fresh engine reading ledger from disk).
	restarted := &engine{mu: &sync.RWMutex{}, cfg: e.cfg, client: e.client, dir: e.dir}

	// A delayed snapshot from the purged retired epoch naming a brand-new
	// segment and even a higher revision must be rejected without calling the
	// provider or overwriting the active epoch.
	f.mu.Lock()
	callsBefore := len(f.calls)
	f.mu.Unlock()

	delayed := fixtureGlobalRetain("chat:epoch-fence", "DELAYED-EPOCH-1-DAY3", "private")
	delayed.Source.Segment = "day-3"
	delayed.Source.Revision = 5
	delayed.Epoch = "epoch-1"
	delayed.EpochSegments = []string{"day-3"}
	delayed.OperationID = "op-delayed-e1-day3"
	if _, err := restarted.retain(t.Context(), delayed); err != errConflict {
		t.Fatalf("delayed retired epoch after purge = %v, want errConflict", err)
	}

	// A never-seen non-active epoch with a revision below the active fence must
	// also be rejected without calling the provider.
	staleEpoch := fixtureGlobalRetain("chat:epoch-fence", "STALE-EPOCH-0", "private")
	staleEpoch.Source.Segment = "day-0"
	staleEpoch.Source.Revision = 1
	staleEpoch.Epoch = "epoch-0"
	staleEpoch.EpochSegments = []string{"day-0"}
	staleEpoch.OperationID = "op-stale-e0"
	if _, err := restarted.retain(t.Context(), staleEpoch); err != errConflict {
		t.Fatalf("below-fence unknown epoch = %v, want errConflict", err)
	}

	f.mu.Lock()
	callsAfter := len(f.calls)
	f.mu.Unlock()
	if callsAfter != callsBefore {
		t.Fatalf("rejected retired epochs contacted provider: +%d calls", callsAfter-callsBefore)
	}

	after := loadStateFor(t, restarted, newSeg.partition)
	if after.Epochs[newSeg.Source.ID].Active != "epoch-2" || !after.Documents[newSeg.Source.documentID()].committed() {
		t.Fatalf("active epoch corrupted: %+v", after.Epochs[newSeg.Source.ID])
	}
}

func TestRetainReconcileRevalidatesFailedRetryAndConcurrentSubmitted(t *testing.T) {
	t.Run("failed retry succeeds after reconciling unrelated intent", func(t *testing.T) {
		f, e := newFake(t)

		// Submit docA asynchronously, mark provider operation failed, and poll
		// so Receipts[keyA] is persisted as Status="failed".
		docA := fixtureGlobalRetain("reconcile-doc-a", "RECONCILE-A", "shared_with_workers")
		docA.OperationID = "op-reconcile-a"
		docA.Async = true
		subA, err := e.retain(t.Context(), docA)
		if err != nil || subA.Status != "submitted" {
			t.Fatalf("submit A: %+v %v", subA, err)
		}
		f.mu.Lock()
		f.banks[subA.BankID].operations[subA.ProviderOperation] = "failed"
		f.mu.Unlock()
		failedA, err := e.retain(t.Context(), docA)
		if err != nil || failedA.Status != "failed" {
			t.Fatalf("poll failed A: %+v %v", failedA, err)
		}

		// Leave a failed-on-provider retain Intent for an unrelated docB so
		// retrying docA must release the lock to reconcile docB and reload state.
		docB := fixtureGlobalRetain("reconcile-doc-b", "RECONCILE-B", "shared_with_workers")
		docB.OperationID = "op-reconcile-b"
		retainPendingFixture(t, f, e, docB, "failed")

		retried, err := e.retain(t.Context(), docA)
		if err != nil || retried.Status != "submitted" || retried.ProviderOperation == subA.ProviderOperation {
			t.Fatalf("failed retry after reconcile = %+v, %v; want fresh submitted operation", retried, err)
		}
		completed, err := e.retain(t.Context(), docA)
		mustComplete(t, completed, err)
		state := loadStateFor(t, e, docA.partition)
		if !state.Documents[docA.Source.documentID()].committed() || state.Intent != nil {
			t.Fatalf("expected docA committed and docB intent cleared: docs=%+v intent=%+v", state.Documents, state.Intent)
		}
	})

	t.Run("concurrent submission during reconcile window blocks second write", func(t *testing.T) {
		f, e := newFake(t)
		retainComplete(t, e, fixtureGlobalRetain("seed-reconcile-win", "SEED-WIN", "shared_with_workers"))

		docB := fixtureGlobalRetain("reconcile-blocker", "BLOCKER-B", "shared_with_workers")
		docB.OperationID = "op-blocker-b"
		retainPendingFixture(t, f, e, docB, "not_found")

		gate := newRequestGate(t)
		gated := gatedEngine(t, e, func(r *http.Request) bool {
			return r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/operations/")
		}, gate, true)

		docA1 := fixtureGlobalRetain("concurrent-doc-a", "CONCURRENT-A-1", "shared_with_workers")
		docA1.OperationID = "op-concurrent-a-1"
		docA1.Async = true

		docA2 := fixtureGlobalRetain("concurrent-doc-a", "CONCURRENT-A-2", "shared_with_workers")
		docA2.Source.Revision = 2
		docA2.OperationID = "op-concurrent-a-2"
		docA2.Async = true

		// Goroutine 1 starts retain(docA2), releases the ledger lock to reconcile
		// docB, and pauses on GET /operations/.
		done := make(chan error, 1)
		go func() {
			_, err := gated.retain(t.Context(), docA2)
			done <- err
		}()
		<-gate.entered

		// While goroutine 1 is unlocked reconciling docB, goroutine 2 clears docB
		// and submits docA1 asynchronously so Receipts[op-concurrent-a-1] is "submitted".
		sub1, err := e.retain(t.Context(), docA1)
		if err != nil || sub1.Status != "submitted" {
			gate.open()
			<-done
			t.Fatalf("concurrent async submit A1: %+v %v", sub1, err)
		}

		// Release goroutine 1; after reacquiring the lock it must detect A1's
		// active submitted receipt for the same document and return errBusy.
		gate.open()
		if err := <-done; err != errBusy {
			t.Fatalf("second writer after reconcile window = %v, want errBusy", err)
		}
	})
}

func TestPurgeFreshRetainConflictAndSupersededNoResurrection(t *testing.T) {
	t.Run("fresh retain on purged async document returns conflict not busy", func(t *testing.T) {
		_, e := newFake(t)
		p := fixtureGlobalRetain("purged-async-doc", "PURGED-ASYNC-TEXT", "shared")
		p.Project = "atlas"
		p.Topic = "plan"
		p.OperationID = "op-async-before-purge"
		p.Async = true
		sub, err := e.retain(t.Context(), p)
		if err != nil || sub.Status != "submitted" {
			t.Fatalf("submit: %+v %v", sub, err)
		}

		purgedRes, err := e.purge(t.Context(), purgeRequest{
			partition:  p.partition,
			PurgeID:    "purge-after-async",
			Source:     p.Source,
			Scope:      p.Scope,
			Visibility: p.Visibility,
		})
		mustComplete(t, purgedRes, err)

		// Replaying the original operation ID returns cancelled without hitting provider.
		replayed, err := e.retain(t.Context(), p)
		if err != nil || replayed.Status != "cancelled" {
			t.Fatalf("original op replay after purge = %+v, %v; want cancelled", replayed, err)
		}

		// Receipt lookup with project/topic coordinates still succeeds on tombstone.
		rec, err := e.operationReceipt(t.Context(), receiptRequest{
			Project: "atlas",
			Topic:   "plan",
			access: access{
				partition:  p.partition,
				Scopes:     []scope{p.Scope},
				Visibility: []string{"shared"},
			},
			OperationID: p.OperationID,
		})
		if err != nil || rec.Status != "cancelled" {
			t.Fatalf("receipt lookup with coordinates after purge = %+v, %v", rec, err)
		}

		// A fresh operation ID against the purged document must return errConflict
		// (permanent tombstone), never errBusy.
		fresh := p
		fresh.OperationID = "op-fresh-after-purge"
		fresh.Source.Revision = 2
		fresh.Content = "RESURRECT-ATTEMPT"
		if _, err := e.retain(t.Context(), fresh); err != errConflict {
			t.Fatalf("fresh retain on purged doc with lingering submitted receipt = %v, want errConflict", err)
		}
	})

	t.Run("superseded summary cannot be resurrected at same revision via fresh op", func(t *testing.T) {
		f, e := newFake(t)
		req := fixtureRetain("default", "project:atlas", "atlas", "OLD-SUMMARY", 1)
		req.Source.Segment = "summary"
		req.OperationID = "op-summary-v1"
		retainComplete(t, e, req)

		_, err := e.supersedeSummary(t.Context(), ext.MemoryRetainParams{
			OwnerID:     req.OwnerID,
			DatasetID:   req.DatasetID,
			Space:       "main",
			SpaceID:     "main",
			Project:     "atlas",
			Scope:       ext.MemoryRetainScope(req.Scope),
			Visibility:  "shared",
			OperationID: "op-supersede-v1",
			SourceRef:   ext.MemoryRetainSourceRef(req.Source),
		})
		if err != nil {
			t.Fatalf("supersedeSummary: %v", err)
		}

		f.mu.Lock()
		callsBefore := len(f.calls)
		f.mu.Unlock()

		// Original operation ID replay stays idempotent.
		replayedReq, err := e.retain(t.Context(), req)
		mustComplete(t, replayedReq, err)

		// Fresh operation ID at the same revision must be rejected with errConflict.
		resurrect := req
		resurrect.OperationID = "op-resurrect-same-rev"
		if _, err := e.retain(t.Context(), resurrect); err != errConflict {
			t.Fatalf("resurrect superseded summary at same revision = %v, want errConflict", err)
		}

		f.mu.Lock()
		callsAfter := len(f.calls)
		f.mu.Unlock()
		if callsAfter != callsBefore {
			t.Fatalf("superseded replay/reject contacted provider: +%d calls", callsAfter-callsBefore)
		}

		// Strictly higher revision legitimately replaces the superseded summary.
		newer := req
		newer.OperationID = "op-summary-v2"
		newer.Source.Revision = 2
		newer.Content = "NEW-SUMMARY"
		retainComplete(t, e, newer)
		if got := recallFixture(t, e, fixtureAccess("default", "atlas")).Candidates; len(got) != 1 || got[0].Text != "NEW-SUMMARY" {
			t.Fatalf("newer revision did not replace superseded summary: %+v", got)
		}
	})
}

func TestConcurrentEnsureCreatedAbandonDoesNotPanic(t *testing.T) {
	f, e := newFake(t)
	part := fixturePartition("default")
	bankID, err := e.bankID(part)
	if err != nil {
		t.Fatal(err)
	}

	// Verify nil-intent safety directly on pendingFor.
	emptyBank := &bank{id: bankID}
	if r := emptyBank.pendingFor(nil, "bank_create"); r.Status != "pending" || r.BankID != bankID {
		t.Fatalf("pendingFor(nil) = %+v", r)
	}

	gate := newRequestGate(t)
	base := e.client.http.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	gated := *e
	gated.client = newClient(t.Context(), gated.cfg, e.client.key, &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.Method == http.MethodPut && strings.HasSuffix(req.URL.Path, "/banks/"+bankID) {
				if err := gate.wait(req.Context()); err != nil {
					return nil, err
				}
				return jsonHTTPResponse(req, http.StatusInternalServerError, []byte(`{}`)), nil
			}
			return base.RoundTrip(req)
		}),
	})

	reqA := fixtureGlobalRetain("create-race-a", "CREATE-RACE-A", "shared_with_workers")
	reqA.OperationID = "op-create-race-a"

	type outcome struct {
		r   receipt
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		r, err := gated.retain(t.Context(), reqA)
		done <- outcome{r, err}
	}()
	<-gate.entered

	// While reqA is paused inside PUT bank creation, a concurrent purge of reqA
	// reconciles and abandons reqA's intent on disk (setting Intent=nil).
	purged, err := e.purge(t.Context(), purgeRequest{
		partition:  part,
		PurgeID:    "purge-during-create",
		Source:     reqA.Source,
		Scope:      reqA.Scope,
		Visibility: reqA.Visibility,
	})
	mustComplete(t, purged, err)

	// Unblock the failing PUT; reqA must return cleanly (errBusy or pending)
	// without dereferencing a nil b.state.Intent.
	gate.open()
	out := <-done
	if out.err != errBusy && (out.err != nil || out.r.Status != "pending") {
		t.Fatalf("concurrent create failure after abandon = %+v, %v", out.r, out.err)
	}
	_ = f
}

func TestConcurrentEnsureCreatedReplacedIntentReturnsBusyWithoutLeakingPeerReceipt(t *testing.T) {
	f, e := newFake(t)
	part := fixturePartition("default")
	bankID, err := e.bankID(part)
	if err != nil {
		t.Fatal(err)
	}

	// Make bank creation PUT fail with 503 on both requests so reqB leaves its
	// own Intent persisted on disk and reqA fails inside ensureCreated after
	// b.update reloads reqB's Intent into reqA's b.state.Intent.
	f.mu.Lock()
	f.createHTTPError = http.StatusServiceUnavailable
	f.mu.Unlock()

	gate := newRequestGate(t)
	gatedA := gatedEngine(t, e, func(req *http.Request) bool {
		return req.Method == http.MethodGet && req.URL.Path == "/v1/default/banks"
	}, gate, true)

	reqA := fixtureGlobalRetain("create-leak-a", "CREATE-LEAK-A", "shared_with_workers")
	reqA.OperationID = "op-create-leak-a"
	reqB := fixtureGlobalRetain("create-leak-b", "CREATE-LEAK-B", "shared_with_workers")
	reqB.OperationID = "op-create-leak-b"

	type outcome struct {
		r   receipt
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		r, err := gatedA.retain(t.Context(), reqA)
		done <- outcome{r, err}
	}()
	<-gate.entered

	// While reqA is paused on GET /v1/default/banks, reqB abandons reqA's intent,
	// writes its own Intent onto disk, and fails bank creation PUT so reqB's
	// Intent remains on disk.
	rB, errB := e.retain(t.Context(), reqB)
	if errB != nil || rB.Status != "pending" || rB.OperationID != reqB.OperationID {
		gate.open()
		<-done
		t.Fatalf("concurrent reqB pending bank_create = %+v, %v", rB, errB)
	}
	state := loadStateFor(t, e, part)
	if state.Intent == nil || state.Intent.ID != reqB.OperationID {
		gate.open()
		<-done
		t.Fatalf("expected reqB intent on disk, got %+v", state.Intent)
	}

	// Resume reqA: ensureCreated loads reqB's Intent during b.update(Creating=true)
	// and then fails PUT /v1/default/banks/<bankID>. reqA must return errBusy and
	// never leak reqB's OperationID, DocumentID, or ProviderOperation.
	gate.open()
	out := <-done
	if out.err != errBusy {
		t.Fatalf("reqA after concurrent intent replacement = %+v, %v; want errBusy (must not leak %q / %q)", out.r, out.err, reqB.OperationID, bankID)
	}
	if out.r.OperationID != "" || out.r.DocumentID != "" || out.r.ProviderOperation != "" {
		t.Fatalf("reqA leaked receipt fields on errBusy: %+v", out.r)
	}
}

func TestGuestSpaceAndReceiptVisibilityIsolationAndConcurrentSupersedeRace(t *testing.T) {
	t.Run("assistant_only receipt grant cannot read owner_only receipt", func(t *testing.T) {
		_, e := newFake(t)
		ownerDoc := fixtureGlobalRetain("owner-secret", "OWNER-SECRET-TEXT", "owner_only")
		ownerDoc.OperationID = "op-owner-secret"
		retainComplete(t, e, ownerDoc)

		sharedDoc := fixtureGlobalRetain("shared-worker", "SHARED-WORKER-TEXT", "shared")
		sharedDoc.OperationID = "op-shared-worker"
		retainComplete(t, e, sharedDoc)

		// assistant_only must NOT be widened to private to read owner_only.
		if _, err := e.operationReceipt(t.Context(), receiptRequest{
			access: access{
				partition:  ownerDoc.partition,
				Scopes:     []scope{ownerDoc.Scope},
				Visibility: []string{"assistant_only"},
			},
			OperationID: ownerDoc.OperationID,
		}); err != errDenied {
			t.Fatalf("assistant_only read owner_only receipt = %v, want errDenied", err)
		}

		// Explicit owner_only and canonical private grants still succeed.
		for _, grant := range []string{"owner_only", "private"} {
			r, err := e.operationReceipt(t.Context(), receiptRequest{
				access: access{
					partition:  ownerDoc.partition,
					Scopes:     []scope{ownerDoc.Scope},
					Visibility: []string{grant},
				},
				OperationID: ownerDoc.OperationID,
			})
			mustComplete(t, r, err)
		}

		// Legacy shared_with_workers still reads canonical shared receipts.
		r, err := e.operationReceipt(t.Context(), receiptRequest{
			access: access{
				partition:  sharedDoc.partition,
				Scopes:     []scope{sharedDoc.Scope},
				Visibility: []string{"shared_with_workers"},
			},
			OperationID: sharedDoc.OperationID,
		})
		mustComplete(t, r, err)
	})

	t.Run("guest space denies private visibility in retainRPC and legacy recallRPC", func(t *testing.T) {
		f, e := newFake(t)
		for _, vis := range []string{"private", "assistant_only", "owner_only"} {
			// Object-scope retainRPC into guest-* space.
			p := rpcParams(fixtureGlobalRetain("guest-priv-"+vis, "SECRET", vis))
			p["space_id"] = "guest-red"
			raw, _ := json.Marshal(p)
			if _, err := e.retainRPC(t.Context(), raw); err != errDenied {
				t.Fatalf("retainRPC object-scope guest-%s = %v, want errDenied", vis, err)
			}

			// Empty-scope retainRPC into guest-* space.
			delete(p, "scope")
			raw, _ = json.Marshal(p)
			if _, err := e.retainRPC(t.Context(), raw); err != errDenied {
				t.Fatalf("retainRPC empty-scope guest-%s = %v, want errDenied", vis, err)
			}

			// Legacy array-visibility recallRPC in guest-* space.
			rec := map[string]any{
				"owner_id":   "test-owner",
				"dataset_id": "default",
				"space_id":   "guest-red",
				"visibility": []string{vis},
				"scope":      []map[string]string{{"kind": "global", "id": "main"}},
				"query":      "SECRET",
				"limit":      10,
			}
			raw, _ = json.Marshal(rec)
			if _, err := e.recallRPC(t.Context(), raw); err != errDenied {
				t.Fatalf("recallRPC legacy guest-%s = %v, want errDenied", vis, err)
			}
		}

		// Legacy recallRPC rejects invalid topic coordinates.
		badTopic, _ := json.Marshal(map[string]any{
			"owner_id":   "test-owner",
			"dataset_id": "default",
			"space_id":   "main",
			"visibility": []string{"shared_with_workers"},
			"scope":      []map[string]string{{"kind": "global", "id": "main"}},
			"topic":      "bad\ntopic",
			"query":      "hello",
			"limit":      10,
		})
		if _, err := e.recallRPC(t.Context(), badTopic); err != errDenied {
			t.Fatalf("recallRPC legacy bad topic = %v, want errDenied", err)
		}

		f.mu.Lock()
		calls := len(f.calls)
		f.mu.Unlock()
		if calls != 0 {
			t.Fatalf("denied guest/topic RPCs reached provider: %v", f.calls)
		}
	})

	t.Run("concurrent Init and experimental_supersede are race free", func(t *testing.T) {
		prog := program(nil)
		dir := t.TempDir()
		if _, err := prog.Init(t.Context(), makeHindsightInit("http://127.0.0.1:8888", dir, true, true), nil); err != nil {
			t.Fatalf("initial Init: %v", err)
		}
		supersedeRaw, _ := json.Marshal(map[string]any{
			"contribution":     contributionID,
			"contract_version": 2,
			"owner_id":         "owner-1",
			"dataset_id":       "ds-1",
			"space":            "main",
			"space_id":         "main",
			"operation_id":     "op-sup-race",
			"scope":            map[string]any{"kind": "global", "id": "main"},
			"visibility":       "private",
			"source":           map[string]any{"source_id": "doc:race", "segment": "summary", "source_revision": 1},
		})

		var wg sync.WaitGroup
		for g := range 4 {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				for i := range 30 {
					if id == 0 {
						enabled := i%2 == 0
						_, _ = prog.Init(t.Context(), makeHindsightInit("http://127.0.0.1:8888", dir, enabled, enabled), nil)
					} else {
						_, _ = prog.Namespaces["memory"](t.Context(), "experimental_supersede", supersedeRaw)
					}
				}
			}(g)
		}
		wg.Wait()
	})
}

type hardeningModelDoc struct {
	source      sourceRef
	scope       scope
	visibility  string
	epoch       string
	project     string
	text        string
	uncommitted bool
	superseded  bool
	purged      bool
	submittedOp string
}

type hardeningCounters struct {
	steps                  int
	epochAdvances          int
	retiredEpochRejects    int
	retiredSegmentPurges   int
	asyncSubmits           int
	failedRetriesReconcile int
	purgedAsyncConflicts   int
	supersededResurrectRej int
	guestPrivateRejects    int
	lingeringForgetChecks  int
	restarts               int
	readIsolationChecks    int
}

// TestBoundedEpochPurgeAndSubmissionFencingStateMachineProperty verifies the
// epoch-retirement fence, purged-tombstone submission conflict, failed-retry
// reconciliation, superseded non-resurrection, guest-space isolation, and
// forget readback invariants against a reference model across 20 deterministic
// seeds with anti-vacuity gates (REVIEW.md New-FSM rule).
func TestBoundedEpochPurgeAndSubmissionFencingStateMachineProperty(t *testing.T) {
	seeds := []uint64{
		101, 103, 107, 109, 113, 127, 131, 137, 139, 149,
		151, 157, 163, 167, 173, 179, 181, 191, 193, 197,
	}
	const stepsPerSeed = 18
	var counters hardeningCounters

	for _, seed := range seeds {
		t.Run(fmt.Sprintf("seed-%d", seed), func(t *testing.T) {
			rng := rand.New(rand.NewPCG(seed, seed*6364136223846793005+1))
			f, e := newFake(t)
			part := fixturePartition("default")

			// Reference model state for the epoch stream and per-document lifecycles.
			epochSourceID := fmt.Sprintf("chat:prop-%d", seed)
			activeEpoch := ""
			activeFence := uint64(0)
			retiredEpochs := map[string]bool{}
			epochCounter := 0
			revCounter := uint64(0)
			epochDocs := map[string]*hardeningModelDoc{} // docID -> doc

			// Non-epoch summary doc for supersede non-resurrection testing.
			summarySrcID := fmt.Sprintf("project:atlas-%d", seed)
			summaryProject := fmt.Sprintf("atlas-%d", seed)
			summaryRev := uint64(1)
			summaryText := fmt.Sprintf("SUMMARY-V1-%d", seed)
			summaryReq := fixtureRetain("default", summarySrcID, summaryProject, summaryText, summaryRev)
			summaryReq.Source.Segment = "summary"
			summaryReq.OperationID = fmt.Sprintf("op-sum-init-%d", seed)
			retainComplete(t, e, summaryReq)
			summarySuperseded := false

			// Seed initial epoch-1.
			epochCounter++
			revCounter++
			initEpoch := fmt.Sprintf("ep-%d", epochCounter)
			initSeg := fmt.Sprintf("seg-%d", revCounter)
			initReq := fixtureGlobalRetain(epochSourceID, fmt.Sprintf("EP-TEXT-%d-%d", seed, revCounter), "private")
			initReq.Source.Segment = initSeg
			initReq.Source.Revision = revCounter
			initReq.Epoch = initEpoch
			initReq.EpochSegments = []string{initSeg}
			initReq.OperationID = fmt.Sprintf("op-ep-init-%d", seed)
			retainComplete(t, e, initReq)
			activeEpoch = initEpoch
			activeFence = revCounter
			epochDocs[initReq.Source.documentID()] = &hardeningModelDoc{
				source:     initReq.Source,
				scope:      initReq.Scope,
				visibility: initReq.Visibility,
				epoch:      initEpoch,
				text:       initReq.Content,
			}

			// Seed guest-space shared doc to verify cross-space isolation.
			guestShared := fixtureGlobalRetain(fmt.Sprintf("guest-shared-%d", seed), fmt.Sprintf("GUEST-SHARED-%d", seed), "shared")
			guestShared.SpaceID = "guest-room"
			guestShared.OperationID = fmt.Sprintf("op-guest-shared-%d", seed)
			retainComplete(t, e, guestShared)

			asyncSeq := 0
			actionBag := []string{
				"epoch_advance",
				"retired_epoch_reject",
				"purge_retired_segment",
				"failed_retry_reconcile",
				"purge_submitted_conflict",
				"supersede_no_resurrect",
				"guest_private_reject",
				"forget_lingering_check",
				"restart",
			}

			assertInvariants := func() {
				t.Helper()
				state := loadStateFor(t, e, part)
				if state.Intent != nil {
					t.Fatalf("unexpected lingering intent: %+v", state.Intent)
				}
				if state.Rebuild {
					t.Fatal("unexpected rebuild flag")
				}
				progress := state.Epochs[epochSourceID]
				if progress.Active != activeEpoch || progress.Fence != activeFence {
					t.Fatalf("epoch progress = %+v, want active=%q fence=%d", progress, activeEpoch, activeFence)
				}
				for retired := range retiredEpochs {
					if !slices.Contains(progress.Retired, retired) {
						t.Fatalf("retired epoch %q missing from ledger %+v", retired, progress.Retired)
					}
				}
				for docID, want := range epochDocs {
					got, ok := state.Documents[docID]
					if !ok {
						t.Fatalf("missing doc %s in ledger", docID)
					}
					if got.Purged != want.purged || (!want.purged && got.Superseded != want.superseded) {
						t.Fatalf("doc %s state=%+v want purged=%v superseded=%v", docID, got, want.purged, want.superseded)
					}
				}
				// Verify private epoch docs never leak to worker/guest readers.
				workerEnv := entriesV2Params("", nil, "EP-TEXT")
				workerEnv.Scope = "worker"
				workerEnv.Visibility = "shared"
				workerPage, err := e.answerEntries(t.Context(), workerEnv)
				if err != nil {
					t.Fatalf("worker entries: %v", err)
				}
				for _, entry := range workerPage.Entries {
					if strings.HasPrefix(entry.Text, "EP-TEXT-") {
						t.Fatalf("worker saw private epoch memory: %+v", entry)
					}
				}
				guestEnv := entriesV2Params("guest-room", nil, "EP-TEXT")
				guestEnv.Scope = "guest:room"
				guestPage, err := e.answerEntries(t.Context(), guestEnv)
				if err != nil {
					t.Fatalf("guest entries: %v", err)
				}
				if len(guestPage.Entries) != 1 || guestPage.Entries[0].Text != guestShared.Content {
					t.Fatalf("guest entries = %+v, want only %q", guestPage.Entries, guestShared.Content)
				}
				counters.readIsolationChecks++
			}

			for step := range stepsPerSeed {
				if step%len(actionBag) == 0 {
					rng.Shuffle(len(actionBag), func(i, j int) { actionBag[i], actionBag[j] = actionBag[j], actionBag[i] })
				}
				action := actionBag[step%len(actionBag)]
				counters.steps++

				switch action {
				case "epoch_advance":
					epochCounter++
					revCounter++
					nextEpoch := fmt.Sprintf("ep-%d", epochCounter)
					seg := fmt.Sprintf("seg-%d", revCounter)
					req := fixtureGlobalRetain(epochSourceID, fmt.Sprintf("EP-TEXT-%d-%d", seed, revCounter), "private")
					req.Source.Segment = seg
					req.Source.Revision = revCounter
					req.Epoch = nextEpoch
					req.EpochSegments = []string{seg}
					req.OperationID = fmt.Sprintf("op-ep-adv-%d-%d", seed, step)
					retainComplete(t, e, req)
					if activeEpoch != "" {
						retiredEpochs[activeEpoch] = true
					}
					for _, d := range epochDocs {
						if !d.purged && d.epoch != nextEpoch && d.source.Revision < revCounter {
							d.superseded = true
						}
					}
					activeEpoch = nextEpoch
					activeFence = revCounter
					epochDocs[req.Source.documentID()] = &hardeningModelDoc{
						source:     req.Source,
						scope:      req.Scope,
						visibility: req.Visibility,
						epoch:      nextEpoch,
						text:       req.Content,
					}
					counters.epochAdvances++

				case "retired_epoch_reject":
					if len(retiredEpochs) == 0 {
						break
					}
					keys := make([]string, 0, len(retiredEpochs))
					for ep := range retiredEpochs {
						keys = append(keys, ep)
					}
					slices.Sort(keys)
					targetEpoch := keys[rng.IntN(len(keys))]
					delayed := fixtureGlobalRetain(epochSourceID, fmt.Sprintf("DELAYED-%d-%d", seed, step), "private")
					delayed.Source.Segment = fmt.Sprintf("late-seg-%d-%d", seed, step)
					delayed.Source.Revision = activeFence + 10
					delayed.Epoch = targetEpoch
					delayed.EpochSegments = []string{delayed.Source.Segment}
					delayed.OperationID = fmt.Sprintf("op-late-rej-%d-%d", seed, step)
					if _, err := e.retain(t.Context(), delayed); err != errConflict {
						t.Fatalf("retired epoch %q accepted: %v", targetEpoch, err)
					}
					counters.retiredEpochRejects++

				case "purge_retired_segment":
					var candidate *hardeningModelDoc
					ids := make([]string, 0, len(epochDocs))
					for id := range epochDocs {
						ids = append(ids, id)
					}
					slices.Sort(ids)
					for _, id := range ids {
						d := epochDocs[id]
						if d.superseded && !d.purged {
							candidate = d
							break
						}
					}
					if candidate == nil {
						break
					}
					r, err := e.purge(t.Context(), purgeRequest{
						partition:  part,
						PurgeID:    fmt.Sprintf("purge-ep-%d-%d", seed, step),
						Source:     candidate.source,
						Scope:      candidate.scope,
						Visibility: candidate.visibility,
					})
					mustComplete(t, r, err)
					candidate.purged = true
					counters.retiredSegmentPurges++

				case "failed_retry_reconcile":
					asyncSeq++
					docA := fixtureGlobalRetain(fmt.Sprintf("prop-fail-%d-%d", seed, asyncSeq), fmt.Sprintf("FAIL-RETRY-%d-%d", seed, asyncSeq), "shared_with_workers")
					docA.OperationID = fmt.Sprintf("op-fail-%d-%d", seed, asyncSeq)
					docA.Async = true
					sub, err := e.retain(t.Context(), docA)
					if err != nil || sub.Status != "submitted" {
						t.Fatalf("async submit: %+v %v", sub, err)
					}
					counters.asyncSubmits++
					f.mu.Lock()
					f.banks[sub.BankID].operations[sub.ProviderOperation] = "failed"
					f.mu.Unlock()
					if failed, err := e.retain(t.Context(), docA); err != nil || failed.Status != "failed" {
						t.Fatalf("poll failed: %+v %v", failed, err)
					}
					blocker := fixtureGlobalRetain(fmt.Sprintf("prop-block-%d-%d", seed, asyncSeq), fmt.Sprintf("BLOCK-%d-%d", seed, asyncSeq), "shared_with_workers")
					blocker.OperationID = fmt.Sprintf("op-block-%d-%d", seed, asyncSeq)
					retainPendingFixture(t, f, e, blocker, "not_found")
					retried, err := e.retain(t.Context(), docA)
					if err != nil || retried.Status != "submitted" || retried.ProviderOperation == sub.ProviderOperation {
						t.Fatalf("failed retry after reconcile = %+v %v", retried, err)
					}
					doneRetry, err := e.retain(t.Context(), docA)
					mustComplete(t, doneRetry, err)
					counters.failedRetriesReconcile++

				case "purge_submitted_conflict":
					asyncSeq++
					doc := fixtureGlobalRetain(fmt.Sprintf("prop-psub-%d-%d", seed, asyncSeq), fmt.Sprintf("PSUB-%d-%d", seed, asyncSeq), "shared")
					doc.Project = summaryProject
					doc.OperationID = fmt.Sprintf("op-psub-%d-%d", seed, asyncSeq)
					doc.Async = true
					sub, err := e.retain(t.Context(), doc)
					if err != nil || sub.Status != "submitted" {
						t.Fatalf("submit psub: %+v %v", sub, err)
					}
					counters.asyncSubmits++
					purgedSub, err := e.purge(t.Context(), purgeRequest{
						partition:  part,
						PurgeID:    fmt.Sprintf("purge-psub-%d-%d", seed, asyncSeq),
						Source:     doc.Source,
						Scope:      doc.Scope,
						Visibility: doc.Visibility,
					})
					mustComplete(t, purgedSub, err)
					fresh := doc
					fresh.OperationID = fmt.Sprintf("op-psub-fresh-%d-%d", seed, asyncSeq)
					fresh.Source.Revision = 2
					if _, err := e.retain(t.Context(), fresh); err != errConflict {
						t.Fatalf("fresh retain on purged submitted doc = %v, want errConflict", err)
					}
					counters.purgedAsyncConflicts++

				case "supersede_no_resurrect":
					if !summarySuperseded {
						_, err := e.supersedeSummary(t.Context(), ext.MemoryRetainParams{
							OwnerID:     summaryReq.OwnerID,
							DatasetID:   summaryReq.DatasetID,
							Space:       "main",
							SpaceID:     "main",
							Project:     summaryProject,
							Scope:       ext.MemoryRetainScope(summaryReq.Scope),
							Visibility:  "shared",
							OperationID: fmt.Sprintf("op-sup-%d-%d", seed, step),
							SourceRef:   ext.MemoryRetainSourceRef(summaryReq.Source),
						})
						if err != nil {
							t.Fatalf("supersedeSummary: %v", err)
						}
						summarySuperseded = true
					}
					resurrect := summaryReq
					resurrect.OperationID = fmt.Sprintf("op-resurrect-%d-%d", seed, step)
					if _, err := e.retain(t.Context(), resurrect); err != errConflict {
						t.Fatalf("resurrect superseded summary = %v, want errConflict", err)
					}
					// Advance to a new revision so the next cycle can supersede again.
					summaryRev++
					summaryReq.Source.Revision = summaryRev
					summaryReq.OperationID = fmt.Sprintf("op-sum-rev-%d-%d", seed, step)
					summaryReq.Content = fmt.Sprintf("SUMMARY-V%d-%d", summaryRev, seed)
					retainComplete(t, e, summaryReq)
					summarySuperseded = false
					counters.supersededResurrectRej++

				case "guest_private_reject":
					vis := []string{"private", "assistant_only", "owner_only"}[rng.IntN(3)]
					p := rpcParams(fixtureGlobalRetain(fmt.Sprintf("guest-deny-%d-%d", seed, step), "DENY", vis))
					p["space_id"] = "guest-room"
					raw, _ := json.Marshal(p)
					if _, err := e.retainRPC(t.Context(), raw); err != errDenied {
						t.Fatalf("guest private retainRPC = %v, want errDenied", err)
					}
					rec, _ := json.Marshal(map[string]any{
						"owner_id":   "test-owner",
						"dataset_id": "default",
						"space_id":   "guest-room",
						"visibility": []string{vis},
						"scope":      []map[string]string{{"kind": "global", "id": "main"}},
						"query":      "DENY",
						"limit":      5,
					})
					if _, err := e.recallRPC(t.Context(), rec); err != errDenied {
						t.Fatalf("guest private recallRPC = %v, want errDenied", err)
					}
					counters.guestPrivateRejects++

				case "forget_lingering_check":
					bankID, err := e.bankID(part)
					if err != nil {
						t.Fatal(err)
					}
					lingerSrc := sourceRef{ID: fmt.Sprintf("linger-%d-%d", seed, step), Revision: 1}
					lingerID := lingerSrc.documentID()
					f.mu.Lock()
					f.banks[bankID].docs[lingerID] = providerDocument{ID: lingerID, BankID: bankID}
					f.mu.Unlock()
					req := ext.MemoryForgetParams{
						OwnerID:    part.OwnerID,
						SpaceID:    part.SpaceID,
						DatasetID:  part.DatasetID,
						PurgeID:    fmt.Sprintf("forget-linger-%d-%d", seed, step),
						Source:     ext.MemoryRetainSourceRef(lingerSrc),
						Scope:      ext.MemoryRetainScope{Kind: "global", ID: "main"},
						Visibility: "shared",
						Readback:   true,
					}
					res, err := e.forget(t.Context(), req)
					if err != nil || res.Remaining == nil || *res.Remaining != 1 {
						t.Fatalf("lingering forget = %+v, %v; want Remaining=1", res, err)
					}
					f.mu.Lock()
					delete(f.banks[bankID].docs, lingerID)
					f.mu.Unlock()
					res, err = e.forget(t.Context(), req)
					if err != nil || res.Remaining == nil || *res.Remaining != 0 {
						t.Fatalf("cleared forget = %+v, %v; want Remaining=0", res, err)
					}
					counters.lingeringForgetChecks++

				case "restart":
					e = &engine{mu: &sync.RWMutex{}, cfg: e.cfg, client: e.client, dir: e.dir, changed: e.changed}
					counters.restarts++
				}

				assertInvariants()
			}
		})
	}

	if counters.steps != len(seeds)*stepsPerSeed {
		t.Fatalf("executed %d steps, want %d", counters.steps, len(seeds)*stepsPerSeed)
	}
	minimums := map[string]int{
		"epochAdvances":          len(seeds) * 2,
		"retiredEpochRejects":    len(seeds),
		"retiredSegmentPurges":   len(seeds),
		"asyncSubmits":           len(seeds) * 4,
		"failedRetriesReconcile": len(seeds) * 2,
		"purgedAsyncConflicts":   len(seeds) * 2,
		"supersededResurrectRej": len(seeds) * 2,
		"guestPrivateRejects":    len(seeds) * 2,
		"lingeringForgetChecks":  len(seeds) * 2,
		"restarts":               len(seeds) * 2,
		"readIsolationChecks":    len(seeds) * stepsPerSeed,
	}
	actuals := map[string]int{
		"epochAdvances":          counters.epochAdvances,
		"retiredEpochRejects":    counters.retiredEpochRejects,
		"retiredSegmentPurges":   counters.retiredSegmentPurges,
		"asyncSubmits":           counters.asyncSubmits,
		"failedRetriesReconcile": counters.failedRetriesReconcile,
		"purgedAsyncConflicts":   counters.purgedAsyncConflicts,
		"supersededResurrectRej": counters.supersededResurrectRej,
		"guestPrivateRejects":    counters.guestPrivateRejects,
		"lingeringForgetChecks":  counters.lingeringForgetChecks,
		"restarts":               counters.restarts,
		"readIsolationChecks":    counters.readIsolationChecks,
	}
	var shortfalls []string
	for name, minimum := range minimums {
		if actuals[name] < minimum {
			shortfalls = append(shortfalls, fmt.Sprintf("%s=%d<%d", name, actuals[name], minimum))
		}
	}
	if len(shortfalls) > 0 {
		slices.Sort(shortfalls)
		t.Fatalf("anti-vacuity gate failed: %s", strings.Join(shortfalls, ", "))
	}
}
