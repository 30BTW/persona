package collab

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/collabwire"
	"pgregory.net/rapid"
)

func catchPanic(fn func()) (panicked bool, val any) {
	defer func() {
		if r := recover(); r != nil {
			panicked = true
			val = r
		}
	}()
	fn()
	return false, nil
}

type panicKVCell struct {
	mu      sync.Mutex
	raw     []byte
	fail    error
	panicOn bool
}

func (c *panicKVCell) load() ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]byte(nil), c.raw...), nil
}

func (c *panicKVCell) save(raw []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.panicOn {
		panic("kv save panic")
	}
	if c.fail != nil {
		return c.fail
	}
	c.raw = append([]byte(nil), raw...)
	return nil
}

func TestMemoryStoreAtomicallyPanicRollsBackAndClearsBatching(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	type backend struct {
		name    string
		make    func(t *testing.T) (store *MemoryStore, reopen func() (*MemoryStore, error))
		durable bool
	}

	backends := []backend{
		{
			name: "memory",
			make: func(t *testing.T) (*MemoryStore, func() (*MemoryStore, error)) {
				s := NewMemoryStore()
				return s, nil
			},
		},
		{
			name:    "file",
			durable: true,
			make: func(t *testing.T) (*MemoryStore, func() (*MemoryStore, error)) {
				p := filepath.Join(t.TempDir(), "collab.json")
				s, err := NewFileStore(p)
				if err != nil {
					t.Fatal(err)
				}
				return s, func() (*MemoryStore, error) { return NewFileStore(p) }
			},
		},
		{
			name:    "kv",
			durable: true,
			make: func(t *testing.T) (*MemoryStore, func() (*MemoryStore, error)) {
				cell := &panicKVCell{}
				s, err := NewKVStore(cell.load, cell.save)
				if err != nil {
					t.Fatal(err)
				}
				return s, func() (*MemoryStore, error) { return NewKVStore(cell.load, cell.save) }
			},
		},
	}

	for _, tc := range backends {
		t.Run(tc.name, func(t *testing.T) {
			store, reopen := tc.make(t)
			seed := collabwire.Group{ID: "grp_seed", Name: "Seed", CreatedAt: now, UpdatedAt: now}
			if err := store.PutGroup(ctx, seed); err != nil {
				t.Fatalf("seed PutGroup: %v", err)
			}

			panicked, _ := catchPanic(func() {
				_ = store.Atomically(func() error {
					partial := collabwire.Group{ID: "grp_partial", Name: "Partial", CreatedAt: now, UpdatedAt: now}
					if err := store.PutGroup(ctx, partial); err != nil {
						return err
					}
					panic("callback boom")
				})
			})
			if !panicked {
				t.Fatal("expected Atomically to re-panic")
			}

			if _, ok, err := store.GetGroup(ctx, "grp_partial"); err != nil || ok {
				t.Fatalf("partial mutation survived panic: ok=%v err=%v", ok, err)
			}
			if _, ok, err := store.GetGroup(ctx, "grp_seed"); err != nil || !ok {
				t.Fatalf("seed group lost after panic rollback: ok=%v err=%v", ok, err)
			}

			// Subsequent Atomically calls must not fail with "nested atomic change".
			afterAtomic := collabwire.Group{ID: "grp_after_atomic", Name: "AfterAtomic", CreatedAt: now, UpdatedAt: now}
			if err := store.Atomically(func() error {
				return store.PutGroup(ctx, afterAtomic)
			}); err != nil {
				t.Fatalf("subsequent Atomically failed after panic: %v", err)
			}

			// Subsequent direct writes must actually flush to durable storage (not be suppressed by stuck batching).
			afterDirect := collabwire.Group{ID: "grp_after_direct", Name: "AfterDirect", CreatedAt: now, UpdatedAt: now}
			if err := store.PutGroup(ctx, afterDirect); err != nil {
				t.Fatalf("subsequent PutGroup failed: %v", err)
			}

			if tc.durable {
				reopened, err := reopen()
				if err != nil {
					t.Fatalf("reopen: %v", err)
				}
				if _, ok, _ := reopened.GetGroup(ctx, "grp_partial"); ok {
					t.Fatal("partial group leaked into durable store")
				}
				for _, id := range []collabwire.GroupID{"grp_seed", "grp_after_atomic", "grp_after_direct"} {
					if _, ok, _ := reopened.GetGroup(ctx, id); !ok {
						t.Fatalf("group %s missing after reopen (persistence stuck off)", id)
					}
				}
			}
		})
	}
}

