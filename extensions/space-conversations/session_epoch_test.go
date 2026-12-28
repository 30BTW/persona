package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

func TestSaveBlockedInTracksAcrossInitCannotPolluteNewSessionCache(t *testing.T) {
	t.Run("empty_new_session_same_slug_and_signature", func(t *testing.T) {
		tracksEntered := make(chan struct{}, 1)
		releaseTracks := make(chan struct{})
		saveDone := make(chan error, 1)

		var newSpaceMDReads atomic.Int32
		oldSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.URL.Path == "/api/v1/assistant/tracks" && r.Method == http.MethodGet:
				select {
				case tracksEntered <- struct{}{}:
				default:
				}
				<-releaseTracks
				_ = json.NewEncoder(w).Encode(map[string]any{"tracks": []map[string]any{spaceTrack("finance", "财务")}})
			case r.URL.Path == "/api/v1/assistant/tracks/finance/space-md" && r.Method == http.MethodPut:
				_ = json.NewEncoder(w).Encode(SpaceMD{Content: "OLD HUB SECRET", Digest: "d-old"})
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(oldSrv.Close)
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(releaseTracks) }) }
		t.Cleanup(release)

		newSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/v1/assistant/tracks":
				_ = json.NewEncoder(w).Encode(map[string]any{"tracks": []map[string]any{spaceTrack("finance", "财务")}})
			case "/api/v1/assistant/tracks/finance/conversations":
				_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m-new", "total": 1, "conversations": []map[string]any{}})
			case "/api/v1/assistant/tracks/finance/space-md":
				newSpaceMDReads.Add(1)
				_ = json.NewEncoder(w).Encode(SpaceMD{Content: "NEW HUB CLEAN", Digest: "d-new"})
			case "/api/v1/assistant/tracks/launchers":
				_ = json.NewEncoder(w).Encode(TrackLaunchers{})
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(newSrv.Close)

		// 1. Verify direct App cache state stays completely clean (neither trackState nor spaceMD polluted).
		a := &App{client: NewClient(oldSrv.URL, "tok-old")}
		go func() {
			_, err := a.action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
				Contribution: "edit",
				State:        "finance",
				Action:       "save",
				Values:       map[string]string{"slug": "finance", "content": "OLD HUB SECRET", "digest": "d0"},
			}})
			saveDone <- err
		}()

		select {
		case <-tracksEntered:
		case <-time.After(5 * time.Second):
			t.Fatal("old save never entered Tracks")
		}

		// Simulate Init re-initialization to newSrv while old save is still blocked in c.Tracks(ctx).
		a.mu.Lock()
		a.client = NewClient(newSrv.URL, "tok-new")
		a.cache.reset()
		a.mu.Unlock()

		release()
		if err := <-saveDone; err != nil {
			t.Fatalf("old save failed: %v", err)
		}

		if content, ok := a.cache.getSpaceMD("finance", clock()); ok {
			t.Fatalf("old save polluted new session spaceMD cache: %q", content)
		}
		a.cache.mu.Lock()
		trackStateLen := len(a.cache.trackState)
		a.cache.mu.Unlock()
		if trackStateLen != 0 {
			t.Fatalf("old save polluted new session trackState with %d entries", trackStateLen)
		}

		v := render(t, a, "space", "finance")
		if got := v.Sections[2].Items[0].Subtitle; got != "NEW HUB CLEAN" {
			t.Fatalf("new session render subtitle = %q, want NEW HUB CLEAN", got)
		}
		if newSpaceMDReads.Load() == 0 {
			t.Fatal("new session never fetched SPACE.md from new Hub")
		}
	})

	t.Run("warm_new_session_via_program_init_same_slug_and_signature", func(t *testing.T) {
		tracksEntered := make(chan struct{}, 1)
		releaseTracks := make(chan struct{})
		saveDone := make(chan error, 1)

		var financeMDReads, travelMDReads atomic.Int32
		oldSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.URL.Path == "/api/v1/assistant/tracks" && r.Method == http.MethodGet:
				select {
				case tracksEntered <- struct{}{}:
				default:
				}
				<-releaseTracks
				// Identical slug and track signature to newSrv's "finance"; lacks "travel".
				_ = json.NewEncoder(w).Encode(map[string]any{"tracks": []map[string]any{spaceTrack("finance", "财务")}})
			case r.URL.Path == "/api/v1/assistant/tracks/finance/space-md" && r.Method == http.MethodPut:
				_ = json.NewEncoder(w).Encode(SpaceMD{Content: "OLD HUB SECRET", Digest: "d-old"})
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(oldSrv.Close)
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(releaseTracks) }) }
		t.Cleanup(release)

		newSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/v1/assistant/tracks":
				_ = json.NewEncoder(w).Encode(map[string]any{"tracks": []map[string]any{
					spaceTrack("finance", "财务"),
					spaceTrack("travel", "旅行"),
				}})
			case "/api/v1/assistant/tracks/finance/conversations", "/api/v1/assistant/tracks/travel/conversations":
				_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m-new", "total": 1, "conversations": []map[string]any{}})
			case "/api/v1/assistant/tracks/finance/space-md":
				financeMDReads.Add(1)
				_ = json.NewEncoder(w).Encode(SpaceMD{Content: "NEW HUB CLEAN", Digest: "d-new"})
			case "/api/v1/assistant/tracks/travel/space-md":
				travelMDReads.Add(1)
				_ = json.NewEncoder(w).Encode(SpaceMD{Content: "NEW TRAVEL CLEAN", Digest: "d-travel"})
			case "/api/v1/assistant/tracks/launchers":
				_ = json.NewEncoder(w).Encode(TrackLaunchers{})
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(newSrv.Close)

		prog := program()
		if _, err := prog.Init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{Hub: wire.HubInfo{URL: oldSrv.URL, Token: "tok-old"}}}, nil); err != nil {
			t.Fatalf("Init old: %v", err)
		}

		go func() {
			_, err := prog.UI["edit"].Action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
				Contribution: "edit",
				State:        "finance",
				Action:       "save",
				Values:       map[string]string{"slug": "finance", "content": "OLD HUB SECRET", "digest": "d0"},
			}})
			saveDone <- err
		}()

		select {
		case <-tracksEntered:
		case <-time.After(5 * time.Second):
			t.Fatal("old save never entered Tracks")
		}

		// Re-init to newSrv and warm both "finance" and "travel" in the new session cache.
		if _, err := prog.Init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{Hub: wire.HubInfo{URL: newSrv.URL, Token: "tok-new"}}}, nil); err != nil {
			t.Fatalf("Init new: %v", err)
		}
		v1, err := prog.UI["space"].Render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: "space", State: "finance", UIVersion: 6}})
		if err != nil {
			t.Fatalf("new session initial finance render: %v", err)
		}
		if got := v1.Sections[2].Items[0].Subtitle; got != "NEW HUB CLEAN" {
			t.Fatalf("initial new session finance subtitle = %q, want NEW HUB CLEAN", got)
		}
		vTravel, err := prog.UI["space"].Render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: "space", State: "travel", UIVersion: 6}})
		if err != nil {
			t.Fatalf("new session initial travel render: %v", err)
		}
		if got := vTravel.Sections[2].Items[0].Subtitle; got != "NEW TRAVEL CLEAN" {
			t.Fatalf("initial new session travel subtitle = %q, want NEW TRAVEL CLEAN", got)
		}
		readsBeforeFin := financeMDReads.Load()
		readsBeforeTrv := travelMDReads.Load()

		// Release old save blocked in Tracks; it runs reconcileTracks + PutSpaceMD + commitSavedSpaceMD.
		release()
		if err := <-saveDone; err != nil {
			t.Fatalf("old save failed: %v", err)
		}

		// New session's warm cache for "finance" must still serve NEW HUB CLEAN without overwriting or evicting.
		v2, err := prog.UI["space"].Render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: "space", State: "finance", UIVersion: 6}})
		if err != nil {
			t.Fatalf("post-old-save finance render: %v", err)
		}
		if got := v2.Sections[2].Items[0].Subtitle; got != "NEW HUB CLEAN" {
			t.Fatalf("old save overwrote warm new session cache: got %q, want NEW HUB CLEAN", got)
		}
		if got := financeMDReads.Load(); got != readsBeforeFin {
			t.Fatalf("stale-epoch save disturbed warm finance cache: reads=%d want %d", got, readsBeforeFin)
		}

		// New session's warm cache for "travel" must not have been evicted by old save's reconcileTracks.
		vTravel2, err := prog.UI["space"].Render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: "space", State: "travel", UIVersion: 6}})
		if err != nil {
			t.Fatalf("post-old-save travel render: %v", err)
		}
		if got := vTravel2.Sections[2].Items[0].Subtitle; got != "NEW TRAVEL CLEAN" {
			t.Fatalf("post-old-save travel subtitle = %q, want NEW TRAVEL CLEAN", got)
		}
		if got := travelMDReads.Load(); got != readsBeforeTrv {
			t.Fatalf("stale-epoch reconcileTracks evicted new session travel cache: reads=%d want %d", got, readsBeforeTrv)
		}
	})
}

