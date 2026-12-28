package secrets

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestBatchStoreGlobalStopRevokesPreparedPeerKeysAndInFlightPrepare(t *testing.T) {
	t.Run("commit global stop revokes already prepared peer key", func(t *testing.T) {
		var commitCalls atomic.Int32
		prov := &batchStorageFake{
			commitFn: func(in wire.SecretStoreParams) (wire.SecretStoreResult, error) {
				commitCalls.Add(1)
				if in.Target.Title == "One" {
					return wire.SecretStoreResult{}, &extmgr.SecretError{Code: "locked"}
				}
				return wire.SecretStoreResult{
					Target:     in.Target,
					References: map[string]string{"credential": "op://vlt-dev/" + in.Target.Title + "/credential"},
				}, nil
			},
		}
		h := newBatchStoreHost(t, prov)
		var book Approvals

		targets := []wire.SecretStoreTarget{
			{Operation: "create", Vault: "Dev", Title: "One", Category: "API_CREDENTIAL", Fields: []wire.SecretStoreField{{Name: "credential", Type: "CONCEALED"}}},
			{Operation: "create", Vault: "Dev", Title: "Two", Category: "API_CREDENTIAL", Fields: []wire.SecretStoreField{{Name: "credential", Type: "CONCEALED"}}},
		}
		prepRaw, _ := json.Marshal(storeToolArgs{Phase: "prepare_batch", Targets: targets})
		prepRes := h.secrets(&book).Store(t.Context(), "mac", "writer", prepRaw, false)
		if prepRes.IsError {
			t.Fatalf("prepare_batch: %+v", prepRes)
		}
		var prep storeBatchPrepareResult
		_ = json.Unmarshal([]byte(prepRes.Content[0].Text), &prep)

		// Prepare both slot 0 and slot 1 before committing either.
		var keys [2]wire.SecretStoreResult
		for i := range 2 {
			idx := i
			raw, _ := json.Marshal(storeToolArgs{
				Phase:       "prepare_batch_item",
				BatchID:     prep.BatchID,
				BatchDigest: prep.BatchDigest,
				Index:       &idx,
				Target:      prep.Targets[i],
			})
			res := h.secrets(&book).Store(t.Context(), "mac", "writer", raw, false)
			if res.IsError {
				t.Fatalf("prepare_batch_item[%d]: %+v", i, res)
			}
			_ = json.Unmarshal([]byte(res.Content[0].Text), &keys[i])
		}

		// Slot 0 commit hits global-stop error (locked).
		idx0 := 0
		c0Raw, _ := json.Marshal(storeToolArgs{
			Phase:   "commit",
			Target:  keys[0].Target,
			KeyID:   keys[0].KeyID,
			Sealed:  "enc0",
			BatchID: prep.BatchID,
			Index:   &idx0,
		})
		c0Res := h.secrets(&book).Store(t.Context(), "mac", "writer", c0Raw, false)
		if !c0Res.IsError || c0Res.ErrorKind != proto.ToolErrorUnavailable {
			t.Fatalf("slot 0 commit = %+v, want unavailable", c0Res)
		}

		// Slot 1's already-prepared key MUST be revoked and rejected without hitting the provider.
		idx1 := 1
		c1Raw, _ := json.Marshal(storeToolArgs{
			Phase:   "commit",
			Target:  keys[1].Target,
			KeyID:   keys[1].KeyID,
			Sealed:  "enc1",
			BatchID: prep.BatchID,
			Index:   &idx1,
		})
		c1Res := h.secrets(&book).Store(t.Context(), "mac", "writer", c1Raw, false)
		if !c1Res.IsError {
			t.Fatalf("slot 1 committed after global-stop revocation: %+v", c1Res)
		}
		if got := commitCalls.Load(); got != 1 {
			t.Fatalf("provider commit calls = %d, want 1 (slot 1 must not reach provider)", got)
		}
		book.mu.Lock()
		remBatches := len(book.batches)
		remPending := len(book.pending)
		book.mu.Unlock()
		if remBatches != 0 || remPending != 0 {
			t.Fatalf("after global stop: batches=%d pending=%d, want 0/0", remBatches, remPending)
		}
	})

	t.Run("in-flight prepare_batch_item fails closed when peer triggers global stop", func(t *testing.T) {
		slot1InPrepare := make(chan struct{})
		releaseSlot1 := make(chan struct{})
		prov := &batchStorageFake{
			prepareFn: func(in wire.SecretStoreParams) (wire.SecretStoreResult, error) {
				if in.Target.Title == "Two" {
					close(slot1InPrepare)
					<-releaseSlot1
					return wire.SecretStoreResult{
						Target: in.Target,
						KeyID:  "late-slot1-key",
						Key:    "recipient-late",
					}, nil
				}
				return wire.SecretStoreResult{}, &extmgr.SecretError{Code: "rate_limited"}
			},
		}
		h := newBatchStoreHost(t, prov)
		var book Approvals

		targets := []wire.SecretStoreTarget{
			{Operation: "create", Vault: "Dev", Title: "One", Category: "API_CREDENTIAL", Fields: []wire.SecretStoreField{{Name: "credential", Type: "CONCEALED"}}},
			{Operation: "create", Vault: "Dev", Title: "Two", Category: "API_CREDENTIAL", Fields: []wire.SecretStoreField{{Name: "credential", Type: "CONCEALED"}}},
		}
		prepRaw, _ := json.Marshal(storeToolArgs{Phase: "prepare_batch", Targets: targets})
		prepRes := h.secrets(&book).Store(t.Context(), "mac", "writer", prepRaw, false)
		if prepRes.IsError {
			t.Fatalf("prepare_batch: %+v", prepRes)
		}
		var prep storeBatchPrepareResult
		_ = json.Unmarshal([]byte(prepRes.Content[0].Text), &prep)

		idx1 := 1
		p1Raw, _ := json.Marshal(storeToolArgs{
			Phase:       "prepare_batch_item",
			BatchID:     prep.BatchID,
			BatchDigest: prep.BatchDigest,
			Index:       &idx1,
			Target:      prep.Targets[1],
		})
		slot1Done := make(chan proto.ToolResult, 1)
		go func() {
			slot1Done <- h.secrets(&book).Store(t.Context(), "mac", "writer", p1Raw, false)
		}()
		<-slot1InPrepare

		// While slot 1 is mid-prepare, slot 0 hits global-stop rate_limited error.
		idx0 := 0
		p0Raw, _ := json.Marshal(storeToolArgs{
			Phase:       "prepare_batch_item",
			BatchID:     prep.BatchID,
			BatchDigest: prep.BatchDigest,
			Index:       &idx0,
			Target:      prep.Targets[0],
		})
		p0Res := h.secrets(&book).Store(t.Context(), "mac", "writer", p0Raw, false)
		if !p0Res.IsError || p0Res.ErrorKind != proto.ToolErrorRateLimited {
			t.Fatalf("slot 0 prepare = %+v, want rate_limited", p0Res)
		}

		// Now let slot 1 finish its provider call; it must NOT register a pending key.
		close(releaseSlot1)
		p1Res := <-slot1Done
		if !p1Res.IsError {
			t.Fatalf("in-flight slot 1 succeeded after global stop: %+v", p1Res)
		}
		if !strings.Contains(p1Res.Content[0].Text, "batch secret storage approval") {
			t.Fatalf("slot 1 error %q should identify batch lease stop", p1Res.Content[0].Text)
		}
		book.mu.Lock()
		remBatches := len(book.batches)
		remPending := len(book.pending)
		book.mu.Unlock()
		if remBatches != 0 || remPending != 0 {
			t.Fatalf("after concurrent global stop: batches=%d pending=%d, want 0/0", remBatches, remPending)
		}
	})
}

