package kbtools

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extmgr/memoryhost"
	"github.com/nwverse/persona/server/internal/extwire"
)

func MergeProviderReads(reads []extmgr.MemorySourceRead) memoryapp.Merged {
	sources := make([]memoryapp.SourceRead, 0, len(reads))
	for _, r := range reads {
		sources = append(sources, memoryapp.ReadSource(r.Extension, r.Contribution, r.Dataset, r.Name, r.Pages, r.Drops, r.SceneMatched, r.Err != nil))
	}
	return memoryapp.MergeSources(sources)
}

// FailedSourceReads counts provider contributions that failed in one merged read; logs keep only this count, never
// contribution names or error text tied to a source.
func FailedSourceReads(reads []extmgr.MemorySourceRead) int {
	failed := 0
	for _, r := range reads {
		if r.Err != nil {
			failed++
		}
	}
	return failed
}

// SceneQueryAllowed screens outbound queries before either scene or unified recall.
func SceneQueryAllowed(query, space string) bool {
	return !strings.HasPrefix(space, "guest-") && (query == "" || memoryQueryAllowed(query))
}

func ReadScene(ctx context.Context, provider interface{ MemorySourcesGeneration() uint64 }, scene memoryapp.Scene, auto bool, pool memoryapp.Merged) memoryapp.Merged {
	pool = pool.ForScene(scene)
	reader, ok := provider.(interface {
		MemorySceneReads(context.Context, extmgr.MemoryReadBounds, wire.MemoryEntriesParams) []extmgr.MemorySourceRead
	})
	if !ok {
		return pool
	}
	if ctx.Err() != nil {
		return memoryapp.Merged{}
	}
	gen := provider.MemorySourcesGeneration()
	configured := memoryapp.SceneConfigured(provider)
	if configured || pool.Generation() != nil && *pool.Generation() != gen {
		pool = memoryapp.Merged{}
	}
	params := scene.Request(auto)
	if !SceneQueryAllowed(params.Query, params.Space) {
		return pool
	}
	timeout := 350 * time.Millisecond
	if configured {
		if params.Query == "" {
			return pool
		}
		timeout = semanticSearchTimeout
	}
	readCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	reads := reader.MemorySceneReads(readCtx, extmgr.DefaultMemoryReadBounds(), params)
	if gen != provider.MemorySourcesGeneration() || ctx.Err() != nil || slices.ContainsFunc(reads, extmgr.MemorySourceRead.Revoked) {
		return memoryapp.Merged{}
	}
	if readCtx.Err() == context.DeadlineExceeded {
		return pool
	}
	if !slices.ContainsFunc(reads, func(r extmgr.MemorySourceRead) bool { return r.Err == nil && len(r.Pages) > 0 }) {
		return pool
	}
	return MergeProviderReads(reads).WithPool(pool, gen, scene)
}

// IsRecallUnsupported reports whether err signals a provider without memory.recall support.
func IsRecallUnsupported(err error) bool {
	return errors.Is(err, extmgr.ErrMemoryMethodUndeclared) || errors.Is(err, extmgr.ErrMemoryMethodUnknown)
}

// IsActiveRecallUnsupported reports whether err signals no active recall provider or method.
func IsActiveRecallUnsupported(err error) bool {
	return IsRecallUnsupported(err) || errors.Is(err, extmgr.ErrMemoryProviderMissing)
}

// ReadTrustedEntries loads server-side trusted entries for direct recall
// validity verification, preserving per-source (source, entryID) records
// without cross-source deduplication. When provider is scene-configured, it
// reads live entries for scene via MemorySceneReads; otherwise it delegates to
// loadBatch. Any missing provider, cancelled context, or failed read returns
// (nil, false) so callers fail closed.
func ReadTrustedEntries(ctx context.Context, provider any, scene memoryapp.Scene, loadBatch func(context.Context) ([]memoryapp.Entry, bool)) ([]memoryapp.Entry, bool) {
	if ctx == nil || ctx.Err() != nil || provider == nil {
		return nil, false
	}
	if memoryapp.SceneConfigured(provider) {
		return ReadSceneTrusted(ctx, provider, scene)
	}
	if loadBatch == nil {
		return nil, false
	}
	return loadBatch(ctx)
}

