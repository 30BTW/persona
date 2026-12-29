package phonetools

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

var idleSendCheck = assistantwire.MCPToolsQuery{SessionID: "chat", Assistant: true, CatalogOnly: true, IdleSendCheck: true}

// phoneHub answers phone.tools: every request counts, those it fails included.
type phoneHub struct {
	mu    sync.Mutex
	asked atomic.Int32
	down  bool
	tools []string
	hold  chan struct{} // when set, an answer waits for it
}

func (h *phoneHub) set(tools ...string) {
	h.mu.Lock()
	h.tools = slices.Clone(tools)
	h.mu.Unlock()
}

func (h *phoneHub) setDown(down bool) {
	h.mu.Lock()
	h.down = down
	h.mu.Unlock()
}

func (h *phoneHub) fetch(ctx context.Context, out any) error {
	h.asked.Add(1)
	h.mu.Lock()
	tools, down, hold := slices.Clone(h.tools), h.down, h.hold
	h.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if down {
		return errors.New("the hub's link is down")
	}
	listed := make([]proto.Tool, 0, len(tools))
	for _, name := range tools {
		listed = append(listed, proto.Tool{Name: name})
	}
	raw, err := json.Marshal(map[string]any{"tools": listed})
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

// list is one listing for q, its tools by name.
func (h *phoneHub) list(k *Cache, q assistantwire.MCPToolsQuery) []string {
	return h.listCtx(context.Background(), k, q)
}

func (h *phoneHub) listCtx(ctx context.Context, k *Cache, q assistantwire.MCPToolsQuery) []string {
	tools := k.List(ForQuery(ctx, q), 3, 500*time.Millisecond, h.fetch, func(tools []proto.Tool) []proto.Tool { return tools }, func(string, ...any) {})
	if tools == nil {
		return nil
	}
	names := make([]string, 0, len(tools))
	for _, tool := range tools {
		names = append(names, tool.Name)
	}
	return names
}

// wantList lists for q and checks the tools and how often the hub was asked for them.
func (h *phoneHub) wantList(t *testing.T, k *Cache, q assistantwire.MCPToolsQuery, asked int, tools ...string) {
	t.Helper()
	before := h.asked.Load()
	if got := h.list(k, q); got == nil || !slices.Equal(got, tools) {
		t.Fatalf("listed %#v, want %v", got, tools)
	}
	if n := int(h.asked.Load() - before); n != asked {
		t.Fatalf("asked the hub %d times, want %d", n, asked)
	}
}

func TestEventInvalidatedCacheHitsAcrossAllQueries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k, h := &Cache{}, &phoneHub{tools: []string{"phone_notify"}}
		normal := assistantwire.MCPToolsQuery{SessionID: "chat", Assistant: true}
		catalog := assistantwire.MCPToolsQuery{SessionID: "chat", Assistant: true, CatalogOnly: true}
		markedFull := assistantwire.MCPToolsQuery{SessionID: "chat", Assistant: true, IdleSendCheck: true}
		watch := assistantwire.MCPToolsQuery{SessionID: "chat", Assistant: true, Revision: "rev-1"}

		h.wantList(t, k, normal, 1, "phone_notify") // cold fetch
		h.set("phone_notify", "phone_reminders_create")

		// All query shapes hit the cache past the legacy 45s window until invalidated or safetyTTL expires.
		time.Sleep(time.Minute) // sleep-ok: the bubble's clock
		for _, q := range []assistantwire.MCPToolsQuery{normal, catalog, markedFull, watch, idleSendCheck} {
			h.wantList(t, k, q, 0, "phone_notify")
		}

		// Explicit invalidation forces a fresh fetch on the very next read.
		k.Invalidate()
		h.wantList(t, k, normal, 1, "phone_notify", "phone_reminders_create")
		h.wantList(t, k, watch, 0, "phone_notify", "phone_reminders_create")

		// Safety TTL backstop refreshes if an invalidation signal was ever missed.
		h.set("phone_calendar_events")
		time.Sleep(safetyTTL + time.Nanosecond) // sleep-ok: the bubble's clock
		h.wantList(t, k, normal, 1, "phone_calendar_events")
		h.wantList(t, k, idleSendCheck, 0, "phone_calendar_events")
	})
}

