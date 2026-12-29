package devicelist

import (
	"context"
	"sync"
)

type snapshot[T any] struct {
	reply  T
	err    error
	cached bool
}

// Memo shares an inventory within a request. Its zero value starts without a snapshot.
type Memo[T any] struct {
	once      sync.Once
	first     snapshot[T]
	checkOnce sync.Once
	checked   snapshot[T]
}

// SeededMemo shares an inventory already read by the caller.
func SeededMemo[T any](reply T) *Memo[T] {
	m := &Memo[T]{}
	m.once.Do(func() { m.first.reply = reply })
	return m
}

// MemoKey is the context key for a request-scoped Memo[T].
type MemoKey[T any] struct{}

// MemoFrom returns the request-scoped memo stored in ctx, if any.
func MemoFrom[T any](ctx context.Context) *Memo[T] {
	m, _ := ctx.Value(MemoKey[T]{}).(*Memo[T])
	return m
}

// WithMemo attaches a fresh request-scoped Memo[T] to ctx.
func WithMemo[T any](ctx context.Context) context.Context {
	return context.WithValue(ctx, MemoKey[T]{}, new(Memo[T]))
}

// WithSeededMemo attaches a request-scoped Memo[T] seeded with reply to ctx.
func WithSeededMemo[T any](ctx context.Context, reply T) context.Context {
	return context.WithValue(ctx, MemoKey[T]{}, SeededMemo(reply))
}

// WithoutMemo clears any request-scoped Memo[T] from ctx.
func WithoutMemo[T any](ctx context.Context) context.Context {
	if MemoFrom[T](ctx) == nil {
		return ctx
	}
	return context.WithValue(ctx, MemoKey[T]{}, nil)
}

// ReadWithMemo reads through ctx's request-scoped Memo[T] when present, or directly from c.
func ReadWithMemo[T any](ctx context.Context, c *Cache[T], fetch func(context.Context) (T, error)) (T, error) {
	if m := MemoFrom[T](ctx); m != nil {
		return m.Read(ctx, c, fetch)
	}
	return c.Read(ctx, fetch)
}

// Read reuses a fetched snapshot across the request. If LiveContext is used after a
// cache hit, it shares one recheck instead. An ordinary display read keeps its original view.
func (m *Memo[T]) Read(ctx context.Context, c *Cache[T], fetch func(context.Context) (T, error)) (T, error) {
	m.once.Do(func() { m.first.reply, m.first.err, m.first.cached = c.read(ctx, fetch) })
	if !m.first.cached || !c.isLiveRead(ctx) {
		return m.first.reply, m.first.err
	}
	m.checkOnce.Do(func() { m.checked.reply, m.checked.err = c.Read(ctx, fetch) })
	return m.checked.reply, m.checked.err
}
