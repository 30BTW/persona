package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestStaleTracksSnapshotCannotResurrectArchivedSpaceOrEvictNewlyCreatedSpace(t *testing.T) {
	t.Run("stale_render_blocked_in_tracks_across_archive_cannot_repopulate_cache", func(t *testing.T) {
		firstTracksEntered := make(chan struct{}, 1)
		releaseFirstTracks := make(chan struct{})
		renderDone := make(chan error, 1)

		var tracksCalls atomic.Int32
		var archived atomic.Bool

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.URL.Path == "/api/v1/assistant/tracks" && r.Method == http.MethodGet:
				if tracksCalls.Add(1) == 1 {
					select {
					case firstTracksEntered <- struct{}{}:
					default:
					}
					<-releaseFirstTracks
					// Return pre-archive snapshot where "finance" is still active.
					_ = json.NewEncoder(w).Encode(map[string]any{
						"tracks": []map[string]any{spaceTrack("finance", "财务"), spaceTrack("reading", "阅读")},
					})
					return
				}
				fin := spaceTrack("finance", "财务")
				fin["archived"] = archived.Load()
				_ = json.NewEncoder(w).Encode(map[string]any{
					"tracks": []map[string]any{fin, spaceTrack("reading", "阅读")},
				})
			case r.URL.Path == "/api/v1/assistant/tracks/finance" && r.Method == http.MethodPut:
				archived.Store(true)
				w.WriteHeader(http.StatusOK)
			case r.URL.Path == "/api/v1/assistant/tracks/finance/conversations":
				// Even if a slow/eventually-consistent node answers 200 for the stale render,
				// snapshot fencing must prevent it from repopulating shared cache for the archived space.
				_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m1", "total": 4, "conversations": []map[string]any{}})
			case r.URL.Path == "/api/v1/assistant/tracks/finance/space-md":
				_ = json.NewEncoder(w).Encode(SpaceMD{Content: "STALE FINANCE SECRET", Digest: "d1"})
			case r.URL.Path == "/api/v1/assistant/tracks/reading/conversations":
				_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m1", "total": 1, "conversations": []map[string]any{}})
			case r.URL.Path == "/api/v1/assistant/tracks/reading/space-md":
				_ = json.NewEncoder(w).Encode(SpaceMD{Content: "Reading notes", Digest: "r1"})
			case r.URL.Path == "/api/v1/assistant/tracks/launchers":
				_ = json.NewEncoder(w).Encode(TrackLaunchers{
					Default:   TrackLauncherDefault{Launcher: "claude"},
					Launchers: []TrackLauncher{{Name: "claude", DisplayName: "Claude"}},
				})
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(srv.Close)
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(releaseFirstTracks) }) }
		t.Cleanup(release)

		a := &App{client: NewClient(srv.URL, "test-token")}

		// 1. Start a render for "finance" and park it in GET /tracks before archive happens.
		go func() {
			_, err := a.render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
				Contribution: "space", State: "finance", UIVersion: 8,
			}})
			renderDone <- err
		}()

		select {
		case <-firstTracksEntered:
		case <-time.After(5 * time.Second):
			t.Fatal("stale render never entered GET /tracks")
		}

		// 2. Archive "finance" while the stale render is still blocked in GET /tracks.
		res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Contribution: "space", State: "finance", Action: "archive",
			Values: map[string]string{"slug": "finance"}, UIVersion: 8,
		}})
		if err != nil || res == nil || res.View == nil {
			t.Fatalf("archive failed: res=%#v err=%v", res, err)
		}

		// 3. Release the stale pre-archive Tracks response and wait for the stale render to finish.
		release()
		if err := <-renderDone; err != nil {
			t.Fatalf("stale render error: %v", err)
		}

		// 4. Archived "finance" must NOT be resurrected in trackState, spaceMD, counts, or launchers.
		now := clock()
		if md, ok := a.cache.getSpaceMD("finance", now); ok {
			t.Fatalf("stale render repopulated archived spaceMD: %q", md)
		}
		if cnt, ok := a.cache.getCount("finance", now); ok {
			t.Fatalf("stale render repopulated archived count: %d", cnt)
		}
		if l, ok := a.cache.getLaunchers("finance", now); ok {
			t.Fatalf("stale render repopulated archived launchers: %#v", l)
		}
		a.cache.mu.Lock()
		_, hasTrackState := a.cache.trackState["finance"]
		a.cache.mu.Unlock()
		if hasTrackState {
			t.Fatal("stale render resurrected trackState for archived space")
		}
	})

	t.Run("stale_render_blocked_in_tracks_across_create_cannot_evict_new_space_cache", func(t *testing.T) {
		firstTracksEntered := make(chan struct{}, 1)
		releaseFirstTracks := make(chan struct{})
		renderDone := make(chan error, 1)

		var tracksCalls atomic.Int32
		var created atomic.Bool

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.URL.Path == "/api/v1/assistant/tracks" && r.Method == http.MethodGet:
				if tracksCalls.Add(1) == 1 {
					select {
					case firstTracksEntered <- struct{}{}:
					default:
					}
					<-releaseFirstTracks
					// Pre-create snapshot: does NOT include "travel".
					_ = json.NewEncoder(w).Encode(map[string]any{
						"tracks": []map[string]any{spaceTrack("reading", "阅读")},
					})
					return
				}
				list := []map[string]any{spaceTrack("reading", "阅读")}
				if created.Load() {
					list = append(list, spaceTrack("travel", "旅行"))
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"tracks": list})
			case r.URL.Path == "/api/v1/assistant/tracks" && r.Method == http.MethodPost:
				created.Store(true)
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(spaceTrack("travel", "旅行"))
			case r.URL.Path == "/api/v1/assistant/tracks/reading/conversations":
				_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m1", "total": 1, "conversations": []map[string]any{}})
			case r.URL.Path == "/api/v1/assistant/tracks/reading/space-md":
				_ = json.NewEncoder(w).Encode(SpaceMD{Content: "Reading", Digest: "r1"})
			case r.URL.Path == "/api/v1/assistant/tracks/travel/conversations":
				_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m1", "total": 2, "conversations": []map[string]any{}})
			case r.URL.Path == "/api/v1/assistant/tracks/travel/space-md":
				_ = json.NewEncoder(w).Encode(SpaceMD{Content: "Fresh Travel Plan", Digest: "t1"})
			case r.URL.Path == "/api/v1/assistant/tracks/launchers":
				_ = json.NewEncoder(w).Encode(TrackLaunchers{
					Default:   TrackLauncherDefault{Launcher: "claude"},
					Launchers: []TrackLauncher{{Name: "claude", DisplayName: "Claude"}},
				})
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(srv.Close)
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(releaseFirstTracks) }) }
		t.Cleanup(release)

		a := &App{client: NewClient(srv.URL, "test-token")}

		// 1. Start a home render before "travel" exists and park it in GET /tracks.
		go func() {
			_, err := a.render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
				Contribution: "home", State: "", UIVersion: 8,
			}})
			renderDone <- err
		}()

		select {
		case <-firstTracksEntered:
		case <-time.After(5 * time.Second):
			t.Fatal("pre-create render never entered GET /tracks")
		}

		// 2. Create "travel" and render it so its cache is freshly warmed.
		res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Contribution: "new", Action: "create",
			Values: map[string]string{"title": "旅行", "slug": "travel"},
		}})
		if err != nil || res == nil || res.Push == nil || res.Push.State != "travel" {
			t.Fatalf("create failed: res=%#v err=%v", res, err)
		}
		if _, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Contribution: "space", State: "travel", UIVersion: 8,
		}}); err != nil {
			t.Fatalf("render travel: %v", err)
		}
		if md, ok := a.cache.getSpaceMD("travel", clock()); !ok || md != "Fresh Travel Plan" {
			t.Fatalf("expected warm travel spaceMD before release, got %q ok=%v", md, ok)
		}

		// 3. Release the older pre-create Tracks response (missing "travel").
		release()
		if err := <-renderDone; err != nil {
			t.Fatalf("pre-create render failed: %v", err)
		}

		// 4. Freshly created "travel" cache must remain intact.
		now := clock()
		if md, ok := a.cache.getSpaceMD("travel", now); !ok || md != "Fresh Travel Plan" {
			t.Fatalf("stale pre-create render evicted new spaceMD: got %q ok=%v", md, ok)
		}
		if cnt, ok := a.cache.getCount("travel", now); !ok || cnt != 2 {
			t.Fatalf("stale pre-create render evicted new count: got %d ok=%v", cnt, ok)
		}
		if l, ok := a.cache.getLaunchers("travel", now); !ok || l.Default.Launcher != "claude" {
			t.Fatalf("stale pre-create render evicted new launchers: got %#v ok=%v", l, ok)
		}
	})
}

