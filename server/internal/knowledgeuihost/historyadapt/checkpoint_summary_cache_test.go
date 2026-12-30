package historyadapt

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

func TestHistoryAnchorsSummaryCacheBoundedEviction(t *testing.T) {
	cache := newAnchorSummaryCache(4)
	now := time.Now().UTC()
	for i := range 10 {
		dir := t.TempDir()
		src := fmt.Sprintf("src-%d", i)
		c := &historyAnchorsCache{
			Source:  src,
			Done:    true,
			Anchors: []history.HistoryAnchor{{Chat: "c1", Position: "1", At: now, Mine: true}},
		}
		if err := saveHistoryAnchors(dir, src, c, now); err != nil {
			t.Fatal(err)
		}
		if _, err := cache.load(historyAnchorsPath(dir, src), src); err != nil {
			t.Fatal(err)
		}
	}
	cache.mu.Lock()
	gotEntries := len(cache.entries)
	cache.mu.Unlock()
	if gotEntries > 4 {
		t.Fatalf("cache entries = %d, want <= 4", gotEntries)
	}
}

func TestHistoryAnchorsSummaryCacheSingleflightCoalescesSameStamp(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC()
	c := &historyAnchorsCache{
		Source:  testSource,
		Done:    true,
		Anchors: []history.HistoryAnchor{{Chat: "c1", Position: "1", At: now, Mine: true}},
	}
	if err := saveHistoryAnchors(dir, testSource, c, now); err != nil {
		t.Fatal(err)
	}
	path := historyAnchorsPath(dir, testSource)

	cache := newAnchorSummaryCache(8)

	synctest.Test(t, func(t *testing.T) {
		started := make(chan struct{})
		release := make(chan struct{})
		var startOnce sync.Once
		cache.parseFn = func(p, src string) (*historyAnchorsSummary, bool, anchorFileStamp, error) {
			startOnce.Do(func() { close(started) })
			<-release
			return parseHistoryAnchorsSummary(p, src)
		}

		const readers = 4
		results := make(chan *historyAnchorsSummary, readers)
		errs := make(chan error, readers)
		var wg sync.WaitGroup

		// Start the first reader and wait until it is inside parseFn with inFlight registered.
		wg.Add(1)
		go func() {
			defer wg.Done()
			s, err := cache.load(path, testSource)
			errs <- err
			results <- s
		}()
		<-started

		// Launch additional concurrent readers for the same unchanged stamp; all must join the in-flight call.
		for range readers - 1 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				s, err := cache.load(path, testSource)
				errs <- err
				results <- s
			}()
		}

		// Block deterministically until every follower goroutine is parked on the in-flight channel.
		synctest.Wait()
		close(release)
		wg.Wait()
		close(errs)
		close(results)

		for err := range errs {
			if err != nil {
				t.Fatalf("singleflight load error: %v", err)
			}
		}
		for s := range results {
			if s == nil || !s.Done || s.Source != testSource {
				t.Fatalf("unexpected singleflight summary: %+v", s)
			}
		}
	})
	if got := cache.parseCount(); got != 1 {
		t.Fatalf("singleflight parses = %d, want 1", got)
	}
}

func TestHistoryAnchorsSummaryCacheCleanJournalFalseEvictsOnAppend(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC()
	// Legacy Format 0 document has cleanJournal=false even though it is cacheable for unchanged reads.
	legacy := &historyAnchorsCache{
		Format:  0,
		Source:  testSource,
		Done:    true,
		Anchors: []history.HistoryAnchor{{Chat: "legacy-chat", Position: "1", At: now, Mine: true}},
	}
	path := historyAnchorsPath(dir, testSource)
	if err := writeJSONFile(path, legacy); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	stamp := anchorStampFromInfo(info)

	cache := newAnchorSummaryCache(8)
	s1, err := cache.load(path, testSource)
	if err != nil || !s1.Done {
		t.Fatalf("first legacy load: s=%+v err=%v", s1, err)
	}
	s2, err := cache.load(path, testSource)
	if err != nil || !s2.Done {
		t.Fatalf("second legacy load: s=%+v err=%v", s2, err)
	}
	if got := cache.parseCount(); got != 1 {
		t.Fatalf("unchanged legacy parses = %d, want 1", got)
	}

	// applyAppend against a cleanJournal=false entry must evict instead of patching in place.
	cache.applyAppend(path, testSource, stamp, stamp, true, historyAnchorDelta{
		V:    historyAnchorDeltaVersion,
		Done: false,
	})
	if _, err := cache.load(path, testSource); err != nil {
		t.Fatal(err)
	}
	if got := cache.parseCount(); got != 2 {
		t.Fatalf("parses after applyAppend on cleanJournal=false = %d, want 2 (evicted)", got)
	}
}

