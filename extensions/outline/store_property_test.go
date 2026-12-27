package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// TestWriteStoreStateMachineProperty runs a bounded seeded model-based property
// test over the two-phase + per-request_id singleflight writeStore concurrency
// protocol, asserting at-most-once execution, replay fidelity, parameter-mismatch
// rejection, panic/cancel waiter safety, disk-memory rollback consistency,
// capacity bounds, and anti-vacuity coverage across all transition branches.
func TestWriteStoreStateMachineProperty(t *testing.T) {
	type modelEntry struct {
		key    string
		status string // "pending" or "done"
		text   string
	}
	type coverage struct {
		succeeded           int
		replayed            int
		inflightCoalesced   int
		inflightCancelled   int
		inflightMismatch    int
		durableMismatch     int
		remoteFailures      int
		pendingRefusals     int
		phase1DiskFailures  int
		phase2DiskRollbacks int
		leaderPanics        int
		preCancelledSkipped int
		restarts            int
		independentWaves    int
		capacityRejected    int
	}
	var cov coverage

	seeds := []uint64{0x0011223344556677, 0x13579bdf2468ace0, 0xfeedfacecafebeef}
	for _, seed := range seeds {
		rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatalf("seed %#x openWriteStore: %v", seed, err)
		}

		model := map[string]modelEntry{}
		execCount := map[string]*atomic.Int32{}
		const idPool = 14
		ids := make([]string, idPool)
		for i := range idPool {
			ids[i] = fmt.Sprintf("req-%02d", i)
			execCount[ids[i]] = &atomic.Int32{}
		}

		assertMemoryMatchesDisk := func(step int) {
			t.Helper()
			reloaded, err := openWriteStore(dir)
			if err != nil {
				t.Fatalf("seed %#x step %d reload failed: %v", seed, step, err)
			}
			store.mu.Lock()
			memCount := len(store.entries)
			inflightCount := len(store.inflight)
			memCopy := make(map[string]writeReceipt, memCount)
			for k, v := range store.entries {
				memCopy[k] = v
			}
			store.mu.Unlock()
			if inflightCount != 0 {
				t.Fatalf("seed %#x step %d leaked %d inflight entries", seed, step, inflightCount)
			}
			if memCount != len(model) || len(reloaded.entries) != len(model) {
				t.Fatalf("seed %#x step %d entry counts mismatch: mem=%d disk=%d model=%d", seed, step, memCount, len(reloaded.entries), len(model))
			}
			for id, want := range model {
				gotMem, okMem := memCopy[id]
				gotDisk, okDisk := reloaded.entries[id]
				if !okMem || !okDisk {
					t.Fatalf("seed %#x step %d missing id %s (mem=%v disk=%v)", seed, step, id, okMem, okDisk)
				}
				if gotMem.Key != want.key || gotMem.Status != want.status || gotMem.Text != want.text {
					t.Fatalf("seed %#x step %d mem[%s]=%+v want %+v", seed, step, id, gotMem, want)
				}
				if gotDisk.Key != want.key || gotDisk.Status != want.status || gotDisk.Text != want.text {
					t.Fatalf("seed %#x step %d disk[%s]=%+v want %+v", seed, step, id, gotDisk, want)
				}
			}
			for id, counter := range execCount {
				if n := counter.Load(); n > 1 {
					t.Fatalf("seed %#x step %d id %s executed %d times (must be <= 1)", seed, step, id, n)
				}
			}
		}

		const steps = 60
		for step := range steps {
			op := rng.IntN(10)
			id := ids[rng.IntN(len(ids))]
			altKey := fmt.Sprintf("sha256:alt-%d-%d", seed, step)

			switch op {
			case 0, 1:
				// Normal write or replay with matching/mismatched key.
				existing, has := model[id]
				key := fmt.Sprintf("sha256:key-%s", id)
				if has && rng.IntN(3) == 0 {
					key = altKey
				}
				wantText := fmt.Sprintf("Created %s", id)
				got, err := store.commit(t.Context(), id, key, "", func() (string, error) {
					execCount[id].Add(1)
					return wantText, nil
				})
				if has {
					if key != existing.key {
						if err == nil {
							t.Fatalf("seed %#x step %d durable key mismatch accepted for %s", seed, step, id)
						}
						cov.durableMismatch++
					} else if existing.status == "done" {
						if err != nil || got != existing.text {
							t.Fatalf("seed %#x step %d replay %s got (%q,%v), want (%q,nil)", seed, step, id, got, err, existing.text)
						}
						cov.replayed++
					} else {
						if err == nil {
							t.Fatalf("seed %#x step %d pending %s was retried", seed, step, id)
						}
						cov.pendingRefusals++
					}
				} else {
					if err != nil || got != wantText {
						t.Fatalf("seed %#x step %d fresh commit %s failed: (%q,%v)", seed, step, id, got, err)
					}
					model[id] = modelEntry{key: key, status: "done", text: wantText}
					cov.succeeded++
				}

			case 2:
				// Remote failure leaves durable pending (unknown outcome).
				if _, has := model[id]; has {
					continue
				}
				key := fmt.Sprintf("sha256:key-%s", id)
				_, err := store.commit(t.Context(), id, key, "", func() (string, error) {
					execCount[id].Add(1)
					return "", errUnavailable
				})
				if !errors.Is(err, errUnavailable) {
					t.Fatalf("seed %#x step %d remote failure err = %v, want errUnavailable", seed, step, err)
				}
				model[id] = modelEntry{key: key, status: "pending"}
				cov.remoteFailures++

			case 3:
				// Pre-cancelled context on fresh ID must not reserve pending or execute fn.
				if _, has := model[id]; has {
					continue
				}
				cctx, cancel := context.WithCancel(t.Context())
				cancel()
				_, err := store.commit(cctx, id, fmt.Sprintf("sha256:key-%s", id), "", func() (string, error) {
					execCount[id].Add(1)
					return "should-not-run", nil
				})
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("seed %#x step %d pre-cancelled commit err = %v, want context.Canceled", seed, step, err)
				}
				cov.preCancelledSkipped++

			case 4:
				// Concurrent wave on a fresh ID: coalesced waiter + cancelled waiter + mismatched waiter + optional independent ID.
				if _, has := model[id]; has {
					continue
				}
				key := fmt.Sprintf("sha256:key-%s", id)
				wantText := fmt.Sprintf("Coalesced %s", id)
				entered := make(chan struct{})
				release := make(chan struct{})
				failRemote := rng.IntN(3) == 0

				type res struct {
					text string
					err  error
				}
				leaderCh := make(chan res, 1)
				go func() {
					txt, err := store.commit(t.Context(), id, key, "", func() (string, error) {
						execCount[id].Add(1)
						close(entered)
						<-release
						if failRemote {
							return "", errRateLimited
						}
						return wantText, nil
					})
					leaderCh <- res{text: txt, err: err}
				}()
				<-entered

				// Independent fresh ID must complete while leader is blocked in fn.
				for _, otherID := range ids {
					if otherID == id {
						continue
					}
					if _, used := model[otherID]; !used {
						otherKey := fmt.Sprintf("sha256:key-%s", otherID)
						otherText := fmt.Sprintf("Independent %s", otherID)
						got, err := store.commit(t.Context(), otherID, otherKey, "", func() (string, error) {
							execCount[otherID].Add(1)
							return otherText, nil
						})
						if err != nil || got != otherText {
							close(release)
							t.Fatalf("seed %#x step %d independent %s failed while %s in flight: (%q,%v)", seed, step, otherID, id, got, err)
						}
						model[otherID] = modelEntry{key: otherKey, status: "done", text: otherText}
						cov.independentWaves++
						break
					}
				}

				// Mismatched in-flight key must fail immediately without waiting.
				if _, err := store.commit(t.Context(), id, altKey, "", func() (string, error) {
					execCount[id].Add(1)
					return "bad", nil
				}); err == nil {
					close(release)
					t.Fatalf("seed %#x step %d in-flight key mismatch accepted", seed, step)
				}
				cov.inflightMismatch++

				waitAttached := make(chan string, 4)
				store.mu.Lock()
				store.onWait = func(waitID string) { waitAttached <- waitID }
				store.mu.Unlock()

				// Cancelled waiter must unblock promptly without cancelling leader.
				wCtx, wCancel := context.WithCancel(t.Context())
				wDone := make(chan error, 1)
				go func() {
					_, err := store.commit(wCtx, id, key, "", func() (string, error) {
						execCount[id].Add(1)
						return "dup-cancel", nil
					})
					wDone <- err
				}()
				<-waitAttached
				wCancel()
				if err := <-wDone; !errors.Is(err, context.Canceled) {
					close(release)
					t.Fatalf("seed %#x step %d cancelled waiter err = %v, want context.Canceled", seed, step, err)
				}
				cov.inflightCancelled++

				// Live coalesced waiter must receive leader's exact outcome.
				coalescedCh := make(chan res, 1)
				go func() {
					txt, err := store.commit(t.Context(), id, key, "", func() (string, error) {
						execCount[id].Add(1)
						return "dup-live", nil
					})
					coalescedCh <- res{text: txt, err: err}
				}()
				<-waitAttached
				store.mu.Lock()
				store.onWait = nil
				store.mu.Unlock()

				close(release)
				lRes := <-leaderCh
				cRes := <-coalescedCh
				if failRemote {
					if !errors.Is(lRes.err, errRateLimited) || !errors.Is(cRes.err, errRateLimited) {
						t.Fatalf("seed %#x step %d coalesced fail mismatch: leader=%v waiter=%v", seed, step, lRes.err, cRes.err)
					}
					model[id] = modelEntry{key: key, status: "pending"}
					cov.remoteFailures++
				} else {
					if lRes.err != nil || cRes.err != nil || lRes.text != wantText || cRes.text != wantText {
						t.Fatalf("seed %#x step %d coalesced ok mismatch: leader=%+v waiter=%+v", seed, step, lRes, cRes)
					}
					model[id] = modelEntry{key: key, status: "done", text: wantText}
					cov.succeeded++
				}
				cov.inflightCoalesced++

			case 5:
				// Leader panic must unblock concurrent waiter and leave durable pending receipt.
				if _, has := model[id]; has {
					continue
				}
				key := fmt.Sprintf("sha256:key-%s", id)
				entered := make(chan struct{})
				release := make(chan struct{})
				panicked := make(chan any, 1)
				go func() {
					defer func() { panicked <- recover() }()
					_, _ = store.commit(t.Context(), id, key, "", func() (string, error) {
						execCount[id].Add(1)
						close(entered)
						<-release
						panic("synthetic leader panic")
					})
				}()
				<-entered

				waitAttached := make(chan string, 2)
				store.mu.Lock()
				store.onWait = func(waitID string) { waitAttached <- waitID }
				store.mu.Unlock()

				waiterErr := make(chan error, 1)
				go func() {
					_, err := store.commit(t.Context(), id, key, "", func() (string, error) {
						execCount[id].Add(1)
						return "never", nil
					})
					waiterErr <- err
				}()
				<-waitAttached
				store.mu.Lock()
				store.onWait = nil
				store.mu.Unlock()
				close(release)
				if rec := <-panicked; rec == nil {
					t.Fatalf("seed %#x step %d expected leader panic to propagate", seed, step)
				}
				if err := <-waiterErr; err == nil {
					t.Fatalf("seed %#x step %d waiter after leader panic got nil error", seed, step)
				}
				model[id] = modelEntry{key: key, status: "pending"}
				cov.leaderPanics++

			case 6:
				// Phase-1 persistence failure must roll back memory completely.
				if _, has := model[id]; has {
					continue
				}
				backup, hadFile := readOptionalFile(t, store.path)
				_ = os.Remove(store.path)
				if err := os.Mkdir(store.path, 0o700); err != nil {
					t.Fatal(err)
				}
				_, err := store.commit(t.Context(), id, fmt.Sprintf("sha256:key-%s", id), "", func() (string, error) {
					execCount[id].Add(1)
					return "never", nil
				})
				_ = os.Remove(store.path)
				if hadFile {
					if werr := os.WriteFile(store.path, backup, 0o600); werr != nil {
						t.Fatal(werr)
					}
				}
				if err == nil {
					t.Fatalf("seed %#x step %d phase-1 persist failure unexpectedly succeeded", seed, step)
				}
				cov.phase1DiskFailures++

			case 7:
				// Phase-2 persistence failure must roll back memory to durable pending.
				if _, has := model[id]; has {
					continue
				}
				key := fmt.Sprintf("sha256:key-%s", id)
				var phase1Snap []byte
				_, err := store.commit(t.Context(), id, key, "", func() (string, error) {
					execCount[id].Add(1)
					var rerr error
					phase1Snap, rerr = os.ReadFile(store.path)
					if rerr != nil {
						t.Errorf("read phase-1 snapshot: %v", rerr)
					}
					_ = os.Remove(store.path)
					_ = os.Mkdir(store.path, 0o700)
					return "done-not-persisted", nil
				})
				_ = os.Remove(store.path)
				if werr := os.WriteFile(store.path, phase1Snap, 0o600); werr != nil {
					t.Fatal(werr)
				}
				if err == nil {
					t.Fatalf("seed %#x step %d phase-2 persist failure unexpectedly succeeded", seed, step)
				}
				model[id] = modelEntry{key: key, status: "pending"}
				cov.phase2DiskRollbacks++

			case 8, 9:
				// Simulated process restart from write-receipts.json.
				reloaded, err := openWriteStore(dir)
				if err != nil {
					t.Fatalf("seed %#x step %d restart openWriteStore: %v", seed, step, err)
				}
				store = reloaded
				cov.restarts++
			}
			assertMemoryMatchesDisk(step)
		}
	}

	// Capacity bound check: 256 entries succeed, existing replay succeeds at full capacity, 257th fails closed.
	capStore, err := openWriteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for i := range maxReceiptEntries {
		id := fmt.Sprintf("cap-%03d", i)
		key := fmt.Sprintf("sha256:cap-%03d", i)
		if _, err := capStore.commit(t.Context(), id, key, "", func() (string, error) { return "ok-" + id, nil }); err != nil {
			t.Fatalf("capacity entry %d failed: %v", i, err)
		}
	}
	if got, err := capStore.commit(t.Context(), "cap-000", "sha256:cap-000", "", func() (string, error) {
		t.Fatal("replay at full capacity executed fn")
		return "", nil
	}); err != nil || got != "ok-cap-000" {
		t.Fatalf("replay at full capacity got (%q,%v)", got, err)
	}
	if _, err := capStore.commit(t.Context(), "cap-overflow", "sha256:overflow", "", func() (string, error) {
		t.Fatal("overflow entry executed fn")
		return "", nil
	}); err == nil {
		t.Fatal("257th receipt was accepted")
	}
	cov.capacityRejected++

	// Anti-vacuity gate: every modeled branch must have executed.
	for name, count := range map[string]int{
		"succeeded":           cov.succeeded,
		"replayed":            cov.replayed,
		"inflightCoalesced":   cov.inflightCoalesced,
		"inflightCancelled":   cov.inflightCancelled,
		"inflightMismatch":    cov.inflightMismatch,
		"durableMismatch":     cov.durableMismatch,
		"remoteFailures":      cov.remoteFailures,
		"pendingRefusals":     cov.pendingRefusals,
		"phase1DiskFailures":  cov.phase1DiskFailures,
		"phase2DiskRollbacks": cov.phase2DiskRollbacks,
		"leaderPanics":        cov.leaderPanics,
		"preCancelledSkipped": cov.preCancelledSkipped,
		"restarts":            cov.restarts,
		"independentWaves":    cov.independentWaves,
		"capacityRejected":    cov.capacityRejected,
	} {
		if count == 0 {
			t.Fatalf("anti-vacuity failure: branch %q was never exercised", name)
		}
	}
}