func TestFanOutSemaphoreWaitFencesPostReconcileInvalidation(t *testing.T) {
	// Six spaces guarantee that with fetchParallel=4, later goroutines queue on sem AFTER
	// reconcileTracksSnapshotForEpoch runs. Archiving "finance" while it is queued on sem
	// must prevent its delayed fan-out goroutines from repopulating spaceMD or counts.
	semFull := make(chan struct{}, 1)
	releaseSem := make(chan struct{})
	renderDone := make(chan error, 1)

	var inFlightBlocker atomic.Int32
	var financeArchived atomic.Bool

	blockerSlugs := []string{"s1", "s2", "s3", "s4"}
	isBlocker := func(path string) bool {
		for _, s := range blockerSlugs {
			if strings.Contains(path, "/tracks/"+s+"/") {
				return true
			}
		}
		return false
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v1/assistant/tracks" && r.Method == http.MethodGet:
			list := make([]map[string]any, 0, 6)
			for _, s := range blockerSlugs {
				list = append(list, spaceTrack(s, s))
			}
			list = append(list, spaceTrack("s5", "s5"))
			fin := spaceTrack("finance", "财务")
			fin["archived"] = financeArchived.Load()
			list = append(list, fin)
			_ = json.NewEncoder(w).Encode(map[string]any{"tracks": list})
		case r.URL.Path == "/api/v1/assistant/tracks/finance" && r.Method == http.MethodPut:
			financeArchived.Store(true)
			w.WriteHeader(http.StatusOK)
		case isBlocker(r.URL.Path):
			if inFlightBlocker.Add(1) >= fetchParallel {
				select {
				case semFull <- struct{}{}:
				default:
				}
			}
			<-releaseSem
			if strings.HasSuffix(r.URL.Path, "/space-md") {
				_ = json.NewEncoder(w).Encode(SpaceMD{Content: "ok", Digest: "d"})
			} else {
				_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m1", "total": 1, "conversations": []map[string]any{}})
			}
		case strings.HasSuffix(r.URL.Path, "/space-md"):
			_ = json.NewEncoder(w).Encode(SpaceMD{Content: "QUEUED FINANCE SECRET", Digest: "df"})
		case strings.HasSuffix(r.URL.Path, "/conversations"):
			_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m1", "total": 9, "conversations": []map[string]any{}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseSem) }) }
	t.Cleanup(release)

	a := &App{client: NewClient(srv.URL, "test-token")}

	// 1. Start overview render across 6 spaces; s1..s4 saturate fetchParallel=4 while finance waits on sem.
	go func() {
		_, err := a.render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
			Contribution: "home", State: "", UIVersion: 8,
		}})
		renderDone <- err
	}()

	select {
	case <-semFull:
	case <-time.After(5 * time.Second):
		t.Fatal("fetchAll semaphore never saturated")
	}

	// 2. Archive "finance" (invalidating its cache and trackState) while its goroutines wait on sem.
	if err := a.client.Archive(t.Context(), Track{Slug: "finance", Revision: 1}, true); err != nil {
		t.Fatalf("direct archive: %v", err)
	}
	a.cache.invalidateSpaceForEpoch("finance", a.cache.epoch())

	// 3. Release sem so queued goroutines proceed.
	release()
	if err := <-renderDone; err != nil {
		t.Fatalf("overview render failed: %v", err)
	}

	// 4. Queued "finance" fan-out goroutines must not have committed spaceMD or count into cache.
	now := clock()
	if md, ok := a.cache.getSpaceMD("finance", now); ok {
		t.Fatalf("queued fan-out goroutine populated archived spaceMD: %q", md)
	}
	if cnt, ok := a.cache.getCount("finance", now); ok {
		t.Fatalf("queued fan-out goroutine populated archived count: %d", cnt)
	}
}

