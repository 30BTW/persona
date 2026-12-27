package fileinfo

import (
	"strconv"
	"sync"
	"testing"
)

func TestLookupCachedBoundedAndConcurrentOutsideLock(t *testing.T) {
	cache := map[int]string{}
	started := make(chan struct{})
	release := make(chan struct{})

	var wg sync.WaitGroup
	wg.Add(2)
	var got1, got2 string
	go func() {
		defer wg.Done()
		got1 = lookupCached(cache, 1, func() string {
			close(started)
			<-release
			return "alice"
		})
	}()
	go func() {
		defer wg.Done()
		<-started
		// While goroutine 1 is blocked inside its OS lookup, another lookup must
		// NOT deadlock waiting on namesMu.
		got2 = lookupCached(cache, 2, func() string {
			return "bob"
		})
		close(release)
	}()
	wg.Wait()
	if got1 != "alice" || got2 != "bob" {
		t.Fatalf("got (%q, %q), want (alice, bob)", got1, got2)
	}

	// Cache must stay bounded at maxCachedNames.
	for i := 0; i < maxCachedNames+200; i++ {
		_ = lookupCached(cache, i, func() string { return strconv.Itoa(i) })
	}
	namesMu.Lock()
	size := len(cache)
	namesMu.Unlock()
	if size != maxCachedNames {
		t.Fatalf("cache size = %d, want capped at %d", size, maxCachedNames)
	}
}
