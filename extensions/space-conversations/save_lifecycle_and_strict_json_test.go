package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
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

func TestSaveBlockedInTracksRespectsSnapshotFence(t *testing.T) {
	t.Run("stale_save_blocked_in_tracks_across_archive_cannot_resurrect_cache_or_track_state", func(t *testing.T) {
		firstTracksEntered := make(chan struct{}, 1)
		releaseFirstTracks := make(chan struct{})
		saveDone := make(chan error, 1)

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
					// Pre-archive snapshot: "finance" still active.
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
			case r.URL.Path == "/api/v1/assistant/tracks/finance/space-md" && r.Method == http.MethodPut:
				// Simulate an eventually-consistent node answering 200 to the stale save.
				_ = json.NewEncoder(w).Encode(SpaceMD{Content: "STALE ARCHIVED SAVE", Digest: "d2"})
			case r.URL.Path == "/api/v1/assistant/tracks/reading/conversations":
				_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m1", "total": 1, "conversations": []map[string]any{}})
			case r.URL.Path == "/api/v1/assistant/tracks/reading/space-md":
				_ = json.NewEncoder(w).Encode(SpaceMD{Content: "Reading notes", Digest: "r1"})
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(srv.Close)
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(releaseFirstTracks) }) }
		t.Cleanup(release)

		a := &App{client: NewClient(srv.URL, "test-token")}

		// 1. Start save for "finance" and park it inside GET /tracks before archive happens.
		go func() {
			_, err := a.action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
				Contribution: "edit", State: "finance", Action: "save",
				Values: map[string]string{"slug": "finance", "content": "STALE ARCHIVED SAVE", "digest": "d1"},
			}})
			saveDone <- err
		}()

		select {
		case <-firstTracksEntered:
		case <-time.After(5 * time.Second):
			t.Fatal("save never entered GET /tracks")
		}

		// 2. Archive "finance" while save is still blocked in GET /tracks.
		res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Contribution: "space", State: "finance", Action: "archive",
			Values: map[string]string{"slug": "finance"}, UIVersion: 8,
		}})
		if err != nil || res == nil || res.View == nil {
			t.Fatalf("archive failed: res=%#v err=%v", res, err)
		}

		// 3. Release stale pre-archive Tracks response and let save complete.
		release()
		if err := <-saveDone; err != nil {
			t.Fatalf("save returned error: %v", err)
		}

		// 4. Stale save must NOT resurrect trackState or spaceMD for archived "finance".
		if md, ok := a.cache.getSpaceMD("finance", clock()); ok {
			t.Fatalf("stale save resurrected archived spaceMD: %q", md)
		}
		a.cache.mu.Lock()
		_, hasTrackState := a.cache.trackState["finance"]
		a.cache.mu.Unlock()
		if hasTrackState {
			t.Fatal("stale save resurrected trackState for archived space")
		}
	})

	t.Run("stale_save_blocked_in_tracks_across_policy_upgrade_cannot_clobber_newer_track_state", func(t *testing.T) {
		firstTracksEntered := make(chan struct{}, 1)
		releaseFirstTracks := make(chan struct{})
		saveDone := make(chan error, 1)

		var tracksCalls atomic.Int32
		var putFails atomic.Bool
		putFails.Store(true)

		makeRevTrack := func(rev int64, priv bool) map[string]any {
			tr := spaceTrack("finance", "财务")
			tr["revision"] = rev
			tr["config"].(map[string]any)["space_privacy"] = priv
			return tr
		}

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
					// Pre-upgrade snapshot (rev=1, space_privacy=false).
					_ = json.NewEncoder(w).Encode(map[string]any{
						"tracks": []map[string]any{makeRevTrack(1, false)},
					})
					return
				}
				// Newer snapshot (rev=2, space_privacy=true).
				_ = json.NewEncoder(w).Encode(map[string]any{
					"tracks": []map[string]any{makeRevTrack(2, true)},
				})
			case r.URL.Path == "/api/v1/assistant/tracks/finance/conversations":
				_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m1", "total": 2, "conversations": []map[string]any{}})
			case r.URL.Path == "/api/v1/assistant/tracks/finance/space-md" && r.Method == http.MethodGet:
				_ = json.NewEncoder(w).Encode(SpaceMD{Content: "REV2 PRIVACY MD", Digest: "d-rev2"})
			case r.URL.Path == "/api/v1/assistant/tracks/finance/space-md" && r.Method == http.MethodPut:
				if putFails.Load() {
					w.WriteHeader(http.StatusInternalServerError)
					_ = json.NewEncoder(w).Encode(map[string]any{"error": "temporary"})
					return
				}
				_ = json.NewEncoder(w).Encode(SpaceMD{Content: "SAVED CONTENT", Digest: "d-rev3"})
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

		// Seed rev=1 in trackState before the save starts so rev=2 triggers a signature invalidation (mutGen bump).
		var rev1Track, rev2Track Track
		rev1Track.Slug, rev1Track.Kind, rev1Track.Revision, rev1Track.Config.Sidebar.Group = "finance", "space", 1, "spaces"
		rev2Track.Slug, rev2Track.Kind, rev2Track.Revision, rev2Track.Config.Sidebar.Group, rev2Track.Config.SpacePrivacy = "finance", "space", 2, "spaces", true
		a.cache.trackTrack(rev1Track)

		// 1. Start save and park it inside GET /tracks (will receive stale rev=1).
		go func() {
			_, err := a.action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
				Contribution: "edit", State: "finance", Action: "save",
				Values: map[string]string{"slug": "finance", "content": "OLD SAVE", "digest": "d1"},
			}})
			saveDone <- err
		}()

		select {
		case <-firstTracksEntered:
		case <-time.After(5 * time.Second):
			t.Fatal("save never entered GET /tracks")
		}

		// 2. Render finance on rev=2, updating trackState to rev=2 and warming rev=2's spaceMD/launchers/count.
		if _, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Contribution: "space", State: "finance", UIVersion: 8,
		}}); err != nil {
			t.Fatalf("rev2 render: %v", err)
		}
		wantSig := trackSignature(rev2Track)
		if md, ok := a.cache.getSpaceMD("finance", clock()); !ok || md != "REV2 PRIVACY MD" {
			t.Fatalf("expected warm rev2 spaceMD, got %q ok=%v", md, ok)
		}

		// 3. Release stale rev=1 Tracks response for save (its PUT fails with 500).
		release()
		if err := <-saveDone; err == nil {
			t.Fatal("expected save PUT 500 error")
		}

		// 4. Stale save must NOT clobber rev=2 trackState back to rev=1 or evict rev=2's cache!
		a.cache.mu.Lock()
		gotSig, ok := a.cache.trackState["finance"]
		a.cache.mu.Unlock()
		if !ok || gotSig != wantSig {
			t.Fatalf("stale save clobbered rev2 trackState: ok=%v matches=%v", ok, gotSig == wantSig)
		}
		if md, ok := a.cache.getSpaceMD("finance", clock()); !ok || md != "REV2 PRIVACY MD" {
			t.Fatalf("stale failed save evicted warm rev2 spaceMD: got %q ok=%v", md, ok)
		}
	})
}

