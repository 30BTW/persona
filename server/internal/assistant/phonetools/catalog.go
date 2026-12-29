package phonetools

import (
	"context"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"golang.org/x/sync/singleflight"
)

const (
	// safetyTTL bounds how long an event-invalidated entry stays valid as a backstop
	// if an invalidation signal is ever delayed or dropped.
	safetyTTL = 5 * time.Minute
	// legacyRecentFor preserves the prior 45-second idle-send-check cache window (#40169)
	// when connected to an older hub that does not push phone-tool invalidation events.
	legacyRecentFor = 45 * time.Second
	// defaultFlightTimeout bounds a shared singleflight fetch that outlives a cancelled caller.
	defaultFlightTimeout = 15 * time.Second
)

type recentKey struct{}

// ForQuery marks ctx for answering q. In event-invalidated mode all queries share the cached
// catalog; when degraded for an older hub without invalidation events, only the node's check
// before an idle send (IdleSendCheck) reuses the recent list (#40169).
func ForQuery(ctx context.Context, q assistantwire.MCPToolsQuery) context.Context {
	if !q.IdleSendCheck || !q.CatalogOnly || q.Revision != "" {
		return ctx
	}
	return context.WithValue(ctx, recentKey{}, true)
}

// Cache is the phone's tools as the hub last listed them. Its zero value starts empty and
// operates in event-invalidated mode with singleflight coalescing across concurrent misses.
type Cache struct {
	mu         sync.Mutex
	tools      []proto.Tool
	hasKept    bool   // true once any hub fetch succeeded (last-known-good fallback, #6422)
	valid      bool   // true while tools is valid for gen
	legacyMode bool   // true only when connected to an older hub without invalidation events
	gen        uint64 // bumped on every Invalidate() and Reconnected()
	started    uint64 // monotonic fetch sequence number
	keptGen    uint64 // generation of the fetch stored in tools
	keptSeq    uint64 // sequence number of the fetch stored in tools
	// When the kept request was sent, by the monotonic clock (stands still while the computer sleeps)
	// and by the wall clock (can be set back).
	at, wall time.Time
	group    singleflight.Group
}

// SetEventDriven selects between full event-invalidated caching (on == true, default) and
// legacy 45-second IdleSendCheck-only caching (on == false) for rolling upgrades against
// older hubs that do not emit fleet.phone_tools_changed.
func (k *Cache) SetEventDriven(on bool) {
	k.mu.Lock()
	k.legacyMode = !on
	k.mu.Unlock()
}

// Invalidate marks the cached phone tool list stale and advances the generation so any
// in-flight fetch started before this invalidation cannot mark the cache valid or overwrite
// a post-invalidation generation. The last-known-good list stays available for unreachable-hub
// fallback (#6422).
func (k *Cache) Invalidate() {
	k.mu.Lock()
	k.gen++
	k.valid = false
	k.mu.Unlock()
}

// Reconnected notes that a new hub connection begins. The kept list stays for when the hub
// cannot answer (#6422), and any pre-reconnect cache or in-flight fetch is invalidated.
func (k *Cache) Reconnected() {
	k.Invalidate()
}

// cachedLocked returns a clone of the cached tools if valid for the caller's mode and within
// the applicable TTL window. Caller holds k.mu.
func (k *Cache) cachedLocked(idleSendCheck bool) ([]proto.Tool, bool) {
	if !k.valid {
		return nil, false
	}
	age := max(time.Since(k.at), time.Since(k.wall))
	if k.legacyMode {
		if !idleSendCheck || age > legacyRecentFor {
			return nil, false
		}
	} else if age > safetyTTL {
		return nil, false
	}
	return slices.Clone(k.tools), true
}

// recent returns the cached list if valid for an idle send check (used by tests).
func (k *Cache) recent() ([]proto.Tool, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.cachedLocked(true)
}

// startFetch numbers a fetch attempt and captures the start timestamp.
func (k *Cache) startFetch() (seq uint64, at time.Time) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.started++
	return k.started, time.Now()
}

