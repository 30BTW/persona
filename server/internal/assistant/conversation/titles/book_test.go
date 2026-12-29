package titles

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

type fakeStore struct {
	mu       sync.Mutex
	data     map[string]any
	readErr  error
	writeErr error
	puts     int
}

func (f *fakeStore) Setting(_ context.Context, key string, out any) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.readErr != nil {
		return false, f.readErr
	}
	if m, ok := f.data[key]; ok {
		if dst, ok := out.(*map[string]*record); ok {
			*dst = m.(map[string]*record)
		}
		return true, nil
	}
	return false, nil
}

func (f *fakeStore) PutSetting(_ context.Context, key string, v any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.puts++
	if f.writeErr != nil {
		return f.writeErr
	}
	if f.data == nil {
		f.data = map[string]any{}
	}
	f.data[key] = v
	return nil
}

type fakeCore struct{ st *fakeStore }

func (c fakeCore) Store() Store        { return c.st }
func (c fakeCore) Logf(string, ...any) {}

func newBook(st *fakeStore) *Book {
	b := &Book{}
	b.Bind(fakeCore{st: st})
	return b
}

func TestBookSetSnapshotAndCached(t *testing.T) {
	st := &fakeStore{}
	b := newBook(st)
	if views, ok := b.Snapshot(); !ok || len(views) != 0 {
		t.Fatalf("empty snapshot = %+v ok=%v", views, ok)
	}
	if !b.Set("mac", "c1", "My title", "user") {
		t.Fatal("Set should store")
	}
	views, ok := b.Snapshot()
	if !ok || views["c1"].Title() != "My title" || views["c1"].MachineID() != "mac" {
		t.Fatalf("snapshot = %+v ok=%v", views, ok)
	}
	if v, ok := b.Cached("c1"); !ok || v.Title() != "My title" {
		t.Fatalf("cached = %+v %v", v, ok)
	}
	if by, _ := b.Of("c1"); by != "user" {
		t.Fatalf("By = %q", by)
	}
}

func TestBookLoadFailureDoesNotOverwrite(t *testing.T) {
	st := &fakeStore{readErr: errors.New("db down")}
	b := newBook(st)
	if b.Set("m", "c", "x", "user") {
		t.Fatal("Set must fail when the store cannot be read")
	}
	if b.Loaded() {
		t.Fatal("book must stay unloaded after a failed read")
	}
	if st.puts != 0 {
		t.Fatalf("failed read must not save, puts=%d", st.puts)
	}
}

func TestConsumeRefinementRestoresOnSaveFailure(t *testing.T) {
	st := &fakeStore{writeErr: errors.New("write failed")}
	b := newBook(st)
	if !b.Set("m", "c", "old", auto) {
		t.Fatal("seed")
	}
	b.mu.Lock()
	rec := b.m["c"]
	rec.By = auto
	rec.Refine = true
	b.mu.Unlock()
	turn, began := b.Begin("c", nil)
	if !began || !turn.Refining() {
		t.Fatalf("began=%v refining=%v", began, turn.Refining())
	}
	if b.ConsumeRefinement(turn) {
		t.Fatal("ConsumeRefinement must fail when the save fails")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !rec.Refine {
		t.Fatal("Refine must be restored after a failed save")
	}
}

func TestCommitAutoRejectsChangedRecord(t *testing.T) {
	st := &fakeStore{}
	b := newBook(st)
	b.InsertPending("m", "c", time.Now(), nil)
	turn, began := b.Begin("c", nil)
	if !began {
		t.Fatal("begin")
	}
	if !b.Set("m", "c", "user rename", "user") {
		t.Fatal("user set")
	}
	if b.CommitAuto(turn, "auto title", true, true, false) {
		t.Fatal("commit must be rejected after a user rename")
	}
}

func TestFixedTitlePublishedForExistingRecord(t *testing.T) {
	st := &fakeStore{}
	b := newBook(st)
	if !b.Fixed("m", "c", time.Now(), "scheduled", "task name", time.UTC, false) {
		t.Fatal("fixed first")
	}
	if !b.Fixed("m", "c", time.Now(), "scheduled", "task name", time.UTC, false) {
		t.Fatal("fixed again on an existing record must still report publish")
	}
}