// ReadTrustedIndex loads a pre-indexed (source, entryID) to-do index for
// direct recall validity verification without cross-source deduplication. When
// provider is scene-configured, it builds the index from live MemorySceneReads;
// otherwise it delegates to loadBatch for O(1) warm-cache reuse.
func ReadTrustedIndex(ctx context.Context, provider any, scene memoryapp.Scene, loadBatch func(context.Context) (*memoryapp.RecallTodoIndex, bool)) (*memoryapp.RecallTodoIndex, bool) {
	if ctx == nil || ctx.Err() != nil || provider == nil {
		return nil, false
	}
	if memoryapp.SceneConfigured(provider) {
		return ReadSceneTrustedIndex(ctx, provider, scene)
	}
	if loadBatch == nil {
		return nil, false
	}
	return loadBatch(ctx)
}

// ReadSceneTrusted reads trusted entries from a scene-configured provider via
// MemorySceneReads without cross-source deduplication or observation dropping.
// Returns (entries, true) only when the read completes cleanly without timeout,
// generation drift, revocation, or source errors.
func ReadSceneTrusted(ctx context.Context, provider any, scene memoryapp.Scene) ([]memoryapp.Entry, bool) {
	sources, ok := readSceneTrustedSources(ctx, provider, scene)
	if !ok {
		return nil, false
	}
	return memoryapp.MergeTrustedSources(sources), true
}

// ReadSceneTrustedIndex reads live scene sources and builds a (source, entryID)
// to-do index directly without cross-source deduplication.
func ReadSceneTrustedIndex(ctx context.Context, provider any, scene memoryapp.Scene) (*memoryapp.RecallTodoIndex, bool) {
	sources, ok := readSceneTrustedSources(ctx, provider, scene)
	if !ok {
		return nil, false
	}
	return memoryapp.MergeTrustedIndex(sources), true
}

func readSceneTrustedSources(ctx context.Context, provider any, scene memoryapp.Scene) ([]memoryapp.SourceRead, bool) {
	if ctx == nil || ctx.Err() != nil || provider == nil {
		return nil, false
	}
	reader, ok := provider.(interface {
		MemorySceneReads(context.Context, extmgr.MemoryReadBounds, wire.MemoryEntriesParams) []extmgr.MemorySourceRead
	})
	if !ok {
		return nil, false
	}
	versioned, hasGen := provider.(interface{ MemorySourcesGeneration() uint64 })
	var gen uint64
	if hasGen {
		gen = versioned.MemorySourcesGeneration()
	}
	params := scene.Request(false)
	if params.Query == "" || !SceneQueryAllowed(params.Query, params.Space) {
		return nil, false
	}
	readCtx, cancel := context.WithTimeout(ctx, semanticSearchTimeout)
	defer cancel()
	reads := reader.MemorySceneReads(readCtx, extmgr.DefaultMemoryReadBounds(), params)
	if ctx.Err() != nil || readCtx.Err() != nil || len(reads) == 0 {
		return nil, false
	}
	if hasGen && versioned.MemorySourcesGeneration() != gen {
		return nil, false
	}
	sources := make([]memoryapp.SourceRead, 0, len(reads))
	for _, r := range reads {
		if r.Err != nil || r.Revoked() {
			return nil, false
		}
		sources = append(sources, memoryapp.ReadSource(r.Extension, r.Contribution, r.Dataset, r.Name, r.Pages, r.Drops, r.SceneMatched, false))
	}
	return sources, true
}