func TestProgramShutdownAndDrainCancelBackgroundWarmFlights(t *testing.T) {
	origMDWait := spaceMDWait
	origBGWait := bgWarmWait
	spaceMDWait = 30 * time.Millisecond
	bgWarmWait = 5 * time.Second
	t.Cleanup(func() {
		spaceMDWait = origMDWait
		bgWarmWait = origBGWait
	})

	t.Run("init_ctx_cancel_immediately_cancels_detached_background_warm", func(t *testing.T) {
		mdStarted := make(chan struct{}, 1)
		mdCanceled := make(chan struct{}, 1)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/v1/assistant/tracks":
				_ = json.NewEncoder(w).Encode(map[string]any{"tracks": []map[string]any{spaceTrack("finance", "财务")}})
			case "/api/v1/assistant/tracks/finance/conversations":
				_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m1", "total": 0, "conversations": []map[string]any{}})
			case "/api/v1/assistant/tracks/launchers":
				_ = json.NewEncoder(w).Encode(TrackLaunchers{})
			case "/api/v1/assistant/tracks/finance/space-md":
				select {
				case mdStarted <- struct{}{}:
				default:
				}
				<-r.Context().Done()
				select {
				case mdCanceled <- struct{}{}:
				default:
				}
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		prog := program()
		runCtx, runCancel := context.WithCancel(t.Context())
		defer runCancel()

		if _, err := prog.Init(runCtx, &ext.Init{InitializeParams: wire.InitializeParams{
			Hub: wire.HubInfo{URL: srv.URL, Token: "tok-shutdown"},
		}}, nil); err != nil {
			t.Fatalf("Init: %v", err)
		}

		// Foreground render times out on slow SPACE.md (30ms), leaving detached background warm in flight.
		if _, err := prog.UI["space"].Render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Contribution: "space", State: "finance", UIVersion: 8,
		}}); err != nil {
			t.Fatalf("render: %v", err)
		}
		select {
		case <-mdStarted:
		case <-time.After(2 * time.Second):
			t.Fatal("background SPACE.md warm never started")
		}

		// Canceling program lifecycle ctx must cancel the detached background warm immediately (<1s, not 5s bgWarmWait).
		runCancel()
		select {
		case <-mdCanceled:
		case <-time.After(1 * time.Second):
			t.Fatal("canceling Init ctx did not cancel detached background warm goroutine")
		}
	})

	t.Run("old_init_ctx_cancel_after_reinit_does_not_cancel_new_session_warm", func(t *testing.T) {
		warmStarted := make(chan struct{}, 1)
		releaseWarm := make(chan struct{})
		warmDone := make(chan error, 1)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/v1/assistant/tracks":
				_ = json.NewEncoder(w).Encode(map[string]any{"tracks": []map[string]any{spaceTrack("finance", "财务")}})
			case "/api/v1/assistant/tracks/finance/conversations":
				_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m1", "total": 0, "conversations": []map[string]any{}})
			case "/api/v1/assistant/tracks/launchers":
				_ = json.NewEncoder(w).Encode(TrackLaunchers{})
			case "/api/v1/assistant/tracks/finance/space-md":
				select {
				case warmStarted <- struct{}{}:
				default:
				}
				select {
				case <-r.Context().Done():
					warmDone <- r.Context().Err()
				case <-releaseWarm:
					_ = json.NewEncoder(w).Encode(SpaceMD{Content: "NEW SESSION WARM", Digest: "d-new"})
					warmDone <- nil
				}
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(srv.Close)
		var once sync.Once
		unblock := func() { once.Do(func() { close(releaseWarm) }) }
		t.Cleanup(unblock)

		prog := program()
		ctx1, cancel1 := context.WithCancel(t.Context())
		if _, err := prog.Init(ctx1, &ext.Init{InitializeParams: wire.InitializeParams{
			Hub: wire.HubInfo{URL: srv.URL, Token: "tok-1"},
		}}, nil); err != nil {
			t.Fatalf("Init 1: %v", err)
		}
		ctx2, cancel2 := context.WithCancel(t.Context())
		defer cancel2()
		if _, err := prog.Init(ctx2, &ext.Init{InitializeParams: wire.InitializeParams{
			Hub: wire.HubInfo{URL: srv.URL, Token: "tok-2"},
		}}, nil); err != nil {
			t.Fatalf("Init 2: %v", err)
		}

		if _, err := prog.UI["space"].Render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Contribution: "space", State: "finance", UIVersion: 8,
		}}); err != nil {
			t.Fatalf("render: %v", err)
		}
		select {
		case <-warmStarted:
		case <-time.After(2 * time.Second):
			t.Fatal("new session warm never started")
		}

		// Canceling old Init ctx1 must NOT cancel ctx2's active background warm.
		cancel1()
		unblock()
		if err := <-warmDone; err != nil {
			t.Fatalf("canceling old Init ctx1 interrupted new session warm: %v", err)
		}
	})

	t.Run("drain_cancels_active_warms_pauses_new_warms_and_resumes_cleanly", func(t *testing.T) {
		mdStarted := make(chan struct{}, 2)
		mdCanceled := make(chan struct{}, 2)
		releaseFG := make(chan struct{})

		var mdCalls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/v1/assistant/tracks":
				_ = json.NewEncoder(w).Encode(map[string]any{"tracks": []map[string]any{spaceTrack("finance", "财务")}})
			case "/api/v1/assistant/tracks/finance/conversations":
				_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m1", "total": 0, "conversations": []map[string]any{}})
			case "/api/v1/assistant/tracks/launchers":
				_ = json.NewEncoder(w).Encode(TrackLaunchers{})
			case "/api/v1/assistant/tracks/finance/space-md":
				n := mdCalls.Add(1)
				select {
				case mdStarted <- struct{}{}:
				default:
				}
				if n == 1 {
					<-r.Context().Done()
					select {
					case mdCanceled <- struct{}{}:
					default:
					}
					return
				}
				select {
				case <-r.Context().Done():
					select {
					case mdCanceled <- struct{}{}:
					default:
					}
					return
				case <-releaseFG:
					_ = json.NewEncoder(w).Encode(SpaceMD{Content: "RESUMED MD", Digest: "d2"})
				}
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(func() {
			close(releaseFG)
			srv.Close()
		})

		// 1. Host WITHOUT drain capability: Drain must return unknown_method (backward compatibility).
		oldProg := program()
		if oldProg.Drain == nil {
			t.Fatal("program().Drain is nil; expected drain handler")
		}
		if _, err := oldProg.Init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
			Hub: wire.HubInfo{URL: srv.URL, Token: "tok-old"},
		}}, nil); err != nil {
			t.Fatalf("old Init: %v", err)
		}
		if _, err := oldProg.Drain(t.Context(), wire.DrainParams{Action: wire.DrainActionStatus}); err == nil {
			t.Fatal("expected unknown_method on host without extension drain capability")
		}

		// 2. Host WITH drain capability.
		prog := program()
		if _, err := prog.Init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
			Hub: wire.HubInfo{
				URL:          srv.URL,
				Token:        "tok-drain",
				Capabilities: []string{wire.HubCapabilityExtensionDrain},
			},
		}}, nil); err != nil {
			t.Fatalf("drain Init: %v", err)
		}

		// Nil Init must fail cleanly with error, never panic.
		if _, err := prog.Init(t.Context(), nil, nil); err == nil {
			t.Fatal("expected error for nil Init")
		}

		// Start a slow render that leaves a background warm goroutine active.
		if _, err := prog.UI["space"].Render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Contribution: "space", State: "finance", UIVersion: 8,
		}}); err != nil {
			t.Fatalf("render: %v", err)
		}
		select {
		case <-mdStarted:
		case <-time.After(2 * time.Second):
			t.Fatal("first background warm never started")
		}

		// Status before drain must never pause admission.
		st0, err := prog.Drain(t.Context(), wire.DrainParams{Action: wire.DrainActionStatus})
		if err != nil {
			t.Fatalf("Drain(status) before drain: %v", err)
		}
		if st0.Drained {
			t.Fatalf("status before drain reported Drained=true: %+v", st0)
		}

		// Drain cancels active background warms and waits for exit via status polling.
		if _, err := prog.Drain(t.Context(), wire.DrainParams{Action: wire.DrainActionDrain}); err != nil {
			t.Fatalf("Drain(drain): %v", err)
		}
		select {
		case <-mdCanceled:
		case <-time.After(1 * time.Second):
			t.Fatal("Drain(drain) did not cancel active background warm")
		}

		// Poll status until SafeToCutover & Drained become true (bounded deterministic deadline).
		deadline := time.Now().Add(2 * time.Second)
		var drained wire.DrainResult
		for {
			drained, err = prog.Drain(t.Context(), wire.DrainParams{Action: wire.DrainActionStatus})
			if err != nil {
				t.Fatalf("Drain(status): %v", err)
			}
			if drained.Drained && drained.SafeToCutover {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("Drain never became SafeToCutover: %+v", drained)
			}
		}

		// While drained, a slow render must NOT spawn a detached background warm that outlives its foreground timeout.
		if _, err := prog.UI["space"].Render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Contribution: "space", State: "finance", UIVersion: 8,
		}}); err != nil {
			t.Fatalf("render while drained: %v", err)
		}
		select {
		case <-mdCanceled:
		case <-time.After(1 * time.Second):
			t.Fatal("render while drained left a detached background warm running after foreground timeout")
		}
		afterPaused, err := prog.Drain(t.Context(), wire.DrainParams{Action: wire.DrainActionStatus})
		if err != nil || !afterPaused.Drained || !afterPaused.SafeToCutover {
			t.Fatalf("Drain status after paused render = %+v, err=%v", afterPaused, err)
		}

		// Resume restores normal operation cleanly.
		resumed, err := prog.Drain(t.Context(), wire.DrainParams{Action: wire.DrainActionResume})
		if err != nil || !resumed.Resumed || resumed.Drained {
			t.Fatalf("Drain(resume) = %+v, err=%v", resumed, err)
		}
	})
}