func TestBatchStoreCommitRequiresBatchBinding(t *testing.T) {
	prov := &batchStorageFake{}
	h := newBatchStoreHost(t, prov)
	var book Approvals

	targets := []wire.SecretStoreTarget{
		{Operation: "create", Vault: "Dev", Title: "Bound", Category: "API_CREDENTIAL", Fields: []wire.SecretStoreField{{Name: "credential", Type: "CONCEALED"}}},
	}
	prepRaw, _ := json.Marshal(storeToolArgs{Phase: "prepare_batch", Targets: targets})
	prepRes := h.secrets(&book).Store(t.Context(), "mac", "writer", prepRaw, false)
	if prepRes.IsError {
		t.Fatalf("prepare_batch: %+v", prepRes)
	}
	var prep storeBatchPrepareResult
	_ = json.Unmarshal([]byte(prepRes.Content[0].Text), &prep)

	idx0 := 0
	itemPrepRaw, _ := json.Marshal(storeToolArgs{
		Phase:       "prepare_batch_item",
		BatchID:     prep.BatchID,
		BatchDigest: prep.BatchDigest,
		Index:       &idx0,
		Target:      prep.Targets[0],
	})
	itemPrepRes := h.secrets(&book).Store(t.Context(), "mac", "writer", itemPrepRaw, false)
	if itemPrepRes.IsError {
		t.Fatalf("prepare_batch_item: %+v", itemPrepRes)
	}
	var key wire.SecretStoreResult
	_ = json.Unmarshal([]byte(itemPrepRes.Content[0].Text), &key)

	// Omitting batch_id and index when committing a batch-minted KeyID MUST be rejected.
	unboundCommitRaw, _ := json.Marshal(storeToolArgs{
		Phase:  "commit",
		Target: key.Target,
		KeyID:  key.KeyID,
		Sealed: "encrypted",
	})
	res := h.secrets(&book).Store(t.Context(), "mac", "writer", unboundCommitRaw, false)
	if !res.IsError {
		t.Fatalf("batch-issued key committed without batch_id/index: %+v", res)
	}
}

