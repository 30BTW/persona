package main

import (
	"context"
	"encoding/json"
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

func TestLateSaveCannotResurrectArchivedOrResetSpaceCache(t *testing.T) {
	t.Run("save_in_flight_across_archive_does_not_resurrect_cache_or_track_state", func(t *testing.T) {
		putEntered := make(chan struct{}, 1)
		releasePut := make(chan struct{})
		saveDone := make(chan error, 1)

		var archived atomic.Bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.URL.Path == "/api/v1/assistant/tracks" && r.Method == http.MethodGet:
				tr := spaceTrack("finance", "财务")
				tr["archived"] = archived.Load()
				_ = json.NewEncoder(w).Encode(map[string]any{"tracks": []map[string]any{tr}})
			case r.URL.Path == "/api/v1/assistant/tracks/finance" && r.Method == http.MethodPut:
				archived.Store(true)
				w.WriteHeader(http.StatusOK)
			case r.URL.Path == "/api/v1/assistant/tracks/finance/space-md" && r.Method == http.MethodPut:
				select {
				case putEntered <- struct{}{}:
				default:
				}
				<-releasePut
				_ = json.NewEncoder(w).Encode(SpaceMD{Content: "ARCHIVED SECRET", Digest: "d2"})
			case r.URL.Path == "/api/v1/assistant/tracks/finance/conversations":
				_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m1", "total": 1, "conversations": []map[string]any{}})
			case r.URL.Path == "/api/v1/assistant/tracks/launchers":
				_ = json.NewEncoder(w).Encode(TrackLaunchers{})
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(srv.Close)
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(releasePut) }) }
		t.Cleanup(release)

		a := &App{client: NewClient(srv.URL, "test-token")}

		// 1. Start a save for "finance" and park it while PutSpaceMD is in flight.
		go func() {
			_, err := a.action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
				Contribution: "edit",
				State:        "finance",
				Action:       "save",
				Values:       map[string]string{"slug": "finance", "content": "ARCHIVED SECRET", "digest": "d1"},
			}})
			saveDone <- err
		}()

		select {
		case <-putEntered:
		case <-time.After(5 * time.Second):
			t.Fatal("PutSpaceMD never entered")
		}

		// 2. Concurrently archive "finance", invalidating its cache.
		res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Contribution: "space",
			State:        "finance",
			Action:       "archive",
			Values:       map[string]string{"slug": "finance"},
		}})
		if err != nil || res == nil || res.View == nil {
			t.Fatalf("archive failed: res=%#v err=%v", res, err)
		}

		// 3. Release the pre-archive PutSpaceMD response and wait for save to finish.
		release()
		if err := <-saveDone; err != nil {
			t.Fatalf("save returned error: %v", err)
		}

		// 4. Late save must not resurrect SPACE.md or active trackState for the archived space.
		if content, ok := a.cache.getSpaceMD("finance", clock()); ok {
			t.Fatalf("late save resurrected archived spaceMD in cache: %q", content)
		}
		a.cache.mu.Lock()
		_, hasTrackState := a.cache.trackState["finance"]
		a.cache.mu.Unlock()
		if hasTrackState {
			t.Fatal("late save resurrected stale active trackState for archived space")
		}
	})

	t.Run("out_of_order_older_save_cannot_overwrite_newer_save_in_cache", func(t *testing.T) {
		firstEntered := make(chan struct{}, 1)
		releaseFirst := make(chan struct{})
		firstDone := make(chan error, 1)

		var putCount atomic.Int32
		var latestContent atomic.Value
		latestContent.Store("V2 NEWER")

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.URL.Path == "/api/v1/assistant/tracks":
				_ = json.NewEncoder(w).Encode(map[string]any{"tracks": []map[string]any{spaceTrack("reading", "阅读")}})
			case r.URL.Path == "/api/v1/assistant/tracks/reading/space-md" && r.Method == http.MethodPut:
				var in map[string]string
				_ = json.NewDecoder(r.Body).Decode(&in)
				if putCount.Add(1) == 1 {
					select {
					case firstEntered <- struct{}{}:
					default:
					}
					<-releaseFirst
					_ = json.NewEncoder(w).Encode(SpaceMD{Content: in["content"], Digest: "d2"})
					return
				}
				latestContent.Store(in["content"])
				_ = json.NewEncoder(w).Encode(SpaceMD{Content: in["content"], Digest: "d3"})
			case r.URL.Path == "/api/v1/assistant/tracks/reading/space-md" && r.Method == http.MethodGet:
				_ = json.NewEncoder(w).Encode(SpaceMD{Content: latestContent.Load().(string), Digest: "d3"})
			case r.URL.Path == "/api/v1/assistant/tracks/reading/conversations":
				_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m1", "total": 0, "conversations": []map[string]any{}})
			case r.URL.Path == "/api/v1/assistant/tracks/launchers":
				_ = json.NewEncoder(w).Encode(TrackLaunchers{})
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(srv.Close)
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(releaseFirst) }) }
		t.Cleanup(release)

		a := &App{client: NewClient(srv.URL, "test-token")}

		// 1. Start older save ("V1 STALE") and park its HTTP response.
		go func() {
			_, err := a.action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
				Contribution: "edit",
				State:        "reading",
				Action:       "save",
				Values:       map[string]string{"slug": "reading", "content": "V1 STALE", "digest": "d1"},
			}})
			firstDone <- err
		}()

		select {
		case <-firstEntered:
		case <-time.After(5 * time.Second):
			t.Fatal("first PutSpaceMD never entered")
		}

		// 2. Complete newer save ("V2 NEWER") first.
		if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Contribution: "edit",
			State:        "reading",
			Action:       "save",
			Values:       map[string]string{"slug": "reading", "content": "V2 NEWER", "digest": "d2"},
		}}); err != nil {
			t.Fatalf("second save failed: %v", err)
		}

		// 3. Release older save response and wait for completion.
		release()
		if err := <-firstDone; err != nil {
			t.Fatalf("first save failed: %v", err)
		}

		// 4. Subsequent render must show "V2 NEWER", never overwritten by "V1 STALE".
		if cached, ok := a.cache.getSpaceMD("reading", clock()); ok && cached == "V1 STALE" {
			t.Fatalf("out-of-order older save overwrote newer cache entry with %q", cached)
		}
		v := render(t, a, "space", "reading")
		if got := v.Sections[2].Items[0].Subtitle; got != "V2 NEWER" {
			t.Fatalf("space subtitle after out-of-order save = %q, want V2 NEWER", got)
		}
	})

	t.Run("save_in_flight_across_init_reset_cannot_poison_new_session_cache", func(t *testing.T) {
		putEntered := make(chan struct{}, 1)
		releasePut := make(chan struct{})
		saveDone := make(chan error, 1)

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
				_ = json.NewEncoder(w).Encode(SpaceMD{Content: "OLD SESSION SECRET", Digest: "d1"})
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
				_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m2", "total": 0, "conversations": []map[string]any{}})
			case "/api/v1/assistant/tracks/finance/space-md":
				_ = json.NewEncoder(w).Encode(SpaceMD{Content: "NEW SESSION CLEAN", Digest: "d-new"})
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
				Values:       map[string]string{"slug": "finance", "content": "OLD SESSION SECRET", "digest": "d0"},
			}})
			saveDone <- err
		}()

		select {
		case <-putEntered:
		case <-time.After(5 * time.Second):
			t.Fatal("old session PutSpaceMD never entered")
		}

		// Re-initialize program against new Hub/token while old save is in flight.
		if _, err := prog.Init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{Hub: wire.HubInfo{URL: newSrv.URL, Token: "tok-new"}}}, nil); err != nil {
			t.Fatalf("Init new: %v", err)
		}

		release()
		if err := <-saveDone; err != nil {
			t.Fatalf("old save failed: %v", err)
		}

		v, err := prog.UI["space"].Render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: "space", State: "finance", UIVersion: 6}})
		if err != nil {
			t.Fatalf("new session render: %v", err)
		}
		if got := v.Sections[2].Items[0].Subtitle; got != "NEW SESSION CLEAN" {
			t.Fatalf("old session save poisoned new session cache: got %q, want NEW SESSION CLEAN", got)
		}
	})

	t.Run("save_cannot_commit_after_track_state_eviction_and_external_archive", func(t *testing.T) {
		var cache pageCache
		var target Track
		target.Slug = "finance"
		target.Kind = "space"
		target.Title = "财务"
		target.Revision = 1
		target.Config.Sidebar.Group = "spaces"

		cache.trackTrack(target)
		gen := cache.beginSpaceMDRead("finance")

		// Evict uncached "finance" from trackState via >trackStateMaxEntries other spaces.
		for i := range trackStateMaxEntries + 8 {
			var other Track
			other.Slug = fmt.Sprintf("other-%d", i)
			other.Kind = "space"
			other.Title = other.Slug
			other.Revision = 1
			other.Config.Sidebar.Group = "spaces"
			cache.trackTrack(other)
		}

		// Reconcile without "finance" (simulating external archive/delete after trackState eviction).
		cache.reconcileTracks(nil)

		if committed := cache.commitSavedSpaceMD(target, "EVICTED SECRET", clock(), gen); committed {
			t.Fatal("commitSavedSpaceMD committed after trackState eviction")
		}
		if md, ok := cache.getSpaceMD("finance", clock()); ok {
			t.Fatalf("evicted spaceMD resurrected in cache: %q", md)
		}
	})
}