func TestCrossEndpointAccessDenialSuppressesParallelDataAndEvictsCache(t *testing.T) {
	t.Run("selected_space_md_403_suppresses_conversations_and_launchers", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/v1/assistant/tracks":
				_ = json.NewEncoder(w).Encode(map[string]any{"tracks": []map[string]any{spaceTrack("finance", "财务")}})
			case "/api/v1/assistant/tracks/finance/conversations":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"machine_id": "m1", "total": 3,
					"conversations": []map[string]any{chat("s-1", "SECRET TAX CHAT", time.Now())},
				})
			case "/api/v1/assistant/tracks/finance/space-md":
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "forbidden", "scope": "spaces"})
			case "/api/v1/assistant/tracks/launchers":
				_ = json.NewEncoder(w).Encode(TrackLaunchers{
					Default:   TrackLauncherDefault{Launcher: "claude"},
					Launchers: []TrackLauncher{{Name: "claude", DisplayName: "Claude Secret"}},
				})
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		a := &App{client: NewClient(srv.URL, "test-token")}
		v, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Contribution: "space", State: "finance", UIVersion: 8,
		}})
		if err != nil {
			t.Fatalf("render: %v", err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("CheckView: %v", err)
		}
		rendered := viewText(v)
		if strings.Contains(rendered, "SECRET TAX CHAT") || strings.Contains(rendered, "Claude Secret") {
			t.Fatalf("403 on space-md failed to suppress parallel conversations/launchers: %s", rendered)
		}
		now := clock()
		if _, ok := a.cache.getCount("finance", now); ok {
			t.Fatal("count cache survived space-md 403 denial")
		}
		if _, ok := a.cache.getLaunchers("finance", now); ok {
			t.Fatal("launchers cache survived space-md 403 denial")
		}
	})

	t.Run("selected_space_launchers_403_suppresses_conversations_and_space_md", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/v1/assistant/tracks":
				_ = json.NewEncoder(w).Encode(map[string]any{"tracks": []map[string]any{spaceTrack("finance", "财务")}})
			case "/api/v1/assistant/tracks/finance/conversations":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"machine_id": "m1", "total": 2,
					"conversations": []map[string]any{chat("s-2", "SECRET CHAT 2", time.Now())},
				})
			case "/api/v1/assistant/tracks/finance/space-md":
				_ = json.NewEncoder(w).Encode(SpaceMD{Content: "SECRET MD BODY", Digest: "d1"})
			case "/api/v1/assistant/tracks/launchers":
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "missing scope", "scope": "spaces"})
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		a := &App{client: NewClient(srv.URL, "test-token")}
		v, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Contribution: "space", State: "finance", UIVersion: 8,
		}})
		if err != nil {
			t.Fatalf("render: %v", err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("CheckView: %v", err)
		}
		rendered := viewText(v)
		if strings.Contains(rendered, "SECRET CHAT 2") || strings.Contains(rendered, "SECRET MD BODY") {
			t.Fatalf("403 on launchers failed to suppress parallel conversations/space-md: %s", rendered)
		}
		now := clock()
		if _, ok := a.cache.getSpaceMD("finance", now); ok {
			t.Fatal("spaceMD cache survived launchers 403 denial")
		}
		if _, ok := a.cache.getCount("finance", now); ok {
			t.Fatal("count cache survived launchers 403 denial")
		}
	})

	t.Run("all_overview_space_md_403_suppresses_merged_conversations_and_count", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/v1/assistant/tracks":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"tracks": []map[string]any{spaceTrack("reading", "阅读"), spaceTrack("finance", "财务")},
				})
			case "/api/v1/assistant/tracks/reading/conversations":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"machine_id": "m1", "total": 1,
					"conversations": []map[string]any{chat("r-1", "Public Book Club", time.Now())},
				})
			case "/api/v1/assistant/tracks/reading/space-md":
				_ = json.NewEncoder(w).Encode(SpaceMD{Content: "Public reading list", Digest: "r1"})
			case "/api/v1/assistant/tracks/finance/conversations":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"machine_id": "m1", "total": 5,
					"conversations": []map[string]any{chat("f-1", "PRIVATE AUDIT CHAT", time.Now())},
				})
			case "/api/v1/assistant/tracks/finance/space-md":
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "forbidden", "scope": "spaces"})
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		a := &App{client: NewClient(srv.URL, "test-token")}
		v, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Contribution: "home", State: "", UIVersion: 8,
		}})
		if err != nil {
			t.Fatalf("render home: %v", err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("CheckView: %v", err)
		}
		rendered := viewText(v)
		if !strings.Contains(rendered, "Public Book Club") {
			t.Fatalf("overview lost unaffected reading conversation: %s", rendered)
		}
		if strings.Contains(rendered, "PRIVATE AUDIT CHAT") || strings.Contains(rendered, "5 个对话") {
			t.Fatalf("overview leaked finance conversation/count despite space-md 403: %s", rendered)
		}
		if _, ok := a.cache.getCount("finance", clock()); ok {
			t.Fatal("finance count remained cached after space-md 403")
		}
	})
}

