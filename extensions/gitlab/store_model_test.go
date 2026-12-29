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
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type modelReceipt struct {
	key       string
	legacyKey string
	status    string
	text      string
}

func (m modelReceipt) matches(key, legacyKey string) bool {
	if m.key == key {
		return true
	}
	return legacyKey != "" && m.key == legacyKey
}

type storeModelCounters struct {
	freshDone              int
	replayedDone           int
	replayedPending        int
	paramMismatch          int
	singleflightHit        int
	singleflightErrReuse   int
	singleflightCanceled   int
	singleflightMismatch   int
	phase1DiskFail         int
	phase2DiskFailRollback int
	fnFailPending          int
	fnPanicRecovered       int
	independentOverlap     int
	legacyReplay           int
	capacityRejected       int
	restarts               int
}

func assertStoreMatchesModel(t *testing.T, s *writeStore, model map[string]modelReceipt, contextLabel string) {
	t.Helper()
	s.mu.Lock()
	if len(s.inflight) != 0 {
		s.mu.Unlock()
		t.Fatalf("%s: leaked %d inflight entries", contextLabel, len(s.inflight))
	}
	if len(s.entries) > maxReceiptEntries {
		s.mu.Unlock()
		t.Fatalf("%s: entry count %d exceeds cap %d", contextLabel, len(s.entries), maxReceiptEntries)
	}
	mem := make(map[string]writeReceipt, len(s.entries))
	for k, v := range s.entries {
		mem[k] = v
	}
	path := s.path
	s.mu.Unlock()

	if len(mem) != len(model) {
		t.Fatalf("%s: memory entries=%d, model=%d", contextLabel, len(mem), len(model))
	}
	for id, want := range model {
		got, ok := mem[id]
		if !ok {
			t.Fatalf("%s: memory missing id %q", contextLabel, id)
		}
		if got.Status != want.status || got.Key != want.key || got.Text != want.text {
			t.Fatalf("%s: memory[%q] = %+v, want status=%q key=%q text=%q", contextLabel, id, got, want.status, want.key, want.text)
		}
	}

	if path == "" {
		return
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		if len(model) != 0 {
			t.Fatalf("%s: disk file missing with %d model entries", contextLabel, len(model))
		}
		return
	}
	if err != nil {
		t.Fatalf("%s: stat disk store: %v", contextLabel, err)
	}
	if !info.Mode().IsRegular() || info.Size() > maxReceiptFileBytes {
		t.Fatalf("%s: invalid disk file mode=%v size=%d", contextLabel, info.Mode(), info.Size())
	}
	reloaded, err := openWriteStore(filepath.Dir(path))
	if err != nil {
		t.Fatalf("%s: disk store failed reload: %v", contextLabel, err)
	}
	if len(reloaded.entries) != len(model) {
		t.Fatalf("%s: disk entries=%d, model=%d", contextLabel, len(reloaded.entries), len(model))
	}
	for id, want := range model {
		got, ok := reloaded.entries[id]
		if !ok {
			t.Fatalf("%s: disk missing id %q", contextLabel, id)
		}
		if got.Status != want.status || got.Key != want.key || got.Text != want.text {
			t.Fatalf("%s: disk[%q] = %+v, want status=%q key=%q text=%q", contextLabel, id, got, want.status, want.key, want.text)
		}
	}
}