func readOptionalFile(t *testing.T, path string) ([]byte, bool) {
	t.Helper()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return data, true
}

// TestDeclarativeViewsSeededBoundsProperty verifies that randomized adversarial
// inputs across all supported locales, view modes, and UI versions always produce
// wire.CheckView-valid views with State <= wire.StateMost.
func TestDeclarativeViewsSeededBoundsProperty(t *testing.T) {
	rng := rand.New(rand.NewPCG(0x5eed123456789abc, 0x0fedcba987654321))
	alphabet := []rune{'a', '字', '<', '>', '&', '"', '\n', '\t', '\u202e', '\u2028', '\u2029', ' '}
	randText := func(n int) string {
		var b strings.Builder
		for range n {
			b.WriteRune(alphabet[rng.IntN(len(alphabet))])
		}
		return b.String()
	}

	locales := []string{"en", "ja", "zh-Hans", "fr-FR"}
	checkedCreate, checkedReview, checkedDetail := 0, 0, 0
	for i := range 60 {
		loc := locales[i%len(locales)]
		req := &ext.UIRequest{UIParams: wire.UIParams{Locale: loc, UIVersion: 6}}
		title := randText(rng.IntN(220))
		body := randText(rng.IntN(6000))
		st := pageState{
			Mode:         "review-create",
			CollectionID: "personal",
			Title:        title,
			Text:         body,
			DraftID:      fmt.Sprintf("draft-%d", i),
		}
		rv := createView(req, st)
		if err := wire.CheckView(rv); err != nil {
			t.Fatalf("case %d review-create CheckView failed: %v", i, err)
		}
		checkedReview++

		st.Mode = "create"
		cv := createView(req, st)
		if err := wire.CheckView(cv); err != nil {
			t.Fatalf("case %d create CheckView failed: %v", i, err)
		}
		checkedCreate++

		dv := detailView(req, pageState{Mode: "detail", DocumentID: fmt.Sprintf("doc-%d", i)}, document{
			ID:        fmt.Sprintf("doc-%d", i),
			Title:     title,
			Text:      body,
			UpdatedAt: randText(rng.IntN(80)),
		})
		if err := wire.CheckView(dv); err != nil {
			t.Fatalf("case %d detailView CheckView failed: %v", i, err)
		}
		checkedDetail++
	}
	if checkedCreate < 60 || checkedReview < 60 || checkedDetail < 60 {
		t.Fatalf("anti-vacuity failure: checkedCreate=%d checkedReview=%d checkedDetail=%d", checkedCreate, checkedReview, checkedDetail)
	}
}