func TestHistoryAnchorsSummaryCacheParseErrorNotCachedAndRecovers(t *testing.T) {
	dir := t.TempDir()
	path := historyAnchorsPath(dir, testSource)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{broken json"), 0o600); err != nil {
		t.Fatal(err)
	}

	cache := newAnchorSummaryCache(8)
	if _, err := cache.load(path, testSource); err == nil {
		t.Fatal("first corrupt load unexpectedly succeeded")
	}
	// Errors must never be cached: a second read of the corrupt file retries parsing.
	if _, err := cache.load(path, testSource); err == nil {
		t.Fatal("second corrupt load unexpectedly succeeded")
	}
	if got := cache.parseCount(); got != 2 {
		t.Fatalf("corrupt parses = %d, want 2 (errors must not be cached)", got)
	}

	// Repair the file and verify immediate recovery plus caching on subsequent reads.
	now := time.Now().UTC()
	repaired := &historyAnchorsCache{
		Source:  testSource,
		Done:    true,
		Anchors: []history.HistoryAnchor{{Chat: "repaired", Position: "1", At: now, Mine: true}},
	}
	if err := saveHistoryAnchors(dir, testSource, repaired, now); err != nil {
		t.Fatal(err)
	}
	got1, err := cache.load(path, testSource)
	if err != nil || !got1.Done {
		t.Fatalf("repaired load 1: s=%+v err=%v", got1, err)
	}
	got2, err := cache.load(path, testSource)
	if err != nil || !got2.Done {
		t.Fatalf("repaired load 2: s=%+v err=%v", got2, err)
	}
	if got := cache.parseCount(); got != 3 {
		t.Fatalf("parses after repair + cached hit = %d, want 3", got)
	}
}

func TestHistoryAnchorsSummaryCacheAppendPostOKCheckAndEviction(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC()
	c := &historyAnchorsCache{
		Source:  testSource,
		Done:    false,
		Anchors: []history.HistoryAnchor{{Chat: "c1", Position: "1", At: now, Mine: true}},
	}
	if err := saveHistoryAnchors(dir, testSource, c, now); err != nil {
		t.Fatal(err)
	}
	path := historyAnchorsPath(dir, testSource)
	cache := newAnchorSummaryCache(8)
	if _, err := cache.load(path, testSource); err != nil {
		t.Fatal(err)
	}
	if cache.parseCount() != 1 {
		t.Fatalf("initial parses = %d, want 1", cache.parseCount())
	}

	// Clean appendSynced verifies exact byte length and same inode, setting postOK=true.
	deltaLine := []byte(`{"v":1,"updated_at":"2026-12-26T12:00:01Z","done":true}` + "\n")
	app, err := appendSynced(path, deltaLine)
	if err != nil {
		t.Fatal(err)
	}
	if !app.postOK || app.newSize != app.appendOff+int64(len(deltaLine)) {
		t.Fatalf("clean appendSynced: postOK=%v off=%d newSize=%d deltaLen=%d", app.postOK, app.appendOff, app.newSize, len(deltaLine))
	}

	// When postOK is false (e.g., concurrent external append shifted newSize or inode), applyAppend must evict.
	cache.applyAppend(path, testSource, app.preStamp, app.postStamp, false, historyAnchorDelta{V: historyAnchorDeltaVersion, Done: true})
	sum, err := cache.load(path, testSource)
	if err != nil || !sum.Done {
		t.Fatalf("post-eviction reload: sum=%+v err=%v", sum, err)
	}
	if cache.parseCount() != 2 {
		t.Fatalf("parses after postOK=false eviction = %d, want 2", cache.parseCount())
	}

	// Parse error via injected parseFn must not poison cache.
	cache2 := newAnchorSummaryCache(8)
	cache2.parseFn = func(string, string) (*historyAnchorsSummary, bool, anchorFileStamp, error) {
		return nil, false, anchorFileStamp{}, errors.New("synthetic parse error")
	}
	if _, err := cache2.load(path, testSource); err == nil {
		t.Fatal("expected synthetic parse error")
	}
	cache2.mu.Lock()
	cached := len(cache2.entries)
	cache2.mu.Unlock()
	if cached != 0 {
		t.Fatalf("error path cached %d entries, want 0", cached)
	}
}
