package briefs

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/db"
)

// orderStore holds the first durable state write while the second transition waits for the write lock, and records
// the last state that reached the store.
type orderStore struct {
	records.BriefStore
	armed   atomic.Bool
	calls   atomic.Int32
	first   chan struct{}
	second  chan struct{}
	release chan struct{}

	mu   sync.Mutex
	last json.RawMessage
}

func (s *orderStore) CreateTaskBrief(context.Context, db.TaskBriefRow) (bool, error) {
	return true, nil
}

func (s *orderStore) PutTaskBriefState(_ context.Context, _ string, state json.RawMessage, _ time.Time) (bool, error) {
	if s.armed.Load() {
		switch s.calls.Add(1) {
		case 1:
			close(s.first)
			<-s.release
		default:
			select {
			case <-s.second:
			default:
				close(s.second)
			}
		}
	}
	s.mu.Lock()
	s.last = append(json.RawMessage(nil), state...)
	s.mu.Unlock()
	return true, nil
}

func TestWritesSerializeDurableCommitOrder(t *testing.T) {
	st := &orderStore{first: make(chan struct{}), second: make(chan struct{}), release: make(chan struct{})}
	h := &fakeHost{store: st}
	b := New()
	if _, err := b.Create(context.Background(), h, BriefRecord{ID: "brief_order", Goal: "g"}, ""); err != nil {
		t.Fatal(err)
	}
	st.armed.Store(true)

	firstDone := make(chan struct{})
	go func() {
		_, _, _ = appendScope(context.Background(), b, h, "brief_order",
			BriefEvent{Kind: EventScope, Todo: "todo1", DoneWhen: []string{"older"}})
		close(firstDone)
	}()
	select {
	case <-st.first:
	case <-time.After(2 * time.Second):
		t.Fatal("first write did not enter the store")
	}

	secondDone := make(chan struct{})
	go func() {
		_, _, _ = appendScope(context.Background(), b, h, "brief_order",
			BriefEvent{Kind: EventScope, Todo: "todo1", DoneWhen: []string{"newer"}})
		close(secondDone)
	}()
	// The second transition must wait for the write lock rather than overwrite the paused first write.
	select {
	case <-st.second:
		t.Fatal("second writer entered the store while the first write was held")
	case <-time.After(50 * time.Millisecond):
	}

	close(st.release)
	select {
	case <-firstDone:
	case <-time.After(2 * time.Second):
		t.Fatal("first writer did not finish")
	}
	select {
	case <-secondDone:
	case <-time.After(2 * time.Second):
		t.Fatal("second writer did not finish")
	}

	var stored BriefState
	if err := json.Unmarshal(st.last, &stored); err != nil {
		t.Fatal(err)
	}
	if len(stored.Log) == 0 || stored.Log[len(stored.Log)-1].DoneWhen[0] != "newer" {
		t.Fatalf("older writer overwrote the newer durable scope: %+v", stored.Log)
	}
}
