package integration_test

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	g "github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	w "github.com/nwverse/persona/server/internal/assistantwire"
)

type snapshotResultKey struct{}

type profileHub struct{ *snapshotStallHub }

func (h profileHub) Snapshot(ctx context.Context, snap w.Snapshot) (w.SnapshotResult, error) {
	if ch, ok := ctx.Value(snapshotResultKey{}).(chan w.Snapshot); ok {
		ch <- snap
	}
	return h.snapshotStallHub.Snapshot(ctx, snap)
}

func TestSnapshotProfilePublication(t *testing.T) {
	for _, name := range []string{"blocked read", "waiting for build"} {
		t.Run(name, func(t *testing.T) {
			wait := name == "waiting for build"
			st := new(g.CompositeStore)
			g.Put(t, st, settings.ProfileKey, assistant.Settings{Main: g.Main, Timezone: "UTC"})
			h := &snapshotStallHub{Node: g.Inventory("server", g.Main, g.Other), entered: make(chan struct{}), release: make(chan struct{})}
			s := assistant.New(assistant.Options{Hub: profileHub{h}, Store: func() assistant.Store { return st }, Logf: t.Logf})
			t.Cleanup(s.Close)
			var publishers sync.WaitGroup
			t.Cleanup(publishers.Wait)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			publish := func(ctx context.Context) <-chan w.Snapshot {
				result := make(chan w.Snapshot, 1)
				publishers.Go(func() { s.Resync(context.WithValue(ctx, snapshotResultKey{}, result)) })
				return result
			}
			receive := func(ch <-chan w.Snapshot) w.Snapshot {
				t.Helper()
				select {
				case snap := <-ch:
					return snap
				case <-ctx.Done():
					t.Fatal("publish blocked")
					return w.Snapshot{}
				}
			}
			s.Resync(ctx)
			releaseBuild := sync.OnceFunc(func() { close(h.release) })
			defer releaseBuild()
			if wait {
				h.armed.Store(true)
				publishers.Go(func() { s.Resync(ctx) })
				select {
				case <-h.entered:
				case <-ctx.Done():
					t.Fatal("hub not reached")
				}
			}
			// Expire the profile and prevent ProfileChanged from warming it again.
			st.FailKey(settings.ProfileKey, context.DeadlineExceeded)
			s.ProfileChanged(ctx)
			st.FailKey(settings.ProfileKey, nil)
			read, release := make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			defer unblock()
			trace := &g.Trace{AfterDigestRead: sync.OnceFunc(func() { close(read); <-release })}
			old := publish(trace.Context(ctx))
			select {
			case <-read:
			case <-ctx.Done():
				t.Fatal("preload did not reach the store before the build lock")
			}
			if wait {
				unblock()
				// Join the in-flight load before writing. The hub still holds the build lock.
				if s.Location(ctx).String() != "UTC" {
					t.Fatal("old read did not finish")
				}
			}
			// A menu-only edit installs the whole updated row without publishing.
			g.Put(t, st, settings.ProfileKey, assistant.Settings{Main: g.Other, Timezone: "Asia/Tokyo"})
			new(g.Trace).Do(t, s, "PATCH", g.Root, `{"main_context_menu":true}`, http.StatusOK)
			releaseBuild()
			newer := receive(publish(ctx))
			unblock()
			older := receive(old)
			for _, snap := range []w.Snapshot{newer, older} {
				if snap.Profile == nil || snap.Profile.Main != g.Other || snap.Profile.Timezone != "Asia/Tokyo" ||
					!slices.ContainsFunc(snap.Sessions, func(v w.SessionView) bool { return v.SessionID == g.Other }) {
					t.Fatalf("stale snapshot: %+v", snap.Profile)
				}
			}
			if !wait && older.Seq <= newer.Seq {
				t.Fatal("blocked publisher did not publish last")
			}
		})
	}
}

type snapshotStore struct{ g.CompositeStore }

func (st *snapshotStore) SettingsWithAttentionDigest(ctx context.Context, key string, out any) (*int, error) {
	if n, ok := ctx.Value(st).(*atomic.Int32); ok {
		n.Add(1)
	}
	return st.CompositeStore.SettingsWithAttentionDigest(ctx, key, out)
}

func TestSnapshotProfileFailureKeepsMain(t *testing.T) {
	st := new(snapshotStore)
	g.Put(t, st, settings.ProfileKey, assistant.Settings{Main: g.Main, Leaders: []string{g.Other}})
	h := profileHub{&snapshotStallHub{Node: g.Inventory("server", g.Main, g.Other)}}
	s := assistant.New(assistant.Options{Hub: h, Store: func() assistant.Store { return st }, Logf: t.Logf})
	t.Cleanup(s.Close)
	s.Resync(t.Context())
	st.FailKey(settings.ProfileKey, context.DeadlineExceeded)
	s.ProfileChanged(t.Context())
	var reads atomic.Int32
	ctx := context.WithValue(t.Context(), st, &reads)
	result := make(chan w.Snapshot, 1)
	s.Resync(context.WithValue(ctx, snapshotResultKey{}, result))
	select {
	case snap := <-result:
		if reads.Load() != 1 || snap.Profile != nil || !snap.Partial ||
			!slices.ContainsFunc(snap.Sessions, func(v w.SessionView) bool { return v.SessionID == g.Main && v.Title != "" }) {
			t.Fatalf("reads=%d partial=%v profile=%v sessions=%v", reads.Load(), snap.Partial, snap.Profile, snap.Sessions)
		}
	default:
		t.Fatal("missing snapshot")
	}
}