func TestEditRenderSpaceMDGoneEvictsCachedSpaceData(t *testing.T) {
	var denied atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/assistant/tracks":
			_ = json.NewEncoder(w).Encode(map[string]any{"tracks": []map[string]any{spaceTrack("finance", "财务")}})
		case "/api/v1/assistant/tracks/finance/conversations":
			_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m1", "total": 4, "conversations": []map[string]any{}})
		case "/api/v1/assistant/tracks/finance/launchers", "/api/v1/assistant/tracks/launchers":
			_ = json.NewEncoder(w).Encode(TrackLaunchers{
				Default:   TrackLauncherDefault{Launcher: "claude"},
				Launchers: []TrackLauncher{{Name: "claude", DisplayName: "Claude"}},
			})
		case "/api/v1/assistant/tracks/finance/space-md":
			if denied.Load() {
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "permission_denied", "scope": "spaces"})
				return
			}
			_ = json.NewEncoder(w).Encode(SpaceMD{Content: "SENSITIVE FINANCE MD", Digest: "d1"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	a := &App{client: NewClient(srv.URL, "test-token")}
	v := render(t, a, "space", "finance")
	if !strings.Contains(viewText(v), "SENSITIVE FINANCE MD") {
		t.Fatalf("expected initial SPACE.md cached: %s", viewText(v))
	}

	// Revoke access on /space-md and open edit page.
	denied.Store(true)
	if _, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: "edit", State: "finance", UIVersion: 6}}); err == nil {
		t.Fatal("expected edit render to fail when /space-md returns 403")
	}

	if content, ok := a.cache.getSpaceMD("finance", clock()); ok {
		t.Fatalf("editView 403 left cached spaceMD %q", content)
	}
	if total, ok := a.cache.getCount("finance", clock()); ok {
		t.Fatalf("editView 403 left cached count %d", total)
	}
	if l, ok := a.cache.getLaunchers("finance", clock()); ok {
		t.Fatalf("editView 403 left cached launchers %+v", l)
	}
}