// Automatic reads require complete results. Only a screened personal main turn may include owner-only entries.
// timeoutScope attributes a caller budget to its independent timeout backoff; empty leaves the read exempt.
func recallPrimaryFacts(ctx context.Context, reader memorySearchReader, p wire.MemoryEntriesParams, includeAssistantOnly bool, timeoutScope extwire.MemoryTimeoutScope) (memoryapp.Merged, bool) {
	reads := primaryFactReads(ctx, reader, p, includeAssistantOnly, timeoutScope, "")
	return mergePrimaryRecall(ctx, reads, true)
}

func primaryFactReads(ctx context.Context, reader memorySearchReader, p wire.MemoryEntriesParams, includeAssistantOnly bool, timeoutScope extwire.MemoryTimeoutScope, fallback string) []extmgr.MemorySourceRead {
	p.Query = memoryapp.TurnEntityQuery(p.Query)
	if ctx.Err() != nil || !memoryQueryAllowed(p.Query) {
		return nil
	}
	bounds := extmgr.DefaultMemoryReadBounds()
	bounds.TotalMost, bounds.AnswerMost, bounds.MaxPages = 256<<10, 128<<10, 0
	bounds.TimeoutScope = timeoutScope
	if p.AllSharedProjects {
		bounds.WorkerFallbackProject, bounds.EngineTimeout = fallback, memoryapp.SharedSearchTimeout
	}
	reads := reader.PrimaryMemorySceneReads(ctx, bounds, p, includeAssistantOnly)
	classifyPrimaryReads(ctx, reads)
	return reads
}

// classifyPrimaryReads records the dominant provider-read reason for the
// automatic-injection trace. It inspects error classes and result shapes only,
// never query or entry content.
func classifyPrimaryReads(ctx context.Context, reads []extmgr.MemorySourceRead) {
	if injectTraceFrom(ctx) == nil {
		return
	}
	switch {
	case ctx.Err() == context.DeadlineExceeded:
		noteInjectReason(ctx, injectTimeout)
	case slices.ContainsFunc(reads, func(r extmgr.MemorySourceRead) bool {
		return errors.Is(r.Err, memoryhost.ErrSourceBackoff)
	}):
		noteInjectReason(ctx, injectSourceBackoff)
	case slices.ContainsFunc(reads, func(r extmgr.MemorySourceRead) bool {
		return r.Err != nil
	}):
		noteInjectReason(ctx, injectSourceUnavailable)
	case len(reads) == 0:
		noteInjectReason(ctx, injectSourceUnavailable)
	case !hasReturnedEntries(reads):
		// A healthy source that answered with no entries is a confirmed empty
		// result, distinct from a failed or incomplete strict read.
		noteInjectReason(ctx, injectSourceEmpty)
	}
}

func hasReturnedEntries(reads []extmgr.MemorySourceRead) bool {
	for _, r := range reads {
		for _, page := range r.Pages {
			if len(page.Entries) > 0 {
				return true
			}
		}
	}
	return false
}

func mergePrimaryRecall(ctx context.Context, reads []extmgr.MemorySourceRead, strict bool) (memoryapp.Merged, bool) {
	if ctx.Err() != nil || len(reads) == 0 {
		return memoryapp.Merged{}, false
	}
	sources := make([]memoryapp.SourceRead, 0, len(reads))
	for _, r := range reads {
		if strict && (r.Err != nil || !r.SceneMatched || len(r.Drops) > 0 || len(r.Pages) == 0 || slices.ContainsFunc(r.Pages, func(page wire.MemoryEntriesResult) bool { return !page.Tagged })) {
			return memoryapp.Merged{}, false
		}
		sources = append(sources, memoryapp.ReadSource(r.Extension, r.Contribution, r.Dataset, r.Name, r.Pages, r.Drops, r.SceneMatched, r.Err != nil))
	}
	merged := memoryapp.MergeSearchSources(sources)
	return merged, !strict || merged.Tagged() && len(merged.SemanticDrops()) == 0
}