func TestRenderBlockedInTracksAcrossInitCannotPolluteNewSessionCache(t *testing.T) {
	tracksEntered := make(chan struct{}, 1)
	releaseTracks := make(chan struct{})
	renderDone := make(chan error, 1)

	var newMDReads, newLauncherReads atomic.Int32
	oldSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/assistant/tracks":
			select {
			case tracksEntered <- struct{}{}:
			default:
			}
			<-releaseTracks
			_ = json.NewEncoder(w).Encode(map[string]any{"tracks": []map[string]any{spaceTrack("finance", "财务")}})
		case "/api/v1/assistant/tracks/finance/conversations":
			_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m-old", "total": 99, "conversations": []map[string]any{}})
		case "/api/v1/assistant/tracks/finance/space-md":
			_ = json.NewEncoder(w).Encode(SpaceMD{Content: "OLD RENDER SECRET", Digest: "d-old"})
		case "/api/v1/assistant/tracks/launchers":
			_ = json.NewEncoder(w).Encode(TrackLaunchers{
				Default:   TrackLauncherDefault{Launcher: "old-launcher"},
				Launchers: []TrackLauncher{{Name: "old-launcher", DisplayName: "Old Launcher"}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(oldSrv.Close)
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseTracks) }) }
	t.Cleanup(release)

	newSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/assistant/tracks":
			_ = json.NewEncoder(w).Encode(map[string]any{"tracks": []map[string]any{
				spaceTrack("finance", "财务"),
				spaceTrack("travel", "旅行"),
			}})
		case "/api/v1/assistant/tracks/finance/conversations":
			_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m-new", "total": 2, "conversations": []map[string]any{}})
		case "/api/v1/assistant/tracks/travel/conversations":
			_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m-new", "total": 0, "conversations": []map[string]any{}})
		case "/api/v1/assistant/tracks/finance/space-md":
			newMDReads.Add(1)
			_ = json.NewEncoder(w).Encode(SpaceMD{Content: "NEW RENDER CLEAN", Digest: "d-new"})
		case "/api/v1/assistant/tracks/travel/space-md":
			_ = json.NewEncoder(w).Encode(SpaceMD{Content: "NEW TRAVEL CLEAN", Digest: "d-trv"})
		case "/api/v1/assistant/tracks/launchers":
			newLauncherReads.Add(1)
			_ = json.NewEncoder(w).Encode(TrackLaunchers{
				Default:   TrackLauncherDefault{Launcher: "new-launcher"},
				Launchers: []TrackLauncher{{Name: "new-launcher", DisplayName: "New Launcher"}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(newSrv.Close)

	prog := program()
	if _, err := prog.Init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{Hub: wire.HubInfo{URL: oldSrv.URL, Token: "tok-old"}}}, nil); err != nil {
		t.Fatalf("Init old: %v", err)
	}

	go func() {
		_, err := prog.UI["space"].Render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: "space", State: "finance", UIVersion: 6}})
		renderDone <- err
	}()

	select {
	case <-tracksEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("old render never entered Tracks")
	}

	// Switch session to newSrv while old render is blocked in Tracks.
	if _, err := prog.Init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{Hub: wire.HubInfo{URL: newSrv.URL, Token: "tok-new"}}}, nil); err != nil {
		t.Fatalf("Init new: %v", err)
	}

	release()
	if err := <-renderDone; err != nil {
		t.Fatalf("old render failed: %v", err)
	}

	// Render travel first so finance count badge would come from cache if old render polluted counts.
	vTravel, err := prog.UI["space"].Render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: "space", State: "travel", UIVersion: 6}})
	if err != nil {
		t.Fatalf("new session travel render: %v", err)
	}
	for _, tab := range vTravel.Tabs.Items {
		if tab.Value == "finance" && tab.Badge == "99" {
			t.Fatalf("old render polluted new session sibling count cache with badge %q", tab.Badge)
		}
	}

	// Render finance on new session: must show NEW RENDER CLEAN and New Launcher, never old session data.
	vFin, err := prog.UI["space"].Render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: "space", State: "finance", UIVersion: 6}})
	if err != nil {
		t.Fatalf("new session finance render: %v", err)
	}
	txt := viewText(vFin)
	if strings.Contains(txt, "OLD RENDER SECRET") || strings.Contains(txt, "Old Launcher") {
		t.Fatalf("old render polluted new session view: %s", txt)
	}
	if !strings.Contains(txt, "NEW RENDER CLEAN") {
		t.Fatalf("new session finance view missing NEW RENDER CLEAN: %s", txt)
	}
	if newMDReads.Load() == 0 {
		t.Fatal("new session never read SPACE.md from new Hub")
	}
	if newLauncherReads.Load() == 0 {
		t.Fatal("new session never read launchers from new Hub")
	}
}