func TestKVStorePersistPanicRollsBackInMemoryState(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	cell := &panicKVCell{}
	store, err := NewKVStore(cell.load, cell.save)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.PutGroup(ctx, collabwire.Group{ID: "grp_ok", Name: "OK", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}

	// Direct write where persist panics must roll back in-memory state.
	cell.mu.Lock()
	cell.panicOn = true
	cell.mu.Unlock()

	panicked, _ := catchPanic(func() {
		_ = store.PutGroup(ctx, collabwire.Group{ID: "grp_direct_panic", Name: "BadDirect", CreatedAt: now, UpdatedAt: now})
	})
	if !panicked {
		t.Fatal("expected direct PutGroup persist panic")
	}
	if _, ok, _ := store.GetGroup(ctx, "grp_direct_panic"); ok {
		t.Fatal("unpersisted direct write remained in memory after persist panic")
	}

	// Atomically where final flush persist panics must roll back and clear batching.
	panicked, _ = catchPanic(func() {
		_ = store.Atomically(func() error {
			return store.PutGroup(ctx, collabwire.Group{ID: "grp_atomic_panic", Name: "BadAtomic", CreatedAt: now, UpdatedAt: now})
		})
	})
	if !panicked {
		t.Fatal("expected Atomically flush persist panic")
	}
	if _, ok, _ := store.GetGroup(ctx, "grp_atomic_panic"); ok {
		t.Fatal("unpersisted atomic write remained in memory after persist panic")
	}

	// Once persist recovers, both Atomically and direct writes succeed and persist.
	cell.mu.Lock()
	cell.panicOn = false
	cell.mu.Unlock()

	if err := store.Atomically(func() error {
		return store.PutGroup(ctx, collabwire.Group{ID: "grp_recovered", Name: "Recovered", CreatedAt: now, UpdatedAt: now})
	}); err != nil {
		t.Fatalf("Atomically after persist panic failed: %v", err)
	}
	reopened, err := NewKVStore(cell.load, cell.save)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := reopened.GetGroup(ctx, "grp_recovered"); !ok {
		t.Fatal("recovered group was not persisted")
	}
	if _, ok, _ := reopened.GetGroup(ctx, "grp_ok"); !ok {
		t.Fatal("original group lost")
	}
}

func TestEngineAtomicPanicSuppressesPhantomEvents(t *testing.T) {
	ctx := context.Background()
	cell := &panicKVCell{}
	store, err := NewKVStore(cell.load, cell.save)
	if err != nil {
		t.Fatal(err)
	}
	var (
		events    []collabwire.CollabEvent
		messaging []wire.MessagingChanged
	)
	eng := NewEngine(
		store,
		WithEventListener(func(ev collabwire.CollabEvent) { events = append(events, ev) }),
		WithMessagingChangedSink(func(ch wire.MessagingChanged) { messaging = append(messaging, ch) }),
	)

	// 1. Panic during CreateGroupWithMembers save must not publish GroupCreated or MemberAdded events.
	cell.mu.Lock()
	cell.panicOn = true
	cell.mu.Unlock()

	panicked, _ := catchPanic(func() {
		_, _, _ = eng.CreateGroupWithMembers(ctx, collabwire.CreateGroupRequest{Name: "Phantom"}, createMembers())
	})
	if !panicked {
		t.Fatal("expected CreateGroupWithMembers to panic on panicking save")
	}
	if len(events) != 0 || len(messaging) != 0 {
		t.Fatalf("phantom notifications published on CreateGroupWithMembers panic: events=%+v messaging=%+v", events, messaging)
	}
	if groups, _ := eng.ListGroups(ctx); len(groups) != 0 {
		t.Fatalf("phantom group left behind after panic: %+v", groups)
	}

	// 2. Recover save, create group normally, then panic mid-PostMessage inside commitTurnChange.
	cell.mu.Lock()
	cell.panicOn = false
	cell.mu.Unlock()

	g, _, err := eng.CreateGroupWithMembers(ctx, collabwire.CreateGroupRequest{Name: "Real"}, createMembers())
	if err != nil {
		t.Fatalf("CreateGroupWithMembers after recovery failed: %v", err)
	}
	// Start an active linear run so a second @-mention enters reconcileLinearMentionLocked -> kernel.Schedule.
	if _, err := eng.PostMessage(ctx, collabwire.PostMessageRequest{
		GroupID:  g.ID,
		SenderID: "owner",
		Text:     "@Codex please start",
	}); err != nil {
		t.Fatalf("initial PostMessage: %v", err)
	}
	eventsBefore := len(events)
	messagingBefore := len(messaging)

	// Panic during commitTurnChange (PostMessage emits MessageAppended before the atomic flush panics).
	cell.mu.Lock()
	cell.panicOn = true
	cell.mu.Unlock()
	panicked, _ = catchPanic(func() {
		_, _ = eng.PostMessage(ctx, collabwire.PostMessageRequest{
			GroupID:  g.ID,
			SenderID: "owner",
			Text:     "@Codex trigger panic after message emit",
		})
	})
	cell.mu.Lock()
	cell.panicOn = false
	cell.mu.Unlock()
	if !panicked {
		t.Fatal("expected PostMessage to panic during atomic commit")
	}
	if len(events) != eventsBefore || len(messaging) != messagingBefore {
		t.Fatalf("phantom events published after commitTurnChange panic: new events=%+v new messaging=%+v",
			events[eventsBefore:], messaging[messagingBefore:])
	}

	// Confirm the engine and store still operate normally and persist after recovery.
	if _, err := eng.PostMessage(ctx, collabwire.PostMessageRequest{
		GroupID:  g.ID,
		SenderID: "owner",
		Text:     "plain follow-up after recovery",
	}); err != nil {
		t.Fatalf("PostMessage after panic recovery failed: %v", err)
	}
	msgs, _, _, err := store.ListMessages(ctx, g.ID, 0, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 2 {
		t.Fatalf("stored messages = %d, want 2 (initial + recovered; panicked message must be rolled back)", len(msgs))
	}
	reopened, err := NewKVStore(cell.load, cell.save)
	if err != nil {
		t.Fatal(err)
	}
	persistedMsgs, _, _, err := reopened.ListMessages(ctx, g.ID, 0, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(persistedMsgs) != 2 {
		t.Fatalf("persisted messages after reopen = %d, want 2", len(persistedMsgs))
	}
}

func TestMemoryStoreAtomicallyPanicStateMachineProperty(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	rapid.Check(t, func(rt *rapid.T) {
		cell := &panicKVCell{}
		store, err := NewKVStore(cell.load, cell.save)
		if err != nil {
			rt.Fatal(err)
		}
		steps := rapid.IntRange(1, 25).Draw(rt, "steps")
		nextID := 0
		newGroup := func() collabwire.Group {
			nextID++
			return collabwire.Group{
				ID:        collabwire.GroupID(fmt.Sprintf("grp_%06d", nextID)),
				Name:      fmt.Sprintf("Group %d", nextID),
				CreatedAt: now.Add(time.Duration(nextID) * time.Second),
				UpdatedAt: now.Add(time.Duration(nextID) * time.Second),
			}
		}

		for step := 0; step < steps; step++ {
			op := rapid.IntRange(0, 6).Draw(rt, fmt.Sprintf("op_%d", step))
			switch op {
			case 0: // direct commit
				cell.fail = nil
				cell.panicOn = false
				if err := store.PutGroup(ctx, newGroup()); err != nil {
					rt.Fatalf("step %d direct commit err: %v", step, err)
				}
			case 1: // direct save error
				cell.fail = errors.New("io error")
				cell.panicOn = false
				if err := store.PutGroup(ctx, newGroup()); err == nil {
					rt.Fatalf("step %d expected direct save error", step)
				}
				cell.fail = nil
			case 2: // direct save panic
				cell.fail = nil
				cell.panicOn = true
				panicked, _ := catchPanic(func() {
					_ = store.PutGroup(ctx, newGroup())
				})
				cell.panicOn = false
				if !panicked {
					rt.Fatalf("step %d expected direct save panic", step)
				}
			case 3: // atomic commit
				cell.fail = nil
				cell.panicOn = false
				n := rapid.IntRange(1, 3).Draw(rt, fmt.Sprintf("atomic_n_%d", step))
				if err := store.Atomically(func() error {
					for i := 0; i < n; i++ {
						if err := store.PutGroup(ctx, newGroup()); err != nil {
							return err
						}
					}
					return nil
				}); err != nil {
					rt.Fatalf("step %d atomic commit err: %v", step, err)
				}
			case 4: // atomic returns error after partial writes
				cell.fail = nil
				cell.panicOn = false
				_ = store.Atomically(func() error {
					_ = store.PutGroup(ctx, newGroup())
					return errors.New("abort")
				})
			case 5: // atomic panics inside callback after partial writes
				cell.fail = nil
				cell.panicOn = false
				panicked, _ := catchPanic(func() {
					_ = store.Atomically(func() error {
						_ = store.PutGroup(ctx, newGroup())
						panic("fn panic")
					})
				})
				if !panicked {
					rt.Fatalf("step %d expected fn panic", step)
				}
			case 6: // atomic panics inside persist flush
				cell.fail = nil
				cell.panicOn = true
				panicked, _ := catchPanic(func() {
					_ = store.Atomically(func() error {
						return store.PutGroup(ctx, newGroup())
					})
				})
				cell.panicOn = false
				if !panicked {
					rt.Fatalf("step %d expected atomic persist panic", step)
				}
			}

			// Invariant 1: batching is never stuck true (no-op Atomically must succeed).
			if err := store.Atomically(func() error { return nil }); err != nil {
				rt.Fatalf("step %d probe Atomically failed: %v", step, err)
			}

			// Invariant 2: in-memory group set matches durable KV snapshot exactly.
			memGroups, err := store.ListGroups(ctx)
			if err != nil {
				rt.Fatal(err)
			}
			reopened, err := NewKVStore(cell.load, cell.save)
			if err != nil {
				rt.Fatal(err)
			}
			diskGroups, err := reopened.ListGroups(ctx)
			if err != nil {
				rt.Fatal(err)
			}
			memIDs := make([]collabwire.GroupID, len(memGroups))
			for i, g := range memGroups {
				memIDs[i] = g.ID
			}
			diskIDs := make([]collabwire.GroupID, len(diskGroups))
			for i, g := range diskGroups {
				diskIDs[i] = g.ID
			}
			if !slices.Equal(memIDs, diskIDs) {
				rt.Fatalf("step %d memory/durable divergence: mem=%v disk=%v", step, memIDs, diskIDs)
			}
		}
	})
}
