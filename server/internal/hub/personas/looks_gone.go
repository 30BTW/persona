package personas

import (
	"context"
	"slices"
	"sync"
)

// LooksGone keeps the removal notifications that arrived while hub writes were paused. Its mutex protects only that
// list: resume takes the list and releases the lock before reading the choice or the available looks.
type LooksGone[L any] struct {
	mu      sync.Mutex
	pending []string
}

// LooksGoneEnv is the hub adapter for one check: whether settings exist, write-quiesce admission, the current choice,
// the currently served looks and the effect of choosing the default. The decision stays here. Looks is called at most
// once and the same list is used to decide whether the chosen look is gone and to store the fallback.
type LooksGoneEnv[L any] = looksGoneEnv[L]

type looksGoneEnv[L any] struct {
	Enabled       bool
	BeginOrDefer  func(onPaused func()) bool
	End           func()
	Choice        func(ctx context.Context) (id string, found bool, err error)
	Looks         func() []L
	ID            func(look L) string
	ChooseDefault func(ctx context.Context, looks []L) error
	Logf          func(format string, args ...any)
}

func (g *LooksGone[L]) deferIDs(ids []string) {
	g.mu.Lock()
	g.pending = append(g.pending, ids...)
	g.mu.Unlock()
}

// TakePending removes and returns the ids waiting for resume. The caller runs the check without holding g.mu.
func (g *LooksGone[L]) TakePending() []string {
	g.mu.Lock()
	ids := g.pending
	g.pending = nil
	g.mu.Unlock()
	return ids
}

// Check handles one extension-look removal. A read failure or a look that is available again leaves the user's
// current choice untouched. Writes paused by a snapshot leave the ids pending for the resume pass.
func (g *LooksGone[L]) Check(ctx context.Context, ids []string, env LooksGoneEnv[L]) {
	if !env.Enabled {
		return
	}
	if !env.BeginOrDefer(func() { g.deferIDs(ids) }) {
		return
	}
	defer env.End()
	chosen, found, err := env.Choice(ctx)
	if err != nil {
		if env.Logf != nil {
			env.Logf("look: read choice after removal: %v", err)
		}
		return
	}
	if !found || !slices.Contains(ids, chosen) {
		return
	}
	looks := env.Looks()
	if slices.ContainsFunc(looks, func(v L) bool { return env.ID(v) == chosen }) {
		return
	}
	if err := env.ChooseDefault(ctx, looks); err != nil && env.Logf != nil {
		env.Logf("look: back to the default after %s went: %v", chosen, err)
	}
}
