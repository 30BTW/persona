package todolist

import (
	"context"
	"sync"
)

type sharedWorkKey struct{}

// sharedWork is what one read of a kept list has worked out, by name. now is the list's version in this process, without
// the database's part.
type sharedWork struct {
	now     func() Version
	mu      sync.Mutex
	results map[string]sharedResult
}

type sharedResult struct {
	answer any
	since  Version // now, before the work
}

// withSharedWork is ctx for one read of a kept list: checking the list and building a new one share what Once works out.
func (s Source) withSharedWork(ctx context.Context) context.Context {
	return context.WithValue(ctx, sharedWorkKey{}, &sharedWork{now: s.local, results: map[string]sharedResult{}})
}

// Once answers what work does, and does the work once in a read of a kept list. Checking the list does it to compare the
// answer with the one the list was built from; when the list no longer holds, building the new one is given that answer.
// It is not when this process wrote something after the work began, since the new list goes out under the revision of
// that write; nor when the work failed (whole is false) or a part of it is missing (RejectInput). name says what is
// worked out, and about what. Outside such a read the work is done each time.
func Once[T any](ctx context.Context, name string, work func() (answer T, whole bool)) T {
	shared, _ := ctx.Value(sharedWorkKey{}).(*sharedWork)
	if shared == nil {
		answer, _ := work()
		return answer
	}
	since := shared.now()
	shared.mu.Lock()
	kept, done := shared.results[name]
	shared.mu.Unlock()
	if done && kept.since == since {
		answer, _ := kept.answer.(T)
		return answer
	}
	answer, whole := work()
	if inputs, ok := InputsFromContext(ctx); whole && (!ok || !inputs.Incomplete()) {
		shared.mu.Lock()
		shared.results[name] = sharedResult{answer, since}
		shared.mu.Unlock()
	}
	return answer
}
