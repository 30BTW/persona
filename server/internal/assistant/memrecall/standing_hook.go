package memrecall

import (
	"context"
	"sync"
)

type standingHookKey struct{}

type standingHook struct {
	mu          sync.Mutex
	section     string
	scope       string
	confirmed   bool
	recorded    bool
	cacheSeen   bool
	cacheHealth bool
	deferCommit bool
	commit      func()
}

// WithStandingTracker attaches a per-read standing-section tracker to ctx so
// BatchCache.Cached and standing memory assembly can report the rendered standing
// section, its canonical visibility scope key, and whether an empty result was
// confirmed by a healthy read.
func WithStandingTracker(ctx context.Context) context.Context {
	return context.WithValue(ctx, standingHookKey{}, &standingHook{})
}

// EnsureStandingTracker returns ctx unchanged when it already carries a standing
// tracker, or attaches a fresh tracker so callers outside ResolveStanding still
// capture source and cache health for the current read.
func EnsureStandingTracker(ctx context.Context) context.Context {
	if standingHookOf(ctx) != nil {
		return ctx
	}
	return WithStandingTracker(ctx)
}

// RecordStandingReadFailure records a non-cache source read error on ctx's
// standing tracker so an empty batch from a failed read is never treated as a
// confirmed empty standing set.
func RecordStandingReadFailure(ctx context.Context) {
	recordCacheHealth(ctx, false)
}

// StandingEmptyConfirmed reports whether the standing tracker on ctx recorded an
// empty read that is confirmed healthy (noExtension is true, no source/cache
// health failure was recorded, or the cache read reported healthy).
func StandingEmptyConfirmed(ctx context.Context, noExtension bool) bool {
	if noExtension {
		return true
	}
	if h := standingHookOf(ctx); h != nil {
		h.mu.Lock()
		defer h.mu.Unlock()
		return !h.cacheSeen || h.cacheHealth
	}
	return false
}

func standingHookOf(ctx context.Context) *standingHook {
	if ctx == nil {
		return nil
	}
	h, _ := ctx.Value(standingHookKey{}).(*standingHook)
	return h
}

func recordCacheHealth(ctx context.Context, healthy bool) {
	if h := standingHookOf(ctx); h != nil {
		h.mu.Lock()
		h.cacheSeen = true
		h.cacheHealth = healthy
		h.mu.Unlock()
	}
}

// ReportStanding records an explicit standing section outcome (such as caller-denied empty)
// on ctx and returns section unchanged.
func ReportStanding(ctx context.Context, section string, confirmedEmpty bool) string {
	return ReportStandingScoped(ctx, section, "", confirmedEmpty)
}

// ReportStandingScoped records an explicit standing section outcome together with its
// visibility scope key on ctx and returns section unchanged.
func ReportStandingScoped(ctx context.Context, section, scope string, confirmedEmpty bool) string {
	if h := standingHookOf(ctx); h != nil {
		h.mu.Lock()
		h.section = section
		h.scope = scope
		h.confirmed = section == "" && confirmedEmpty
		h.recorded = true
		h.mu.Unlock()
	}
	return section
}

// ReportStandingFromCache records section and visibility scope key on ctx and returns section
// unchanged. When section is empty, confirmedEmpty is true only if noExtension is true, or
// BatchCache reported a healthy (!failed) read, or no BatchCache was involved.
func ReportStandingFromCache(ctx context.Context, section, scope string, noExtension bool) string {
	if h := standingHookOf(ctx); h != nil {
		h.mu.Lock()
		confirmed := false
		if section == "" {
			confirmed = noExtension || !h.cacheSeen || h.cacheHealth
		}
		h.section = section
		h.scope = scope
		h.confirmed = confirmed
		h.recorded = true
		h.mu.Unlock()
	}
	return section
}

// ReadStandingOutcome returns the standing section, visibility scope key, and confirmedEmpty
// state recorded on ctx.
func ReadStandingOutcome(ctx context.Context) (section, scope string, confirmedEmpty, recorded bool) {
	if h := standingHookOf(ctx); h != nil {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.section, h.scope, h.confirmed, h.recorded
	}
	return "", "", false, false
}

// CommitStanding runs commit immediately for direct callers, or defers it on
// ctx's standing tracker when deferred-commit mode is active (such as bounded
// stand-in resolution) so pin state mutates only if the caller adopts the result.
func CommitStanding(ctx context.Context, commit func()) {
	if commit == nil {
		return
	}
	if h := standingHookOf(ctx); h != nil {
		h.mu.Lock()
		if h.deferCommit {
			h.commit = commit
			h.mu.Unlock()
			return
		}
		h.mu.Unlock()
	}
	commit()
}

// ResolveStanding runs render with a fresh standing tracker on ctx and returns the
// live-filtered standing section, its visibility scope key, and whether an empty result
// was confirmed healthy/denied.
func ResolveStanding(ctx context.Context, render func(context.Context) string) (section, scope string, confirmedEmpty bool) {
	tracked := WithStandingTracker(ctx)
	section = render(tracked)
	sec, sc, confirmed, recorded := ReadStandingOutcome(tracked)
	if recorded {
		return sec, sc, confirmed
	}
	return section, "", section == ""
}

// ResolveStandingCommit runs render with a fresh deferred-commit standing tracker
// on ctx and returns the live-filtered standing section, visibility scope key,
// confirmedEmpty status, and any deferred commit callback. The caller must invoke
// commit only when adopting the rendered result.
func ResolveStandingCommit(ctx context.Context, render func(context.Context) string) (section, scope string, confirmedEmpty bool, commit func()) {
	h := &standingHook{deferCommit: true}
	tracked := context.WithValue(ctx, standingHookKey{}, h)
	section = render(tracked)
	h.mu.Lock()
	commit = h.commit
	if h.recorded {
		sec, sc, confirmed := h.section, h.scope, h.confirmed
		h.mu.Unlock()
		return sec, sc, confirmed, commit
	}
	h.mu.Unlock()
	return section, "", section == "", commit
}
