package inboxlink

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/wireids"
)

type intentStore struct {
	mu               sync.Mutex
	rows             map[string][]byte
	failGet, failPut bool
	failIntent       bool
	putHook          func(string)
}

func (s *intentStore) Setting(_ context.Context, key string, dst any) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failGet {
		return false, errors.New("ledger read failed")
	}
	data, ok := s.rows[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(data, dst)
}

func (s *intentStore) PutSetting(_ context.Context, key string, v any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failIntent && key == ForwardIntentKey {
		return errors.New("intent write failed")
	}
	if s.failPut && key == ReceiptsKey {
		return errors.New("ledger write failed")
	}
	if s.putHook != nil {
		s.putHook(key)
	}
	if s.rows == nil {
		s.rows = make(map[string][]byte)
	}
	data, err := json.Marshal(v)
	if err == nil {
		s.rows[key] = data
	}
	return err
}

func TestInboxTodoForwardLedgerSerializedAndFailedLoadDoesNotClobber(t *testing.T) {
	ctx := context.Background()
	st := &intentStore{failGet: true}
	// Pre-seed a persisted record in the underlying memStore.
	existingKey := ForwardKey("github:existing", "todo_existing")
	if err := st.PutSetting(ctx, ReceiptsKey, map[string]ForwardRecord{
		existingKey: {
			InboxItemID: "github:existing",
			TodoID:      "todo_existing",
			Last:        "c0",
			Status:      "forwarded",
			ForwardedAt: time.Now().UTC(),
		},
	}); err != nil {
		t.Fatal(err)
	}

	var book ForwardLedger

	// Failed initial load must NOT publish an empty map or mark forwardLoaded=true.
	if err := book.Load(ctx, st); err == nil {
		t.Fatal("expected loadTodoForwardLedger to fail when store Setting fails")
	}
	loaded := book.kept != nil
	if loaded {
		t.Fatal("failed initial load must leave forwardLoaded=false")
	}

	// Once load succeeds, the pre-seeded record must be intact.
	st.mu.Lock()
	st.failGet = false
	st.mu.Unlock()
	if err := book.Load(ctx, st); err != nil {
		t.Fatalf("loadTodoForwardLedger after recovery: %v", err)
	}
	claimed, _, err := book.Claim(ctx, st, "github:existing", "todo_existing", "c0")
	if err != nil || claimed {
		t.Fatalf("pre-seeded record must deduplicate, got claimed=%v err=%v", claimed, err)
	}

	// Concurrent finishTodoForward writes for two distinct keys must serialize so neither clobbers the other.
	enteredFirst := make(chan struct{})
	releaseFirst := make(chan struct{})
	var hookOnce sync.Once
	st.mu.Lock()
	st.putHook = func(key string) {
		if key == ReceiptsKey {
			hookOnce.Do(func() {
				close(enteredFirst)
				<-releaseFirst
			})
		}
	}
	st.mu.Unlock()

	var wg sync.WaitGroup
	recA := ForwardRecord{InboxItemID: "github:a", TodoID: "todo_a", Last: "1", Status: "forwarded", ForwardedAt: time.Now().UTC()}
	recB := ForwardRecord{InboxItemID: "github:b", TodoID: "todo_b", Last: "1", Status: "forwarded", ForwardedAt: time.Now().UTC()}
	if ok, _, err := book.Claim(ctx, st, recA.InboxItemID.String(), recA.TodoID.String(), recA.Last); err != nil || !ok {
		t.Fatalf("claim A failed: ok=%v err=%v", ok, err)
	}
	if ok, _, err := book.Claim(ctx, st, recB.InboxItemID.String(), recB.TodoID.String(), recB.Last); err != nil || !ok {
		t.Fatalf("claim B failed: ok=%v err=%v", ok, err)
	}
	wg.Add(2)
	go func() {
		defer wg.Done()
		if err := book.Finish(ctx, st, recA, true); err != nil {
			t.Errorf("finish A: %v", err)
		}
	}()
	<-enteredFirst
	go func() {
		defer wg.Done()
		if err := book.Finish(ctx, st, recB, true); err != nil {
			t.Errorf("finish B: %v", err)
		}
	}()
	close(releaseFirst)
	wg.Wait()

	var persisted map[string]ForwardRecord
	ok, err := st.Setting(ctx, ReceiptsKey, &persisted)
	if err != nil || !ok {
		t.Fatalf("read persisted ledger: ok=%v err=%v", ok, err)
	}
	for _, k := range []string{existingKey, ForwardKey("github:a", "todo_a"), ForwardKey("github:b", "todo_b")} {
		if _, exists := persisted[k]; !exists {
			t.Fatalf("persisted ledger lost concurrent/existing key %q: %+v", k, persisted)
		}
	}
}