// store records a successful fetch result. Only a fetch belonging to the current generation
// can mark the cache valid; a stale pre-invalidation fetch is fenced so it can never validate
// the cache or overwrite a newer generation's result, while still preserving #6422 fallback
// if no newer fetch has populated the fallback yet.
func (k *Cache) store(gen, seq uint64, at time.Time, tools []proto.Tool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.gen == gen {
		if seq > k.keptSeq {
			k.tools, k.hasKept, k.valid, k.keptGen, k.keptSeq = slices.Clone(tools), true, true, gen, seq
			k.at, k.wall = at, at.Round(0)
		}
		return
	}
	if !k.valid && gen >= k.keptGen && seq > k.keptSeq {
		k.tools, k.hasKept, k.keptGen, k.keptSeq = slices.Clone(tools), true, gen, seq
	}
}

func (k *Cache) Recognizes(name string) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.ContainsFunc(k.tools, func(tool proto.Tool) bool { return tool.Name == name })
}

func (k *Cache) fallback(err error, logf func(string, ...any)) []proto.Tool {
	k.mu.Lock()
	tools, ok := slices.Clone(k.tools), k.hasKept
	k.mu.Unlock()
	if !ok {
		logf("mcp tools: the phone's: %v; none listed yet, so none", err)
		return nil
	}
	logf("mcp tools: the phone's: %v; the %d the hub last listed", err, len(tools))
	return tools
}

func (k *Cache) fetchOnce(ctx context.Context, gen uint64, fetch func(context.Context, any) error, augment func([]proto.Tool) []proto.Tool) ([]proto.Tool, error) {
	var phone struct {
		Tools []proto.Tool `json:"tools"`
	}
	seq, at := k.startFetch()
	if err := fetch(ctx, &phone); err != nil {
		return nil, err
	}
	tools := augment(phone.Tools)
	k.store(gen, seq, at, tools)
	return slices.Clone(tools), nil
}

func (k *Cache) fetchWithRetry(ctx context.Context, gen uint64, tries int, retry time.Duration, fetch func(context.Context, any) error, augment func([]proto.Tool) []proto.Tool) ([]proto.Tool, error) {
	var err error
	for try := 1; ; try++ {
		var tools []proto.Tool
		if tools, err = k.fetchOnce(ctx, gen, fetch, augment); err == nil {
			return tools, nil
		}
		if try >= tries || ctx.Err() != nil {
			return nil, err
		}
		t := time.NewTimer(retry)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil, err
		case <-t.C:
		}
	}
}

// List returns the phone's tools for a tool list. Valid entries are served from the event-invalidated
// cache; concurrent cache misses coalesce into a single Hub RPC via generation-keyed singleflight so
// one caller cancelling its context does not poison other waiters. If the hub cannot answer, the list
// it last gave is used so a hub restart never leaves a conversation without phone tools (#6422).
func (k *Cache) List(ctx context.Context, tries int, retry time.Duration, fetch func(context.Context, any) error, augment func([]proto.Tool) []proto.Tool, logf func(string, ...any)) []proto.Tool {
	idleSendCheck := ctx.Value(recentKey{}) != nil
	k.mu.Lock()
	if tools, ok := k.cachedLocked(idleSendCheck); ok {
		k.mu.Unlock()
		return tools
	}
	gen := k.gen
	// An already-cancelled caller does not launch a detached retry flight; probe once with ctx.
	if ctx.Err() != nil {
		k.mu.Unlock()
		tools, err := k.fetchOnce(ctx, gen, fetch, augment)
		if err != nil {
			return k.fallback(err, logf)
		}
		return tools
	}
	ch := k.group.DoChan(strconv.FormatUint(gen, 10), func() (any, error) {
		budget := defaultFlightTimeout
		if retryBudget := time.Duration(max(tries, 1))*retry + defaultFlightTimeout; retryBudget > budget {
			budget = retryBudget
		}
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), budget)
		defer cancel()
		return k.fetchWithRetry(fetchCtx, gen, tries, retry, fetch, augment)
	})
	k.mu.Unlock()

	select {
	case <-ctx.Done():
		return k.fallback(ctx.Err(), logf)
	case res := <-ch:
		if res.Err != nil {
			return k.fallback(res.Err, logf)
		}
		return slices.Clone(res.Val.([]proto.Tool))
	}
}