// TestStoreAdditionalHardeningBoundaries covers remaining store, connector, and
// readState edge cases deterministically without sleeps.
func TestStoreAdditionalHardeningBoundaries(t *testing.T) {
	t.Run("openWriteStore rejects oversized, excess entries, duplicate keys, blank id, and empty key", func(t *testing.T) {
		badPayloads := map[string][]byte{
			"oversized":      append([]byte(`{"a":{"key":"k","status":"done","text":"`), append(make([]byte, maxReceiptFileBytes+16), []byte(`"}}`)...)...),
			"duplicate_id":   []byte(`{"dup":{"key":"k1","status":"done"},"dup":{"key":"k2","status":"done"}}`),
			"case_dup_field": []byte(`{"id1":{"key":"k1","KEY":"k2","status":"done"}}`),
			"blank_id":       []byte(`{"   ":{"key":"k1","status":"done"}}`),
			"control_id":     []byte(`{"id\n1":{"key":"k1","status":"done"}}`),
			"empty_key":      []byte(`{"id1":{"key":"","status":"done"}}`),
			"null_entry":     []byte(`{"id1":null}`),
			"non_object":     []byte(`[]`),
		}
		for name, payload := range badPayloads {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "write-receipts.json"), payload, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := openWriteStore(dir); err == nil {
				t.Fatalf("openWriteStore accepted %s payload", name)
			}
		}

		// >256 entries rejected.
		dir := t.TempDir()
		tooMany := make(map[string]writeReceipt, maxReceiptEntries+1)
		for i := range maxReceiptEntries + 1 {
			tooMany[fmt.Sprintf("id-%d", i)] = writeReceipt{Key: "sha256:k", Status: "done"}
		}
		raw, _ := json.Marshal(tooMany)
		if err := os.WriteFile(filepath.Join(dir, "write-receipts.json"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := openWriteStore(dir); err == nil {
			t.Fatal("openWriteStore accepted >256 receipts")
		}

		// Distinct request IDs differing only in case remain valid in write-receipts.json.
		dirCase := t.TempDir()
		caseRaw := []byte(`{"Req-A":{"key":"sha256:a","status":"done","text":"A"},"req-a":{"key":"sha256:b","status":"done","text":"B"}}`)
		if err := os.WriteFile(filepath.Join(dirCase, "write-receipts.json"), caseRaw, 0o600); err != nil {
			t.Fatal(err)
		}
		if s, err := openWriteStore(dirCase); err != nil || len(s.entries) != 2 {
			t.Fatalf("openWriteStore rejected valid case-distinct request_ids: %v", err)
		}
	})

	t.Run("connector accepts additive rolling-upgrade fields and rejects malformed envelopes", func(t *testing.T) {
		f := newFakeOutline(t)
		a := f.app()
		if _, err := a.connector(t.Context(), "tools.call", []byte(`{"contribution":"outline","name":"outline_collections","args":{},"track":"main","categories":["general"],"conversation_id":"conversation-sample","origin_device_id":"device-sample"}`)); err != nil {
			t.Fatalf("connector rejected additive fields: %v", err)
		}
		for _, bad := range []string{`null`, `[]`, `{"name":"outline_collections"}{}`, `{"Contribution":"outline","name":"outline_collections"}`} {
			if _, err := a.connector(t.Context(), "tools.call", []byte(bad)); err == nil {
				t.Fatalf("connector accepted malformed envelope %s", bad)
			}
		}
	})

	t.Run("readState rejects duplicate keys, unknown fields, null, and invalid IDs", func(t *testing.T) {
		for _, bad := range []string{
			`null`,
			`{"m":"create","m":"review-create"}`,
			`{"m":"create","M":"review-create"}`,
			`{"m":"create","unknown":1}`,
			`{"d":"   "}`,
			`{"d":"bad\nid"}`,
			`{"c":"../evil"}`,
			`{"i":"../evil"}`,
		} {
			if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: bad}}); err == nil {
				t.Fatalf("readState accepted %s", bad)
			}
		}
	})

	t.Run("stale client error after re-init does not overwrite new client status", func(t *testing.T) {
		a := newApp()
		oldClient := newClient("https://old.example.com", testToken)
		newClient := newClient("https://new.example.com", testToken)
		a.mu.Lock()
		a.client = newClient
		a.mu.Unlock()
		a.record(oldClient, errToken)
		if got := a.status()["state"]; got != "ok" {
			t.Fatalf("stale client error poisoned status to %v", got)
		}
	})

	t.Run("concurrent race check across status, page, tools, and writes", func(t *testing.T) {
		f := newFakeOutline(t)
		a := f.app()
		var wg sync.WaitGroup
		for i := range 6 {
			wg.Add(4)
			go func() {
				defer wg.Done()
				_ = a.status()
			}()
			go func() {
				defer wg.Done()
				_, _ = a.callTool(t.Context(), "outline_search", []byte(`{"query":"context"}`))
			}()
			go func() {
				defer wg.Done()
				_, _ = a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}})
			}()
			go func(idx int) {
				defer wg.Done()
				_, _ = a.doAction(t.Context(), fmt.Sprintf("race-%d", idx), "outline_create_document", []byte(`{"collection_id":"personal","title":"Race","text":"Body"}`))
			}(i)
		}
		wg.Wait()
	})
}
