package main

import (
	"errors"
	"testing"
)

func TestRecordForStaleClientDoesNotOverwriteCurrentStatus(t *testing.T) {
	a := newApp()
	old := a.client

	// The current snapshot records a failure.
	a.recordFor(old, errors.New("first failure"))
	a.mu.RLock()
	if a.lastErr == nil {
		a.mu.RUnlock()
		t.Fatal("expected the current client error to be recorded")
	}
	a.mu.RUnlock()

	// A re-init replaces the client while an old request is still in flight.
	next := newClient("https://new.example", "secret")
	a.mu.Lock()
	a.client = next
	a.mu.Unlock()

	// The stale client's late success must not clear the current error.
	a.recordFor(old, nil)
	a.mu.RLock()
	staleCleared := a.lastErr == nil
	a.mu.RUnlock()
	if staleCleared {
		t.Fatal("stale client success overwrote the newer client status")
	}

	// The current client can still update status normally.
	a.recordFor(next, nil)
	a.mu.RLock()
	currentCleared := a.lastErr == nil
	a.mu.RUnlock()
	if !currentCleared {
		t.Fatal("current client success did not clear its own error")
	}
}
