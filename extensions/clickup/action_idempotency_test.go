package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"pgregory.net/rapid"
)

type countingHub struct {
	invalidations atomic.Int32
}

func (h *countingHub) Invalidate(string) error {
	h.invalidations.Add(1)
	return nil
}

func TestDoActionCreateReplaySkipsLivePreflightAndPreservesHealth(t *testing.T) {
	f := newFakeClickUp(t)
	a := f.app()
	hub := &countingHub{}
	a.hub = hub

	args := []byte(`{"list_id":"list-1","name":"Keep reading context","description":"Preserve source context."}`)
	first, err := a.doAction(t.Context(), "create-replay-1", "clickup_create_task", args)
	if err != nil {
		t.Fatalf("first create failed: %v", err)
	}
	if hub.invalidations.Load() != 1 {
		t.Fatalf("invalidations after first create = %d, want 1", hub.invalidations.Load())
	}

	// Simulate an offline/unreachable API and an existing auth error in connector health.
	f.srv.Close()
	a.recordFor(a.api(), errToken)
	if got := a.status()["state"]; got != "not_signed_in" {
		t.Fatalf("precondition status = %v, want not_signed_in", got)
	}

	replayed, err := a.doAction(t.Context(), "create-replay-1", "clickup_create_task", args)
	if err != nil {
		t.Fatalf("replaying completed create hit live network instead of returning stored receipt: %v", err)
	}
	if replayed["text"] != first["text"] {
		t.Fatalf("replayed text = %v, want %v", replayed["text"], first["text"])
	}
	if got := a.status()["state"]; got != "not_signed_in" {
		t.Fatalf("replayed receipt cleared connector auth error: state = %v", got)
	}
	if hub.invalidations.Load() != 1 {
		t.Fatalf("replayed receipt triggered redundant hub invalidation: %d", hub.invalidations.Load())
	}

	// Reusing the request_id with different parameters must reject locally without touching the API.
	different := []byte(`{"list_id":"list-1","name":"Different task title"}`)
	if _, err := a.doAction(t.Context(), "create-replay-1", "clickup_create_task", different); !errors.Is(err, errReceiptMismatch) {
		t.Fatalf("mismatched replay err = %v, want errReceiptMismatch", err)
	}
}

func TestDoActionRecordsAuthAndRateLimitErrorsToStatus(t *testing.T) {
	t.Run("create preflight 401 updates status", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
		}))
		t.Cleanup(srv.Close)

		a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
		_, err := a.doAction(t.Context(), "auth-fail-1", "clickup_create_task", []byte(`{"list_id":"list-1","name":"Task"}`))
		if !errors.Is(err, errToken) {
			t.Fatalf("err = %v, want errToken", err)
		}
		if got := a.status()["state"]; got != "not_signed_in" {
			t.Fatalf("status state = %v, want not_signed_in", got)
		}
	})

	t.Run("update 429 updates status", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		t.Cleanup(srv.Close)

		a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
		_, err := a.doAction(t.Context(), "rate-fail-1", "clickup_update_status", []byte(`{"task_id":"task-1","status":"done"}`))
		if !errors.Is(err, errRateLimited) {
			t.Fatalf("err = %v, want errRateLimited", err)
		}
		if got := a.status()["state"]; got != "rate_limited" {
			t.Fatalf("status state = %v, want rate_limited", got)
		}
	})

	t.Run("archived list rejection keeps status ok and allows retry with another list", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/user":
				_ = json.NewEncoder(w).Encode(map[string]any{"user": user{ID: 42, Username: "reader"}})
			case "/list/list-archived":
				_ = json.NewEncoder(w).Encode(taskList{ID: "list-archived", Name: "Old", Archived: true})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(srv.Close)

		a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
		_, err := a.doAction(t.Context(), "archived-1", "clickup_create_task", []byte(`{"list_id":"list-archived","name":"Task"}`))
		if err == nil {
			t.Fatal("expected archived list error")
		}
		if got := a.status()["state"]; got != "ok" {
			t.Fatalf("archived list error polluted connector health: %v", got)
		}
		if _, exists := a.receipts.entries["archived-1"]; exists {
			t.Fatalf("archived preflight failure should not persist a pending receipt")
		}
	})
}

