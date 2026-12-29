package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestChatViewAndActionTreatNotASpaceAndNotInSpaceAsAccessDenial(t *testing.T) {
	t.Run("not_a_space_404_strips_title_evicts_full_space_cache_and_is_not_missing_route", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": `track "finance" is not a space`})
		}))
		defer srv.Close()

		a := &App{client: NewClient(srv.URL, "test-token")}
		now := clock()
		a.cache.setSpaceMD("finance", "TOP SECRET FINANCE MD", now)
		a.cache.setCount("finance", 5, now)
		a.cache.mu.Lock()
		a.cache.setLaunchersLocked("finance", TrackLaunchers{Default: TrackLauncherDefault{Launcher: "claude"}}, now)
		a.cache.mu.Unlock()

		state := ext.EncodeState(chatState{Slug: "finance", Session: "s-1", Machine: "m-1", Title: "Private Tax Return"})
		v, err := a.chatRender(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Contribution: chatUI, State: state, Platform: wire.PlatformIos, UIVersion: 8,
		}})
		if err != nil {
			t.Fatalf("chatRender: %v", err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("CheckView: %v", err)
		}
		rendered := viewText(v)
		if v.Title != "对话" || strings.Contains(rendered, "Private Tax Return") {
			t.Fatalf("notASpace 404 leaked stale title in chatView: title=%q view=%s", v.Title, rendered)
		}
		if strings.Contains(rendered, "这版 Hub 还不能") {
			t.Fatalf("notASpace 404 misclassified as missingRoute old Hub: %s", rendered)
		}
		if _, ok := a.cache.getSpaceMD("finance", clock()); ok {
			t.Fatal("notASpace 404 left cached spaceMD alive")
		}
		if _, ok := a.cache.getCount("finance", clock()); ok {
			t.Fatal("notASpace 404 left cached count alive")
		}
		if _, ok := a.cache.getLaunchers("finance", clock()); ok {
			t.Fatal("notASpace 404 left cached launchers alive")
		}

		// chatAction send must also not misclassify notASpace 404 as missingRoute old Hub.
		res, err := a.chatAction(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Contribution: chatUI, State: state, Action: chatSendID,
			Values: map[string]string{"text": "hi"}, Platform: wire.PlatformIos,
		}})
		if err != nil || res == nil || res.Toast == "" {
			t.Fatalf("chatAction send on notASpace = %#v, %v", res, err)
		}
		if strings.Contains(res.Toast, "这版 Hub 还不能") {
			t.Fatalf("chatAction misclassified notASpace 404 as old Hub: %q", res.Toast)
		}
	})

	t.Run("not_in_space_and_cross_space_mismatch_evict_full_space_cache", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			h    http.HandlerFunc
		}{
			{
				name: "not_in_space_404",
				h: func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusNotFound)
					_ = json.NewEncoder(w).Encode(map[string]any{"error": "no such open conversation in this space"})
				},
			},
			{
				name: "cross_space_mismatch",
				h: func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(ChatMessages{
						Conversation: Conversation{SessionID: "s-1", MachineID: "m-1", Title: "Health Secret", Space: "health"},
						Messages:     []ChatMessage{{Seq: 1, Role: "assistant", Text: "LEAK"}},
					})
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				srv := httptest.NewServer(tc.h)
				defer srv.Close()

				a := &App{client: NewClient(srv.URL, "test-token")}
				now := clock()
				a.cache.setSpaceMD("finance", "HIDDEN SPACE MD", now)
				a.cache.setCount("finance", 2, now)
				a.cache.mu.Lock()
				a.cache.setLaunchersLocked("finance", TrackLaunchers{Default: TrackLauncherDefault{Launcher: "claude"}}, now)
				a.cache.mu.Unlock()

				state := ext.EncodeState(chatState{Slug: "finance", Session: "s-1", Machine: "m-1", Title: "Old Title"})
				v, err := a.chatRender(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
					Contribution: chatUI, State: state, Platform: wire.PlatformIos,
				}})
				if err != nil {
					t.Fatalf("chatRender: %v", err)
				}
				if err := wire.CheckView(v); err != nil {
					t.Fatalf("CheckView: %v", err)
				}
				if strings.Contains(viewText(v), "Old Title") || strings.Contains(viewText(v), "LEAK") {
					t.Fatalf("chatView leaked title/content: %s", viewText(v))
				}
				if _, ok := a.cache.getSpaceMD("finance", clock()); ok {
					t.Fatalf("%s left cached spaceMD alive", tc.name)
				}
				if _, ok := a.cache.getLaunchers("finance", clock()); ok {
					t.Fatalf("%s left cached launchers alive", tc.name)
				}
				if _, ok := a.cache.getCount("finance", clock()); ok {
					t.Fatalf("%s left cached count alive", tc.name)
				}
			})
		}
	})

	t.Run("chat_state_canonicalized_and_reserved_slugs_rejected", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(ChatMessages{
				Conversation: Conversation{SessionID: "s-1", MachineID: "m-1", Title: "Book Club", Space: "reading"},
				Messages:     []ChatMessage{{Seq: 1, Role: "user", Text: "hello"}},
			})
		}))
		defer srv.Close()

		a := &App{client: NewClient(srv.URL, "test-token")}
		// Untrusted extra JSON keys in r.State must not be echoed back into v.State.
		noisyState := `{"s":"reading","i":"s-1","m":"m-1","extra_secret":"must-not-echo"}`
		v, err := a.chatRender(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Contribution: chatUI, State: noisyState, Platform: wire.PlatformIos,
		}})
		if err != nil {
			t.Fatalf("chatRender: %v", err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("CheckView: %v", err)
		}
		if strings.Contains(v.State, "extra_secret") || strings.Contains(v.State, "must-not-echo") {
			t.Fatalf("chatView echoed untrusted extra state fields: %q", v.State)
		}

		// Reserved non-space slugs must be refused in chatState and handleChat.
		for _, reserved := range []string{"health", "main", "all", "new"} {
			if _, ok := decodeChatState(ext.EncodeState(chatState{Slug: reserved, Session: "s-1", Machine: "m-1"})); ok {
				t.Errorf("decodeChatState accepted reserved non-space slug %q", reserved)
			}
			res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Action: "chat", State: "all", Values: map[string]string{"slug": reserved, "sid": "s-1", "mid": "m-1"},
			}})
			if err != nil || res == nil || res.OpenURL != "" || res.Toast == "" {
				t.Errorf("handleChat accepted reserved non-space slug %q: res=%#v err=%v", reserved, res, err)
			}
		}
	})
}

