package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// TestActionAndChatIsolationPropertyModel runs a 16-seed bounded state-machine property test across
// App render/action/chat/edit/save/archive/start endpoints under changing Hub visibility, drift,
// reserved/traversal inputs, cross-space mismatches, upstream 5xx, and transport failures.
// Every anti-vacuity counter increments only after asserting the post-call observed output.
func TestActionAndChatIsolationPropertyModel(t *testing.T) {
	brokenClient := NewClient("http://127.0.0.1:43210", "secret-token-prop")
	brokenClient.http.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return nil, &url.Error{
			Op:  req.Method,
			URL: req.URL.String(),
			Err: errors.New("dial tcp 127.0.0.1:43210: connect: connection refused"),
		}
	})
	brokenApp := &App{client: brokenClient}

	domainSlugs := []string{"alpha", "beta", "finance"}
	badSlugs := []string{"", ".", "..", "health", "main", "all", "new", "bad/slug"}

	var (
		validViewsChecked        int
		saveDriftBlocked         int
		archiveDriftBlocked      int
		archiveInvalidBlocked    int
		startPrefixDriftBlocked  int
		startArchivedBlocked     int
		chatReservedBlocked      int
		chatNotASpaceEvicted     int
		chatNotInSpaceEvicted    int
		chatScopeDeniedEvicted   int
		chatMismatchEvicted      int
		chatNoisyStateStripped   int
		chat5xxSanitized         int
		transportErrorsSanitized int
		editGoneEvicted          int
		validMutationsSucceeded  int
	)

	const (
		numSeeds     = 16
		stepsPerSeed = 45
	)

	for seed := range uint64(numSeeds) {
		rng := rand.New(rand.NewPCG(seed+101, (seed+101)*0x9e3779b97f4a7c15))

		type spaceMode int
		const (
			modeNormal spaceMode = iota
			modeNotASpace
			modeNotInSpace
			modeScopeDenied
			modeMismatch
			modeServer500
		)

		type hubSpace struct {
			archived bool
			rev      int64
			md       string
			mode     spaceMode
		}

		var (
			mu          sync.Mutex
			hubSpaces   = make(map[string]*hubSpace, len(domainSlugs))
			putMDCalls  int
			putArcCalls int
			startCalls  int
		)
		for _, s := range domainSlugs {
			hubSpaces[s] = &hubSpace{rev: 1, md: "md-" + s + "-v1"}
		}

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			mu.Lock()
			defer mu.Unlock()

			rest, isTrack := strings.CutPrefix(r.URL.Path, "/api/v1/assistant/tracks/")
			switch {
			case r.URL.Path == "/api/v1/assistant/tracks" && r.Method == http.MethodGet:
				builtin := spaceTrack("health", "健康")
				builtin["builtin"] = true
				tracks := []map[string]any{spaceTrack("", "空白异常"), builtin}
				for _, s := range domainSlugs {
					hs := hubSpaces[s]
					tr := spaceTrack(s, "空间 "+s)
					tr["archived"] = hs.archived
					tr["revision"] = hs.rev
					tracks = append(tracks, tr)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"tracks": tracks})

			case r.URL.Path == "/api/v1/assistant/tracks/launchers":
				sp := r.URL.Query().Get("space")
				if hs, ok := hubSpaces[sp]; ok && hs.mode == modeScopeDenied {
					w.WriteHeader(http.StatusForbidden)
					_ = json.NewEncoder(w).Encode(map[string]any{"error": "missing scope", "scope": "spaces"})
					return
				}
				_ = json.NewEncoder(w).Encode(TrackLaunchers{
					Default:   TrackLauncherDefault{Launcher: "claude"},
					Launchers: []TrackLauncher{{Name: "claude", DisplayName: "Claude"}},
				})

			case isTrack && strings.HasSuffix(rest, "/space-md"):
				slug := strings.TrimSuffix(rest, "/space-md")
				hs, ok := hubSpaces[slug]
				if !ok {
					w.WriteHeader(http.StatusNotFound)
					_ = json.NewEncoder(w).Encode(map[string]any{"error": "space_md_missing"})
					return
				}
				if hs.mode == modeScopeDenied || hs.mode == modeNotASpace {
					w.WriteHeader(http.StatusForbidden)
					_ = json.NewEncoder(w).Encode(map[string]any{"error": "permission_denied", "scope": "spaces"})
					return
				}
				if hs.mode == modeServer500 {
					w.WriteHeader(http.StatusInternalServerError)
					_ = json.NewEncoder(w).Encode(map[string]any{"error": "open /var/lib/persona/internal/" + slug + "/SPACE.md: denied"})
					return
				}
				if r.Method == http.MethodPut {
					putMDCalls++
					var in map[string]string
					_ = json.NewDecoder(r.Body).Decode(&in)
					hs.md = in["content"]
					_ = json.NewEncoder(w).Encode(SpaceMD{Content: hs.md, Digest: fmt.Sprintf("d-%d", putMDCalls)})
					return
				}
				_ = json.NewEncoder(w).Encode(SpaceMD{Content: hs.md, Digest: "d-cur"})

			case isTrack && strings.HasSuffix(rest, "/conversations"):
				slug := strings.TrimSuffix(rest, "/conversations")
				hs, ok := hubSpaces[slug]
				if !ok || hs.mode == modeNotASpace {
					w.WriteHeader(http.StatusNotFound)
					_ = json.NewEncoder(w).Encode(map[string]any{"error": fmt.Sprintf("track %q is not a space", slug)})
					return
				}
				if hs.mode == modeScopeDenied {
					w.WriteHeader(http.StatusForbidden)
					_ = json.NewEncoder(w).Encode(map[string]any{"error": "permission_denied", "scope": "spaces"})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"machine_id":    "m1",
					"total":         1,
					"conversations": []map[string]any{{"session_id": "s-" + slug, "title": "会话 " + slug, "space": slug, "updated_at": testNow.Format("2006-01-02T15:04:05Z07:00")}},
				})

			case isTrack && strings.HasSuffix(rest, "/messages"):
				slug, _, _ := strings.Cut(rest, "/")
				hs, ok := hubSpaces[slug]
				if !ok || hs.mode == modeNotASpace {
					w.WriteHeader(http.StatusNotFound)
					_ = json.NewEncoder(w).Encode(map[string]any{"error": fmt.Sprintf("track %q is not a space", slug)})
					return
				}
				switch hs.mode {
				case modeNotInSpace:
					w.WriteHeader(http.StatusNotFound)
					_ = json.NewEncoder(w).Encode(map[string]any{"error": "no such open conversation in this space"})
					return
				case modeScopeDenied:
					w.WriteHeader(http.StatusForbidden)
					_ = json.NewEncoder(w).Encode(map[string]any{"error": "permission_denied", "scope": "spaces"})
					return
				case modeServer500:
					w.WriteHeader(http.StatusInternalServerError)
					_ = json.NewEncoder(w).Encode(map[string]any{"error": "open /var/lib/persona/internal/" + slug + "/chat.db: failed"})
					return
				case modeMismatch:
					if r.Method == http.MethodPost {
						_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
						return
					}
					_ = json.NewEncoder(w).Encode(ChatMessages{
						Conversation: Conversation{SessionID: "s-" + slug, MachineID: "m1", Title: "LEAKED HEALTH", Space: "health"},
						Messages:     []ChatMessage{{Seq: 1, Role: "assistant", Text: "LEAKED HEALTH BODY"}},
					})
					return
				}
				if r.Method == http.MethodPost {
					_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
					return
				}
				_ = json.NewEncoder(w).Encode(ChatMessages{
					Conversation: Conversation{SessionID: "s-" + slug, MachineID: "m1", Title: "对话 " + slug, Space: slug},
					Messages:     []ChatMessage{{Seq: 1, Role: "user", Text: "hello " + slug}},
				})

			case isTrack && r.Method == http.MethodPut:
				putArcCalls++
				if hs, ok := hubSpaces[rest]; ok {
					var body map[string]any
					_ = json.NewDecoder(r.Body).Decode(&body)
					if v, ok := body["archived"].(bool); ok {
						hs.archived = v
						hs.rev++
					}
				}
				w.WriteHeader(http.StatusOK)

			case r.URL.Path == "/api/v1/assistant/conversations" && r.Method == http.MethodPost:
				startCalls++
				_ = json.NewEncoder(w).Encode(map[string]any{"session": map[string]any{"session_id": "s-new", "machine_id": "m1"}})

			default:
				http.NotFound(w, r)
			}
		}))

		a := &App{client: NewClient(srv.URL, "prop-token")}

		checkNoLeaks := func(step int, label, s string) {
			t.Helper()
			for _, forbidden := range []string{"http://", "127.0.0.1", "/api/v1/", "/var/lib/persona", "dial tcp", "prop-token", "secret-token-prop"} {
				if strings.Contains(s, forbidden) {
					t.Fatalf("seed=%d step=%d %s leaked %q in %q", seed, step, label, forbidden, s)
				}
			}
		}

		seedSpaceCache := func(slug string) {
			now := clock()
			a.cache.setSpaceMD(slug, "CACHED-SECRET-"+slug, now)
			a.cache.setCount(slug, 3, now)
			a.cache.mu.Lock()
			a.cache.setLaunchersLocked(slug, TrackLaunchers{Default: TrackLauncherDefault{Launcher: "claude"}}, now)
			a.cache.mu.Unlock()
		}

		assertSpaceCacheEvicted := func(step int, label, slug string) {
			t.Helper()
			now := clock()
			if md, ok := a.cache.getSpaceMD(slug, now); ok {
				t.Fatalf("seed=%d step=%d %s left spaceMD %q cached for %q", seed, step, label, md, slug)
			}
			if cnt, ok := a.cache.getCount(slug, now); ok {
				t.Fatalf("seed=%d step=%d %s left count %d cached for %q", seed, step, label, cnt, slug)
			}
			if l, ok := a.cache.getLaunchers(slug, now); ok {
				t.Fatalf("seed=%d step=%d %s left launchers %+v cached for %q", seed, step, label, l, slug)
			}
		}

		for step := range stepsPerSeed {
			slug := domainSlugs[rng.IntN(len(domainSlugs))]
			other := domainSlugs[(rng.IntN(len(domainSlugs)-1)+1)%len(domainSlugs)]
			if other == slug {
				other = domainSlugs[0]
				if other == slug {
					other = domainSlugs[1]
				}
			}

			switch rng.IntN(11) {
			case 0: // Mutate Hub visibility/mode or archive state.
				mu.Lock()
				hs := hubSpaces[slug]
				if rng.IntN(3) == 0 {
					hs.archived = !hs.archived
					hs.rev++
				} else {
					hs.mode = spaceMode(rng.IntN(6))
				}
				mu.Unlock()

			case 1: // Render space view and check view invariants.
				v, err := a.render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
					Contribution: "space", State: slug, UIVersion: 8,
				}})
				if err != nil {
					checkNoLeaks(step, "render_err", err.Error())
					break
				}
				if !v.NoCache {
					t.Fatalf("seed=%d step=%d: space view missing NoCache", seed, step)
				}
				assertUniqueStreamActionIDs(t, fmt.Sprintf("seed=%d/step=%d/space/%s", seed, step, slug), v)
				checkNoLeaks(step, "render_view", viewText(v))
				validViewsChecked++

			case 2: // Render edit view; verify spaceMDGone evicts cache.
				mu.Lock()
				hs := hubSpaces[slug]
				expectGone := !hs.archived && (hs.mode == modeScopeDenied || hs.mode == modeNotASpace)
				mu.Unlock()
				if expectGone {
					seedSpaceCache(slug)
				}
				v, err := a.render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
					Contribution: "edit", State: slug, UIVersion: 8,
				}})
				if expectGone {
					if err == nil {
						t.Fatalf("seed=%d step=%d: expected edit error for denied space %q", seed, step, slug)
					}
					assertSpaceCacheEvicted(step, "edit_gone", slug)
					editGoneEvicted++
				} else if err == nil {
					if err := wire.CheckView(v); err != nil {
						t.Fatalf("seed=%d step=%d: edit CheckView: %v", seed, step, err)
					}
					validViewsChecked++
				} else {
					checkNoLeaks(step, "edit_err", err.Error())
				}

			case 3: // Save with cross-space drift must be refused with zero Hub PUT.
				mu.Lock()
				before := putMDCalls
				mu.Unlock()
				res, err := a.action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
					Contribution: "edit", State: other, Action: "save",
					Values: map[string]string{"slug": slug, "content": "drifted", "digest": "d-cur"},
				}})
				mu.Lock()
				after := putMDCalls
				mu.Unlock()
				if err != nil || res == nil || !strings.Contains(res.Toast, "空间状态已变化") || after != before {
					t.Fatalf("seed=%d step=%d: save drift not blocked: res=%#v err=%v puts=%d->%d", seed, step, res, err, before, after)
				}
				saveDriftBlocked++

			case 4: // Archive with drift or invalid/empty/reserved slug must never issue Hub PUT.
				mu.Lock()
				before := putArcCalls
				mu.Unlock()
				if rng.IntN(2) == 0 {
					res, err := a.action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
						Contribution: "space", State: other, Action: "archive",
						Values: map[string]string{"slug": slug},
					}})
					mu.Lock()
					after := putArcCalls
					mu.Unlock()
					if err != nil || res == nil || !strings.Contains(res.Toast, "空间状态已变化") || after != before {
						t.Fatalf("seed=%d step=%d: archive drift not blocked: res=%#v err=%v", seed, step, res, err)
					}
					archiveDriftBlocked++
				} else {
					bad := badSlugs[rng.IntN(len(badSlugs))]
					res, err := a.action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
						Contribution: "space", State: bad, Action: "archive",
						Values: map[string]string{"slug": bad},
					}})
					mu.Lock()
					after := putArcCalls
					mu.Unlock()
					if err != nil || res == nil || res.Toast == "" || after != before {
						t.Fatalf("seed=%d step=%d: invalid archive(%q) not blocked: res=%#v err=%v", seed, step, bad, res, err)
					}
					archiveInvalidBlocked++
				}

			case 5: // start:<slug> with mismatched Values["slug"] OR archived space must never call Hub Start.
				mu.Lock()
				before := startCalls
				isArchived := hubSpaces[slug].archived
				mu.Unlock()
				if rng.IntN(2) == 0 || !isArchived {
					res, err := a.action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
						Contribution: "space", State: other, Action: startPrefix + slug,
						Values: map[string]string{"slug": other, "prompt": "secret prompt"},
					}})
					mu.Lock()
					after := startCalls
					mu.Unlock()
					if err != nil || res == nil || !strings.Contains(res.Toast, "空间状态已变化") || after != before {
						t.Fatalf("seed=%d step=%d: start prefix drift not blocked: res=%#v err=%v", seed, step, res, err)
					}
					startPrefixDriftBlocked++
				} else {
					res, err := a.action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
						Contribution: "space", State: slug, Action: "start",
						Values: map[string]string{"slug": slug, "prompt": "archived prompt"},
					}})
					mu.Lock()
					after := startCalls
					mu.Unlock()
					if err != nil || res == nil || !strings.Contains(res.Toast, "已归档") || after != before {
						t.Fatalf("seed=%d step=%d: archived start not blocked: res=%#v err=%v", seed, step, res, err)
					}
					startArchivedBlocked++
				}

			case 6: // Chat open with reserved/traversal slug must return notice, never OpenURL or Push.
				bad := badSlugs[rng.IntN(len(badSlugs))]
				platform := wire.PlatformWeb
				if rng.IntN(2) == 0 {
					platform = wire.PlatformIos
				}
				res, err := a.action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
					Action: "chat", State: "all", Platform: platform,
					Values: map[string]string{"slug": bad, "sid": "s-1", "mid": "m1"},
				}})
				if err != nil || res == nil || res.OpenURL != "" || res.Push != nil || res.Toast == "" {
					t.Fatalf("seed=%d step=%d: bad chat slug %q accepted: res=%#v err=%v", seed, step, bad, res, err)
				}
				chatReservedBlocked++

			case 7, 8: // chatRender and chatAction under current Hub mode.
				mu.Lock()
				mode := hubSpaces[slug].mode
				mu.Unlock()

				if mode == modeNotASpace || mode == modeNotInSpace || mode == modeScopeDenied || mode == modeMismatch {
					seedSpaceCache(slug)
				}
				noisyState := fmt.Sprintf(`{"s":%q,"i":%q,"m":"m1","t":"Secret Stale Title","extra_secret":"drop-me"}`, slug, "s-"+slug)
				v, err := a.chatRender(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
					Contribution: chatUI, State: noisyState, Platform: wire.PlatformIos, UIVersion: 8,
				}})
				if err != nil {
					t.Fatalf("seed=%d step=%d: chatRender error: %v", seed, step, err)
				}
				if err := wire.CheckView(v); err != nil {
					t.Fatalf("seed=%d step=%d: chatRender CheckView: %v", seed, step, err)
				}
				if !v.NoCache {
					t.Fatalf("seed=%d step=%d: chatRender missing NoCache", seed, step)
				}
				rendered := viewText(v)
				checkNoLeaks(step, "chat_view", rendered)
				if strings.Contains(v.State, "extra_secret") || strings.Contains(v.State, "drop-me") {
					t.Fatalf("seed=%d step=%d: chatView echoed extra_secret in state: %q", seed, step, v.State)
				}
				chatNoisyStateStripped++

				switch mode {
				case modeNotASpace:
					if v.Title != "对话" || strings.Contains(rendered, "Secret Stale Title") || strings.Contains(rendered, "这版 Hub 还不能") {
						t.Fatalf("seed=%d step=%d: notASpace leaked title or misclassified: %s", seed, step, rendered)
					}
					assertSpaceCacheEvicted(step, "chat_not_a_space", slug)
					sendRes, sErr := a.chatAction(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
						Contribution: chatUI, State: noisyState, Action: chatSendID,
						Values: map[string]string{"text": "hi"}, Platform: wire.PlatformIos,
					}})
					if sErr != nil || sendRes == nil || strings.Contains(sendRes.Toast, "这版 Hub 还不能") {
						t.Fatalf("seed=%d step=%d: chatAction notASpace misclassified: res=%#v err=%v", seed, step, sendRes, sErr)
					}
					chatNotASpaceEvicted++
				case modeNotInSpace:
					if v.Title != "对话" || strings.Contains(rendered, "Secret Stale Title") {
						t.Fatalf("seed=%d step=%d: notInSpace leaked stale title: %s", seed, step, rendered)
					}
					assertSpaceCacheEvicted(step, "chat_not_in_space", slug)
					chatNotInSpaceEvicted++
				case modeScopeDenied:
					if v.Title != "对话" || strings.Contains(rendered, "Secret Stale Title") || strings.Contains(rendered, "这版 Hub 还不能") {
						t.Fatalf("seed=%d step=%d: scopeDenied leaked stale title or misclassified: %s", seed, step, rendered)
					}
					assertSpaceCacheEvicted(step, "chat_scope_denied", slug)
					chatScopeDeniedEvicted++
				case modeMismatch:
					if v.Title != "对话" || strings.Contains(rendered, "Secret Stale Title") || strings.Contains(rendered, "LEAKED HEALTH") {
						t.Fatalf("seed=%d step=%d: mismatch leaked cross-space content: %s", seed, step, rendered)
					}
					assertSpaceCacheEvicted(step, "chat_mismatch", slug)
					chatMismatchEvicted++
				case modeServer500:
					sendRes, sErr := a.chatAction(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
						Contribution: chatUI, State: noisyState, Action: chatSendID,
						Values: map[string]string{"text": "hi"}, Platform: wire.PlatformIos,
					}})
					if sErr != nil || sendRes == nil || sendRes.Toast == "" {
						t.Fatalf("seed=%d step=%d: chatAction 500 = %#v, %v", seed, step, sendRes, sErr)
					}
					checkNoLeaks(step, "chat_500_toast", sendRes.Toast)
					chat5xxSanitized++
				}

			case 9: // Transport error against closed server must sanitize internal URL/port everywhere.
				st := ext.EncodeState(chatState{Slug: slug, Session: "s-1", Machine: "m1"})
				v, err := brokenApp.chatRender(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
					Contribution: chatUI, State: st, Platform: wire.PlatformIos,
				}})
				if err != nil || wire.CheckView(v) != nil {
					t.Fatalf("seed=%d step=%d: brokenApp chatRender = %v", seed, step, err)
				}
				checkNoLeaks(step, "broken_chat_view", viewText(v))
				res, err := brokenApp.chatAction(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
					Contribution: chatUI, State: st, Action: chatSendID,
					Values: map[string]string{"text": "ping"}, Platform: wire.PlatformIos,
				}})
				if err != nil || res == nil || res.Toast == "" {
					t.Fatalf("seed=%d step=%d: brokenApp chatAction = %#v, %v", seed, step, res, err)
				}
				checkNoLeaks(step, "broken_chat_toast", res.Toast)
				if _, tErr := brokenApp.client.Tracks(context.Background()); tErr == nil {
					t.Fatalf("seed=%d step=%d: expected error from closed server", seed, step)
				} else {
					checkNoLeaks(step, "broken_client_err", tErr.Error())
				}
				transportErrorsSanitized++

			case 10: // Perform a valid save or archive/unarchive when space is in normal mode.
				mu.Lock()
				hs := hubSpaces[slug]
				canSave := !hs.archived && hs.mode == modeNormal
				wasArchived := hs.archived
				mu.Unlock()
				if canSave {
					res, err := a.action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
						Contribution: "edit", State: slug, Action: "save",
						Values: map[string]string{"slug": slug, "content": fmt.Sprintf("saved-%d-%d", seed, step), "digest": "d-cur"},
					}})
					if err != nil || res == nil || res.Push == nil || res.Push.State != slug {
						t.Fatalf("seed=%d step=%d: valid save failed: res=%#v err=%v", seed, step, res, err)
					}
					validMutationsSucceeded++
				} else {
					act := "archive"
					if wasArchived {
						act = "unarchive"
					}
					res, err := a.action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
						Contribution: "space", State: slug, Action: act,
						Values: map[string]string{"slug": slug},
					}})
					if err != nil || res == nil || res.View == nil {
						t.Fatalf("seed=%d step=%d: valid %s failed: res=%#v err=%v", seed, step, act, res, err)
					}
					if err := wire.CheckView(res.View); err != nil {
						t.Fatalf("seed=%d step=%d: %s CheckView: %v", seed, step, act, err)
					}
					validMutationsSucceeded++
				}
			}
		}

		srv.Close()
	}

	// Post-call observed-output anti-vacuity coverage gates: every path must be exercised and verified.
	gates := []struct {
		name  string
		count int
	}{
		{"validViewsChecked", validViewsChecked},
		{"saveDriftBlocked", saveDriftBlocked},
		{"archiveDriftBlocked", archiveDriftBlocked},
		{"archiveInvalidBlocked", archiveInvalidBlocked},
		{"startPrefixDriftBlocked", startPrefixDriftBlocked},
		{"startArchivedBlocked", startArchivedBlocked},
		{"chatReservedBlocked", chatReservedBlocked},
		{"chatNotASpaceEvicted", chatNotASpaceEvicted},
		{"chatNotInSpaceEvicted", chatNotInSpaceEvicted},
		{"chatScopeDeniedEvicted", chatScopeDeniedEvicted},
		{"chatMismatchEvicted", chatMismatchEvicted},
		{"chatNoisyStateStripped", chatNoisyStateStripped},
		{"chat5xxSanitized", chat5xxSanitized},
		{"transportErrorsSanitized", transportErrorsSanitized},
		{"editGoneEvicted", editGoneEvicted},
		{"validMutationsSucceeded", validMutationsSucceeded},
	}
	for _, g := range gates {
		if g.count == 0 {
			t.Errorf("anti-vacuity gate %s fired 0 times", g.name)
		}
	}
}
