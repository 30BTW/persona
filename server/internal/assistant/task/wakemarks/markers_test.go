package wakemarks

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

type markerStore struct {
	mu      sync.Mutex
	vals    map[string]any
	failPut bool
	puts    int
}

func (s *markerStore) Setting(_ context.Context, key string, dst any) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, ok := s.vals[key]
	if !ok {
		return false, nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal(b, dst)
}

func (s *markerStore) PutSetting(_ context.Context, key string, value any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.puts++
	if s.failPut {
		return errors.New("disk full")
	}
	cp, err := json.Marshal(value)
	if err != nil {
		return err
	}
	var decoded any
	if err := json.Unmarshal(cp, &decoded); err != nil {
		return err
	}
	s.vals[key] = decoded
	return nil
}

func (s *markerStore) seed(t *testing.T, key string, value any) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.vals == nil {
		s.vals = map[string]any{}
	}
	s.vals[key] = value
}

func TestPruneHoldsMarkerAcrossClosedRead(t *testing.T) {
	ctx := context.Background()
	st := &markerStore{}
	oldKey := MergeKey("todo-old", "https://example/pr/1", "")
	st.seed(t, MergeWakesKey, map[string]mergeMarker{
		oldKey: {TodoID: "todo-old", PRURL: "https://example/pr/1", State: "merged"},
	})
	b := New(func() Store { return st }, t.Logf)

	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var calls atomic.Int32
	closed := func(ids []string) map[string]bool {
		calls.Add(1)
		if len(ids) != 1 || ids[0] != "todo-old" {
			t.Errorf("closed lookup ids = %v, want [todo-old]", ids)
		}
		entered <- struct{}{}
		<-release
		return map[string]bool{"todo-old": true}
	}

	pruned := make(chan struct{})
	go func() {
		b.PruneMerged(ctx, closed)
		close(pruned)
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("prune did not reach the closed lookup")
	}

	newKey := MergeKey("todo-new", "https://example/pr/2", "")
	remembered := make(chan struct{})
	go func() {
		b.RememberMerged(ctx, []Merge{NewMerge("todo-new", "https://example/pr/2", "", nil)})
		close(remembered)
	}()

	// The concurrent write must wait for the marker lock; the closed lookup happens exactly once inside it.
	select {
	case <-remembered:
		t.Fatal("RememberMerged completed while the closed lookup was still running")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	<-pruned
	<-remembered

	if calls.Load() != 1 {
		t.Fatalf("closed lookup called %d times, want exactly 1", calls.Load())
	}
	if ok, err := b.MergeRecorded(ctx, oldKey); err != nil || ok {
		t.Fatalf("old marker recorded=%v err=%v, want removed", ok, err)
	}
	if ok, err := b.MergeRecorded(ctx, newKey); err != nil || !ok {
		t.Fatalf("new marker recorded=%v err=%v, want kept", ok, err)
	}
}

func TestMarkerPersistenceOnFailure(t *testing.T) {
	ctx := context.Background()

	t.Run("ready keeps old table on write error", func(t *testing.T) {
		st := &markerStore{}
		st.seed(t, ReadyWakesKey, map[string]readyMarker{"todo-old": {Key: "old", At: time.Now()}})
		b := New(func() Store { return st }, t.Logf)
		st.failPut = true
		b.RememberReady(ctx, []Delivered{NewDelivered("todo-new", "new", "main")})
		if ok, _ := b.ReadyRecorded(ctx, "todo-new", "new"); ok {
			t.Fatal("new marker published despite failed save")
		}
		if ok, _ := b.ReadyRecorded(ctx, "todo-old", "old"); !ok {
			t.Fatal("old marker lost after failed save")
		}
	})

	t.Run("merge keeps old table on write error", func(t *testing.T) {
		st := &markerStore{}
		oldKey := MergeKey("todo-old", "https://example/pr/1", "")
		st.seed(t, MergeWakesKey, map[string]mergeMarker{oldKey: {TodoID: "todo-old"}})
		b := New(func() Store { return st }, t.Logf)
		st.failPut = true
		b.RememberMerged(ctx, []Merge{NewMerge("todo-new", "https://example/pr/2", "", nil)})
		newKey := MergeKey("todo-new", "https://example/pr/2", "")
		if ok, _ := b.MergeRecorded(ctx, newKey); ok {
			t.Fatal("new marker published despite failed save")
		}
		if ok, _ := b.MergeRecorded(ctx, oldKey); !ok {
			t.Fatal("old marker lost after failed save")
		}
	})

	t.Run("parents keep old table on write error", func(t *testing.T) {
		st := &markerStore{}
		st.seed(t, ParentWakesKey, map[string]parentMarker{"todo-old": {Key: "old"}})
		b := New(func() Store { return st }, t.Logf)
		st.failPut = true
		b.RememberParents(ctx, []Delivered{NewDelivered("todo-new", "new", "")})
		if ok, _ := b.ParentRecorded(ctx, "todo-new", "new"); ok {
			t.Fatal("new marker published despite failed save")
		}
		if ok, _ := b.ParentRecorded(ctx, "todo-old", "old"); !ok {
			t.Fatal("old marker lost after failed save")
		}
	})

	t.Run("covered keeps new marker in memory on write error", func(t *testing.T) {
		st := &markerStore{}
		b := New(func() Store { return st }, t.Logf)
		st.failPut = true
		marker := db.CoveredByWakeMarker{Key: "episode-1", At: time.Now()}
		if err := b.RememberCovered(ctx, marker); err == nil {
			t.Fatal("expected persistence error")
		}
		if ok, err := b.CoveredRecorded(ctx, "episode-1"); err != nil || !ok {
			t.Fatalf("covered marker recorded=%v err=%v, want retained in memory", ok, err)
		}
	})
}
