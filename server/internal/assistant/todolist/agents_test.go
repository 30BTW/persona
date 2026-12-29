package todolist

import (
	"context"
	"errors"
	"testing"
)

type fakeWorkStore struct {
	linked   map[[2]string]bool
	calls    [][2]string
	legacy   int
	err      error
	errByKey map[[2]string]error
}

var errFakeNotLinked = errors.New("not linked")

func (f *fakeWorkStore) StartTodoWorkForAgent(_ context.Context, _, machineID, sessionID string) error {
	key := [2]string{machineID, sessionID}
	f.calls = append(f.calls, key)
	if f.err != nil {
		return f.err
	}
	if err, ok := f.errByKey[key]; ok {
		return err
	}
	if f.linked[key] {
		return nil
	}
	return errFakeNotLinked
}

func (f *fakeWorkStore) StartTodoWork(_ context.Context, _ string) error {
	f.legacy++
	return f.err
}

func TestStartTodoWorkMachineAliasAndMembershipGuard(t *testing.T) {
	ctx := context.Background()
	isNotLinked := func(err error) bool { return errors.Is(err, errFakeNotLinked) }
	canon := func(m string) string {
		if m == "old-box" || m == "box-alias" {
			return "box"
		}
		return m
	}

	// Reverse alias: persisted DB row uses old-box while canonical(old-box)=="box".
	// Raw lookup succeeds directly without losing the persisted machine ID.
	stReverse := &fakeWorkStore{linked: map[[2]string]bool{{"old-box", "s1"}: true}}
	if !StartTodoWork(ctx, stReverse, "t1", "old-box", "s1", canon, isNotLinked, nil) {
		t.Fatal("reverse alias returned false, want true")
	}
	if len(stReverse.calls) != 1 || stReverse.calls[0] != [2]string{"old-box", "s1"} {
		t.Fatalf("reverse alias calls = %v, want [[old-box s1]]", stReverse.calls)
	}

	// Forward alias: caller passes box-alias while persisted DB row uses canonical "box".
	stForward := &fakeWorkStore{linked: map[[2]string]bool{{"box", "s1"}: true}}
	if !StartTodoWork(ctx, stForward, "t1", "box-alias", "s1", canon, isNotLinked, nil) {
		t.Fatal("forward alias returned false, want true")
	}
	if len(stForward.calls) != 2 || stForward.calls[0] != [2]string{"box-alias", "s1"} || stForward.calls[1] != [2]string{"box", "s1"} {
		t.Fatalf("forward alias calls = %v, want [[box-alias s1] [box s1]]", stForward.calls)
	}

	// Unlinked agent returns false and logs nothing so taskWorks aborts all downstream side effects.
	stUnlinked := &fakeWorkStore{linked: map[[2]string]bool{}}
	logged := 0
	logf := func(string, ...any) { logged++ }
	if StartTodoWork(ctx, stUnlinked, "t1", "box", "s1", canon, isNotLinked, logf) {
		t.Fatal("unlinked returned true, want false")
	}
	if stUnlinked.legacy != 0 || logged != 0 {
		t.Fatalf("unlinked must never fall back or log: legacy=%d logged=%d", stUnlinked.legacy, logged)
	}

	// Transient store error on the raw lookup does not retry canonical and returns true after logging.
	dbErr := errors.New("connection reset")
	stErr := &fakeWorkStore{err: dbErr}
	if !StartTodoWork(ctx, stErr, "t1", "box-alias", "s1", canon, isNotLinked, logf) || logged != 1 {
		t.Fatalf("db error logged=%d, want 1", logged)
	}
	if len(stErr.calls) != 1 || stErr.calls[0] != [2]string{"box-alias", "s1"} {
		t.Fatalf("raw transient error must not retry canonical: calls=%v", stErr.calls)
	}

	// Forward alias: raw returns notLinked, canonical fallback hits a transient DB error.
	// Must log and return true instead of misclassifying the transient error as unlinked.
	stRetryErr := &fakeWorkStore{errByKey: map[[2]string]error{{"box", "s1"}: dbErr}}
	if !StartTodoWork(ctx, stRetryErr, "t1", "box-alias", "s1", canon, isNotLinked, logf) || logged != 2 {
		t.Fatalf("canonical fallback transient error logged=%d, want 2", logged)
	}
	if len(stRetryErr.calls) != 2 || stRetryErr.calls[0] != [2]string{"box-alias", "s1"} || stRetryErr.calls[1] != [2]string{"box", "s1"} {
		t.Fatalf("canonical fallback error calls=%v, want [[box-alias s1] [box s1]]", stRetryErr.calls)
	}
}