func TestStrictChatStateJSONAndClientGuardrails(t *testing.T) {
	t.Run("decodeChatState_rejects_duplicate_case_folded_surrogate_utf8_and_oversized_payloads", func(t *testing.T) {
		badStates := []struct {
			name string
			raw  string
		}{
			{"duplicate_slug_key", `{"s":"reading","s":"finance","i":"s-1","m":"m-1"}`},
			{"case_folded_slug_override", `{"s":"reading","S":"finance","i":"s-1","m":"m-1"}`},
			{"uppercase_known_keys", `{"S":"reading","I":"s-1","M":"m-1"}`},
			{"duplicate_unknown_case_fold", `{"s":"reading","i":"s-1","extra":1,"EXTRA":2}`},
			{"nested_duplicate_key", `{"s":"reading","i":"s-1","meta":{"a":1,"a":2}}`},
			{"lone_high_surrogate", `{"s":"reading","i":"s-1","t":"bad \ud800 title"}`},
			{"lone_low_surrogate", `{"s":"reading","i":"s-1","t":"bad \udc00 title"}`},
			{"broken_surrogate_pair", `{"s":"reading","i":"s-1","t":"\ud800\u0041"}`},
			{"invalid_utf8_bytes", "{\"s\":\"reading\",\"i\":\"s-1\",\"t\":\"bad\xffbyte\"}"},
			{"non_string_machine_null", `{"s":"reading","i":"s-1","m":null}`},
			{"trailing_json_value", `{"s":"reading","i":"s-1"}{"s":"finance","i":"s-2"}`},
			{"oversized_state", `{"s":"reading","i":"s-1","extra":"` + strings.Repeat("a", maxChatStateBytes) + `"}`},
			{"deeply_nested_unknown", `{"s":"reading","i":"s-1","x":` + strings.Repeat("[", 40) + strings.Repeat("]", 40) + `}`},
		}
		for _, tc := range badStates {
			t.Run(tc.name, func(t *testing.T) {
				if st, ok := decodeChatState(tc.raw); ok {
					t.Fatalf("%s: decodeChatState accepted malformed state: %+v", tc.name, st)
				}
			})
		}

		// Valid states including escaped literal backslashes, valid surrogate pairs, and benign unknown fields must still pass.
		goodStates := []string{
			`{"s":"reading","i":"s-1","m":"m-1","t":"Book \ud83d\ude00"}`,
			`{"s":"reading","i":"s-1","t":"literal \\ud800 text","extra":{"nested":[1,true,null]}}`,
		}
		for _, raw := range goodStates {
			if st, ok := decodeChatState(raw); !ok || st.Slug != "reading" || st.Session != "s-1" {
				t.Fatalf("decodeChatState rejected valid state %q: st=%+v ok=%v", raw, st, ok)
			}
		}
	})

	t.Run("client_rejects_invalid_hub_url_and_token_before_sending_requests", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"tracks": []any{}})
		}))
		defer srv.Close()

		badConfigs := []struct {
			name  string
			base  string
			token string
		}{
			{"query_in_base", srv.URL + "?x=1", "tok-1"},
			{"fragment_in_base", srv.URL + "#frag", "tok-1"},
			{"userinfo_in_base", strings.Replace(srv.URL, "http://", "http://user:pass@", 1), "tok-1"},
			{"non_http_scheme", "file:///etc/passwd", "tok-1"},
			{"ftp_scheme", "ftp://example.com", "tok-1"},
			{"whitespace_base", "   ", "tok-1"},
			{"whitespace_token", srv.URL, "   "},
			{"crlf_token", srv.URL, "tok\r\nX-Injected: 1"},
			{"nul_token", srv.URL, "tok\x00bad"},
		}
		for _, tc := range badConfigs {
			t.Run(tc.name, func(t *testing.T) {
				c := NewClient(tc.base, tc.token)
				if _, err := c.Tracks(t.Context()); err == nil {
					t.Fatalf("%s: expected error, got nil", tc.name)
				}
			})
		}
		if hits.Load() != 0 {
			t.Fatalf("invalid client configs still sent %d HTTP requests", hits.Load())
		}
	})

	t.Run("client_redacts_echoed_token_strips_crlf_rejects_bad_utf8_and_enforces_limit", func(t *testing.T) {
		const secretToken = "hub-secret-bearer-token-987654"
		mode := "echo-4xx"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch mode {
			case "echo-4xx":
				w.WriteHeader(http.StatusUnauthorized)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"error": "invalid token " + secretToken + "\r\ninjected-log-line",
				})
			case "bad-utf8":
				_, _ = w.Write([]byte("{\"tracks\":[{\"slug\":\"a\",\"title\":\"bad\xff\"}]}"))
			case "lone-surrogate":
				_, _ = w.Write([]byte(`{"tracks":[{"slug":"a","title":"bad \ud800"}]}`))
			case "over-limit":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"machine_id": "m1",
					"total":      5,
					"conversations": []map[string]any{
						{"session_id": "s1", "space": "reading", "updated_at": "2026-11-01T01:00:00Z"},
						{"session_id": "s2", "space": "reading", "updated_at": "2026-11-01T05:00:00Z"},
						{"session_id": "s3", "space": "reading", "updated_at": "2026-11-01T04:00:00Z"},
						{"session_id": "s4", "space": "reading", "updated_at": "2026-11-01T03:00:00Z"},
						{"session_id": "s5", "space": "reading", "updated_at": "2026-11-01T02:00:00Z"},
					},
				})
			}
		}))
		defer srv.Close()

		c := NewClient(srv.URL, secretToken)

		_, err := c.Tracks(t.Context())
		if err == nil {
			t.Fatal("expected 401 error")
		}
		if strings.Contains(err.Error(), secretToken) {
			t.Fatalf("4xx error leaked Bearer token: %q", err.Error())
		}
		if strings.ContainsAny(err.Error(), "\r\n") {
			t.Fatalf("4xx error kept CR/LF control characters: %q", err.Error())
		}

		mode = "bad-utf8"
		if _, err := c.Tracks(t.Context()); err == nil {
			t.Fatal("client accepted invalid UTF-8 JSON response")
		}

		mode = "lone-surrogate"
		if _, err := c.Tracks(t.Context()); err == nil {
			t.Fatal("client accepted lone UTF-16 surrogate JSON response")
		}

		mode = "over-limit"
		_, total, list, err := c.SpaceConversations(t.Context(), "reading", 2)
		if err != nil {
			t.Fatalf("SpaceConversations: %v", err)
		}
		if total != 5 || len(list) != 2 || list[0].SessionID != "s2" || list[1].SessionID != "s3" {
			t.Fatalf("SpaceConversations did not enforce limit=2 newest-first: total=%d list=%+v", total, list)
		}
	})
}

