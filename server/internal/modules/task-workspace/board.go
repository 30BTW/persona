package taskworkspace

import (
	"context"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/nwverse/persona/server/internal/modapi"
)

const (
	defaultStaleAfter       = 72 * time.Hour
	boardEncodeCacheLimit   = 4
	boardRevisionCacheLimit = 16
)

type cachedBoardEncoding struct {
	ptr      *modapi.WorkspaceBoard
	snapshot modapi.WorkspaceBoard
	raw      []byte
	tag      string
}

type cachedBoardRevision struct {
	queryKey string
	revision string
	tag      string
}

// boardEncodingCache reuses the JSON bytes and weak ETag of *modapi.WorkspaceBoard pointers
// published by TodoPort.WorkspaceBoard, avoiding repeat marshaling and SHA-256 on 304 polls,
// and optionally maps (query, lightweight revision) pairs to their emitted ETag for zero-hydration
// early 304 responses.
//
// Immutability contract: TodoPort.WorkspaceBoard producers publish immutable *WorkspaceBoard
// snapshots (neither producers nor callers may mutate the struct or its backing slices in place
// after publication; mutations must publish a new *WorkspaceBoard pointer). sameBoardHeader
// additionally verifies scalar fields, slice lengths, and slice backing pointers as a cheap O(1)
// guard against in-place test fixture reuse.
type boardEncodingCache struct {
	mu        sync.Mutex
	entries   []cachedBoardEncoding
	revisions []cachedBoardRevision
	hits      uint64
	misses    uint64
	revHits   uint64
}

func sameBoardHeader(a, b *modapi.WorkspaceBoard) bool {
	return a.Counts == b.Counts &&
		a.Due == b.Due &&
		len(a.StatusGroups) == len(b.StatusGroups) &&
		unsafe.SliceData(a.StatusGroups) == unsafe.SliceData(b.StatusGroups) &&
		len(a.DirectionGroups) == len(b.DirectionGroups) &&
		unsafe.SliceData(a.DirectionGroups) == unsafe.SliceData(b.DirectionGroups) &&
		len(a.ProjectGroups) == len(b.ProjectGroups) &&
		unsafe.SliceData(a.ProjectGroups) == unsafe.SliceData(b.ProjectGroups) &&
		len(a.PendingDecisions) == len(b.PendingDecisions) &&
		unsafe.SliceData(a.PendingDecisions) == unsafe.SliceData(b.PendingDecisions) &&
		len(a.SidebarTree) == len(b.SidebarTree) &&
		unsafe.SliceData(a.SidebarTree) == unsafe.SliceData(b.SidebarTree)
}

var (
	noopBoardPhase  = func(int) {}
	noopBoardLookup = func(string) {}
	noopBoardLock   = func() {}
)

func traceBoardPhase(ctx context.Context, tracer modapi.WorkspaceBoardTracer, phase string) (context.Context, func(int)) {
	if tracer == nil {
		return ctx, noopBoardPhase
	}
	return tracer.TraceBoardPhase(ctx, phase)
}

func traceBoardLookup(ctx context.Context, tracer modapi.WorkspaceBoardTracer) (context.Context, func(string)) {
	if tracer == nil {
		return ctx, noopBoardLookup
	}
	return tracer.TraceBoardLookup(ctx)
}

func traceBoardLock(ctx context.Context, tracer modapi.WorkspaceBoardTracer, target string) func() {
	if tracer == nil {
		return noopBoardLock
	}
	return tracer.TraceBoardLock(ctx, target)
}

