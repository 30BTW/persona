package routes

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"sync"

	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

const pageValidatorCacheLimit = 64

type pageValidatorEntry struct {
	query        string
	revision     string
	tag          string
	taskRevision string
}

// PageValidatorCache maps a canonical request key plus a lightweight revision key to the
// previously emitted weak ETag so conditional GET /api/v1/tasks requests can return
// 304 Not Modified before hydrating, projecting, filtering, or marshaling the list.
type PageValidatorCache struct {
	mu      sync.Mutex
	entries []pageValidatorEntry // most recently used at the end
}

// TaskListQueryKey returns the canonical cache key for one GET /api/v1/tasks request shape.
func TaskListQueryKey(query url.Values, lang i18n.Lang, fullRole bool) string {
	return query.Encode() + "|" + string(lang) + "|" + strconv.FormatBool(fullRole)
}

// Match returns the cached weak ETag and task revision when revision matches the last recorded
// build for query and ifNoneMatch matches that ETag.
func (c *PageValidatorCache) Match(query, revision string, ifNoneMatch []string) (tag, taskRevision string, ok bool) {
	if c == nil || revision == "" || len(ifNoneMatch) == 0 {
		return "", "", false
	}
	c.mu.Lock()
	idx := slices.IndexFunc(c.entries, func(e pageValidatorEntry) bool {
		return e.query == query && e.revision == revision
	})
	if idx < 0 {
		c.mu.Unlock()
		return "", "", false
	}
	entry := c.entries[idx]
	if idx < len(c.entries)-1 {
		c.entries = append(slices.Delete(c.entries, idx, idx+1), entry)
	}
	c.mu.Unlock()
	if !assistantwire.WeakETagMatches(ifNoneMatch, entry.tag) {
		return "", "", false
	}
	return entry.tag, entry.taskRevision, true
}

// Record stores the ETag emitted for query at revision, replacing any older revision for the
// same query and evicting the least recently used entry past pageValidatorCacheLimit.
func (c *PageValidatorCache) Record(query, revision, tag, taskRevision string) {
	if c == nil || revision == "" || tag == "" {
		return
	}
	entry := pageValidatorEntry{
		query:        query,
		revision:     revision,
		tag:          tag,
		taskRevision: taskRevision,
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if idx := slices.IndexFunc(c.entries, func(e pageValidatorEntry) bool { return e.query == query }); idx >= 0 {
		c.entries = append(slices.Delete(c.entries, idx, idx+1), entry)
		return
	}
	if len(c.entries) >= pageValidatorCacheLimit {
		c.entries = slices.Delete(c.entries, 0, 1)
	}
	c.entries = append(c.entries, entry)
}

// TaskValidatorKey builds the composite lightweight revision key for GET /api/v1/tasks.
func TaskValidatorKey(taskRev string, rows, categories, gen, moves uint64, storeVer string) string {
	if taskRev == "" {
		return ""
	}
	return taskRev + "|" + strconv.FormatUint(rows, 10) + "|" + strconv.FormatUint(categories, 10) +
		"|" + strconv.FormatUint(gen, 10) + "|" + strconv.FormatUint(moves, 10) + "|" + storeVer
}

// TaskValidatorRevision returns the combined lightweight revision key, task revision, and committed
// store version for an unscoped request.
func TaskValidatorRevision(ctx context.Context, source todolist.Source, taskRevFn func() string) (revKey, taskRev, storeVer string) {
	sourceKey, ver, ok, err := source.ValidatorSnapshot(ctx)
	if err != nil || !ok {
		return "", "", ""
	}
	taskRev = taskRevFn()
	if taskRev == "" {
		return "", "", ver
	}
	return taskRev + "|" + sourceKey, taskRev, ver
}

// TryEarlyNotModified checks whether an eligible non-cursor conditional GET matches a previously
// recorded weak ETag at the current lightweight revision key, writing 304 without hydrating the list.
func (c *PageValidatorCache) TryEarlyNotModified(
	w http.ResponseWriter,
	r *http.Request,
	page assistantwire.TaskPage,
	eligible bool,
	lang i18n.Lang,
	fullRole bool,
	currentRevision func() (revKey, taskRev, storeVer string),
) (queryKey, storeVer string, served bool) {
	if !eligible {
		return "", "", false
	}
	queryKey = TaskListQueryKey(r.URL.Query(), lang, fullRole)
	revKey, _, storeVer := currentRevision()
	inm := r.Header.Values("If-None-Match")
	if len(inm) == 0 || revKey == "" {
		return queryKey, storeVer, false
	}
	tag, taskRev, ok := c.Match(queryKey, revKey, inm)
	if !ok {
		return queryKey, storeVer, false
	}
	ServeNotModified(w, page, tag, taskRev)
	return queryKey, storeVer, true
}

// ServeListPageAndRecord serves a built list snapshot and records its ETag in cache when eligible
// and the lightweight revision remained stable across the build.
func (c *PageValidatorCache) ServeListPageAndRecord(
	w http.ResponseWriter,
	r *http.Request,
	page assistantwire.TaskPage,
	snapshot ListSnapshot,
	pinnedToken string,
	pin func(ListSnapshot) string,
	eligible bool,
	queryKey, beforeStoreVer string,
	currentRevision func() (revKey, taskRev, storeVer string),
) {
	tag := ServeListPageTagged(w, r, page, snapshot, pinnedToken, pin)
	if !eligible || tag == "" || snapshot.Revision() == "" || currentRevision == nil {
		return
	}
	if afterRevKey, afterTaskRev, afterStoreVer := currentRevision(); afterRevKey != "" &&
		afterTaskRev == snapshot.Revision() && (beforeStoreVer == "" || afterStoreVer == beforeStoreVer) {
		c.Record(queryKey, afterRevKey, tag, snapshot.Revision())
	}
}

// ServeNotModified writes a 304 Not Modified response with the same headers as ServeListPageWithPin.
func ServeNotModified(w http.ResponseWriter, page assistantwire.TaskPage, tag, taskRevision string) {
	h := w.Header()
	if page.OwnerRows() {
		h.Set(assistantwire.TaskOwnerRowsHeader, "1")
	}
	h.Set(assistantwire.TaskCloseGuardHeader, "1")
	h.Set("Cache-Control", "private, no-cache")
	h.Set("Content-Type", "application/json")
	h.Set("ETag", tag)
	if taskRevision != "" {
		h.Set(assistantwire.TaskRevisionHeader, taskRevision)
	}
	w.WriteHeader(http.StatusNotModified)
}