func TestStaleEpochSaveGoneErrorCannotEvictNewSessionCache(t *testing.T) {
	putEntered := make(chan struct{}, 1)
	releasePut := make(chan struct{})
	saveDone := make(chan error, 1)

	var newMDReads atomic.Int32
	oldSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/assistant/tracks":
			_ = json.NewEncoder(w).Encode(map[string]any{"tracks": []map[string]any{spaceTrack("finance", "财务")}})
		case "/api/v1/assistant/tracks/finance/space-md":
			select {
			case putEntered <- struct{}{}:
			default:
			}
			<-releasePut
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "permission_denied", "scope": "spaces"})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(oldSrv.Close)
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releasePut) }) }
	t.Cleanup(release)

	newSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/assistant/tracks":
			_ = json.NewEncoder(w).Encode(map[string]any{"tracks": []map[string]any{spaceTrack("finance", "财务")}})
		case "/api/v1/assistant/tracks/finance/conversations":
			_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m-new", "total": 1, "conversations": []map[string]any{}})
		case "/api/v1/assistant/tracks/finance/space-md":
			newMDReads.Add(1)
			_ = json.NewEncoder(w).Encode(SpaceMD{Content: "NEW HUB CLEAN", Digest: "d-new"})
		case "/api/v1/assistant/tracks/launchers":
			_ = json.NewEncoder(w).Encode(TrackLaunchers{})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(newSrv.Close)

	prog := program()
	if _, err := prog.Init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{Hub: wire.HubInfo{URL: oldSrv.URL, Token: "tok-old"}}}, nil); err != nil {
		t.Fatalf("Init old: %v", err)
	}

	go func() {
		_, err := prog.UI["edit"].Action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
			Contribution: "edit",
			State:        "finance",
			Action:       "save",
			Values:       map[string]string{"slug": "finance", "content": "OLD", "digest": "d0"},
		}})
		saveDone <- err
	}()

	select {
	case <-putEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("old save never entered PutSpaceMD")
	}

	if _, err := prog.Init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{Hub: wire.HubInfo{URL: newSrv.URL, Token: "tok-new"}}}, nil); err != nil {
		t.Fatalf("Init new: %v", err)
	}
	if _, err := prog.UI["space"].Render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: "space", State: "finance", UIVersion: 6}}); err != nil {
		t.Fatalf("new session render: %v", err)
	}
	readsBefore := newMDReads.Load()

	release()
	if err := <-saveDone; err == nil {
		t.Fatal("expected old save 403 error")
	}

	if _, err := prog.UI["space"].Render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: "space", State: "finance", UIVersion: 6}}); err != nil {
		t.Fatalf("post-403 new session render: %v", err)
	}
	if got := newMDReads.Load(); got != readsBefore {
		t.Fatalf("stale-epoch 403 evicted new session SPACE.md cache: reads=%d want %d", got, readsBefore)
	}
}