func TestSecretStoreRejectsCollidingActiveKeyIDWithoutClobberingOwner(t *testing.T) {
	prov := &batchStorageFake{
		prepareFn: func(in wire.SecretStoreParams) (wire.SecretStoreResult, error) {
			return wire.SecretStoreResult{
				Target: in.Target,
				KeyID:  "colliding-key-id",
				Key:    "recipient-key",
			}, nil
		},
	}
	h := newBatchStoreHost(t, prov)
	var book Approvals

	tWriter := wire.SecretStoreTarget{Operation: "create", Vault: "Dev", Title: "Writer Secret", Category: "API_CREDENTIAL", Fields: []wire.SecretStoreField{{Name: "credential", Type: "CONCEALED"}}}
	tOther := wire.SecretStoreTarget{Operation: "create", Vault: "Dev", Title: "Other Secret", Category: "API_CREDENTIAL", Fields: []wire.SecretStoreField{{Name: "credential", Type: "CONCEALED"}}}

	wPrepRaw, _ := json.Marshal(storeToolArgs{Phase: "prepare", Target: tWriter})
	wPrepRes := h.secrets(&book).Store(t.Context(), "mac", "writer", wPrepRaw, false)
	if wPrepRes.IsError {
		t.Fatalf("writer prepare failed: %+v", wPrepRes)
	}
	var wKey wire.SecretStoreResult
	_ = json.Unmarshal([]byte(wPrepRes.Content[0].Text), &wKey)

	// Another session gets the same KeyID from provider while writer's key is still active.
	oPrepRaw, _ := json.Marshal(storeToolArgs{Phase: "prepare", Target: tOther})
	oPrepRes := h.secrets(&book).Store(t.Context(), "mac", "other", oPrepRaw, false)
	if !oPrepRes.IsError {
		t.Fatalf("colliding KeyID prepare succeeded and clobbered owner: %+v", oPrepRes)
	}

	// Writer's original pending approval MUST remain intact and committable.
	wCommitRaw, _ := json.Marshal(storeToolArgs{Phase: "commit", Target: wKey.Target, KeyID: wKey.KeyID, Sealed: "enc"})
	wCommitRes := h.secrets(&book).Store(t.Context(), "mac", "writer", wCommitRaw, false)
	if wCommitRes.IsError {
		t.Fatalf("writer commit failed after rejected collision: %+v", wCommitRes)
	}
}