func TestTrackSignatureCoversPolicyAndMemoryBoundaryFields(t *testing.T) {
	base := Track{
		Slug:     "finance",
		Kind:     "space",
		Revision: 1,
		Template: "space",
	}
	base.Config.Sidebar.Group = "spaces"
	base.Config.Assembly = "track"
	base.Config.UserInstructions = "space_md"
	base.Config.Context = "track"
	base.Config.Dispatch = json.RawMessage(`{"launcher":"claude","allow_external_adapters":true}`)

	// Reordered JSON object keys in Dispatch must canonicalize to the same signature.
	reordered := base
	reordered.Config.Dispatch = json.RawMessage(`{"allow_external_adapters": true, "launcher": "claude"}`)
	if trackSignature(base) != trackSignature(reordered) {
		t.Fatal("reordered JSON keys produced different trackSignature")
	}

	mutations := []struct {
		name   string
		mutate func(*Track)
	}{
		{"space_privacy_enabled", func(tr *Track) { tr.Config.SpacePrivacy = true }},
		{"assembly_changed", func(tr *Track) { tr.Config.Assembly = "assistant" }},
		{"user_instructions_cleared", func(tr *Track) { tr.Config.UserInstructions = "" }},
		{"domain_changed", func(tr *Track) { tr.Config.Domain = "wealth" }},
		{"projects_changed", func(tr *Track) { tr.Config.Projects = []string{"tax-2026"} }},
		{"config_default_categories_changed", func(tr *Track) { tr.Config.DefaultCategories = []string{"finance"} }},
		{"tag_focus_changed", func(tr *Track) { tr.Config.TagFocus = []string{"legal_id"} }},
		{"context_changed", func(tr *Track) { tr.Config.Context = "none" }},
		{"template_changed", func(tr *Track) { tr.Template = "health" }},
		{"config_template_changed", func(tr *Track) { tr.Config.Template = "health" }},
	}

	for _, tc := range mutations {
		t.Run(tc.name, func(t *testing.T) {
			var cache pageCache
			now := clock()
			cache.reconcileTracks([]Track{base})
			cache.setSpaceMD("finance", "CACHED BEFORE POLICY CHANGE", now)
			cache.setCount("finance", 4, now)
			cache.mu.Lock()
			cache.setLaunchersLocked("finance", TrackLaunchers{Default: TrackLauncherDefault{Launcher: "claude"}}, now)
			cache.mu.Unlock()

			mutated := base
			tc.mutate(&mutated)
			if mutated.Revision != base.Revision {
				t.Fatalf("test setup error: revision changed")
			}

			cache.reconcileTracks([]Track{mutated})
			if md, ok := cache.getSpaceMD("finance", now); ok {
				t.Fatalf("%s left stale spaceMD cached: %q", tc.name, md)
			}
			if cnt, ok := cache.getCount("finance", now); ok {
				t.Fatalf("%s left stale count cached: %d", tc.name, cnt)
			}
			if l, ok := cache.getLaunchers("finance", now); ok {
				t.Fatalf("%s left stale launchers cached: %#v", tc.name, l)
			}
		})
	}
}