func TestDoActionStatusReplayPreservesHealthAndSkipsInvalidation(t *testing.T) {
	f := newFakeClickUp(t)
	a := f.app()
	hub := &countingHub{}
	a.hub = hub

	args := []byte(`{"task_id":"task-1","status":"in progress"}`)
	if _, err := a.doAction(t.Context(), "status-replay-1", "clickup_update_status", args); err != nil {
		t.Fatalf("first update failed: %v", err)
	}
	if hub.invalidations.Load() != 1 {
		t.Fatalf("invalidations = %d, want 1", hub.invalidations.Load())
	}

	a.recordFor(a.api(), errRateLimited)
	if _, err := a.doAction(t.Context(), "status-replay-1", "clickup_update_status", args); err != nil {
		t.Fatalf("replay failed: %v", err)
	}
	if got := a.status()["state"]; got != "rate_limited" {
		t.Fatalf("replayed status receipt cleared rate_limited state: %v", got)
	}
	if hub.invalidations.Load() != 1 {
		t.Fatalf("replayed status receipt triggered extra invalidation: %d", hub.invalidations.Load())
	}
}

func TestDoActionPreflightLeaderCancellationLetsWaiterSucceed(t *testing.T) {
	var userHits atomic.Int32
	var createHits atomic.Int32
	firstEntered := make(chan struct{})
	releaseFirst := make(chan struct{})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/user":
			if userHits.Add(1) == 1 {
				close(firstEntered)
				select {
				case <-releaseFirst:
				case <-r.Context().Done():
					return
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"user": user{ID: 42, Username: "reader"}})
		case "/list/list-1":
			_ = json.NewEncoder(w).Encode(taskList{ID: "list-1", Name: "Reading"})
		case "/list/list-1/task":
			createHits.Add(1)
			item := sampleTask()
			item.ID, item.Name = "created-task", "Task"
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(item)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	joined := make(chan struct{}, 1)
	a.receipts.onWait = func(string) { joined <- struct{}{} }

	args := []byte(`{"list_id":"list-1","name":"Task"}`)
	ctx1, cancel1 := context.WithCancel(t.Context())
	res1 := make(chan error, 1)
	go func() {
		_, err := a.doAction(ctx1, "preflight-cancel-1", "clickup_create_task", args)
		res1 <- err
	}()
	<-firstEntered

	res2 := make(chan error, 1)
	go func() {
		_, err := a.doAction(t.Context(), "preflight-cancel-1", "clickup_create_task", args)
		res2 <- err
	}()
	select {
	case <-joined:
		cancel1()
		close(releaseFirst)
	case err := <-res2:
		cancel1()
		close(releaseFirst)
		<-res1
		t.Fatalf("second caller bypassed singleflight during preflight (userHits=%d, err=%v)", userHits.Load(), err)
	}

	if err := <-res1; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled leader err = %v, want context.Canceled", err)
	}
	if err := <-res2; err != nil {
		t.Fatalf("live waiter failed after leader preflight cancellation: %v", err)
	}
	if got := createHits.Load(); got != 1 {
		t.Fatalf("create hits = %d, want 1", got)
	}
}

func TestWriteStorePreflightStateMachineRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		dir := t.TempDir()
		s, err := openWriteStore(dir)
		if err != nil {
			rt.Fatal(err)
		}

		type modelEntry struct {
			key    string
			status string
			text   string
		}
		model := map[string]modelEntry{}
		ids := []string{"req-0", "req-1", "req-2", "req-3"}
		keys := []string{"key-a", "key-b"}

		steps := rapid.IntRange(4, 24).Draw(rt, "steps")
		for step := range steps {
			id := ids[rapid.IntRange(0, len(ids)-1).Draw(rt, fmt.Sprintf("id_%d", step))]
			key := keys[rapid.IntRange(0, len(keys)-1).Draw(rt, fmt.Sprintf("key_%d", step))]
			mode := rapid.IntRange(0, 4).Draw(rt, fmt.Sprintf("mode_%d", step))

			var preflightCalls, writeCalls int
			var preflight func(context.Context) error
			switch mode {
			case 0: // preflight succeeds, write succeeds
				preflight = func(context.Context) error {
					preflightCalls++
					return nil
				}
			case 1: // preflight fails (business/API error)
				preflight = func(context.Context) error {
					preflightCalls++
					return errors.New("preflight rejected")
				}
			case 2: // preflight panics
				preflight = func(context.Context) error {
					preflightCalls++
					panic("preflight panic")
				}
			case 3: // preflight succeeds, write fails
				preflight = func(context.Context) error {
					preflightCalls++
					return nil
				}
			case 4: // nil preflight, write succeeds
				preflight = nil
			}

			wantText := fmt.Sprintf("ok-%s-%s-%d", id, key, step)
			fn := func() (string, error) {
				writeCalls++
				if mode == 3 {
					return "", errors.New("remote write failed")
				}
				return wantText, nil
			}

			gotText, replayed, gotErr := s.commitWithPreflight(t.Context(), id, key, preflight, fn)

			if existing, ok := model[id]; ok {
				if preflightCalls != 0 || writeCalls != 0 {
					rt.Fatalf("step %d: existing receipt (%s) triggered preflight=%d write=%d", step, existing.status, preflightCalls, writeCalls)
				}
				switch {
				case existing.key != key:
					if !errors.Is(gotErr, errReceiptMismatch) || replayed {
						rt.Fatalf("step %d: mismatch got=(%q,%v,%v)", step, gotText, replayed, gotErr)
					}
				case existing.status == "done":
					if gotErr != nil || !replayed || gotText != existing.text {
						rt.Fatalf("step %d: done replay got=(%q,%v,%v), want (%q,true,nil)", step, gotText, replayed, gotErr, existing.text)
					}
				default:
					if !errors.Is(gotErr, errUnknownOutcome) || replayed {
						rt.Fatalf("step %d: pending replay got=(%q,%v,%v), want errUnknownOutcome", step, gotText, replayed, gotErr)
					}
				}
			} else {
				switch mode {
				case 0, 4:
					if gotErr != nil || replayed || gotText != wantText || writeCalls != 1 {
						rt.Fatalf("step %d: fresh success got=(%q,%v,%v) writes=%d", step, gotText, replayed, gotErr, writeCalls)
					}
					if mode == 0 && preflightCalls != 1 {
						rt.Fatalf("step %d: preflight calls = %d, want 1", step, preflightCalls)
					}
					model[id] = modelEntry{key: key, status: "done", text: wantText}
				case 1:
					if gotErr == nil || replayed || writeCalls != 0 || preflightCalls != 1 {
						rt.Fatalf("step %d: preflight fail got=(%q,%v,%v) pre=%d write=%d", step, gotText, replayed, gotErr, preflightCalls, writeCalls)
					}
				case 2:
					if !errors.Is(gotErr, errInflightAborted) || replayed || writeCalls != 0 || preflightCalls != 1 {
						rt.Fatalf("step %d: preflight panic got=(%q,%v,%v) pre=%d write=%d", step, gotText, replayed, gotErr, preflightCalls, writeCalls)
					}
				case 3:
					if gotErr == nil || replayed || writeCalls != 1 || preflightCalls != 1 {
						rt.Fatalf("step %d: write fail got=(%q,%v,%v) pre=%d write=%d", step, gotText, replayed, gotErr, preflightCalls, writeCalls)
					}
					model[id] = modelEntry{key: key, status: "pending"}
				}
			}

			if len(s.inflight) != 0 {
				rt.Fatalf("step %d: leaked inflight entries: %d", step, len(s.inflight))
			}
			reloaded, err := openWriteStore(dir)
			if err != nil {
				rt.Fatalf("step %d: reopen store: %v", step, err)
			}
			if len(reloaded.entries) != len(model) {
				rt.Fatalf("step %d: disk entries = %d, want %d", step, len(reloaded.entries), len(model))
			}
			for mid, want := range model {
				got := reloaded.entries[mid]
				if got.Key != want.key || got.Status != want.status || got.Text != want.text {
					rt.Fatalf("step %d id %s: disk=%+v want=%+v", step, mid, got, want)
				}
			}
		}
	})
}