func TestWriteStoreProtocolProperty(t *testing.T) {
	var counters storeModelCounters

	// Seeded randomized protocol runs verifying at-most-once execution, singleflight reuse,
	// non-blocking distinct request IDs, disk-failure rollback, panic safety, and restart parity.
	for seed := uint64(1); seed <= 16; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*97+13))
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}

		var failNextPersist atomic.Int32
		installHook := func(s *writeStore) {
			s.persist = func(path string, data []byte) error {
				if failNextPersist.Load() > 0 && failNextPersist.Add(-1) >= 0 {
					return errors.New("injected disk persist failure")
				}
				return os.WriteFile(path, data, 0o600)
			}
		}
		installHook(store)

		model := map[string]modelReceipt{}
		execCounts := map[string]*atomic.Int32{}
		getExec := func(id string) *atomic.Int32 {
			if c, ok := execCounts[id]; ok {
				return c
			}
			c := &atomic.Int32{}
			execCounts[id] = c
			return c
		}

		// Seed one legacy v0.1.8 plaintext receipt on disk before starting randomized operations.
		legacyID := fmt.Sprintf("legacy-%d", seed)
		legacyRawKey := fmt.Sprintf(`{"action":"gitlab_approve","project":"17","iid":%d}`, seed)
		legacyText := fmt.Sprintf("Approved MR !%d", seed)
		initial := map[string]writeReceipt{
			legacyID: {Key: legacyRawKey, Status: "done", StartedAt: time.Now().UTC(), Text: legacyText},
		}
		rawInit, err := json.Marshal(initial)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(store.path, rawInit, 0o600); err != nil {
			t.Fatal(err)
		}
		store, err = openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		installHook(store)
		model[legacyID] = modelReceipt{key: legacyRawKey, legacyKey: legacyRawKey, status: "done", text: legacyText}
		var idSeq int

		nextFreshID := func(prefix string) string {
			idSeq++
			return fmt.Sprintf("%s-s%d-%d", prefix, seed, idSeq)
		}

		existingIDs := func() []string {
			out := make([]string, 0, len(model))
			for id := range model {
				out = append(out, id)
			}
			return out
		}

		for step := range 45 {
			op := rng.IntN(10)
			switch op {
			case 0:
				// Fresh commit succeeding cleanly.
				id := nextFreshID("ok")
				rawKey := fmt.Sprintf("approve:%d:%d", seed, step)
				digest := hashReceiptKey(rawKey)
				wantText := fmt.Sprintf("Approved MR !%d", step+1)
				exec := getExec(id)
				text, replayed, err := store.commitWithKeys(t.Context(), id, digest, rawKey, nil, func() (string, error) {
					exec.Add(1)
					return wantText, nil
				})
				if err != nil || replayed || text != wantText {
					t.Fatalf("seed=%d step=%d fresh commit failed: text=%q replayed=%v err=%v", seed, step, text, replayed, err)
				}
				if exec.Load() != 1 {
					t.Fatalf("seed=%d step=%d exec count=%d want 1", seed, step, exec.Load())
				}
				model[id] = modelReceipt{key: digest, legacyKey: rawKey, status: "done", text: wantText}
				counters.freshDone++

			case 1:
				// Replay existing receipt (matching key, legacy key, or mismatched key).
				ids := existingIDs()
				id := ids[rng.IntN(len(ids))]
				entry := model[id]
				exec := getExec(id)
				beforeExec := exec.Load()
				if rng.IntN(3) == 0 {
					// Parameter mismatch.
					_, _, err := store.commitWithKeys(t.Context(), id, hashReceiptKey("wrong-"+id), "wrong-"+id, nil, func() (string, error) {
						exec.Add(1)
						return "never", nil
					})
					if err == nil || !strings.Contains(err.Error(), "different") {
						t.Fatalf("seed=%d step=%d expected mismatch error for %q, got %v", seed, step, id, err)
					}
					if exec.Load() != beforeExec {
						t.Fatalf("seed=%d step=%d mismatch executed fn", seed, step)
					}
					counters.paramMismatch++
				} else {
					keyToSend := entry.key
					if id == legacyID {
						keyToSend = hashReceiptKey(entry.legacyKey)
					}
					text, replayed, err := store.commitWithKeys(t.Context(), id, keyToSend, entry.legacyKey, nil, func() (string, error) {
						exec.Add(1)
						return "never", nil
					})
					if exec.Load() != beforeExec {
						t.Fatalf("seed=%d step=%d replay executed fn for %q", seed, step, id)
					}
					if entry.status == "done" {
						if err != nil || !replayed || text != entry.text {
							t.Fatalf("seed=%d step=%d replay done failed: text=%q replayed=%v err=%v", seed, step, text, replayed, err)
						}
						counters.replayedDone++
						if id == legacyID {
							counters.legacyReplay++
						}
					} else {
						if err == nil || !strings.Contains(err.Error(), "inspect") {
							t.Fatalf("seed=%d step=%d replay pending expected unknown error, got %v", seed, step, err)
						}
						counters.replayedPending++
					}
				}

			case 2:
				// Phase-1 disk persist failure: fn must not execute, store must stay unchanged.
				id := nextFreshID("p1fail")
				rawKey := fmt.Sprintf("p1:%d:%d", seed, step)
				digest := hashReceiptKey(rawKey)
				exec := getExec(id)
				failNextPersist.Store(1)
				_, _, err := store.commitWithKeys(t.Context(), id, digest, rawKey, nil, func() (string, error) {
					exec.Add(1)
					return "never", nil
				})
				failNextPersist.Store(0)
				if err == nil {
					t.Fatalf("seed=%d step=%d expected phase-1 disk failure", seed, step)
				}
				if exec.Load() != 0 {
					t.Fatalf("seed=%d step=%d phase-1 failure ran fn", seed, step)
				}
				counters.phase1DiskFail++

			case 3:
				// Phase-2 disk persist failure: memory must roll back to pending matching disk.
				id := nextFreshID("p2fail")
				rawKey := fmt.Sprintf("p2:%d:%d", seed, step)
				digest := hashReceiptKey(rawKey)
				exec := getExec(id)
				_, _, err := store.commitWithKeys(t.Context(), id, digest, rawKey, nil, func() (string, error) {
					exec.Add(1)
					failNextPersist.Store(1)
					return "Approved MR !99", nil
				})
				failNextPersist.Store(0)
				if err == nil || !strings.Contains(err.Error(), "inspect") {
					t.Fatalf("seed=%d step=%d expected phase-2 rollback error, got %v", seed, step, err)
				}
				if exec.Load() != 1 {
					t.Fatalf("seed=%d step=%d exec=%d want 1", seed, step, exec.Load())
				}
				model[id] = modelReceipt{key: digest, legacyKey: rawKey, status: "pending"}
				counters.phase2DiskFailRollback++

			case 4:
				// Remote fn error leaves receipt pending.
				id := nextFreshID("fnerr")
				rawKey := fmt.Sprintf("err:%d:%d", seed, step)
				digest := hashReceiptKey(rawKey)
				exec := getExec(id)
				_, _, err := store.commitWithKeys(t.Context(), id, digest, rawKey, nil, func() (string, error) {
					exec.Add(1)
					return "", errUnavailable
				})
				if err == nil || !strings.Contains(err.Error(), "inspect") {
					t.Fatalf("seed=%d step=%d expected unknown outcome error, got %v", seed, step, err)
				}
				if exec.Load() != 1 {
					t.Fatalf("seed=%d step=%d exec=%d want 1", seed, step, exec.Load())
				}
				model[id] = modelReceipt{key: digest, legacyKey: rawKey, status: "pending"}
				counters.fnFailPending++

			case 5:
				// Concurrent singleflight burst on the same request_id (success or failure outcome).
				id := nextFreshID("sf")
				rawKey := fmt.Sprintf("sf:%d:%d", seed, step)
				digest := hashReceiptKey(rawKey)
				wantFail := rng.IntN(2) == 0
				wantText := fmt.Sprintf("Commented on MR !%d", step+1)
				exec := getExec(id)
				started := make(chan struct{})
				release := make(chan struct{})

				type outcome struct {
					text     string
					replayed bool
					err      error
				}
				primaryCh := make(chan outcome, 1)
				go func() {
					text, replayed, err := store.commitWithKeys(t.Context(), id, digest, rawKey, nil, func() (string, error) {
						exec.Add(1)
						close(started)
						<-release
						if wantFail {
							return "", errUnavailable
						}
						return wantText, nil
					})
					primaryCh <- outcome{text, replayed, err}
				}()

				<-started

				// Mismatched concurrent caller fails fast before release.
				_, _, mismatchErr := store.commitWithKeys(t.Context(), id, hashReceiptKey("mismatch-"+id), "", nil, func() (string, error) {
					exec.Add(1)
					return "never", nil
				})
				if mismatchErr == nil || !strings.Contains(mismatchErr.Error(), "different") {
					close(release)
					t.Fatalf("seed=%d step=%d singleflight mismatch got %v", seed, step, mismatchErr)
				}
				counters.singleflightMismatch++

				// Canceled waiter exits promptly without disturbing primary.
				wctx, wcancel := context.WithCancel(t.Context())
				canceledCh := make(chan error, 1)
				go func() {
					_, _, err := store.commitWithKeys(wctx, id, digest, rawKey, nil, func() (string, error) {
						exec.Add(1)
						return "never", nil
					})
					canceledCh <- err
				}()
				wcancel()
				if err := <-canceledCh; !errors.Is(err, context.Canceled) {
					close(release)
					t.Fatalf("seed=%d step=%d canceled waiter got %v", seed, step, err)
				}
				counters.singleflightCanceled++

				// Two matching waiters join and reuse the exact first result.
				var wg sync.WaitGroup
				waiters := make([]outcome, 2)
				for i := range waiters {
					wg.Add(1)
					go func(idx int) {
						defer wg.Done()
						text, replayed, err := store.commitWithKeys(t.Context(), id, digest, rawKey, nil, func() (string, error) {
							exec.Add(1)
							return "never", nil
						})
						waiters[idx] = outcome{text, replayed, err}
					}(i)
				}

				close(release)
				primary := <-primaryCh
				wg.Wait()

				if exec.Load() != 1 {
					t.Fatalf("seed=%d step=%d singleflight ran fn %d times, want 1", seed, step, exec.Load())
				}
				if wantFail {
					if primary.err == nil {
						t.Fatalf("seed=%d step=%d expected primary failure", seed, step)
					}
					for i, w := range waiters {
						if w.err == nil || !strings.Contains(w.err.Error(), "inspect") {
							t.Fatalf("seed=%d step=%d waiter %d expected shared unknown error, got %+v", seed, step, i, w)
						}
					}
					model[id] = modelReceipt{key: digest, legacyKey: rawKey, status: "pending"}
					counters.singleflightErrReuse++
				} else {
					if primary.err != nil || primary.text != wantText || primary.replayed {
						t.Fatalf("seed=%d step=%d primary unexpected %+v", seed, step, primary)
					}
					for i, w := range waiters {
						if w.err != nil || w.text != wantText || !w.replayed {
							t.Fatalf("seed=%d step=%d waiter %d did not reuse first result: %+v", seed, step, i, w)
						}
					}
					model[id] = modelReceipt{key: digest, legacyKey: rawKey, status: "done", text: wantText}
					counters.singleflightHit++
				}

			case 6:
				// Concurrent independent request_ids overlap without blocking: A waits for B to complete.
				idA := nextFreshID("indA")
				idB := nextFreshID("indB")
				rawA, rawB := fmt.Sprintf("a:%d:%d", seed, step), fmt.Sprintf("b:%d:%d", seed, step)
				digA, digB := hashReceiptKey(rawA), hashReceiptKey(rawB)
				execA, execB := getExec(idA), getExec(idB)
				startedA := make(chan struct{})
				bFinished := make(chan struct{})
				errA := make(chan error, 1)

				go func() {
					_, _, err := store.commitWithKeys(t.Context(), idA, digA, rawA, nil, func() (string, error) {
						execA.Add(1)
						close(startedA)
						<-bFinished
						return "A-ok", nil
					})
					errA <- err
				}()
				<-startedA

				textB, _, errB := store.commitWithKeys(t.Context(), idB, digB, rawB, nil, func() (string, error) {
					execB.Add(1)
					return "B-ok", nil
				})
				close(bFinished)
				if errB != nil || textB != "B-ok" {
					t.Fatalf("seed=%d step=%d independent B failed: %q %v", seed, step, textB, errB)
				}
				if err := <-errA; err != nil {
					t.Fatalf("seed=%d step=%d independent A failed: %v", seed, step, err)
				}
				model[idA] = modelReceipt{key: digA, legacyKey: rawA, status: "done", text: "A-ok"}
				model[idB] = modelReceipt{key: digB, legacyKey: rawB, status: "done", text: "B-ok"}
				counters.independentOverlap++

			case 7:
				// Panic inside fn cleans up inflight entry, unblocks waiters, and preserves pending.
				id := nextFreshID("panic")
				rawKey := fmt.Sprintf("panic:%d:%d", seed, step)
				digest := hashReceiptKey(rawKey)
				exec := getExec(id)
				started := make(chan struct{})
				release := make(chan struct{})
				panicked := make(chan any, 1)

				go func() {
					defer func() { panicked <- recover() }()
					_, _, _ = store.commitWithKeys(t.Context(), id, digest, rawKey, nil, func() (string, error) {
						exec.Add(1)
						close(started)
						<-release
						panic("injected panic")
					})
				}()
				<-started
				waiterErr := make(chan error, 1)
				go func() {
					_, _, err := store.commitWithKeys(t.Context(), id, digest, rawKey, nil, func() (string, error) {
						exec.Add(1)
						return "never", nil
					})
					waiterErr <- err
				}()
				close(release)
				if rec := <-panicked; rec == nil {
					t.Fatalf("seed=%d step=%d expected panic", seed, step)
				}
				if err := <-waiterErr; err == nil || !strings.Contains(err.Error(), "inspect") {
					t.Fatalf("seed=%d step=%d waiter after panic got %v", seed, step, err)
				}
				if exec.Load() != 1 {
					t.Fatalf("seed=%d step=%d panic exec=%d want 1", seed, step, exec.Load())
				}
				model[id] = modelReceipt{key: digest, legacyKey: rawKey, status: "pending"}
				counters.fnPanicRecovered++

			default:
				// Restart/reopen from disk and verify exact parity with model.
				reopened, err := openWriteStore(dir)
				if err != nil {
					t.Fatalf("seed=%d step=%d restart failed: %v", seed, step, err)
				}
				installHook(reopened)
				store = reopened
				counters.restarts++
			}

			assertStoreMatchesModel(t, store, model, fmt.Sprintf("seed=%d step=%d op=%d", seed, step, op))
		}
	}

	// Capacity boundary verification: fill to exactly 256, confirm concurrent 257th writes are rejected,
	// while existing done receipts still replay.
	capDir := t.TempDir()
	capStore, err := openWriteStore(capDir)
	if err != nil {
		t.Fatal(err)
	}
	for i := range maxReceiptEntries {
		id := fmt.Sprintf("cap-%03d", i)
		if _, err := capStore.commit(id, "key-"+id, func() (string, error) {
			return "ok-" + id, nil
		}); err != nil {
			t.Fatalf("fill %s failed: %v", id, err)
		}
	}
	var overWG sync.WaitGroup
	var overExecuted atomic.Int32
	for i := range 4 {
		overWG.Add(1)
		go func(idx int) {
			defer overWG.Done()
			id := fmt.Sprintf("cap-over-%d", idx)
			_, err := capStore.commit(id, "key-"+id, func() (string, error) {
				overExecuted.Add(1)
				return "never", nil
			})
			if err == nil || !strings.Contains(err.Error(), "full") {
				t.Errorf("expected full error for %s, got %v", id, err)
			}
		}(i)
	}
	overWG.Wait()
	if overExecuted.Load() != 0 {
		t.Fatalf("overflow writes executed fn %d times", overExecuted.Load())
	}
	counters.capacityRejected += 4
	if text, err := capStore.commit("cap-000", "key-cap-000", func() (string, error) {
		t.Fatal("replay at capacity re-executed fn")
		return "", nil
	}); err != nil || text != "ok-cap-000" {
		t.Fatalf("replay at capacity failed: %q %v", text, err)
	}
	if _, err := openWriteStore(capDir); err != nil {
		t.Fatalf("reopening full 256-entry store failed: %v", err)
	}

	// Anti-vacuity assertions: guarantee every protocol branch actually ran.
	checks := []struct {
		name  string
		count int
	}{
		{"freshDone", counters.freshDone},
		{"replayedDone", counters.replayedDone},
		{"replayedPending", counters.replayedPending},
		{"paramMismatch", counters.paramMismatch},
		{"singleflightHit", counters.singleflightHit},
		{"singleflightErrReuse", counters.singleflightErrReuse},
		{"singleflightCanceled", counters.singleflightCanceled},
		{"singleflightMismatch", counters.singleflightMismatch},
		{"phase1DiskFail", counters.phase1DiskFail},
		{"phase2DiskFailRollback", counters.phase2DiskFailRollback},
		{"fnFailPending", counters.fnFailPending},
		{"fnPanicRecovered", counters.fnPanicRecovered},
		{"independentOverlap", counters.independentOverlap},
		{"legacyReplay", counters.legacyReplay},
		{"capacityRejected", counters.capacityRejected},
		{"restarts", counters.restarts},
	}
	for _, c := range checks {
		if c.count == 0 {
			t.Fatalf("anti-vacuity failure: branch %q was never exercised", c.name)
		}
	}
}

