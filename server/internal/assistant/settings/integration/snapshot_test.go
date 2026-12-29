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
	"github.com/nwverse/persona/server/internal/assistant/settings/timezone"
	w "github.com/nwverse/persona/server/internal/assistantwire"
)

type snapshotResultKey struct{}
type buildGateKey struct{}

type buildGateStore struct {
	g.CompositeStore
}

func (st *buildGateStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if gate, ok := ctx.Value(buildGateKey{}).(func()); ok && key != settings.ProfileKey {
		gate()
	}
	return st.CompositeStore.Setting(ctx, key, out)
}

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
			st := new(buildGateStore)
			g.Put(t, st, settings.ProfileKey, assistant.Settings{Main: g.Main, Zone: timezone.Named("UTC")})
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
				buildCtx := context.WithValue(ctx, buildGateKey{}, sync.OnceFunc(func() {
					close(h.entered)
					<-h.release
				}))
				publishers.Go(func() { s.Resync(buildCtx) })
				select {
				case <-h.entered:
				case <-ctx.Done():
					t.Fatal("snapshot build not reached")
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
				// Join the in-flight load before writing while the earlier build still holds pubMu.build.
				if s.Location(ctx).String() != "UTC" {
					t.Fatal("old read did not finish")
				}
			}
			// A menu-only edit installs the whole updated row without publishing.
			g.Put(t, st, settings.ProfileKey, assistant.Settings{Main: g.Other, Zone: timezone.Named("Asia/Tokyo")})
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

type slimSnapshotHub struct {
	*snapshotStallHub
	slim  bool
	mu    sync.Mutex
	snaps []w.Snapshot
}

func (h *slimSnapshotHub) Hello(ctx context.Context) (w.Hello, error) {
	hello, err := h.snapshotStallHub.Hello(ctx)
	hello.SlimSnapshot = h.slim
	return hello, err
}

func (h *slimSnapshotHub) Snapshot(ctx context.Context, snap w.Snapshot) (w.SnapshotResult, error) {
	h.mu.Lock()
	h.snaps = append(h.snaps, snap)
	h.mu.Unlock()
	return h.snapshotStallHub.Snapshot(ctx, snap)
}

func TestSnapshotSlimDedupeAndUnlockBeforeRPC(t *testing.T) {
	st := new(g.CompositeStore)
	g.Put(t, st, settings.ProfileKey, assistant.Settings{Main: g.Main, Zone: timezone.Named("UTC")})
	node := g.Inventory("server", g.Main, g.Other)
	stall := &snapshotStallHub{Node: node, entered: make(chan struct{}), release: make(chan struct{})}
	h := &slimSnapshotHub{snapshotStallHub: stall, slim: true}
	s := assistant.New(assistant.Options{Hub: h, Devices: node.Fleet(), Store: func() assistant.Store { return st }, Logf: t.Logf})
	t.Cleanup(s.Close)
	releaseRPC := sync.OnceFunc(func() { close(stall.release) })
	defer releaseRPC()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	// 1. Initial Resync delivers a slimmed snapshot (Work/Tasks/Channels/Inbox/Title stripped).
	s.Resync(ctx)
	h.mu.Lock()
	if len(h.snaps) != 1 {
		h.mu.Unlock()
		t.Fatalf("got %d snapshots, want 1", len(h.snaps))
	}
	first := h.snaps[0]
	h.mu.Unlock()
	if first.Work != nil || first.Tasks != nil || first.Channels != nil || first.Inbox != nil {
		t.Fatalf("slim snapshot retained ignored fields: work=%v tasks=%d channels=%v inbox=%v",
			first.Work != nil, len(first.Tasks), first.Channels != nil, first.Inbox != nil)
	}
	for _, sv := range first.Sessions {
		if sv.Title != "" || sv.Direction != nil {
			t.Fatalf("slim snapshot retained unused session view fields: %+v", sv)
		}
	}

	// 2. Slow RPC must not hold pubMu: FleetUp acquires pubMu and must return immediately.
	stall.armed.Store(true)
	resyncDone := make(chan struct{})
	go func() {
		s.Resync(ctx)
		close(resyncDone)
	}()
	select {
	case <-stall.entered:
	case <-ctx.Done():
		t.Fatal("stalled snapshot RPC was not reached")
	}
	fleetDone := make(chan struct{})
	go func() {
		s.FleetUp(ctx)
		close(fleetDone)
	}()
	select {
	case <-fleetDone:
	case <-time.After(2 * time.Second):
		t.Fatal("FleetUp blocked on pubMu while snapshot RPC was in flight")
	}
	releaseRPC()
	select {
	case <-resyncDone:
	case <-ctx.Done():
		t.Fatal("stalled Resync did not finish after release")
	}
}