func TestBatchStoreExpiredPendingKeySweepReclaimsBatchLease(t *testing.T) {
	prov := &batchStorageFake{}
	h := newBatchStoreHost(t, prov)
	var book Approvals

	targets := []wire.SecretStoreTarget{
		{Operation: "create", Vault: "Dev", Title: "Orphaned", Category: "API_CREDENTIAL", Fields: []wire.SecretStoreField{{Name: "credential", Type: "CONCEALED"}}},
	}
	prepRaw, _ := json.Marshal(storeToolArgs{Phase: "prepare_batch", Targets: targets})
	prepRes := h.secrets(&book).Store(t.Context(), "mac", "writer", prepRaw, false)
	if prepRes.IsError {
		t.Fatalf("prepare_batch: %+v", prepRes)
	}
	var prep storeBatchPrepareResult
	_ = json.Unmarshal([]byte(prepRes.Content[0].Text), &prep)

	idx0 := 0
	itemPrepRaw, _ := json.Marshal(storeToolArgs{
		Phase:       "prepare_batch_item",
		BatchID:     prep.BatchID,
		BatchDigest: prep.BatchDigest,
		Index:       &idx0,
		Target:      prep.Targets[0],
	})
	itemPrepRes := h.secrets(&book).Store(t.Context(), "mac", "writer", itemPrepRaw, false)
	if itemPrepRes.IsError {
		t.Fatalf("prepare_batch_item: %+v", itemPrepRes)
	}
	var key wire.SecretStoreResult
	_ = json.Unmarshal([]byte(itemPrepRes.Content[0].Text), &key)

	// Expire only the prepared pending key (simulating 2m key expiry before 5m batch lease expiry).
	book.mu.Lock()
	p := book.pending[key.KeyID]
	p.until = time.Now().Add(-time.Second)
	book.pending[key.KeyID] = p
	book.mu.Unlock()

	// Trigger pending sweep via an unrelated single-item prepare.
	unrelated := wire.SecretStoreTarget{Operation: "create", Vault: "Dev", Title: "Fresh", Category: "API_CREDENTIAL", Fields: []wire.SecretStoreField{{Name: "credential", Type: "CONCEALED"}}}
	unrelatedRaw, _ := json.Marshal(storeToolArgs{Phase: "prepare", Target: unrelated})
	if res := h.secrets(&book).Store(t.Context(), "mac", "writer", unrelatedRaw, false); res.IsError {
		t.Fatalf("unrelated prepare: %+v", res)
	}

	// Dead batch lease (whose only slot's key expired) MUST be reclaimed instead of leaking until b.until.
	book.mu.Lock()
	_, stillLeaked := book.batches[prep.BatchID]
	book.mu.Unlock()
	if stillLeaked {
		t.Fatalf("batch lease %s leaked after its only prepared pending key expired and was swept", prep.BatchID)
	}
}