func TestForwardIntentSurvivesReceiptLoss(t *testing.T) {
	for _, mode := range []string{"restart before receipt", "failed receipt", "legacy timeout"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			st := &intentStore{}
			r := ForwardRecord{InboxItemID: "event", TodoID: "owner", Last: "a", MachineID: "node", SessionID: "worker", ClientMsgID: "original", Status: "uncertain"}
			var before, after ForwardLedger
			if won, _, err := before.Claim(ctx, st, r.InboxItemID.String(), r.TodoID.String(), r.Last); !won || err != nil {
				t.Fatalf("initial claim: %v", err)
			}
			if mode == "legacy timeout" {
				if err := before.Finish(ctx, st, r, true); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := before.Intent(ctx, st, r, true); err != nil {
					t.Fatal(err)
				}
				if mode == "failed receipt" {
					st.failPut = true
					sent := r
					sent.Status = "forwarded"
					if err := before.Finish(ctx, st, sent, true); err == nil {
						t.Fatal("expected receipt write to fail")
					}
					st.failPut = false
				}
			}
			if won, _, err := after.Claim(ctx, st, r.InboxItemID.String(), "other", r.Last); won || err != nil {
				t.Fatalf("another task could claim pending delivery: %v", err)
			}
			won, retry, err := after.Claim(ctx, st, r.InboxItemID.String(), r.TodoID.String(), r.Last)
			if !won || err != nil || retry == nil || *retry != r {
				t.Fatalf("lost original destination or message ID: %+v, %v", retry, err)
			}
			r.Status = "forwarded"
			if err := after.Finish(ctx, st, r, true); err != nil {
				t.Fatal(err)
			}
			if won, _, err := after.Claim(ctx, st, r.InboxItemID.String(), "other", r.Last); !won || err != nil {
				t.Fatalf("another task could not claim its own delivery: %v", err)
			}
			after.Release(ForwardKey(r.InboxItemID.String(), "other"))
			if won, _, err := after.Claim(ctx, st, r.InboxItemID.String(), r.TodoID.String(), r.Last); won || err != nil {
				t.Fatal("settled task could claim the same version again")
			}
			if won, retry, err := after.Claim(ctx, st, r.InboxItemID.String(), "other", "b"); !won || retry != nil || err != nil {
				t.Fatal("new cursor blocked")
			}
		})
	}
}

func TestForwardLegacyJSONRoundTrip(t *testing.T) {
	const old = `{"inbox_item_id":"item","todo_id":"task","last":"a","canonical_url":"https://example.com/review","status":"uncertain","machine_id":"node","session_id":"agent","client_msg_id":"original","was_resume":true,"reason":"timeout","forwarded_at":"2026-01-02T03:04:05Z"}`
	var rec ForwardRecord
	if err := json.Unmarshal([]byte(old), &rec); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(rec)
	if err != nil || string(raw) != old {
		t.Fatalf("stored receipt changed: %s, %v", raw, err)
	}
}