func TestPageCacheEpochFencingUnit(t *testing.T) {
	var cache pageCache
	now := clock()
	oldEpoch := cache.epoch()

	var fin Track
	fin.Slug = "finance"
	fin.Kind = "space"
	fin.Title = "财务"
	fin.Revision = 1
	fin.Config.Sidebar.Group = "spaces"

	var trv Track
	trv.Slug = "travel"
	trv.Kind = "space"
	trv.Title = "旅行"
	trv.Revision = 1
	trv.Config.Sidebar.Group = "spaces"

	// Advance session epoch via reset and populate new-epoch cache entries.
	cache.reset()
	newEpoch := cache.epoch()
	if newEpoch <= oldEpoch {
		t.Fatalf("reset did not advance sessionEpoch: old=%d new=%d", oldEpoch, newEpoch)
	}

	cache.reconcileTracksForEpoch([]Track{fin, trv}, newEpoch)
	mdGenNew, ok := cache.beginSpaceSaveForEpoch(fin, newEpoch)
	if !ok {
		t.Fatal("beginSpaceSaveForEpoch rejected current epoch")
	}
	if !cache.commitSavedSpaceMDForEpoch(fin, "NEW-EPOCH-MD", now, mdGenNew, newEpoch) {
		t.Fatal("commitSavedSpaceMDForEpoch rejected current epoch")
	}
	countGenNew := cache.beginCountRead("finance")
	if !cache.setCountIfGenForEpoch("finance", 7, now, countGenNew, newEpoch) {
		t.Fatal("setCountIfGenForEpoch rejected current epoch")
	}
	cache.setSpaceMD("travel", "NEW-TRAVEL-MD", now)

	// Every stale-epoch mutator must be a silent no-op and leave new-epoch entries intact.
	cache.reconcileTracksForEpoch([]Track{fin}, oldEpoch)
	cache.trackTrackForEpoch(Track{Slug: "ghost", Kind: "space", Revision: 1, Config: fin.Config}, oldEpoch)
	if _, ok := cache.beginSpaceSaveForEpoch(fin, oldEpoch); ok {
		t.Fatal("beginSpaceSaveForEpoch accepted stale epoch")
	}
	if cache.commitSavedSpaceMDForEpoch(fin, "OLD-EPOCH-MD", now, cache.beginSpaceMDRead("finance"), oldEpoch) {
		t.Fatal("commitSavedSpaceMDForEpoch accepted stale epoch")
	}
	if cache.setCountIfGenForEpoch("finance", 99, now, cache.beginCountRead("finance"), oldEpoch) {
		t.Fatal("setCountIfGenForEpoch accepted stale epoch")
	}
	cache.invalidateSpaceForEpoch("finance", oldEpoch)
	cache.invalidateCountForEpoch("finance", oldEpoch)

	// Stale-epoch reads must not see new-epoch entries.
	if _, ok := cache.getSpaceMDForEpoch("finance", now, oldEpoch); ok {
		t.Fatal("getSpaceMDForEpoch leaked new-epoch SPACE.md to stale epoch")
	}
	if _, ok := cache.getCountForEpoch("finance", now, oldEpoch); ok {
		t.Fatal("getCountForEpoch leaked new-epoch count to stale epoch")
	}
	if _, ok := cache.getLaunchersForEpoch("finance", now, oldEpoch); ok {
		t.Fatal("getLaunchersForEpoch leaked new-epoch launchers to stale epoch")
	}

	// Stale-epoch bounded fetches must return immediately without HTTP calls or cache writes.
	var staleHTTP atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		staleHTTP.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	staleClient := NewClient(srv.URL, "tok-old")

	if _, err := cache.fetchSpaceMDBoundedForEpoch(t.Context(), staleClient, "finance", time.Second, oldEpoch); !errors.Is(err, context.Canceled) {
		t.Fatalf("fetchSpaceMDBoundedForEpoch stale err = %v, want context.Canceled", err)
	}
	if l := cache.fetchLaunchersBoundedForEpoch(t.Context(), staleClient, "finance", oldEpoch); len(l.Launchers) != 0 {
		t.Fatalf("fetchLaunchersBoundedForEpoch stale returned launchers: %+v", l)
	}
	if staleHTTP.Load() != 0 {
		t.Fatalf("stale-epoch bounded fetch made %d unexpected HTTP calls", staleHTTP.Load())
	}

	// Confirm new-epoch cache entries remain completely undisturbed.
	if got, ok := cache.getSpaceMDForEpoch("finance", now, newEpoch); !ok || got != "NEW-EPOCH-MD" {
		t.Fatalf("new-epoch finance spaceMD = (%q, %v), want (NEW-EPOCH-MD, true)", got, ok)
	}
	if got, ok := cache.getSpaceMDForEpoch("travel", now, newEpoch); !ok || got != "NEW-TRAVEL-MD" {
		t.Fatalf("new-epoch travel spaceMD = (%q, %v), want (NEW-TRAVEL-MD, true)", got, ok)
	}
	if got, ok := cache.getCountForEpoch("finance", now, newEpoch); !ok || got != 7 {
		t.Fatalf("new-epoch finance count = (%d, %v), want (7, true)", got, ok)
	}
	cache.mu.Lock()
	_, hasGhost := cache.trackState["ghost"]
	cache.mu.Unlock()
	if hasGhost {
		t.Fatal("stale-epoch trackTrackForEpoch inserted ghost into new-epoch trackState")
	}
}

