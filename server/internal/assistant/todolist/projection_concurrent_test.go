package todolist_test

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestConcurrentPageReads(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		version := projectionVersion("a")
		source := todolist.NewSource(&version, false, time.Now, func() todolist.Version {
			return todolist.NewVersion(1, 1, 1, "")
		})
		var projection todolist.Projection[string]
		ctx := i18n.With(context.Background(), i18n.En)
		token := projection.PinCursor(ctx, source, "owner", "old", "old", 3)
		release := make(chan struct{})
		var builds atomic.Int32
		read := func(ctx context.Context, query, label string, match func(string) bool) <-chan string {
			result := make(chan string, 1)
			go func() {
				val, _, _, err := projection.ReadOrCursor(ctx, source, "", query, match, func(v string) string { return v }, lenString, func(ctx context.Context) (string, error) {
					builds.Add(1)
					todolist.RejectInput(ctx) // This snapshot must never survive the flight.
					<-release
					return label, nil
				})
				if err != nil {
					result <- err.Error()
					return
				}
				result <- val
			}()
			if label == "first" || label == "duplicate" || label == "detail" {
				synctest.Wait()
			}
			return result
		}
		first := read(ctx, "owner", "first", nil)
		duplicate := read(ctx, "owner", "duplicate", nil)
		cursor := make(chan string, 1)
		go func() { val, _ := projection.ReadCursor(ctx, source, token, "owner", nil); cursor <- val }()
		synctest.Wait()
		select {
		case v := <-cursor:
			if v != "old" {
				t.Errorf("pinned value %q", v)
			}
		default:
			t.Error("cursor blocked behind page build")
		}
		detailed := read(ctx, "owner", "detail", func(s string) bool { return s == "detail" })
		version = "b"
		other := read(ctx, "public", "other", nil)
		newer := read(ctx, "owner", "newer", nil)
		close(release)
		synctest.Wait()
		for ch, want := range map[<-chan string]string{first: "first", duplicate: "first", other: "other", detailed: "detail", newer: "newer", read(ctx, "owner", "fresh", nil): "fresh"} {
			if v := <-ch; v != want {
				t.Errorf("got %q, want %q", v, want)
			}
		}
		if builds.Load() != 5 {
			t.Errorf("got %d builds, want 5", builds.Load())
		}
	})
}

func lenString(s string) int { return len(s) }

func TestPageBuildsSeparateScopesAndBoundWork(t *testing.T) {
	version := projectionVersion("a")
	source := todolist.NewSource(&version, false, time.Now, func() todolist.Version { return todolist.NewVersion(1, 1, 1, "") })
	var cache todolist.Projection[string]
	started := make(chan string, 4)
	stop := make(chan struct{})
	defer close(stop)
	run := func(ctx context.Context, key string) <-chan error {
		done := make(chan error, 1)
		go func() {
			_, _, _, err := cache.ReadOrCursor(ctx, source, "", key, nil, func(v string) string { return v }, lenString, func(ctx context.Context) (string, error) {
				started <- key
				select {
				case <-stop:
					return key, nil
				case <-ctx.Done():
					return "", ctx.Err()
				}
			})
			done <- err
		}()
		return done
	}
	for _, k := range []string{"owner", "conversation"} {
		run(t.Context(), k)
		select {
		case got := <-started:
			if got != k {
				t.Fatalf("building %q, want %q", got, k)
			}
		case <-time.After(time.Second):
			t.Fatalf("%s blocked behind an unrelated rebuild", k)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	third := run(ctx, "other")
	select {
	case k := <-started:
		t.Fatalf("started a third build: %s", k)
	case <-time.After(30 * time.Millisecond):
	}
	cancel()
	select {
	case err := <-third:
		if err != context.Canceled {
			t.Fatalf("canceled page returned %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("canceled page still waiting for a slot")
	}
}

func TestReadCoalescesSameKeyAndBuildsDistinctKeysConcurrently(t *testing.T) {
	version := projectionVersion("v1")
	source := todolist.NewSource(&version, false, time.Now, func() todolist.Version { return todolist.NewVersion(1, 1, 1, "") })
	var cache todolist.Projection[string]
	ctx := i18n.With(t.Context(), i18n.En)

	// Pre-warm a cached key so we can prove warm hits bypass build slots.
	if val, err := cache.Read(ctx, source, "warm", func(context.Context) (string, error) { return "warm-val", nil }); err != nil || val != "warm-val" {
		t.Fatalf("warm prime = %q, %v", val, err)
	}

	started := make(chan string, 4)
	release := make(chan struct{})
	var keyABuilds atomic.Int32
	var keyBBuilds atomic.Int32

	readKey := func(key string, counter *atomic.Int32) <-chan string {
		ch := make(chan string, 1)
		go func() {
			val, err := cache.Read(ctx, source, key, func(context.Context) (string, error) {
				counter.Add(1)
				started <- key
				<-release
				return key + "-built", nil
			})
			if err != nil {
				ch <- "err:" + err.Error()
				return
			}
			ch <- val
		}()
		return ch
	}

	// Start keyA and verify keyB starts concurrently (no global weight=2 serialization).
	a1 := readKey("keyA", &keyABuilds)
	select {
	case got := <-started:
		if got != "keyA" {
			t.Fatalf("started %q, want keyA", got)
		}
	case <-time.After(time.Second):
		t.Fatal("keyA did not start")
	}

	// Coalesce multiple concurrent callers for identical keyA via singleflight.
	a2 := readKey("keyA", &keyABuilds)
	a3 := readKey("keyA", &keyABuilds)

	// Distinct keyB must build concurrently with keyA.
	b1 := readKey("keyB", &keyBBuilds)
	select {
	case got := <-started:
		if got != "keyB" {
			t.Fatalf("started %q, want keyB", got)
		}
	case <-time.After(time.Second):
		t.Fatal("distinct keyB blocked behind keyA build")
	}

	// Even with both build slots occupied, a warm cache hit completes immediately without waiting.
	warmDone := make(chan string, 1)
	go func() {
		val, err := cache.Read(ctx, source, "warm", func(context.Context) (string, error) {
			t.Error("warm cache hit unexpectedly invoked build")
			return "", nil
		})
		if err != nil {
			warmDone <- "err:" + err.Error()
			return
		}
		warmDone <- val
	}()
	select {
	case got := <-warmDone:
		if got != "warm-val" {
			t.Fatalf("warm hit = %q, want warm-val", got)
		}
	case <-time.After(time.Second):
		t.Fatal("warm cache hit blocked behind busy build slots")
	}

	close(release)
	for name, ch := range map[string]<-chan string{"a1": a1, "a2": a2, "a3": a3} {
		if got := <-ch; got != "keyA-built" {
			t.Fatalf("%s = %q, want keyA-built", name, got)
		}
	}
	if got := <-b1; got != "keyB-built" {
		t.Fatalf("b1 = %q, want keyB-built", got)
	}
	if keyABuilds.Load() != 1 {
		t.Fatalf("keyA builds = %d, want 1 (singleflight coalescing)", keyABuilds.Load())
	}
	if keyBBuilds.Load() != 1 {
		t.Fatalf("keyB builds = %d, want 1", keyBBuilds.Load())
	}
}