// A and B are independently matched tasks. A single link with ambiguous
// ownership never produces this pair.
func TestForwardTaskRecipients(t *testing.T) {
	for _, mode := range []string{"simultaneous", "reassigned", "settled"} {
		t.Run(mode, func(t *testing.T) {
			ctx, st := t.Context(), &intentStore{}
			var first, restart, replay ForwardLedger
			a := ForwardRecord{InboxItemID: "item", TodoID: "a", Last: "v1", Status: "uncertain", MachineID: "node", SessionID: "one", ClientMsgID: "original"}
			b := ForwardRecord{InboxItemID: "item", TodoID: "b", Last: "v1", Status: "forwarded", MachineID: "node", SessionID: "two", ClientMsgID: "second"}
			claim := func(l *ForwardLedger, r ForwardRecord, want bool, matches ...string) *ForwardRecord {
				t.Helper()
				won, retry, err := l.Claim(ctx, st, "item", r.TodoID.String(), r.Last, matches...)
				if err != nil || won != want {
					t.Fatalf("claim %s: got %v want %v, err %v", r.TodoID, won, want, err)
				}
				return retry
			}
			finish := func(l *ForwardLedger, r ForwardRecord) {
				t.Helper()
				if err := l.Finish(ctx, st, r, true); err != nil {
					t.Fatal(err)
				}
			}
			claim(&first, a, true)
			if err := first.Intent(ctx, st, a, true); err != nil {
				t.Fatal(err)
			}
			if mode == "settled" {
				a.Status = "forwarded"
				finish(&first, a)
			}
			if mode == "reassigned" {
				finish(&first, a)
				claim(&restart, b, false, "b")
				if err := restart.Intent(ctx, st, a, false); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "reassigned" {
				restart = ForwardLedger{}
			}
			if mode == "simultaneous" {
				finish(&first, a)
				claim(&restart, b, true, "a", "b")
			} else {
				claim(&restart, b, true, "b")
			}
			finish(&restart, b)
			claim(&restart, b, false)
			if mode == "simultaneous" {
				retry := claim(&restart, a, true, "a", "b")
				if retry == nil || retry.ClientMsgID != a.ClientMsgID {
					t.Fatalf("retry lost original ID: %+v", retry)
				}
				a.Status = "forwarded"
				finish(&restart, a)
			}
			claim(&replay, b, false)
			if mode != "reassigned" {
				claim(&replay, a, false)
			}
		})
	}
}

func TestForwardPendingDifferentVersion(t *testing.T) {
	ctx, st := t.Context(), &intentStore{}
	var ledger ForwardLedger
	if won, _, err := ledger.Claim(ctx, st, "item", "a", "old"); err != nil || !won {
		t.Fatal("initial claim", err)
	}
	if err := ledger.Finish(ctx, st, ForwardRecord{InboxItemID: "item", TodoID: "a", Last: "old", Status: "uncertain", MachineID: "node", SessionID: "one", ClientMsgID: "first"}, true); err != nil {
		t.Fatal(err)
	}
	var next ForwardLedger
	if won, previous, err := next.Claim(ctx, st, "item", "b", "new"); err != nil || !won || previous != nil {
		t.Fatal("previous version blocked a new owner", err)
	}
}

func TestForwardCommittedDespiteIntentCleanupFailure(t *testing.T) {
	ctx, st := t.Context(), &intentStore{}
	var book, restart ForwardLedger
	r := ForwardRecord{InboxItemID: "item", TodoID: "task", Last: "v1", MachineID: "box", SessionID: "agent", ClientMsgID: "one"}
	if won, _, err := book.Claim(ctx, st, "item", "task", "v1"); !won || err != nil {
		t.Fatal(won, err)
	}
	if err := book.Intent(ctx, st, r, true); err != nil {
		t.Fatal(err)
	}
	st.failIntent = true
	r.Status = "forwarded"
	if err := book.Finish(ctx, st, r, true); err != nil {
		t.Fatalf("committed delivery reported as failed: %v", err)
	}
	st.failIntent = false
	for _, l := range []*ForwardLedger{&book, &restart} {
		if won, retry, err := l.Claim(ctx, st, "item", "task", "v1"); won || retry != nil || err != nil {
			t.Fatal(won, retry, err)
		}
	}
	var pending map[string]ForwardRecord
	if _, err := st.Setting(ctx, ForwardIntentKey, &pending); err != nil || len(pending) != 0 {
		t.Fatal("stale intent after reload", pending, err)
	}
}

func TestForwardLedgerProperty(t *testing.T) {
	ctx := t.Context()
	rapid.Check(t, func(t *rapid.T) {
		st, book := &intentStore{}, new(ForwardLedger)
		tasks := []string{"a", "b"}
		version := 1
		// Versions advance monotonically. At most one exclusive owner can
		// have an unresolved send for the current version.
		delivered := map[string]bool{}
		var owner, message string
		claim := func(l *ForwardLedger, task string) bool {
			won, retry, err := l.Claim(ctx, st, "item", task, strconv.Itoa(version))
			want := !delivered[task] && (owner == "" || owner == task)
			if err != nil || won != want {
				t.Fatalf("v%d task=%s owner=%q delivered=%v won=%t want=%t err=%v", version, task, owner, delivered, won, want, err)
			}
			if won && owner == "" && retry != nil {
				t.Fatal("unexpected retry", retry)
			}
			if won && owner == task && (retry == nil || retry.ClientMsgID.String() != message || retry.SessionID.String() != task) {
				t.Fatal("lost retry identity", retry)
			}
			return won
		}
		for step := range 20 {
			task := rapid.SampledFrom(tasks).Draw(t, "task")
			op := rapid.SampledFrom([]string{"release", "prepare", "deliver", "timeout", "refuse", "receipt failure", "intent failure", "restart", "advance"}).Draw(t, "operation")
			switch op {
			case "advance":
				version++
				delivered = map[string]bool{}
				owner, message = "", ""
			case "restart":
				book = new(ForwardLedger)
			default:
				if claim(book, task) {
					key := ForwardKey("item", task)
					if won, _, err := book.Claim(ctx, st, "item", task, strconv.Itoa(version)); err != nil || won {
						t.Fatal("duplicate claim", err)
					}
					if op == "release" {
						book.Release(key)
						break
					}
					if owner == "" {
						message = strconv.Itoa(step + 1)
					}
					r := ForwardRecord{InboxItemID: "item", TodoID: wireids.TodoID(task), Last: strconv.Itoa(version), MachineID: "node", SessionID: wireids.SessionID(task), ClientMsgID: wireids.ClientMsgID(message), Status: "uncertain"}
					st.failIntent = op == "intent failure"
					err := book.Intent(ctx, st, r, true)
					st.failIntent = false
					if (err != nil) != (op == "intent failure") {
						t.Fatal("write intent", err)
					}
					if err != nil {
						book.Release(key)
						break
					}
					owner = task
					switch op {
					case "prepare":
						book = new(ForwardLedger)
					case "refuse":
						if err := book.Intent(ctx, st, r, false); err != nil {
							t.Fatal(err)
						}
						book.Release(key)
						owner, message = "", ""
					default:
						if op != "timeout" {
							r.Status = "forwarded"
						}
						st.failPut = op == "receipt failure"
						err := book.Finish(ctx, st, r, true)
						st.failPut = false
						if (err != nil) != (op == "receipt failure") {
							t.Fatal("write receipt", err)
						}
						if op == "deliver" {
							delivered[task] = true
							owner, message = "", ""
						}
					}
				}
			}
			// Probe both the live and recovered decisions without sending.
			for _, l := range []*ForwardLedger{book, new(ForwardLedger)} {
				for _, id := range tasks {
					if claim(l, id) {
						l.Release(ForwardKey("item", id))
					}
				}
			}
		}
	})
}