func TestDeclarativeViewsProperty(t *testing.T) {
	rng := rand.New(rand.NewPCG(4242, 99173))
	localesList := []string{"en", "ja", "zh-Hans"}
	uiVersions := []int{1, 3, 6}
	urlPool := []string{
		"https://gitlab.example.com/group/repo/-/merge_requests/7",
		"HTTPS://gitlab.example.com/group/repo/-/merge_requests/8",
		"http://gitlab.example.com/group/repo/-/merge_requests/9",
		"javascript:alert(1)",
		"https://user:secret@gitlab.example.com/mr/1",
		"https://gitlab.example.com/mr/\u202e1",
		"https://gitlab.example.com:99999/mr/1",
		"",
	}
	titlePool := []string{
		"Fix parser",
		"   ",
		"\u202e\u2066",
		"Safe title\nInjected line\u202eReversed",
		strings.Repeat("标题", 1200),
		"Line1\r\nLine2\u2028Line3",
	}

	var safeLinksRendered, unsafeLinksDropped, descriptionsClipped, notesClipped, bidiStripped int

	for i := range 60 {
		locale := localesList[i%len(localesList)]
		uiVer := uiVersions[i%len(uiVersions)]
		rawTitle := titlePool[rng.IntN(len(titlePool))]
		rawURL := urlPool[rng.IntN(len(urlPool))]

		descLines := rng.IntN(260)
		var desc strings.Builder
		for l := range descLines {
			fmt.Fprintf(&desc, "Line %d \u202e %s\n", l, strings.Repeat("x", rng.IntN(40)))
		}
		if descLines > maxDescriptionItems {
			descriptionsClipped++
		}

		numReviewers := rng.IntN(120)
		reviewers := make([]user, numReviewers)
		for r := range numReviewers {
			switch r % 4 {
			case 0:
				reviewers[r] = user{Name: fmt.Sprintf("Rev %d", r), Username: fmt.Sprintf("rev%d", r)}
			case 1:
				reviewers[r] = user{Name: "\u202e", Username: ""}
			case 2:
				reviewers[r] = user{Name: "", Username: strings.Repeat("u", 2200)}
			default:
				reviewers[r] = user{Name: "Name\nLine\u202e", Username: "user\u200f"}
			}
		}

		numNotes := rng.IntN(180)
		notes := make([]note, numNotes)
		for n := range numNotes {
			notes[n] = note{
				ID:     int64(n + 1),
				System: n%5 == 0,
				Author: user{Name: titlePool[n%len(titlePool)], Username: fmt.Sprintf("u%d", n)},
				Body:   fmt.Sprintf("Note %d\n\u202e%s", n, strings.Repeat("comment ", rng.IntN(30))),
			}
		}

		item := mergeRequest{
			ID:           int64(1000 + i),
			IID:          int64(i + 1),
			ProjectID:    17,
			Title:        rawTitle,
			Description:  desc.String(),
			SourceBranch: "feat/a\n\u202eb",
			TargetBranch: "main",
			WebURL:       rawURL,
			Author:       user{Name: rawTitle, Username: "author"},
			Reviewers:    reviewers,
		}
		nextPage := ""
		if i%3 == 0 {
			nextPage = "6"
		}
		req := &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: uiVer}}
		st := pageState{Scope: "assigned_to_me", Project: "17", IID: item.IID, Mode: "detail", DraftID: "draft-prop"}
		v := detailView(req, st, item, notes, nextPage)

		if err := wire.CheckView(v); err != nil {
			t.Fatalf("iter=%d locale=%s ui=%d failed CheckView: %v", i, locale, uiVer, err)
		}
		if count := viewItemCount(v); count > maxViewMergeRequests {
			t.Fatalf("iter=%d item count %d exceeds %d", i, count, maxViewMergeRequests)
		}

		hasLink := false
		for _, comp := range v.Sections[0].Items {
			if comp.Type == wire.ComponentLink {
				hasLink = true
				if !strings.HasPrefix(comp.URL, "https://") {
					t.Fatalf("iter=%d non-canonical link %q", i, comp.URL)
				}
			}
			if comp.Action != nil && (comp.Action.ID == "approve" || comp.Action.ID == "unapprove") {
				if len(strings.Split(comp.Action.Confirm, "\n")) != 2 {
					t.Fatalf("iter=%d confirm had injected lines: %q", i, comp.Action.Confirm)
				}
				for _, r := range comp.Action.Confirm {
					if isBiDiControl(r) {
						t.Fatalf("iter=%d confirm leaked BiDi rune %U", i, r)
					}
				}
				if strings.ContainsRune(rawTitle, '\u202e') {
					bidiStripped++
				}
			}
		}
		if hasLink {
			safeLinksRendered++
		} else if rawURL != "" {
			unsafeLinksDropped++
		}
		if numNotes > 100 && viewItemCount(v) == maxViewMergeRequests {
			notesClipped++
		}
	}

	// Anti-vacuity assertions on declarative view property test.
	if safeLinksRendered == 0 || unsafeLinksDropped == 0 || descriptionsClipped == 0 || notesClipped == 0 || bidiStripped == 0 {
		t.Fatalf("anti-vacuity failure: safeLinks=%d unsafeLinks=%d descClipped=%d notesClipped=%d bidiStripped=%d",
			safeLinksRendered, unsafeLinksDropped, descriptionsClipped, notesClipped, bidiStripped)
	}
}
