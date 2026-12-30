package local

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/nodeproto"
)

type blockingManagedHost struct {
	entered chan struct{}
	release chan struct{}
	guards  atomic.Int32
	once    sync.Once
}

func (h *blockingManagedHost) RealPath(p string) (string, error) { return realPath(p), nil }
func (h *blockingManagedHost) VisiblePath(p string) string       { return p }
func (h *blockingManagedHost) OffLimitsResolved(string) error    { return nil }
func (h *blockingManagedHost) SessionScopeAllows(string) bool    { return true }
func (h *blockingManagedHost) HomeSpelling(string) string        { return "" }
func (h *blockingManagedHost) GuardAgentDirectory(_ context.Context, _ string) error {
	if h.guards.Add(1) == 1 {
		h.once.Do(func() { close(h.entered) })
		<-h.release
	}
	return nil
}

// Two Service instances share the long-lived State lock, as the root does across RPC calls: the second preparation
// waits for the first, then reuses the directory it created.
func TestPrepareScratchSharesLockAcrossServices(t *testing.T) {
	home := workspaceTemp(t)
	dir := home + "/.persona"
	state := &State{}
	host := &blockingManagedHost{entered: make(chan struct{}), release: make(chan struct{})}
	first := &Service{state: state, home: home, dir: dir}
	second := &Service{state: state, home: home, dir: dir}

	run := func(s *Service, result chan<- nodeproto.ScratchWorkspaceResult, err chan<- error) {
		got, e := s.PrepareScratch(context.Background(), host, nodeproto.ScratchWorkspaceRequest{TodoID: "todo_shared1"})
		result <- got
		err <- e
	}
	results := make(chan nodeproto.ScratchWorkspaceResult, 2)
	errs := make(chan error, 2)
	go run(first, results, errs)
	<-host.entered
	go run(second, results, errs)

	if state.scratchMu.TryLock() {
		t.Fatal("scratch lock was not held while the first preparation was in its guard")
	}

	close(host.release)
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	var created, reused int
	for range 2 {
		got := <-results
		if got.Created {
			created++
		}
		if got.Reused {
			reused++
		}
	}
	if created != 1 || reused != 1 {
		t.Fatalf("created=%d reused=%d, want one of each", created, reused)
	}
}