func TestConcurrentInitWithSavesRendersAndChatActionsRaceFree(t *testing.T) {
	overrideBudgets(t, 50*time.Millisecond, 50*time.Millisecond, 100*time.Millisecond, time.Second, 150*time.Millisecond, 500*time.Millisecond)

	makeHub := func(label string, count int) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			rest, isTrack := strings.CutPrefix(r.URL.Path, "/api/v1/assistant/tracks/")
			switch {
			case r.URL.Path == "/api/v1/assistant/tracks" && r.Method == http.MethodGet:
				_ = json.NewEncoder(w).Encode(map[string]any{"tracks": []map[string]any{
					spaceTrack("finance", "财务"),
					spaceTrack("reading", "阅读"),
				}})
			case isTrack && strings.HasSuffix(rest, "/space-md"):
				if r.Method == http.MethodPut {
					var in map[string]string
					_ = json.NewDecoder(r.Body).Decode(&in)
					_ = json.NewEncoder(w).Encode(SpaceMD{Content: label + "-SAVED", Digest: "d-next"})
					return
				}
				_ = json.NewEncoder(w).Encode(SpaceMD{Content: label + "-MD", Digest: "d-cur"})
			case isTrack && strings.HasSuffix(rest, "/conversations"):
				slug := strings.TrimSuffix(rest, "/conversations")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"machine_id": "m-" + label,
					"total":      count,
					"conversations": []map[string]any{
						{"session_id": "s-" + slug, "title": "对话 " + label, "space": slug, "updated_at": testNow.Format(time.RFC3339)},
					},
				})
			case isTrack && strings.HasSuffix(rest, "/messages"):
				slug, _, _ := strings.Cut(rest, "/")
				if r.Method == http.MethodPost {
					_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
					return
				}
				_ = json.NewEncoder(w).Encode(ChatMessages{
					Conversation: Conversation{SessionID: "s-" + slug, MachineID: "m-" + label, Title: "对话 " + label, Space: slug},
					Messages:     []ChatMessage{{Seq: 1, Role: "user", Text: label + "-msg"}},
				})
			case r.URL.Path == "/api/v1/assistant/tracks/launchers":
				_ = json.NewEncoder(w).Encode(TrackLaunchers{
					Default:   TrackLauncherDefault{Launcher: label + "-launcher"},
					Launchers: []TrackLauncher{{Name: label + "-launcher", DisplayName: label + " Launcher"}},
				})
			case r.URL.Path == "/api/v1/assistant/conversations" && r.Method == http.MethodPost:
				_ = json.NewEncoder(w).Encode(map[string]any{"session": map[string]any{"session_id": "s-new", "machine_id": "m-" + label}})
			default:
				http.NotFound(w, r)
			}
		}))
	}

	hubA := makeHub("HUB-A", 11)
	t.Cleanup(hubA.Close)
	hubB := makeHub("HUB-B", 22)
	t.Cleanup(hubB.Close)
	hubFinal := makeHub("FINAL-CLEAN", 3)
	t.Cleanup(hubFinal.Close)

	prog := program()
	if _, err := prog.Init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{Hub: wire.HubInfo{URL: hubA.URL, Token: "tok-a"}}}, nil); err != nil {
		t.Fatalf("initial Init: %v", err)
	}

	var wg sync.WaitGroup
	errs := make(chan error, 64)
	for i := range 24 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			slug := "finance"
			if i%2 == 1 {
				slug = "reading"
			}
			switch i % 6 {
			case 0:
				targetURL := hubA.URL
				tok := "tok-a"
				if (i/6)%2 == 1 {
					targetURL = hubB.URL
					tok = "tok-b"
				}
				if _, err := prog.Init(context.Background(), &ext.Init{InitializeParams: wire.InitializeParams{Hub: wire.HubInfo{URL: targetURL, Token: tok}}}, nil); err != nil {
					errs <- fmt.Errorf("init %d: %w", i, err)
				}
			case 1:
				if _, err := prog.UI["edit"].Action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
					Contribution: "edit", State: slug, Action: "save",
					Values: map[string]string{"slug": slug, "content": "OLD-SAVE", "digest": "d-cur"},
				}}); err != nil {
					errs <- fmt.Errorf("save %d: %w", i, err)
				}
			case 2:
				v, err := prog.UI["space"].Render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
					Contribution: "space", State: slug, UIVersion: 6,
				}})
				if err != nil {
					errs <- fmt.Errorf("render %d: %w", i, err)
					return
				}
				if err := wire.CheckView(v); err != nil {
					errs <- fmt.Errorf("check view %d: %w", i, err)
				}
			case 3:
				if _, err := prog.UI["space"].Action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
					Contribution: "space", State: slug, Action: "start",
					Values: map[string]string{"slug": slug, "prompt": "concurrent start"},
				}}); err != nil {
					errs <- fmt.Errorf("start %d: %w", i, err)
				}
			case 4:
				st := ext.EncodeState(chatState{Slug: slug, Session: "s-" + slug, Machine: "m1"})
				v, err := prog.UI[chatUI].Render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
					Contribution: chatUI, State: st, Platform: wire.PlatformIos, UIVersion: 8,
				}})
				if err != nil {
					errs <- fmt.Errorf("chat render %d: %w", i, err)
					return
				}
				if err := wire.CheckView(v); err != nil {
					errs <- fmt.Errorf("chat check view %d: %w", i, err)
				}
			case 5:
				st := ext.EncodeState(chatState{Slug: slug, Session: "s-" + slug, Machine: "m1"})
				if _, err := prog.UI[chatUI].Action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
					Contribution: chatUI, State: st, Action: chatSendID,
					Values: map[string]string{"text": "hi"}, Platform: wire.PlatformIos,
				}}); err != nil {
					errs <- fmt.Errorf("chat send %d: %w", i, err)
				}
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent op failed: %v", err)
	}

	// Switch to hubFinal and verify zero stale data from hubA/hubB appears.
	if _, err := prog.Init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{Hub: wire.HubInfo{URL: hubFinal.URL, Token: "tok-final"}}}, nil); err != nil {
		t.Fatalf("final Init: %v", err)
	}
	v, err := prog.UI["space"].Render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: "space", State: "finance", UIVersion: 6}})
	if err != nil {
		t.Fatalf("final render: %v", err)
	}
	txt := viewText(v)
	if strings.Contains(txt, "HUB-A") || strings.Contains(txt, "HUB-B") {
		t.Fatalf("final session view leaked stale hub content: %s", txt)
	}
	if !strings.Contains(txt, "FINAL-CLEAN-MD") {
		t.Fatalf("final session view missing FINAL-CLEAN-MD: %s", txt)
	}
}