func (c *boardEncodingCache) encode(ctx context.Context, tracer modapi.WorkspaceBoardTracer, board *modapi.WorkspaceBoard) ([]byte, string, bool, error) {
	endLock := traceBoardLock(ctx, tracer, "board_cache")
	c.mu.Lock()
	endLock()
	for i := range c.entries {
		if c.entries[i].ptr != board {
			continue
		}
		if sameBoardHeader(&c.entries[i].snapshot, board) {
			entry := c.entries[i]
			if i > 0 {
				copy(c.entries[1:i+1], c.entries[0:i])
				c.entries[0] = entry
			}
			c.hits++
			c.mu.Unlock()
			return entry.raw, entry.tag, true, nil
		}
		// Pointer reused with mutated header (e.g. unit-test fixtures): drop the stale slot.
		copy(c.entries[i:], c.entries[i+1:])
		c.entries[len(c.entries)-1] = cachedBoardEncoding{}
		c.entries = c.entries[:len(c.entries)-1]
		break
	}
	c.mu.Unlock()

	raw, tag, err := encodeWorkspaceJSON(board)
	if err != nil {
		return nil, "", false, err
	}
	entry := cachedBoardEncoding{ptr: board, snapshot: *board, raw: raw, tag: tag}

	endLock = traceBoardLock(ctx, tracer, "board_cache")
	c.mu.Lock()
	endLock()
	c.misses++
	found := -1
	for i := range c.entries {
		if c.entries[i].ptr == board {
			found = i
			break
		}
	}
	switch {
	case found >= 0:
		copy(c.entries[1:found+1], c.entries[0:found])
		c.entries[0] = entry
	case len(c.entries) < boardEncodeCacheLimit:
		c.entries = append(c.entries, cachedBoardEncoding{})
		copy(c.entries[1:], c.entries[:len(c.entries)-1])
		c.entries[0] = entry
	default:
		copy(c.entries[1:], c.entries[:len(c.entries)-1])
		c.entries[0] = entry
	}
	c.mu.Unlock()
	return raw, tag, false, nil
}

func (c *boardEncodingCache) matchRevision(ctx context.Context, tracer modapi.WorkspaceBoardTracer, queryKey, revision string, ifNoneMatch []string) (string, bool) {
	if revision == "" || len(ifNoneMatch) == 0 {
		return "", false
	}
	endLock := traceBoardLock(ctx, tracer, "board_cache")
	c.mu.Lock()
	endLock()
	idx := slices.IndexFunc(c.revisions, func(e cachedBoardRevision) bool {
		return e.queryKey == queryKey && e.revision == revision
	})
	if idx < 0 {
		c.mu.Unlock()
		return "", false
	}
	entry := c.revisions[idx]
	if idx > 0 {
		copy(c.revisions[1:idx+1], c.revisions[0:idx])
		c.revisions[0] = entry
	}
	if !matchesWorkspaceETag(ifNoneMatch, entry.tag) {
		c.mu.Unlock()
		return "", false
	}
	c.revHits++
	c.mu.Unlock()
	return entry.tag, true
}

func (c *boardEncodingCache) recordRevision(ctx context.Context, tracer modapi.WorkspaceBoardTracer, queryKey, revision, tag string) {
	if revision == "" || tag == "" {
		return
	}
	entry := cachedBoardRevision{queryKey: queryKey, revision: revision, tag: tag}
	endLock := traceBoardLock(ctx, tracer, "board_cache")
	c.mu.Lock()
	endLock()
	defer c.mu.Unlock()
	if idx := slices.IndexFunc(c.revisions, func(e cachedBoardRevision) bool { return e.queryKey == queryKey }); idx >= 0 {
		copy(c.revisions[1:idx+1], c.revisions[0:idx])
		c.revisions[0] = entry
		return
	}
	if len(c.revisions) < boardRevisionCacheLimit {
		c.revisions = append(c.revisions, cachedBoardRevision{})
	}
	copy(c.revisions[1:], c.revisions[:len(c.revisions)-1])
	c.revisions[0] = entry
}

func boardQueryKey(q modapi.WorkspaceBoardQuery) string {
	var b strings.Builder
	b.WriteString(string(q.Direction))
	b.WriteByte('|')
	b.WriteString(string(q.Repository))
	b.WriteByte('|')
	if len(q.Repositories) > 0 {
		repos := slices.Clone(q.Repositories)
		slices.Sort(repos)
		for i, repo := range repos {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(string(repo))
		}
	}
	b.WriteByte('|')
	b.WriteString(strconv.FormatInt(int64(q.StaleAfter), 10))
	b.WriteByte('|')
	b.WriteString(strconv.FormatBool(q.IncludeOpenChildren))
	return b.String()
}

func boardHandler(todos modapi.TodoPort, logf func(string, ...any)) http.HandlerFunc {
	return boardHandlerWithCache(todos, logf, &boardEncodingCache{})
}