func TestConcurrentMissesCoalesceViaSingleflight(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k := &Cache{}
		gate := make(chan struct{})
		h := &phoneHub{tools: []string{"phone_notify", "phone_reminders_create"}, hold: gate}

		cancelCtx, cancel := context.WithCancel(context.Background())
		defer cancel()

		const waiters = 12
		results := make(chan []string, waiters)
		cancelled := make(chan []string, 1)

		go func() {
			cancelled <- h.listCtx(cancelCtx, k, assistantwire.MCPToolsQuery{SessionID: "cancelled"})
		}()
		synctest.Wait()

		for i := range waiters {
			q := assistantwire.MCPToolsQuery{SessionID: "s"}
			if i%2 == 0 {
				q = idleSendCheck
			}
			go func(q assistantwire.MCPToolsQuery) {
				results <- h.list(k, q)
			}(q)
		}
		synctest.Wait()

		if got := h.asked.Load(); got != 1 {
			t.Fatalf("concurrent misses fired %d hub fetches; want 1", got)
		}

		// Cancelling one waiter must return promptly without cancelling or poisoning the shared flight.
		cancel()
		synctest.Wait()
		select {
		case got := <-cancelled:
			if got != nil {
				t.Fatalf("cancelled caller before any kept list got %v, want nil", got)
			}
		default:
			t.Fatal("cancelled caller remained blocked on the shared flight")
		}

		close(gate)
		synctest.Wait()
		want := []string{"phone_notify", "phone_reminders_create"}
		for range waiters {
			if got := <-results; !slices.Equal(got, want) {
				t.Fatalf("waiter got %v, want %v", got, want)
			}
		}
		if got := h.asked.Load(); got != 1 {
			t.Fatalf("total hub fetches after release = %d, want 1", got)
		}
	})
}

func TestInvalidateDuringInFlightFencesStaleResult(t *testing.T) {
	t.Run("stale finishes before next read", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			k, h := &Cache{}, &phoneHub{}
			answer := h.held(k, "phone_old")
			k.Invalidate()
			answer()
			// Stale pre-invalidation result must not validate the cache.
			h.set("phone_new")
			h.wantList(t, k, assistantwire.MCPToolsQuery{}, 1, "phone_new")
			h.wantList(t, k, idleSendCheck, 0, "phone_new")
		})
	})

	t.Run("stale finishes after newer generation", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			k, h := &Cache{}, &phoneHub{}
			answerOld := h.held(k, "phone_old")
			k.Invalidate()
			h.set("phone_new")
			h.wantList(t, k, assistantwire.MCPToolsQuery{}, 1, "phone_new")
			answerOld()
			// Late pre-invalidation response must not overwrite cache or fallback.
			h.wantList(t, k, assistantwire.MCPToolsQuery{}, 0, "phone_new")
			k.Invalidate()
			h.setDown(true)
			h.wantList(t, k, assistantwire.MCPToolsQuery{}, 3, "phone_new")
		})
	})
}

func TestReconnectInvalidatesAndPreservesFallback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k, h := &Cache{}, &phoneHub{tools: []string{"phone_notify"}}
		k.Reconnected() // manager's first connection
		h.wantList(t, k, idleSendCheck, 1, "phone_notify")
		h.wantList(t, k, assistantwire.MCPToolsQuery{}, 0, "phone_notify")

		k.Reconnected()
		h.set("phone_reminders_create")
		h.wantList(t, k, assistantwire.MCPToolsQuery{}, 1, "phone_reminders_create")
		h.wantList(t, k, idleSendCheck, 0, "phone_reminders_create")

		// Still falls back to last-known-good when hub is unreachable (#6422).
		k.Reconnected()
		h.setDown(true)
		h.wantList(t, k, idleSendCheck, 3, "phone_reminders_create")
		h.wantList(t, k, assistantwire.MCPToolsQuery{}, 3, "phone_reminders_create")
	})
}

func TestLegacyModeForOlderHubs(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*assistantwire.MCPToolsQuery)
	}{
		{"unmarked catalog check", func(q *assistantwire.MCPToolsQuery) { q.IdleSendCheck = false }},
		{"marked full list", func(q *assistantwire.MCPToolsQuery) { q.CatalogOnly = false }},
		{"marked watch", func(q *assistantwire.MCPToolsQuery) { q.Revision = "revision" }},
		{"tool watch", func(q *assistantwire.MCPToolsQuery) {
			q.IdleSendCheck, q.CatalogOnly, q.Revision = false, false, "revision"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				k, h, q := &Cache{}, &phoneHub{tools: []string{"phone_notify"}}, idleSendCheck
				k.SetEventDriven(false)
				tc.edit(&q)
				h.wantList(t, k, idleSendCheck, 1, "phone_notify")
				time.Sleep(legacyRecentFor - time.Second) // sleep-ok: the bubble's clock
				h.set()
				h.wantList(t, k, q, 1)
				time.Sleep(legacyRecentFor - time.Second) // sleep-ok: the bubble's clock
				h.wantList(t, k, idleSendCheck, 0)
				time.Sleep(time.Second + time.Nanosecond) // sleep-ok: the bubble's clock
				h.set("phone_after_ttl")
				h.wantList(t, k, idleSendCheck, 1, "phone_after_ttl")
			})
		})
	}
}

