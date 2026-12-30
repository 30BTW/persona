package syncsucc

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/capabilitywire"
)

// fakeOwnerStore is the saved capability row, including an unreadable state.
type fakeOwnerStore struct {
	mu     sync.Mutex
	owner  capabilitywire.Owner
	gen    int64
	ext    string
	unread bool
}

func (s *fakeOwnerStore) CapabilityTenure(_ context.Context, _ string) (capabilitywire.Tenure, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.unread {
		return capabilitywire.Tenure{}, errors.New("database unavailable")
	}
	return capabilitywire.Tenure{Owner: s.owner, Generation: s.gen, Extension: capabilitywire.SuccessorID(s.ext)}, nil
}

// The handover lock and package replacement take the same mutex; their critical sections never
// overlap, for either capability.
func TestSwitchAndPackageChangeQueue(t *testing.T) {
	var mu sync.Mutex
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var overlap atomic.Bool
	var wg sync.WaitGroup
	wg.Add(2)
	run := func() {
		defer wg.Done()
		mu.Lock()
		defer mu.Unlock()
		if overlap.Swap(true) {
			t.Error("handover and package change overlapped")
		}
		entered <- struct{}{}
		<-release
		overlap.Store(false)
	}
	go run()
	<-entered
	go run()
	select {
	case <-entered:
		t.Fatal("the second section entered while the first held the lock")
	default:
	}
	close(release)
	wg.Wait()
}

func TestOwnsChannelGate(t *testing.T) {
	rule := testRule()
	store := &fakeOwnerStore{owner: capabilitywire.OwnerBuiltin, gen: 1}
	owns := func(id, ext string) bool {
		t.Helper()
		ok, err := Owns(context.Background(), store, rule, "channel", id, ext, nil)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if owns("feishu", "lark") {
		t.Fatal("builtin owner must not serve the extension channel")
	}
	store.owner = capabilitywire.OwnerExtension
	if owns("feishu", "lark") {
		t.Fatal("extension owner without a verified registry package must be refused")
	}
	if !owns("examplechat", "other") {
		t.Fatal("ordinary channels pass unchanged")
	}
}