func boardHandlerWithCache(todos modapi.TodoPort, logf func(string, ...any), cache *boardEncodingCache) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if todos == nil {
			http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
			return
		}
		query, ok := boardQuery(r.URL.Query())
		if !ok {
			http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
			return
		}
		ctx := r.Context()
		revProvider, hasRev := todos.(modapi.WorkspaceBoardRevisioner)
		tracer, _ := todos.(modapi.WorkspaceBoardTracer)
		var queryKey, beforeRev string
		if hasRev {
			queryKey = boardQueryKey(query)
			revCtx, endRev := traceBoardPhase(ctx, tracer, modapi.BoardPhaseRevision)
			rev, revErr := revProvider.WorkspaceBoardRevision(revCtx, query)
			if revErr == nil && rev != "" {
				beforeRev = rev
				if inm := r.Header.Values("If-None-Match"); len(inm) > 0 {
					if tag, hit := cache.matchRevision(revCtx, tracer, queryKey, beforeRev, inm); hit {
						endRev(-1)
						_, endLookup := traceBoardLookup(ctx, tracer)
						endLookup(modapi.BoardLookupHit)
						w.Header().Set("Cache-Control", "private, no-cache")
						w.Header().Set("ETag", "W/"+tag)
						w.WriteHeader(http.StatusNotModified)
						return
					}
				}
			}
			endRev(-1)
		}
		board, err := todos.WorkspaceBoard(ctx, query)
		if err != nil {
			logf("read board: %v", err)
			http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
			return
		}
		if board == nil {
			if err := writeWorkspaceJSON(w, r, board); err != nil {
				logf("write board: %v", err)
			}
			return
		}
		encCtx, endEnc := traceBoardPhase(ctx, tracer, modapi.BoardPhaseEncode)
		raw, tag, _, err := cache.encode(encCtx, tracer, board)
		endEnc(-1)
		if err != nil {
			http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
			logf("write board: %v", err)
			return
		}
		if hasRev && beforeRev != "" {
			revCtx, endRev := traceBoardPhase(ctx, tracer, modapi.BoardPhaseRevision)
			if afterRev, afterErr := revProvider.WorkspaceBoardRevision(revCtx, query); afterErr == nil && afterRev == beforeRev {
				cache.recordRevision(revCtx, tracer, queryKey, beforeRev, tag)
			}
			endRev(-1)
		}
		if err := writeWorkspaceEncoded(w, r, raw, tag); err != nil {
			logf("write board: %v", err)
		}
	}
}

func boardQuery(values url.Values) (modapi.WorkspaceBoardQuery, bool) {
	query := modapi.WorkspaceBoardQuery{
		Direction:    modapi.WorkspaceDirectionID(strings.TrimSpace(values.Get("direction"))),
		Repositories: repositoryFilter(values["repository"]),
	}
	if len(query.Repositories) == 1 {
		query.Repository = query.Repositories[0]
	}
	switch values.Get("include_open_children") {
	case "true":
		query.IncludeOpenChildren = true
	case "", "false":
	default:
		return query, false
	}
	stale := values.Get("stale")
	switch stale {
	case "true":
		query.StaleAfter = defaultStaleAfter
	case "", "false":
	default:
		return query, false
	}
	if raw := values.Get("stale_hours"); raw != "" {
		hours, err := strconv.ParseFloat(raw, 64)
		duration := hours * float64(time.Hour)
		if err != nil || !(duration >= 1 && duration < math.MaxInt64) {
			return query, false
		}
		if stale != "false" {
			query.StaleAfter = time.Duration(duration)
		}
	}
	return query, true
}

func repositoryFilter(values []string) []modapi.WorkspaceRepositoryID {
	var repos []modapi.WorkspaceRepositoryID
	seen := make(map[modapi.WorkspaceRepositoryID]struct{})
	for _, value := range values {
		for part := range strings.SplitSeq(value, ",") {
			id := modapi.WorkspaceRepositoryID(strings.TrimSpace(part))
			if id == "" {
				continue
			}
			if _, duplicate := seen[id]; duplicate {
				continue
			}
			seen[id] = struct{}{}
			repos = append(repos, id)
		}
	}
	return repos
}