func TestSpaceMDRevisionProvisionalAndConflictHandling(t *testing.T) {
	t.Run("provisional_space_md_renders_read_only_without_save_action", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/v1/assistant/tracks":
				_ = json.NewEncoder(w).Encode(map[string]any{"tracks": []map[string]any{spaceTrack("reading", "阅读")}})
			case "/api/v1/assistant/tracks/reading/space-md":
				_ = json.NewEncoder(w).Encode(SpaceMD{
					Revision:    3,
					Provisional: true,
					Content:     "Provisional draft content",
					Digest:      "d-prov",
				})
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		a := &App{client: NewClient(srv.URL, "test-token")}
		v, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Contribution: "edit", State: "reading", UIVersion: 8,
		}})
		if err != nil {
			t.Fatalf("render edit provisional: %v", err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("CheckView: %v", err)
		}
		if !v.NoCache {
			t.Fatal("provisional edit view must set NoCache")
		}
		rendered := viewText(v)
		if !strings.Contains(rendered, "待确认的临时版本") || !strings.Contains(rendered, "Provisional draft content") {
			t.Fatalf("unexpected provisional view: %s", rendered)
		}
		for _, it := range v.Sections[0].Items {
			if it.Action != nil && it.Action.ID == "save" {
				t.Fatalf("provisional edit view must not expose save button: %#v", it)
			}
			if it.Type == wire.ComponentField && it.Name == "content" {
				t.Fatalf("provisional edit view must not expose editable content field: %#v", it)
			}
		}
	})

	t.Run("positive_revision_roundtrips_base_revision_and_zero_omits_it", func(t *testing.T) {
		var (
			mu            sync.Mutex
			getRevision   int64 = 7
			capturedBody  map[string]any
			putCount      int
			conflictOnPut bool
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			mu.Lock()
			defer mu.Unlock()
			switch {
			case r.URL.Path == "/api/v1/assistant/tracks":
				_ = json.NewEncoder(w).Encode(map[string]any{"tracks": []map[string]any{spaceTrack("reading", "阅读")}})
			case r.URL.Path == "/api/v1/assistant/tracks/reading/space-md" && r.Method == http.MethodGet:
				_ = json.NewEncoder(w).Encode(SpaceMD{Revision: getRevision, Content: "hello", Digest: "d7"})
			case r.URL.Path == "/api/v1/assistant/tracks/reading/space-md" && r.Method == http.MethodPut:
				putCount++
				capturedBody = nil
				_ = json.NewDecoder(r.Body).Decode(&capturedBody)
				if conflictOnPut {
					w.WriteHeader(http.StatusConflict)
					_ = json.NewEncoder(w).Encode(map[string]any{"error": "space_md_stale"})
					return
				}
				_ = json.NewEncoder(w).Encode(SpaceMD{Revision: getRevision + 1, Content: "updated", Digest: "d8"})
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		a := &App{client: NewClient(srv.URL, "test-token")}

		// 1. Positive revision: editView embeds revision and save sends base_revision.
		v, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Contribution: "edit", State: "reading", UIVersion: 8,
		}})
		if err != nil {
			t.Fatalf("render edit rev=7: %v", err)
		}
		var saveAct *wire.Action
		for _, it := range v.Sections[0].Items {
			if it.Action != nil && it.Action.ID == "save" {
				saveAct = it.Action
			}
		}
		if saveAct == nil || saveAct.Values["revision"] != "7" {
			t.Fatalf("save action missing revision=7: %#v", saveAct)
		}
		vals := map[string]string{
			"slug":     saveAct.Values["slug"],
			"digest":   saveAct.Values["digest"],
			"revision": saveAct.Values["revision"],
			"content":  "updated",
		}
		if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Contribution: "edit", State: "reading", Action: "save", Values: vals,
		}}); err != nil {
			t.Fatalf("save rev=7: %v", err)
		}
		mu.Lock()
		gotBaseRev, hasBaseRev := capturedBody["base_revision"]
		mu.Unlock()
		if !hasBaseRev || gotBaseRev != float64(7) {
			t.Fatalf("expected base_revision=7 in PUT body, got %#v", capturedBody)
		}

		// 2. Older hub (Revision == 0): editView omits revision and save omits base_revision.
		mu.Lock()
		getRevision = 0
		mu.Unlock()
		v0, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Contribution: "edit", State: "reading", UIVersion: 8,
		}})
		if err != nil {
			t.Fatalf("render edit rev=0: %v", err)
		}
		saveAct = nil
		for _, it := range v0.Sections[0].Items {
			if it.Action != nil && it.Action.ID == "save" {
				saveAct = it.Action
			}
		}
		if saveAct == nil {
			t.Fatal("missing save action for rev=0")
		}
		if _, exists := saveAct.Values["revision"]; exists {
			t.Fatalf("older hub rev=0 must omit revision value, got %#v", saveAct.Values)
		}
		if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Contribution: "edit", State: "reading", Action: "save",
			Values: map[string]string{"slug": "reading", "digest": "d7", "content": "updated"},
		}}); err != nil {
			t.Fatalf("save rev=0: %v", err)
		}
		mu.Lock()
		_, hasBaseRev = capturedBody["base_revision"]
		putsBeforeInvalid := putCount
		mu.Unlock()
		if hasBaseRev {
			t.Fatalf("older hub save must omit base_revision, got %#v", capturedBody)
		}

		// 3. Malformed revision values are refused with notice and zero PUTs.
		for _, badRev := range []string{"0", "-2", "not-a-number"} {
			res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Contribution: "edit", State: "reading", Action: "save",
				Values: map[string]string{"slug": "reading", "digest": "d7", "revision": badRev, "content": "x"},
			}})
			if err != nil || res == nil || res.Toast == "" {
				t.Fatalf("bad revision %q: got res=%#v err=%v, want notice", badRev, res, err)
			}
		}
		mu.Lock()
		if putCount != putsBeforeInvalid {
			t.Fatalf("malformed revision triggered PUT call (%d -> %d)", putsBeforeInvalid, putCount)
		}
		conflictOnPut = true
		mu.Unlock()

		// 4. 409 Conflict on save must invalidate cached SPACE.md so stale content is not served.
		a.cache.setSpaceMD("reading", "STALE CACHED MD", clock())
		_, err = a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Contribution: "edit", State: "reading", Action: "save",
			Values: map[string]string{"slug": "reading", "digest": "d7", "revision": "7", "content": "conflict"},
		}})
		if err == nil {
			t.Fatal("expected 409 error from save")
		}
		if md, ok := a.cache.getSpaceMD("reading", clock()); ok {
			t.Fatalf("409 conflict left stale spaceMD cached: %q", md)
		}
	})
}