func TestTransportAndUpstreamErrorsDoNotLeakInternalHubURLOrPaths(t *testing.T) {
	t.Run("connection_refused_sanitizes_internal_url_and_port", func(t *testing.T) {
		closedSrv := httptest.NewServer(http.NotFoundHandler())
		closedURL := closedSrv.URL
		closedSrv.Close()

		c := NewClient(closedURL, "secret-hub-token")
		_, err := c.Tracks(t.Context())
		if err == nil {
			t.Fatal("expected error against closed server")
		}
		msg := err.Error()
		for _, leaked := range []string{"http://", "127.0.0.1", "/api/v1/", "secret-hub-token"} {
			if strings.Contains(msg, leaked) {
				t.Fatalf("Client.call error leaked %q: %q", leaked, msg)
			}
		}

		a := &App{client: c}
		state := ext.EncodeState(chatState{Slug: "finance", Session: "s-secret", Machine: "m-1"})
		v, err := a.chatRender(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Contribution: chatUI, State: state, Platform: wire.PlatformIos,
		}})
		if err != nil {
			t.Fatalf("chatRender: %v", err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("CheckView: %v", err)
		}
		rendered := viewText(v)
		for _, leaked := range []string{"http://", "127.0.0.1", "/api/v1/", "dial tcp", "secret-hub-token"} {
			if strings.Contains(rendered, leaked) {
				t.Fatalf("chatView leaked internal error fragment %q: %s", leaked, rendered)
			}
		}

		res, err := a.chatAction(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Contribution: chatUI, State: state, Action: chatSendID,
			Values: map[string]string{"text": "hi"}, Platform: wire.PlatformIos,
		}})
		if err != nil || res == nil || res.Toast == "" {
			t.Fatalf("chatAction: res=%#v err=%v", res, err)
		}
		for _, leaked := range []string{"http://", "127.0.0.1", "/api/v1/", "dial tcp", "secret-hub-token"} {
			if strings.Contains(res.Toast, leaked) {
				t.Fatalf("chatAction toast leaked internal error fragment %q: %q", leaked, res.Toast)
			}
		}
	})

	t.Run("deadline_exceeded_preserves_errors_is_without_leaking_url", func(t *testing.T) {
		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-release:
			case <-r.Context().Done():
			}
		}))
		t.Cleanup(func() {
			close(release)
			srv.Close()
		})

		c := NewClient(srv.URL, "secret-hub-token")
		ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
		defer cancel()

		_, err := c.SpaceMD(ctx, "finance")
		if err == nil {
			t.Fatal("expected deadline error")
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("sanitized deadline error lost errors.Is(context.DeadlineExceeded): %v", err)
		}
		if strings.Contains(err.Error(), "http://") || strings.Contains(err.Error(), "/api/v1/") {
			t.Fatalf("deadline error leaked internal URL/path: %q", err.Error())
		}
	})

	t.Run("upstream_500_internal_path_not_shown_and_4xx_error_message_bounded", func(t *testing.T) {
		hugeErr := "open /var/lib/persona/private/finance/SPACE.md: " + strings.Repeat("x", 4000)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == "/api/v1/assistant/tracks/reading/space-md" {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": strings.Repeat("b", 4000)})
				return
			}
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": hugeErr})
		}))
		defer srv.Close()

		c := NewClient(srv.URL, "test-token")
		_, err := c.Tracks(t.Context())
		if err == nil {
			t.Fatal("expected 500 error")
		}
		var he *HTTPError
		if !errors.As(err, &he) {
			t.Fatalf("expected *HTTPError, got %T", err)
		}
		if strings.Contains(err.Error(), "/var/lib/persona") || strings.Contains(he.Message, "/var/lib/persona") {
			t.Fatalf("500 HTTPError leaked upstream internal path: err=%q msg=%q", err.Error(), he.Message)
		}

		// 4xx error messages must still be strictly bounded.
		_, err400 := c.SpaceMD(t.Context(), "reading")
		var he400 *HTTPError
		if !errors.As(err400, &he400) {
			t.Fatalf("expected *HTTPError for 400, got %v", err400)
		}
		if len(he400.Message) > maxHTTPErrorMessageRunes {
			t.Fatalf("4xx HTTPError.Message unbounded: len=%d > %d", len(he400.Message), maxHTTPErrorMessageRunes)
		}

		a := &App{client: c}
		state := ext.EncodeState(chatState{Slug: "finance", Session: "s-1", Machine: "m-1"})
		v, err := a.chatRender(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Contribution: chatUI, State: state, Platform: wire.PlatformIos,
		}})
		if err != nil {
			t.Fatalf("chatRender: %v", err)
		}
		if strings.Contains(viewText(v), "/var/lib/persona") {
			t.Fatalf("chatView leaked upstream 500 internal path: %s", viewText(v))
		}
	})
}