func TestRapidApprovalsBatchRevocationAndKeyLeaseInvariants(t *testing.T) {
	if testing.Short() {
		t.Skip("property test skipped in -short mode")
	}
	rapid.Check(t, func(rt *rapid.T) {
		nSlots := rapid.IntRange(1, 5).Draw(rt, "nSlots")
		failIdx := rapid.IntRange(0, nSlots-1).Draw(rt, "failIdx")
		globalStop := rapid.Bool().Draw(rt, "globalStop")
		prePrepareAll := rapid.Bool().Draw(rt, "prePrepareAll")

		var mu sync.Mutex
		committed := map[int]bool{}
		prov := &batchStorageFake{
			commitFn: func(in wire.SecretStoreParams) (wire.SecretStoreResult, error) {
				idxStr := strings.TrimPrefix(in.Target.Title, "Item-")
				idx, _ := strconv.Atoi(idxStr)
				if idx == failIdx {
					if globalStop {
						return wire.SecretStoreResult{}, &extmgr.SecretError{Code: "locked"}
					}
					return wire.SecretStoreResult{}, &extmgr.SecretError{Code: "refused"}
				}
				mu.Lock()
				committed[idx] = true
				mu.Unlock()
				return wire.SecretStoreResult{
					Target:     in.Target,
					References: map[string]string{"credential": "op://vlt-dev/" + in.Target.Title + "/credential"},
				}, nil
			},
		}
		h := newBatchStoreHost(t, prov)
		var book Approvals

		targets := make([]wire.SecretStoreTarget, nSlots)
		for i := range nSlots {
			targets[i] = wire.SecretStoreTarget{
				Operation: "create",
				Vault:     "Dev",
				Title:     "Item-" + strconv.Itoa(i),
				Category:  "API_CREDENTIAL",
				Fields:    []wire.SecretStoreField{{Name: "credential", Type: "CONCEALED"}},
			}
		}
		prepRaw, _ := json.Marshal(storeToolArgs{Phase: "prepare_batch", Targets: targets})
		prepRes := h.secrets(&book).Store(context.Background(), "mac", "writer", prepRaw, false)
		if prepRes.IsError {
			rt.Fatalf("prepare_batch: %+v", prepRes)
		}
		var prep storeBatchPrepareResult
		_ = json.Unmarshal([]byte(prepRes.Content[0].Text), &prep)

		keys := make([]wire.SecretStoreResult, nSlots)
		prepareSlot := func(i int) proto.ToolResult {
			idx := i
			raw, _ := json.Marshal(storeToolArgs{
				Phase:       "prepare_batch_item",
				BatchID:     prep.BatchID,
				BatchDigest: prep.BatchDigest,
				Index:       &idx,
				Target:      prep.Targets[i],
			})
			res := h.secrets(&book).Store(context.Background(), "mac", "writer", raw, false)
			if !res.IsError {
				_ = json.Unmarshal([]byte(res.Content[0].Text), &keys[i])
			}
			return res
		}

		if prePrepareAll {
			for i := range nSlots {
				if res := prepareSlot(i); res.IsError {
					rt.Fatalf("pre-prepare slot %d failed: %+v", i, res)
				}
			}
		} else {
			if res := prepareSlot(failIdx); res.IsError {
				rt.Fatalf("prepare failIdx=%d failed: %+v", failIdx, res)
			}
		}

		// Commit failIdx -> triggers either global stop or single-item failure.
		fi := failIdx
		failCommitRaw, _ := json.Marshal(storeToolArgs{
			Phase:   "commit",
			Target:  keys[failIdx].Target,
			KeyID:   keys[failIdx].KeyID,
			Sealed:  "enc",
			BatchID: prep.BatchID,
			Index:   &fi,
		})
		if res := h.secrets(&book).Store(context.Background(), "mac", "writer", failCommitRaw, false); !res.IsError {
			rt.Fatalf("failIdx=%d unexpectedly committed", failIdx)
		}

		if globalStop {
			// Every other slot must be unusable (both already-prepared commits and un-prepared prepares).
			book.mu.Lock()
			remBatches := len(book.batches)
			remPending := len(book.pending)
			book.mu.Unlock()
			if remBatches != 0 || remPending != 0 {
				rt.Fatalf("globalStop left batches=%d pending=%d", remBatches, remPending)
			}
			for i := range nSlots {
				if i == failIdx {
					continue
				}
				if prePrepareAll {
					idx := i
					cRaw, _ := json.Marshal(storeToolArgs{
						Phase:   "commit",
						Target:  keys[i].Target,
						KeyID:   keys[i].KeyID,
						Sealed:  "enc",
						BatchID: prep.BatchID,
						Index:   &idx,
					})
					if res := h.secrets(&book).Store(context.Background(), "mac", "writer", cRaw, false); !res.IsError {
						rt.Fatalf("slot %d committed after globalStop", i)
					}
				} else {
					if res := prepareSlot(i); !res.IsError {
						rt.Fatalf("slot %d prepared after globalStop", i)
					}
				}
			}
			mu.Lock()
			gotCommitted := len(committed)
			mu.Unlock()
			if gotCommitted != 0 {
				rt.Fatalf("committed=%d after globalStop, want 0", gotCommitted)
			}
		} else {
			// Single-item failure leaves all other slots operable and reclaims batch once all finish.
			for i := range nSlots {
				if i == failIdx {
					continue
				}
				if !prePrepareAll {
					if res := prepareSlot(i); res.IsError {
						rt.Fatalf("slot %d prepare failed after single-item error: %+v", i, res)
					}
				}
				idx := i
				cRaw, _ := json.Marshal(storeToolArgs{
					Phase:   "commit",
					Target:  keys[i].Target,
					KeyID:   keys[i].KeyID,
					Sealed:  "enc",
					BatchID: prep.BatchID,
					Index:   &idx,
				})
				if res := h.secrets(&book).Store(context.Background(), "mac", "writer", cRaw, false); res.IsError {
					rt.Fatalf("slot %d commit failed after single-item error: %+v", i, res)
				}
			}
			book.mu.Lock()
			remBatches := len(book.batches)
			remPending := len(book.pending)
			book.mu.Unlock()
			if remBatches != 0 || remPending != 0 {
				rt.Fatalf("after completing remaining slots: batches=%d pending=%d, want 0/0", remBatches, remPending)
			}
		}
	})
}