func TestCrossSpaceActionAndChatSendDriftBoundaries(t *testing.T) {
	var sendCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v1/assistant/tracks" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tracks": []map[string]any{spaceTrack("reading", "阅读"), spaceTrack("finance", "财务")},
			})
		case r.URL.Path == "/api/v1/assistant/tracks" && r.Method == http.MethodPost:
			w.WriteHeader(http.StatusCreated)
			// Return empty slug to verify safe fallback to requested slug.
			_ = json.NewEncoder(w).Encode(map[string]any{"title": "新空间"})
		case r.URL.Path == "/api/v1/assistant/tracks/reading/conversations/s-1/messages" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(ChatMessages{
				Conversation: Conversation{SessionID: "s-1", MachineID: "m-1", Title: "Book Club", Space: "reading"},
				Messages:     []ChatMessage{{Seq: 1, Role: "user", Text: "hi"}},
			})
		case strings.HasSuffix(r.URL.Path, "/messages") && r.Method == http.MethodPost:
			sendCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	a := &App{client: NewClient(srv.URL, "test-token")}

	// 1. Cross-space drift on chat, edit, open, and prefixed action/value disagreements are refused.
	for _, tc := range []struct {
		name   string
		state  string
		action string
		values map[string]string
	}{
		{"chat_slug_drifts_from_space_state", "reading", "chat", map[string]string{"slug": "finance", "sid": "s-1", "mid": "m-1"}},
		{"chat_prefix_sid_disagrees_with_value", "all", "chat:s-1", map[string]string{"slug": "reading", "sid": "s-2", "mid": "m-1"}},
		{"edit_slug_drifts_from_space_state", "reading", "edit", map[string]string{"slug": "finance"}},
		{"edit_prefix_disagrees_with_value", "gone-space", "edit:work", map[string]string{"slug": "other"}},
		{"edit_prefix_reserved_target_rejected", "gone-space", "edit:health", map[string]string{"slug": "health"}},
		{"edit_hash_invalid_target_rejected", "gone-space", "edit#h:0123456789abcdef", map[string]string{"slug": "../secret"}},
		{"open_slug_drifts_from_space_state", "reading", "open", map[string]string{"slug": "finance"}},
		{"pick_prefix_disagrees_with_value", "all", "pick:reading", map[string]string{"space": "finance"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Contribution: "space", State: tc.state, Action: tc.action, Values: tc.values, UIVersion: 8,
			}})
			if err != nil || res == nil || res.Toast == "" || res.Push != nil || res.OpenURL != "" || res.View != nil {
				t.Fatalf("%s: got res=%#v err=%v, want toast-only drift refusal", tc.name, res, err)
			}
		})
	}

	// 1b. Picker rows (edit:<slug> and edit#...) must still open the selected space when the client
	// retains a stale deleted-space route state (e.g. render("edit", "gone-space") fell back to picker).
	longSlug := "work-" + strings.Repeat("a", 130)
	for _, tc := range []struct {
		name      string
		action    string
		values    map[string]string
		wantState string
	}{
		{"edit_picker_row_with_values_from_gone_space", "edit:work", map[string]string{"slug": "work"}, "work"},
		{"edit_picker_row_without_values_from_gone_space", "edit:work", nil, "work"},
		{"edit_picker_hash_row_from_gone_space", "edit#h:0123456789abcdef", map[string]string{"slug": longSlug}, longSlug},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Contribution: "edit", State: "gone-space", Action: tc.action, Values: tc.values, UIVersion: 8,
			}})
			if err != nil || res == nil || res.Push == nil || res.Push.UI != "edit" || res.Push.State != tc.wantState {
				t.Fatalf("%s: got res=%#v err=%v, want Push edit/%q", tc.name, res, err, tc.wantState)
			}
		})
	}

	// 2. Chat on "all" overview still allows opening any space's conversation.
	res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Contribution: "home", State: "all", Action: "chat:s-1",
		Values: map[string]string{"slug": "finance", "sid": "s-1", "mid": "m-1"}, UIVersion: 8,
	}})
	if err != nil || res == nil || res.OpenURL != "persona://tracks/m-1/finance/s-1" {
		t.Fatalf("overview chat open = %#v, %v", res, err)
	}

	// 3. chatView binds slug+sid on the Send button, and chatAction refuses cross-space/cross-session drift.
	state := ext.EncodeState(chatState{Slug: "reading", Session: "s-1", Machine: "m-1"})
	cv, err := a.chatRender(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Contribution: chatUI, State: state, Platform: wire.PlatformIos, UIVersion: 8,
	}})
	if err != nil || wire.CheckView(cv) != nil {
		t.Fatalf("chatRender: %v / %v", err, wire.CheckView(cv))
	}
	var sendBtn *wire.Action
	for _, sec := range cv.Sections {
		for _, it := range sec.Items {
			if it.Action != nil && it.Action.ID == chatSendID {
				sendBtn = it.Action
			}
		}
	}
	if sendBtn == nil || sendBtn.Values["slug"] != "reading" || sendBtn.Values["sid"] != "s-1" {
		t.Fatalf("chatView send button missing target binding: %#v", sendBtn)
	}

	for _, driftVals := range []map[string]string{
		{"text": "hello", "slug": "finance", "sid": "s-1"},
		{"text": "hello", "slug": "reading", "sid": "s-other"},
	} {
		r, err := a.chatAction(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Contribution: chatUI, State: state, Action: chatSendID, Values: driftVals, Platform: wire.PlatformIos,
		}})
		if err != nil || r == nil || r.Toast == "" || r.View != nil {
			t.Fatalf("chatAction drift %v: got res=%#v err=%v", driftVals, r, err)
		}
	}
	if sendCalls.Load() != 0 {
		t.Fatalf("drifted chatAction issued %d POST /messages calls", sendCalls.Load())
	}

	// Matching values and legacy omitted values still send cleanly.
	for _, okVals := range []map[string]string{
		{"text": "matching", "slug": "reading", "sid": "s-1"},
		{"text": "legacy"},
	} {
		r, err := a.chatAction(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Contribution: chatUI, State: state, Action: chatSendID, Values: okVals, Platform: wire.PlatformIos,
		}})
		if err != nil || r == nil || r.View == nil || r.Toast != "已发送" {
			t.Fatalf("valid chatAction %v: got res=%#v err=%v", okVals, r, err)
		}
	}
	if sendCalls.Load() != 2 {
		t.Fatalf("expected 2 valid sends, got %d", sendCalls.Load())
	}

	// 4. All server-reserved slugs are refused consistently across chat, edit, and open.
	for _, reserved := range []string{"main", "health", "assistant", "guest", "spaces", "tracks", "all", "new"} {
		if validSpaceTargetSlug(reserved) {
			t.Errorf("validSpaceTargetSlug accepted reserved slug %q", reserved)
		}
		if _, ok := decodeChatState(ext.EncodeState(chatState{Slug: reserved, Session: "s-1", Machine: "m-1"})); ok {
			t.Errorf("decodeChatState accepted reserved slug %q", reserved)
		}
		for _, act := range []string{"edit", "open"} {
			r, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Contribution: "home", State: "", Action: act, Values: map[string]string{"slug": reserved},
			}})
			if err != nil || r == nil || r.Push != nil || r.Toast == "" {
				t.Errorf("%s accepted reserved slug %q: res=%#v err=%v", act, reserved, r, err)
			}
		}
	}

	// 5. Create rejects oversized description (>500 runes) with notice, and falls back to requested slug when Hub omits it.
	rOver, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Contribution: "new", Action: "create",
		Values: map[string]string{"title": "旅行", "slug": "travel", "description": strings.Repeat("记", 501)},
	}})
	if err != nil || rOver == nil || rOver.Push != nil || rOver.Toast == "" {
		t.Fatalf("oversized create description: res=%#v err=%v", rOver, err)
	}
	rCreate, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Contribution: "new", Action: "create",
		Values: map[string]string{"title": "旅行", "slug": "travel", "description": "短简介"},
	}})
	if err != nil || rCreate == nil || rCreate.Push == nil || rCreate.Push.UI != "space" || rCreate.Push.State != "travel" {
		t.Fatalf("create fallback slug: res=%#v err=%v", rCreate, err)
	}
}

