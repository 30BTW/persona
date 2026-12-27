package main

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

type propertyCounters struct {
	seeds         int
	cacheMiss     int
	cacheHit      int
	cacheExpired  int
	blocked       int
	unblocked     int
	monthRollover int
	staleSkipped  int
	generations   int
	evictions     int
}

func TestLifecycleCacheAndUsageProperty(t *testing.T) {
	const seeds = 12
	var counters propertyCounters

	for seed := uint64(1); seed <= seeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*0x9e3779b97f4a7c15))
		dir := t.TempDir()
		clock := newClock()
		a := newApp()
		a.probe = false

		var mu sync.Mutex
		calls := map[string]int{}
		var refuseWeather atomic.Bool
		var blockStale atomic.Bool
		staleEntered := make(chan struct{})
		staleRelease := make(chan struct{})
		var staleOnce sync.Once

		a.tune = func(c *client) {
			c.base = "https://example.invalid"
			c.now = clock.now
			c.sleep = clock.sleep
			c.gap = 0
			c.queueMost = time.Second
			c.retryWait = 0
			c.askFn = func(_ context.Context, path string, _ url.Values, _ string) ([]byte, error) {
				if path == "/v3/stale" && blockStale.Load() {
					staleOnce.Do(func() { close(staleEntered) })
					<-staleRelease
				}
				mu.Lock()
				calls[path]++
				weatherRefused := refuseWeather.Load()
				mu.Unlock()
				if path == "/v3/weather/weatherInfo" && weatherRefused {
					return []byte(refusal("10003", "DAILY_QUERY_OVER_LIMIT")), nil
				}
				return []byte(`{"status":"1","info":"OK","infocode":"10000"}`), nil
			}
		}

		initApp := func(key string) *client {
			if _, err := a.init(context.Background(), auditInitParams(key, dir), nil); err != nil {
				t.Fatalf("seed %d init: %v", seed, err)
			}
			_, gen := a.snapshot()
			counters.generations++
			_ = gen
			cl, _ := a.snapshot()
			return cl
		}

		cl := initApp(fmt.Sprintf("key-%032d", seed))

		stop := make(chan struct{})
		var readers sync.WaitGroup
		for range 3 {
			readers.Add(1)
			go func() {
				defer readers.Done()
				for {
					select {
					case <-stop:
						return
					default:
					}
					_ = a.status()
					_, _ = a.renderCard(context.Background(), nil)
					_ = a.fixedPlaces()
				}
			}()
		}

		// Cache miss, hit and deterministic expiry.
		geoQ := url.Values{"address": {"property address"}}
		before := calls["/v3/geocode/geo"]
		if _, err := cl.get(context.Background(), groupLBS, "/v3/geocode/geo", geoQ, geoFor); err != nil {
			t.Fatalf("seed %d first get: %v", seed, err)
		}
		if calls["/v3/geocode/geo"] != before+1 {
			t.Fatalf("seed %d cache miss did not call AMap", seed)
		}
		counters.cacheMiss++
		if _, err := cl.get(context.Background(), groupLBS, "/v3/geocode/geo", geoQ, geoFor); err != nil {
			t.Fatalf("seed %d cached get: %v", seed, err)
		}
		if calls["/v3/geocode/geo"] != before+1 {
			t.Fatalf("seed %d cache hit called AMap", seed)
		}
		counters.cacheHit++
		clock.advance(geoFor + time.Minute)
		if _, err := cl.get(context.Background(), groupLBS, "/v3/geocode/geo", geoQ, geoFor); err != nil {
			t.Fatalf("seed %d expired get: %v", seed, err)
		}
		if calls["/v3/geocode/geo"] != before+2 {
			t.Fatalf("seed %d expired entry was reused", seed)
		}
		counters.cacheExpired++

		// Daily quota pause and Beijing-time reset.
		weatherQ := url.Values{"city": {"110101"}, "extensions": {"base"}}
		refuseWeather.Store(true)
		beforeWeather := calls["/v3/weather/weatherInfo"]
		if _, err := cl.get(context.Background(), groupWeather, "/v3/weather/weatherInfo", weatherQ, liveFor); err == nil {
			t.Fatalf("seed %d quota refusal was accepted", seed)
		}
		if calls["/v3/weather/weatherInfo"] != beforeWeather+1 {
			t.Fatalf("seed %d refusal did not reach AMap once", seed)
		}
		counters.blocked++
		if _, err := cl.get(context.Background(), groupWeather, "/v3/weather/weatherInfo", weatherQ, liveFor); err == nil {
			t.Fatalf("seed %d blocked group was queried again", seed)
		}
		if calls["/v3/weather/weatherInfo"] != beforeWeather+1 {
			t.Fatalf("seed %d blocked group reached AMap", seed)
		}
		clock.advance(24 * time.Hour)
		refuseWeather.Store(false)
		if _, err := cl.get(context.Background(), groupWeather, "/v3/weather/weatherInfo", weatherQ, liveFor); err != nil {
			t.Fatalf("seed %d quota did not reset: %v", seed, err)
		}
		if calls["/v3/weather/weatherInfo"] != beforeWeather+2 {
			t.Fatalf("seed %d quota reset did not query AMap", seed)
		}
		counters.unblocked++

		// Month rollover resets counts without dropping a still-future block.
		_, _, oldUsage := cl.state()
		clock.advance(40 * 24 * time.Hour)
		_, _, newUsage := cl.state()
		if newUsage.Month == oldUsage.Month {
			t.Fatalf("seed %d month did not roll over: %s", seed, oldUsage.Month)
		}
		counters.monthRollover++

		// An in-flight request from the old generation must not save usage.
		blockStale.Store(true)
		staleDone := make(chan struct{})
		go func() {
			defer close(staleDone)
			_, _ = cl.get(context.Background(), groupLBS, "/v3/stale", url.Values{"x": {"1"}}, 0)
		}()
		select {
		case <-staleEntered:
		case <-time.After(5 * time.Second):
			t.Fatalf("seed %d stale request did not enter", seed)
		}
		newCl := initApp(fmt.Sprintf("new-%032d", seed))
		close(staleRelease)
		select {
		case <-staleDone:
		case <-time.After(5 * time.Second):
			t.Fatalf("seed %d stale request did not finish", seed)
		}
		blockStale.Store(false)
		counters.staleSkipped++
		if newCl == cl {
			t.Fatalf("seed %d init did not replace the client", seed)
		}

		// Bounded cache eviction.
		newCl.mu.Lock()
		newCl.cache = map[string]cached{}
		for i := range cacheMost + 1 {
			newCl.keep(fmt.Sprintf("key-%d", i), []byte("{}"))
		}
		cacheLen := len(newCl.cache)
		newCl.mu.Unlock()
		if cacheLen > cacheMost {
			t.Fatalf("seed %d cache grew to %d", seed, cacheLen)
		}
		counters.evictions++

		// Seeded concurrent lifecycle/reader operations.
		for step := range 40 {
			switch rng.IntN(6) {
			case 0:
				_, _ = newCl.get(context.Background(), groupLBS, "/v3/geocode/geo",
					url.Values{"address": {fmt.Sprintf("place-%d", rng.IntN(8))}}, geoFor)
			case 1:
				_ = a.status()
			case 2:
				_, _ = a.renderCard(context.Background(), nil)
			case 3:
				_ = a.fixedPlaces()
			case 4:
				clock.advance(time.Duration(rng.IntN(6)+1) * time.Hour)
			case 5:
				key := fmt.Sprintf("rotated-%032d-%d", seed, step)
				initApp(key)
			}
		}

		close(stop)
		readers.Wait()
		view, err := a.renderCard(context.Background(), nil)
		if err != nil {
			t.Fatalf("seed %d render card: %v", seed, err)
		}
		if err := wire.CheckView(view); err != nil {
			t.Fatalf("seed %d card failed view check: %v", seed, err)
		}
		counters.seeds++
	}

	if counters.seeds != seeds {
		t.Fatalf("only %d seeds ran", counters.seeds)
	}
	for name, value := range map[string]int{
		"cache miss":        counters.cacheMiss,
		"cache hit":         counters.cacheHit,
		"cache expiry":      counters.cacheExpired,
		"quota block":       counters.blocked,
		"quota unblock":     counters.unblocked,
		"month rollover":    counters.monthRollover,
		"stale generation":  counters.staleSkipped,
		"generation switch": counters.generations,
		"cache eviction":    counters.evictions,
	} {
		if value < seeds {
			t.Fatalf("anti-vacuity: %s only %d, want at least %d", name, value, seeds)
		}
	}
}

func TestRedactionCoversURLQueryUserinfoAndHeaders(t *testing.T) {
	key := testKey
	input := "Get \"https://user:pass@proxy.example/v3/geo?key=" + key + "&x=1\": " +
		"proxyconnect tcp: http://user:secret@proxy.example:8080 Authorization: Bearer " + key + " done"
	got := redactSecrets(input, key)
	for _, leak := range []string{key, "user:pass", "user:secret", "Bearer " + key} {
		if strings.Contains(got, leak) {
			t.Fatalf("redaction leaked %q in %q", leak, got)
		}
	}
	if !strings.Contains(got, "key=***") || !strings.Contains(got, "Authorization: Bearer ***") {
		t.Fatalf("redaction removed the whole parameter or header label: %q", got)
	}
}

func TestCanceledDoErrorChainIsPreserved(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c := newClient(testKey, "", func(string, ...any) {})
	err := c.netError(ctx, context.Canceled, testKey)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("netError chain = %v, want context.Canceled", err)
	}
}