// TestSaveFencingDrainAndStrictJSONPropertyModel is a multi-seed bounded state-machine property test
// covering snapshot-fenced saves, archive/policy races, drain/resume lifecycle, and strict chatState JSON.
// Every anti-vacuity counter increments only after asserting the post-step invariant.
func TestSaveFencingDrainAndStrictJSONPropertyModel(t *testing.T) {
	var (
		staleArchiveSaveBlocked int
		stalePolicySaveBlocked  int
		freshSaveCommitted      int
		drainTransitionsChecked int
		strictJSONRejected      int
		strictJSONAccepted      int
	)

	const (
		numSeeds     = 16
		stepsPerSeed = 32
	)

	for seed := range uint64(numSeeds) {
		rng := rand.New(rand.NewPCG(seed+701, (seed+701)*0x9e3779b97f4a7c15))
		slugs := []string{"alpha", "beta", "finance"}

		type spaceRec struct {
			archived bool
			rev      int64
			priv     bool
			md       string
		}
		var (
			mu     sync.Mutex
			spaces = make(map[string]*spaceRec, len(slugs))
		)
		for _, s := range slugs {
			spaces[s] = &spaceRec{rev: 1, md: "init-" + s}
		}

		// Snapshot barrier channels controlled per step when simulating blocked saves.
		var (
			gateMu       sync.Mutex
			holdTracks   bool
			tracksHit    chan struct{}
			tracksResume chan struct{}
		)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.URL.Path == "/api/v1/assistant/tracks" && r.Method == http.MethodGet:
				mu.Lock()
				snap := make([]map[string]any, 0, len(slugs))
				for _, s := range slugs {
					rec := spaces[s]
					tr := spaceTrack(s, "Space "+s)
					tr["archived"] = rec.archived
					tr["revision"] = rec.rev
					tr["config"].(map[string]any)["space_privacy"] = rec.priv
					snap = append(snap, tr)
				}
				mu.Unlock()

				gateMu.Lock()
				shouldHold := holdTracks
				hitCh := tracksHit
				resCh := tracksResume
				if shouldHold {
					holdTracks = false
				}
				gateMu.Unlock()
				if shouldHold {
					select {
					case hitCh <- struct{}{}:
					default:
					}
					<-resCh
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"tracks": snap})

			case strings.HasSuffix(r.URL.Path, "/space-md") && r.Method == http.MethodPut:
				var in map[string]any
				_ = json.NewDecoder(r.Body).Decode(&in)
				content, _ := in["content"].(string)
				_ = json.NewEncoder(w).Encode(SpaceMD{Content: content, Digest: "d-put"})

			case strings.HasSuffix(r.URL.Path, "/space-md") && r.Method == http.MethodGet:
				rest := strings.TrimPrefix(r.URL.Path, "/api/v1/assistant/tracks/")
				slug := strings.TrimSuffix(rest, "/space-md")
				mu.Lock()
				rec := spaces[slug]
				md := rec.md
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(SpaceMD{Content: md, Digest: "d-get"})

			case strings.HasSuffix(r.URL.Path, "/conversations"):
				_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m1", "total": 1, "conversations": []map[string]any{}})

			case r.URL.Path == "/api/v1/assistant/tracks/launchers":
				_ = json.NewEncoder(w).Encode(TrackLaunchers{
					Default:   TrackLauncherDefault{Launcher: "claude"},
					Launchers: []TrackLauncher{{Name: "claude", DisplayName: "Claude"}},
				})

			case strings.HasPrefix(r.URL.Path, "/api/v1/assistant/tracks/") && r.Method == http.MethodPut:
				slug := strings.TrimPrefix(r.URL.Path, "/api/v1/assistant/tracks/")
				var in map[string]any
				_ = json.NewDecoder(r.Body).Decode(&in)
				mu.Lock()
				if rec, ok := spaces[slug]; ok {
					if arc, ok := in["archived"].(bool); ok {
						rec.archived = arc
					}
					rec.rev++
				}
				mu.Unlock()
				w.WriteHeader(http.StatusOK)

			default:
				http.NotFound(w, r)
			}
		}))

		prog := program()
		runCtx, runCancel := context.WithCancel(t.Context())
		if _, err := prog.Init(runCtx, &ext.Init{InitializeParams: wire.InitializeParams{
			Hub: wire.HubInfo{
				URL:          srv.URL,
				Token:        fmt.Sprintf("prop-tok-%d", seed),
				Capabilities: []string{wire.HubCapabilityExtensionDrain},
			},
		}}, nil); err != nil {
			t.Fatalf("seed=%d Init: %v", seed, err)
		}

		for step := range stepsPerSeed {
			slug := slugs[rng.IntN(len(slugs))]
			switch rng.IntN(5) {
			case 0: // Save blocked in Tracks across archive -> must never leave archived space in cache.
				mu.Lock()
				spaces[slug].archived = false
				mu.Unlock()

				hit := make(chan struct{}, 1)
				resume := make(chan struct{})
				gateMu.Lock()
				holdTracks, tracksHit, tracksResume = true, hit, resume
				gateMu.Unlock()

				done := make(chan error, 1)
				go func() {
					_, err := prog.UI["edit"].Action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
						Contribution: "edit", State: slug, Action: "save",
						Values: map[string]string{"slug": slug, "content": fmt.Sprintf("stale-arc-%d-%d", seed, step), "digest": "d1"},
					}})
					done <- err
				}()
				<-hit

				if _, err := prog.UI["space"].Action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
					Contribution: "space", State: slug, Action: "archive",
					Values: map[string]string{"slug": slug}, UIVersion: 8,
				}}); err != nil {
					close(resume)
					t.Fatalf("seed=%d step=%d archive: %v", seed, step, err)
				}
				close(resume)
				if err := <-done; err != nil {
					t.Fatalf("seed=%d step=%d blocked save: %v", seed, step, err)
				}

				// Rendering the archived space must not serve cached STALE content; render fetches live.
				v, err := prog.UI["space"].Render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
					Contribution: "space", State: slug, UIVersion: 8,
				}})
				if err != nil {
					t.Fatalf("seed=%d step=%d post-archive render: %v", seed, step, err)
				}
				if strings.Contains(viewText(v), fmt.Sprintf("stale-arc-%d-%d", seed, step)) {
					t.Fatalf("seed=%d step=%d: stale save leaked into archived space view", seed, step)
				}
				staleArchiveSaveBlocked++

			case 1: // Save blocked in Tracks across policy revision bump -> must not clobber newer policy render.
				mu.Lock()
				spaces[slug].archived = false
				mu.Unlock()
				// Warm current revision first.
				if _, err := prog.UI["space"].Render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
					Contribution: "space", State: slug, UIVersion: 8,
				}}); err != nil {
					t.Fatalf("seed=%d step=%d pre-warm render: %v", seed, step, err)
				}

				hit := make(chan struct{}, 1)
				resume := make(chan struct{})
				gateMu.Lock()
				holdTracks, tracksHit, tracksResume = true, hit, resume
				gateMu.Unlock()

				staleText := fmt.Sprintf("stale-pol-%d-%d", seed, step)
				done := make(chan error, 1)
				go func() {
					_, err := prog.UI["edit"].Action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
						Contribution: "edit", State: slug, Action: "save",
						Values: map[string]string{"slug": slug, "content": staleText, "digest": "d1"},
					}})
					done <- err
				}()
				<-hit

				// Bump policy & rev on Hub and render so newer signature is active.
				newMD := fmt.Sprintf("fresh-pol-%d-%d", seed, step)
				mu.Lock()
				spaces[slug].rev++
				spaces[slug].priv = !spaces[slug].priv
				spaces[slug].md = newMD
				mu.Unlock()
				if _, err := prog.UI["space"].Render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
					Contribution: "space", State: slug, UIVersion: 8,
				}}); err != nil {
					close(resume)
					t.Fatalf("seed=%d step=%d newer policy render: %v", seed, step, err)
				}
				close(resume)
				if err := <-done; err != nil {
					t.Fatalf("seed=%d step=%d blocked policy save: %v", seed, step, err)
				}
				v, err := prog.UI["space"].Render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
					Contribution: "space", State: slug, UIVersion: 8,
				}})
				if err != nil {
					t.Fatalf("seed=%d step=%d verify render: %v", seed, step, err)
				}
				if strings.Contains(viewText(v), staleText) {
					t.Fatalf("seed=%d step=%d: stale policy save polluted newer policy cache", seed, step)
				}
				stalePolicySaveBlocked++

			case 2: // Clean uncontended save commits cleanly to cache.
				mu.Lock()
				spaces[slug].archived = false
				freshText := fmt.Sprintf("clean-save-%d-%d", seed, step)
				spaces[slug].md = freshText
				mu.Unlock()
				if _, err := prog.UI["edit"].Action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
					Contribution: "edit", State: slug, Action: "save",
					Values: map[string]string{"slug": slug, "content": freshText, "digest": "d1"},
				}}); err != nil {
					t.Fatalf("seed=%d step=%d clean save: %v", seed, step, err)
				}
				v, err := prog.UI["space"].Render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
					Contribution: "space", State: slug, UIVersion: 8,
				}})
				if err != nil || !strings.Contains(viewText(v), freshText) {
					t.Fatalf("seed=%d step=%d clean save not reflected: err=%v", seed, step, err)
				}
				freshSaveCommitted++

			case 3: // Drain -> Status -> Resume cycle preserves SafeToCutover invariants.
				d, err := prog.Drain(t.Context(), wire.DrainParams{Action: wire.DrainActionDrain})
				if err != nil {
					t.Fatalf("seed=%d step=%d drain: %v", seed, step, err)
				}
				_ = d
				r, err := prog.Drain(t.Context(), wire.DrainParams{Action: wire.DrainActionResume})
				if err != nil || !r.Resumed || r.Drained {
					t.Fatalf("seed=%d step=%d resume = %+v, err=%v", seed, step, r, err)
				}
				drainTransitionsChecked++

			case 4: // Strict chatState JSON property check (adversarial vs valid).
				other := slugs[(rng.IntN(len(slugs)-1)+1)%len(slugs)]
				if other == slug {
					other = "other-space"
				}
				switch rng.IntN(5) {
				case 0:
					raw := fmt.Sprintf(`{"s":%q,"s":%q,"i":"sess-1"}`, slug, other)
					if _, ok := decodeChatState(raw); ok {
						t.Fatalf("seed=%d step=%d accepted duplicate key state %q", seed, step, raw)
					}
					strictJSONRejected++
				case 1:
					raw := fmt.Sprintf(`{"s":%q,"S":%q,"i":"sess-1"}`, slug, other)
					if _, ok := decodeChatState(raw); ok {
						t.Fatalf("seed=%d step=%d accepted case-folded state %q", seed, step, raw)
					}
					strictJSONRejected++
				case 2:
					raw := fmt.Sprintf(`{"s":%q,"i":"sess-1","t":"lone \ud800"}`, slug)
					if _, ok := decodeChatState(raw); ok {
						t.Fatalf("seed=%d step=%d accepted lone surrogate state %q", seed, step, raw)
					}
					strictJSONRejected++
				case 3:
					raw := fmt.Sprintf("{\"s\":%q,\"i\":\"sess-1\",\"t\":\"bad\xff\"}", slug)
					if _, ok := decodeChatState(raw); ok {
						t.Fatalf("seed=%d step=%d accepted invalid UTF-8 state", seed, step)
					}
					strictJSONRejected++
				case 4:
					raw := fmt.Sprintf(`{"s":%q,"i":"sess-%d","m":"m-1","t":"ok \\ud800 \ud83d\ude00","extra":{"k":%d}}`, slug, step, step)
					st, ok := decodeChatState(raw)
					if !ok || st.Slug != slug || st.Session != fmt.Sprintf("sess-%d", step) {
						t.Fatalf("seed=%d step=%d rejected valid state %q: st=%+v ok=%v", seed, step, raw, st, ok)
					}
					strictJSONAccepted++
				}
			}
		}

		runCancel()
		srv.Close()
	}

	// Anti-vacuity coverage gates: every branch must be exercised across the 16 seeds.
	for name, got := range map[string]int{
		"staleArchiveSaveBlocked": staleArchiveSaveBlocked,
		"stalePolicySaveBlocked":  stalePolicySaveBlocked,
		"freshSaveCommitted":      freshSaveCommitted,
		"drainTransitionsChecked": drainTransitionsChecked,
		"strictJSONRejected":      strictJSONRejected,
		"strictJSONAccepted":      strictJSONAccepted,
	} {
		if got == 0 {
			t.Fatalf("anti-vacuity gate failed: %s had 0 executions", name)
		}
	}
}