func TestConcurrentMutationsRendersAndChatActionsRaceFree(t *testing.T) {
	overrideBudgets(t, 50*time.Millisecond, 50*time.Millisecond, 100*time.Millisecond, time.Second, 150*time.Millisecond, 500*time.Millisecond)

	var (
		mu       sync.Mutex
		archived = map[string]bool{}
		mdBody   = map[string]string{"space-0": "初始 0", "space-1": "初始 1", "space-2": "初始 2"}
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		rest, isTrack := strings.CutPrefix(r.URL.Path, "/api/v1/assistant/tracks/")
		switch {
		case r.URL.Path == "/api/v1/assistant/tracks" && r.Method == http.MethodGet:
			mu.Lock()
			tracks := make([]map[string]any, 0, 3)
			for i := range 3 {
				slug := fmt.Sprintf("space-%d", i)
				tr := spaceTrack(slug, fmt.Sprintf("空间 %d", i))
				tr["archived"] = archived[slug]
				tracks = append(tracks, tr)
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"tracks": tracks})
		case isTrack && strings.HasSuffix(rest, "/space-md"):
			slug := strings.TrimSuffix(rest, "/space-md")
			mu.Lock()
			if r.Method == http.MethodPut {
				var in map[string]string
				_ = json.NewDecoder(r.Body).Decode(&in)
				mdBody[slug] = in["content"]
				out := SpaceMD{Content: in["content"], Digest: "d-next"}
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(out)
				return
			}
			out := SpaceMD{Content: mdBody[slug], Digest: "d-cur"}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(out)
		case isTrack && strings.HasSuffix(rest, "/conversations"):
			slug := strings.TrimSuffix(rest, "/conversations")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"machine_id":    "m1",
				"total":         1,
				"conversations": []map[string]any{{"session_id": "s-" + slug, "title": "对话 " + slug, "space": slug, "updated_at": testNow.Format(time.RFC3339)}},
			})
		case isTrack && strings.HasSuffix(rest, "/messages"):
			slug, _, _ := strings.Cut(rest, "/")
			if r.Method == http.MethodPost {
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
				return
			}
			_ = json.NewEncoder(w).Encode(ChatMessages{
				Conversation: Conversation{SessionID: "s-" + slug, MachineID: "m1", Title: "对话 " + slug, Space: slug},
				Messages:     []ChatMessage{{Seq: 1, Role: "user", Text: "hello"}},
			})
		case isTrack && r.Method == http.MethodPut:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if v, ok := body["archived"].(bool); ok {
				mu.Lock()
				archived[rest] = v
				mu.Unlock()
			}
			w.WriteHeader(http.StatusOK)
		case r.URL.Path == "/api/v1/assistant/tracks/launchers":
			sp := r.URL.Query().Get("space")
			_ = json.NewEncoder(w).Encode(TrackLaunchers{
				Default:   TrackLauncherDefault{Launcher: "claude"},
				Launchers: []TrackLauncher{{Name: "claude", DisplayName: "Claude " + sp}},
			})
		case r.URL.Path == "/api/v1/assistant/conversations" && r.Method == http.MethodPost:
			_ = json.NewEncoder(w).Encode(map[string]any{"session": map[string]any{"session_id": "s-new", "machine_id": "m1"}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	a := &App{client: NewClient(srv.URL, "test-token")}
	var wg sync.WaitGroup
	errs := make(chan error, 64)
	for i := range 24 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			slug := fmt.Sprintf("space-%d", i%3)
			switch i % 6 {
			case 0:
				v, err := a.render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: "space", State: slug, UIVersion: 6}})
				if err != nil {
					errs <- err
					return
				}
				if err := wire.CheckView(v); err != nil {
					errs <- err
				}
			case 1:
				if _, err := a.action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
					Contribution: "edit", State: slug, Action: "save",
					Values: map[string]string{"slug": slug, "content": fmt.Sprintf("更新 %d", i), "digest": "d-cur"},
				}}); err != nil {
					errs <- err
				}
			case 2:
				act := "archive"
				if i%12 == 8 {
					act = "unarchive"
				}
				if _, err := a.action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
					Contribution: "space", State: slug, Action: act,
					Values: map[string]string{"slug": slug},
				}}); err != nil {
					errs <- err
				}
			case 3:
				if _, err := a.action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
					Contribution: "space", State: slug, Action: "start",
					Values: map[string]string{"slug": slug, "prompt": "并发消息"},
				}}); err != nil {
					errs <- err
				}
			case 4:
				st := ext.EncodeState(chatState{Slug: slug, Session: "s-" + slug, Machine: "m1"})
				v, err := a.chatRender(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: chatUI, State: st, Platform: wire.PlatformIos, UIVersion: 8}})
				if err != nil {
					errs <- err
					return
				}
				if err := wire.CheckView(v); err != nil {
					errs <- err
				}
			case 5:
				st := ext.EncodeState(chatState{Slug: slug, Session: "s-" + slug, Machine: "m1"})
				if _, err := a.chatAction(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
					Contribution: chatUI, State: st, Action: chatSendID,
					Values: map[string]string{"text": "hi"}, Platform: wire.PlatformIos,
				}}); err != nil {
					errs <- err
				}
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent op failed: %v", err)
	}
}