// A hub that can't answer is asked as often as before and does not make the list it last gave any newer.
func TestFailuresDoNotRenewTheKeptList(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k, h := &Cache{}, &phoneHub{down: true}
		if got := h.list(k, idleSendCheck); got != nil || h.asked.Load() != 3 {
			t.Fatalf("a hub that never answered: listed %v after %d requests, want none after 3", got, h.asked.Load())
		}
		h.setDown(false)
		h.set("phone_notify")
		h.wantList(t, k, idleSendCheck, 1, "phone_notify")
		h.setDown(true)
		time.Sleep(safetyTTL - time.Second) // sleep-ok: the bubble's clock
		h.wantList(t, k, assistantwire.MCPToolsQuery{}, 0, "phone_notify")
		time.Sleep(time.Second + time.Nanosecond) // sleep-ok: the bubble's clock, safetyTTL expired
		h.wantList(t, k, idleSendCheck, 3, "phone_notify")
		h.wantList(t, k, idleSendCheck, 3, "phone_notify")
	})
}

func TestARecentEmptyListIsAList(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k, h := &Cache{}, &phoneHub{tools: []string{"phone_notify"}}
		h.wantList(t, k, idleSendCheck, 1, "phone_notify")
		k.Invalidate()
		h.set() // every source was turned off
		h.wantList(t, k, assistantwire.MCPToolsQuery{}, 1)
		h.wantList(t, k, idleSendCheck, 0)
		if k.Recognizes("phone_notify") {
			t.Fatal("Recognizes still matched a removed tool")
		}
	})
}

// held starts a listing whose answer, tools, waits for the returned function.
func (h *phoneHub) held(k *Cache, tools ...string) (answer func()) {
	hold := make(chan struct{})
	h.mu.Lock()
	h.tools, h.hold = slices.Clone(tools), hold
	h.mu.Unlock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.list(k, assistantwire.MCPToolsQuery{})
	}()
	synctest.Wait()
	h.mu.Lock()
	h.hold = nil
	h.mu.Unlock()
	return func() { close(hold); <-done }
}

// An answer to a request from before a reconnect is the best list there is while the hub can't answer, but not valid.
func TestLateAnswerOfAnEarlierConnectionIsNotValid(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k, h := &Cache{}, &phoneHub{}
		answer := h.held(k, "phone_notify")
		k.Reconnected()
		answer()
		h.setDown(true)
		h.wantList(t, k, idleSendCheck, 3, "phone_notify")
		h.setDown(false)
		h.set("phone_reminders_create")
		h.wantList(t, k, idleSendCheck, 1, "phone_reminders_create")
	})
}

// A list is as old as its request: the hub may have made it any time since.
func TestSlowAnswerAgesFromItsRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k, h := &Cache{}, &phoneHub{}
		answer := h.held(k, "phone_notify")
		const slow = 5 * time.Second
		time.Sleep(slow) // sleep-ok: the bubble's clock
		answer()
		time.Sleep(safetyTTL - slow) // sleep-ok: the bubble's clock
		h.wantList(t, k, idleSendCheck, 0, "phone_notify")
		time.Sleep(time.Nanosecond) // sleep-ok: the bubble's clock
		h.wantList(t, k, idleSendCheck, 1, "phone_notify")
	})
}

// The list ages by the clock that says more: the monotonic one stands still while the computer sleeps, and the wall
// clock can be set back. synctest has no monotonic clock, so this runs on the real ones.
func TestKeptListAgesByBothClocks(t *testing.T) {
	k, h := &Cache{}, &phoneHub{tools: []string{"phone_notify"}}
	h.wantList(t, k, idleSendCheck, 1, "phone_notify")
	h.wantList(t, k, idleSendCheck, 0, "phone_notify")
	if k.at == k.at.Round(0) || k.wall != k.wall.Round(0) { // Round strips the monotonic reading
		t.Fatalf("want a monotonic and a wall clock time, got %v and %v", k.at, k.wall)
	}

	k.wall = k.wall.Add(-time.Hour) // asleep for an hour
	h.wantList(t, k, idleSendCheck, 1, "phone_notify")
	h.wantList(t, k, idleSendCheck, 0, "phone_notify")

	k.at, k.wall = k.at.Add(-safetyTTL-time.Minute), k.wall.Add(-time.Second) // past safetyTTL with wall clock set back
	h.wantList(t, k, idleSendCheck, 1, "phone_notify")
}

func TestRecentListIsACopy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k, h := &Cache{}, &phoneHub{tools: []string{"phone_notify"}}
		h.wantList(t, k, idleSendCheck, 1, "phone_notify")
		tools, ok := k.recent()
		if !ok {
			t.Fatal("the list just fetched is not valid")
		}
		tools[0].Name = "changed"
		h.wantList(t, k, idleSendCheck, 0, "phone_notify")
		if !k.Recognizes("phone_notify") {
			t.Fatal("Recognizes failed after caller mutated copy")
		}
	})
}