func TestStartActionPrefixDriftAndArchiveInputValidation(t *testing.T) {
	var (
		mu         sync.Mutex
		startCalls []string
		putPaths   []string
	)
	padded := spaceTrack(" reading ", "阅读")
	blankSlug := spaceTrack("", "空白")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v1/assistant/tracks" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{"tracks": []map[string]any{
				blankSlug,
				padded,
				spaceTrack("travel", "旅行"),
			}})
		case r.URL.Path == "/api/v1/assistant/conversations" && r.Method == http.MethodPost:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			startCalls = append(startCalls, body["space"].(string))
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"session": map[string]any{"session_id": "s-new", "machine_id": "m1"}})
		case strings.HasPrefix(r.URL.Path, "/api/v1/assistant/tracks/") && r.Method == http.MethodPut:
			mu.Lock()
			putPaths = append(putPaths, r.URL.RequestURI())
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		case strings.HasSuffix(r.URL.Path, "/conversations"):
			_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m1", "total": 0, "conversations": []map[string]any{}})
		case strings.HasSuffix(r.URL.Path, "/space-md"):
			_ = json.NewEncoder(w).Encode(SpaceMD{Content: "正文"})
		case r.URL.Path == "/api/v1/assistant/tracks/launchers":
			_ = json.NewEncoder(w).Encode(TrackLaunchers{})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	a := &App{client: NewClient(srv.URL, "test-token")}

	// 1. start:reading with Values["slug"]="travel" and State="travel" must be refused as drift!
	driftRes, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Contribution: "space",
		State:        "travel",
		Action:       "start:reading",
		Values:       map[string]string{"slug": "travel", "prompt": "不要发错空间"},
	}})
	if err != nil || driftRes == nil || !strings.Contains(driftRes.Toast, "空间状态已变化") {
		t.Fatalf("start:reading vs Values[slug]=travel should be refused as drift: res=%#v err=%v", driftRes, err)
	}

	// 2. archive with empty slug must not match blank-slug track or call PUT /api/v1/assistant/tracks/.
	emptyArc, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Contribution: "home",
		State:        "all",
		Action:       "archive",
		Values:       map[string]string{},
	}})
	if err != nil || emptyArc == nil || emptyArc.Toast == "" {
		t.Fatalf("empty archive should return refusal toast: res=%#v err=%v", emptyArc, err)
	}

	// 3. archive with traversal/reserved slug must be refused without PUT.
	for _, bad := range []string{".", "..", "health", "main", "all", "new", "a/b"} {
		res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Contribution: "space",
			State:        bad,
			Action:       "archive",
			Values:       map[string]string{"slug": bad},
		}})
		if err != nil || res == nil || res.Toast == "" {
			t.Fatalf("archive(%q) should return refusal toast: res=%#v err=%v", bad, res, err)
		}
	}

	mu.Lock()
	if len(startCalls) != 0 {
		mu.Unlock()
		t.Fatalf("drifted start:reading unexpectedly called Hub Start: %v", startCalls)
	}
	if len(putPaths) != 0 {
		mu.Unlock()
		t.Fatalf("invalid archive unexpectedly called Hub PUT: %v", putPaths)
	}
	mu.Unlock()

	// 4. archive on padded track slug " reading " must call trimmed /api/v1/assistant/tracks/reading.
	okArc, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Contribution: "space",
		State:        "reading",
		Action:       "archive",
		Values:       map[string]string{"slug": "reading"},
	}})
	if err != nil || okArc == nil || okArc.View == nil {
		t.Fatalf("valid archive failed: res=%#v err=%v", okArc, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(putPaths) != 1 || putPaths[0] != "/api/v1/assistant/tracks/reading" {
		t.Fatalf("archive PUT paths = %v, want [/api/v1/assistant/tracks/reading]", putPaths)
	}
}