func TestConcurrentSnapshotFencingMutationsAndRendersRaceFree(t *testing.T) {
	var (
		mu         sync.Mutex
		archived   bool
		mdRevision int64 = 1
		mdContent        = "initial"
		spacePriv  bool
		trackRev   int64 = 1
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.URL.Path == "/api/v1/assistant/tracks" && r.Method == http.MethodGet:
			fin := spaceTrack("finance", "财务")
			fin["archived"] = archived
			fin["revision"] = trackRev
			cfg := fin["config"].(map[string]any)
			cfg["space_privacy"] = spacePriv
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tracks": []map[string]any{spaceTrack("reading", "阅读"), fin},
			})
		case r.URL.Path == "/api/v1/assistant/tracks/finance" && r.Method == http.MethodPut:
			var in map[string]any
			_ = json.NewDecoder(r.Body).Decode(&in)
			if v, ok := in["archived"].(bool); ok {
				archived = v
			}
			trackRev++
			w.WriteHeader(http.StatusOK)
		case strings.HasSuffix(r.URL.Path, "/space-md") && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(SpaceMD{Revision: mdRevision, Content: mdContent, Digest: "d"})
		case strings.HasSuffix(r.URL.Path, "/space-md") && r.Method == http.MethodPut:
			mdRevision++
			mdContent = "saved"
			if mdRevision%3 == 0 {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "space_md_stale"})
				return
			}
			_ = json.NewEncoder(w).Encode(SpaceMD{Revision: mdRevision, Content: mdContent, Digest: "d"})
		case strings.HasSuffix(r.URL.Path, "/conversations"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"machine_id": "m1", "total": 1,
				"conversations": []map[string]any{chat("s-1", "Topic", time.Now())},
			})
		case r.URL.Path == "/api/v1/assistant/tracks/launchers":
			_ = json.NewEncoder(w).Encode(TrackLaunchers{
				Default:   TrackLauncherDefault{Launcher: "claude"},
				Launchers: []TrackLauncher{{Name: "claude", DisplayName: "Claude"}},
			})
		case strings.HasSuffix(r.URL.Path, "/messages") && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(ChatMessages{
				Conversation: Conversation{SessionID: "s-1", MachineID: "m1", Title: "Topic", Space: "reading"},
				Messages:     []ChatMessage{{Seq: 1, Role: "user", Text: "ping"}},
			})
		case strings.HasSuffix(r.URL.Path, "/messages") && r.Method == http.MethodPost:
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	prog := program()
	if _, err := prog.Init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
		Hub: wire.HubInfo{URL: srv.URL, Token: "tok-1"},
	}}, nil); err != nil {
		t.Fatalf("Init: %v", err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	chatSt := ext.EncodeState(chatState{Slug: "reading", Session: "s-1", Machine: "m1"})

	var wg sync.WaitGroup
	for g := range 6 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 25 {
				switch (id + i) % 7 {
				case 0:
					v, err := prog.UI["home"].Render(ctx, &ext.UIRequest{UIParams: wire.UIParams{Contribution: "home", UIVersion: 8}})
					if err == nil && v != nil {
						if err := wire.CheckView(v); err != nil {
							t.Errorf("home CheckView: %v", err)
						}
					}
				case 1:
					v, err := prog.UI["space"].Render(ctx, &ext.UIRequest{UIParams: wire.UIParams{Contribution: "space", State: "finance", UIVersion: 8}})
					if err == nil && v != nil {
						if err := wire.CheckView(v); err != nil {
							t.Errorf("space CheckView: %v", err)
						}
					}
				case 2:
					act := "archive"
					if i%2 == 1 {
						act = "unarchive"
					}
					_, _ = prog.UI["space"].Action(ctx, &ext.UIRequest{UIParams: wire.UIParams{
						Contribution: "space", State: "finance", Action: act,
						Values: map[string]string{"slug": "finance"}, UIVersion: 8,
					}})
				case 3:
					_, _ = prog.UI["edit"].Action(ctx, &ext.UIRequest{UIParams: wire.UIParams{
						Contribution: "edit", State: "reading", Action: "save",
						Values: map[string]string{"slug": "reading", "digest": "d", "revision": "1", "content": "next"},
					}})
				case 4:
					mu.Lock()
					spacePriv = !spacePriv
					mu.Unlock()
					_, _ = prog.UI["edit"].Render(ctx, &ext.UIRequest{UIParams: wire.UIParams{Contribution: "edit", State: "finance", UIVersion: 8}})
				case 5:
					_, _ = prog.UI[chatUI].Action(ctx, &ext.UIRequest{UIParams: wire.UIParams{
						Contribution: chatUI, State: chatSt, Action: chatSendID,
						Values: map[string]string{"slug": "reading", "sid": "s-1", "text": "hi"}, Platform: wire.PlatformIos,
					}})
				case 6:
					if i%5 == 0 {
						_, _ = prog.Init(ctx, &ext.Init{InitializeParams: wire.InitializeParams{
							Hub: wire.HubInfo{URL: srv.URL, Token: "tok-reinit"},
						}}, nil)
					}
				}
			}
		}(g)
	}
	wg.Wait()
}
