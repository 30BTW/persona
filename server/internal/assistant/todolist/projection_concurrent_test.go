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
