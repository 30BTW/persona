package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"unicode"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// TestPropertyAppLifecycleAndGenerationFencingFSM exercises the Mattermost connector's
// initialization, reconfiguration, credential clearing, generation-fenced health tracking,
// cancellation handling, and concurrent read state machine under bounded deterministic seeds,
// asserting safety invariants and anti-vacuity coverage gates.
func TestPropertyAppLifecycleAndGenerationFencingFSM(t *testing.T) {
	seeds := []uint64{101, 202, 303, 404}

	var (
		invariantsChecked int
		validInits        int
		clearInits        int
		rejectedInits     int
		staleFencedDrops  int
		canceledCalls     int
		validationErrors  int
		authErrors        int
		rateLimitErrors   int
		serverErrors      int
		recoveriesToOK    int
		uiRenders         int
	)

	for _, seed := range seeds {
		rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))

		const (
			tokA = "synthetic-prop-alpha"
			tokB = "synthetic-prop-beta"
		)

		var statusCodeA atomic.Int32
		var statusCodeB atomic.Int32
		statusCodeA.Store(http.StatusOK)
		statusCodeB.Store(http.StatusOK)

		var gateMu sync.Mutex
		var gateEntered chan struct{}
		var gateRelease chan struct{}

		newBackend := func(wantTok, teamID, chID string, code *atomic.Int32, withGate bool) *httptest.Server {
			return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if withGate {
					gateMu.Lock()
					ent, rel := gateEntered, gateRelease
					gateEntered, gateRelease = nil, nil
					gateMu.Unlock()
					if ent != nil {
						close(ent)
						select {
						case <-rel:
						case <-r.Context().Done():
							return
						}
					}
				}
				if r.Header.Get("Authorization") != "Bearer "+wantTok {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				if sc := int(code.Load()); sc != http.StatusOK {
					w.WriteHeader(sc)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/v4/users/me/teams":
					_ = json.NewEncoder(w).Encode([]team{{ID: teamID, DisplayName: "Team"}})
				case "/api/v4/users/me/teams/" + teamID + "/channels":
					_ = json.NewEncoder(w).Encode([]channel{{ID: chID, TeamID: teamID, Type: "O", DisplayName: "General"}})
				case "/api/v4/users/me/channels/" + chID + "/unread":
					_ = json.NewEncoder(w).Encode(unread{TeamID: teamID, ChannelID: chID, MessageCount: 1, MentionCount: 0})
				case "/api/v4/channels/" + chID + "/posts":
					_ = json.NewEncoder(w).Encode(postList{
						Order: []string{"post-1"},
						Posts: map[string]post{"post-1": {ID: "post-1", CreateAt: 1760000000000, UserID: "user-1", ChannelID: chID, Message: "hello"}},
					})
				case "/api/v4/users/user-1":
					_ = json.NewEncoder(w).Encode(user{ID: "user-1", Username: "alice"})
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
		}

		srvA := newBackend(tokA, "team-a", "ch-a", &statusCodeA, true)
		srvB := newBackend(tokB, "team-b", "ch-b", &statusCodeB, false)
		t.Cleanup(srvA.Close)
		t.Cleanup(srvB.Close)

		a := newApp()

		// Model state mirrors the expected connector FSM at quiescent checkpoints.
		type modelState struct {
			gen        uint64
			configured bool
			activeSrv  string // "", "A", "B"
			state      string // "not_configured", "ok", "not_signed_in", "rate_limited", "error"
			hasLastOK  bool
		}
		m := modelState{state: "not_configured"}

		checkInvariants := func(step int) {
			invariantsChecked++
			a.mu.RLock()
			gotGen := a.gen
			gotClient := a.client
			a.mu.RUnlock()

			if gotGen != m.gen {
				t.Fatalf("seed=%d step=%d gen=%d want %d", seed, step, gotGen, m.gen)
			}
			st := a.status()
			gotState, _ := st["state"].(string)
			if gotState != m.state {
				t.Fatalf("seed=%d step=%d status.state=%q want %q (status=%+v)", seed, step, gotState, m.state, st)
			}
			_, hasSync := st["last_sync"]
			if hasSync != m.hasLastOK {
				t.Fatalf("seed=%d step=%d has last_sync=%v want %v (status=%+v)", seed, step, hasSync, m.hasLastOK, st)
			}
			if !m.configured {
				if gotClient != nil && gotClient.configured() {
					t.Fatalf("seed=%d step=%d unconfigured model has configured client", seed, step)
				}
				if _, hasErr := st["error"]; hasErr {
					t.Fatalf("seed=%d step=%d unconfigured status has stale error: %+v", seed, step, st)
				}
			}
			if errMsg, ok := st["error"].(string); ok {
				if strings.Contains(errMsg, tokA) || strings.Contains(errMsg, tokB) {
					t.Fatalf("seed=%d step=%d status error leaked token: %q", seed, step, errMsg)
				}
			}
		}

		initTo := func(which string) {
			var u, tok string
			if which == "A" {
				u, tok = " "+srvA.URL+" ", "\t"+tokA+"\n"
			} else {
				u, tok = srvB.URL, tokB
			}
			if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
				Config:  json.RawMessage(fmt.Sprintf(`{"instance_url":%q}`, u)),
				Secrets: map[string]string{"api_token": tok},
			}}, nil); err != nil {
				t.Fatalf("init(%s): %v", which, err)
			}
			validInits++
			m.gen++
			m.configured = true
			m.activeSrv = which
			m.state = "ok"
			m.hasLastOK = false
		}

		for step := range 48 {
			op := rng.IntN(10)
			switch op {
			case 0: // init to A or B
				if rng.IntN(2) == 0 {
					initTo("A")
				} else {
					initTo("B")
				}
			case 1: // clear credentials
				if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
					Config:  json.RawMessage(`{"instance_url":"  \t "}`),
					Secrets: map[string]string{"api_token": " \r\n "},
				}}, nil); err != nil {
					t.Fatalf("clear init: %v", err)
				}
				clearInits++
				m.gen++
				m.configured = false
				m.activeSrv = ""
				m.state = "not_configured"
				m.hasLastOK = false
			case 2: // rejected invalid init (bad token or bad URL) must leave state unchanged
				var badIn *ext.Init
				if rng.IntN(2) == 0 {
					badIn = &ext.Init{InitializeParams: wire.InitializeParams{
						Config:  json.RawMessage(fmt.Sprintf(`{"instance_url":%q}`, srvA.URL)),
						Secrets: map[string]string{"api_token": "bad\x00token"},
					}}
				} else {
					badIn = &ext.Init{InitializeParams: wire.InitializeParams{
						Config:  json.RawMessage(`{"instance_url":"https://mm.example.com?"}`),
						Secrets: map[string]string{"api_token": tokA},
					}}
				}
				if _, err := a.init(t.Context(), badIn, nil); err == nil {
					t.Fatalf("seed=%d step=%d invalid init succeeded", seed, step)
				}
				rejectedInits++
			case 3, 4: // healthy or upstream error read
				var code *atomic.Int32
				switch m.activeSrv {
				case "A":
					code = &statusCodeA
				case "B":
					code = &statusCodeB
				}
				if code != nil {
					choices := []int{http.StatusOK, http.StatusUnauthorized, http.StatusTooManyRequests, http.StatusInternalServerError}
					nextCode := choices[rng.IntN(len(choices))]
					code.Store(int32(nextCode))
					_, err := a.callTool(t.Context(), "mattermost_unread", json.RawMessage(`{}`))
					switch nextCode {
					case http.StatusOK:
						if err != nil {
							t.Fatalf("seed=%d step=%d expected ok unread, got %v", seed, step, err)
						}
						if m.state != "ok" {
							recoveriesToOK++
						}
						m.state = "ok"
						m.hasLastOK = true
					case http.StatusUnauthorized:
						if !errors.Is(err, errToken) {
							t.Fatalf("seed=%d step=%d expected errToken, got %v", seed, step, err)
						}
						authErrors++
						m.state = "not_signed_in"
					case http.StatusTooManyRequests:
						if !errors.Is(err, errRateLimited) {
							t.Fatalf("seed=%d step=%d expected errRateLimited, got %v", seed, step, err)
						}
						rateLimitErrors++
						m.state = "rate_limited"
					case http.StatusInternalServerError:
						if err == nil {
							t.Fatalf("seed=%d step=%d expected 500 error", seed, step)
						}
						serverErrors++
						m.state = "error"
					}
					code.Store(http.StatusOK)
				} else {
					if _, err := a.callTool(t.Context(), "mattermost_unread", json.RawMessage(`{}`)); !errors.Is(err, errNotConfigured) {
						t.Fatalf("seed=%d step=%d unconfigured call err=%v want errNotConfigured", seed, step, err)
					}
				}
			case 5: // local validation error must never alter health state
				if _, err := a.callTool(t.Context(), "mattermost_posts", json.RawMessage(`{"channel_id":"../escape"}`)); err == nil {
					t.Fatalf("seed=%d step=%d bad channel_id succeeded", seed, step)
				}
				validationErrors++
			case 6: // pre-canceled context must never alter health state
				ctx, cancel := context.WithCancel(t.Context())
				cancel()
				_, err := a.callTool(ctx, "mattermost_unread", json.RawMessage(`{}`))
				if m.configured && !errors.Is(err, context.Canceled) {
					t.Fatalf("seed=%d step=%d canceled configured call err=%v want context.Canceled", seed, step, err)
				}
				canceledCalls++
			case 7, 8: // cross-generation fenced in-flight request on A while re-init switches to B
				initTo("A")
				statusCodeA.Store(http.StatusUnauthorized)
				ent := make(chan struct{})
				rel := make(chan struct{})
				gateMu.Lock()
				gateEntered, gateRelease = ent, rel
				gateMu.Unlock()

				var wg sync.WaitGroup
				wg.Add(1)
				go func() {
					defer wg.Done()
					_, _ = a.callTool(t.Context(), "mattermost_unread", json.RawMessage(`{}`))
				}()
				<-ent
				initTo("B")
				close(rel)
				wg.Wait()
				statusCodeA.Store(http.StatusOK)
				staleFencedDrops++
			case 9: // UI render must succeed and pass wire.CheckView (when backend healthy or unconfigured)
				statusCodeA.Store(http.StatusOK)
				statusCodeB.Store(http.StatusOK)
				v, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}})
				if err != nil {
					t.Fatalf("seed=%d step=%d render failed: %v", seed, step, err)
				}
				if err := wire.CheckView(v); err != nil {
					t.Fatalf("seed=%d step=%d CheckView failed: %v", seed, step, err)
				}
				if m.configured {
					if m.state != "ok" {
						recoveriesToOK++
					}
					m.state = "ok"
					m.hasLastOK = true
				}
				uiRenders++
			}
			checkInvariants(step)
		}
	}

	// Anti-vacuity assertions ensuring every FSM branch and edge case was genuinely exercised.
	if invariantsChecked < 150 || validInits < 10 || clearInits < 4 || rejectedInits < 4 ||
		staleFencedDrops < 8 || canceledCalls < 4 || validationErrors < 4 ||
		authErrors < 2 || rateLimitErrors < 2 || serverErrors < 2 ||
		recoveriesToOK < 2 || uiRenders < 4 {
		t.Fatalf("anti-vacuity failure: invariants=%d validInits=%d clear=%d rejected=%d staleFenced=%d canceled=%d valErr=%d auth=%d rate=%d srv500=%d recover=%d ui=%d",
			invariantsChecked, validInits, clearInits, rejectedInits, staleFencedDrops,
			canceledCalls, validationErrors, authErrors, rateLimitErrors, serverErrors, recoveriesToOK, uiRenders)
	}
}

// TestPropertyPageStatePaginationAndViewBounds exercises randomized adversarial Mattermost data
// across inbox, channels, posts, pagination, filtered pages, cursor cycles, and all locales,
// asserting wire.CheckView, state round-tripping, sanitization, and pagination bounds.
func TestPropertyPageStatePaginationAndViewBounds(t *testing.T) {
	seeds := []uint64{7, 42, 99, 1337}
	localesList := []string{"en", "ja", "zh-Hans", "de-DE", ""}
	uiVersions := []int{1, 3, 6}

	var (
		viewsChecked          int
		inboxViews            int
		channelViews          int
		postViews             int
		moreSteps             int
		backSteps             int
		filteredPagesWithMore int
		cyclesStopped         int
		capsHit               int
		sanitizedInputs       int
	)

	adversarialStrings := []string{
		"Normal text",
		"Line1\nLine2\r\nLine3\u2028Line4\u2029Line5",
		"\u202e\x00\x1b[31m",
		"hello \x1b[31mred\x1b[0m \x1b]8;;https://evil.example\x07click\x1b]8;;\x07",
		strings.Repeat("x", 2600),
		"   \u200f\u2066\u0007   ",
		"",
	}

	assertViewSafe := func(t *testing.T, v *wire.View, ctxLabel string) {
		t.Helper()
		viewsChecked++
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("%s: wire.CheckView failed: %v", ctxLabel, err)
		}
		if len(v.State) > wire.StateMost {
			t.Fatalf("%s: state len %d exceeds %d", ctxLabel, len(v.State), wire.StateMost)
		}
		if v.State != "" {
			if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: v.State}}); err != nil {
				t.Fatalf("%s: returned state %q failed readState: %v", ctxLabel, v.State, err)
			}
		}
		if len(v.Sections) > 0 && len(v.Sections[0].Items) > maxViewItems {
			t.Fatalf("%s: section 0 items %d > %d", ctxLabel, len(v.Sections[0].Items), maxViewItems)
		}
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("%s: marshal view: %v", ctxLabel, err)
		}
		for _, r := range string(raw) {
			if isBiDiControl(r) || r == '\x1b' || (unicode.IsControl(r) && r != '\n' && r != '\t') {
				t.Fatalf("%s: view JSON leaked unsafe rune U+%04X", ctxLabel, r)
			}
		}
	}

	for _, seed := range seeds {
		rng := rand.New(rand.NewPCG(seed, seed^0xa5a5a5a5a5a5a5a5))

		// Build deterministic adversarial channel + post fixtures for this seed.
		var chList []channel
		nChannels := 260 + rng.IntN(40)
		for i := range nChannels {
			kind := []string{"O", "P", "D", "G", "X\n\u202e" + strings.Repeat("Z", 50)}[rng.IntN(5)]
			disp := adversarialStrings[rng.IntN(len(adversarialStrings))]
			if disp != "Normal text" && disp != "" {
				sanitizedInputs++
			}
			ch := channel{
				ID:          fmt.Sprintf("ch-%d", i),
				TeamID:      "team-1",
				Type:        kind,
				DisplayName: disp,
				Name:        fmt.Sprintf("chan-%d", i),
			}
			if kind == "D" && rng.IntN(2) == 0 {
				ch.DisplayName = ""
				ch.Name = fmt.Sprintf("peer%d__me000001", i)
			}
			chList = append(chList, ch)
		}
		// Add invalid ID and duplicate channel to verify filtering/dedup.
		chList = append(chList, channel{ID: "../bad-id", TeamID: "team-1", Type: "O", DisplayName: "bad"})
		chList = append(chList, chList[0])

		// Post batch modes per channel:
		// ch-0: filtered all-deleted page 0 followed by live page 1
		// ch-1: cursor cycle on page 1
		// ch-2: many multiline posts to hit maxViewItems cap
		// other: mixed adversarial posts with 404/valid authors
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.URL.Path == "/api/v4/users/me":
				_ = json.NewEncoder(w).Encode(user{ID: "me000001", Username: "reader"})
			case r.URL.Path == "/api/v4/users/me/teams":
				_ = json.NewEncoder(w).Encode([]team{{ID: "team-1", DisplayName: "Team"}})
			case r.URL.Path == "/api/v4/users/me/teams/team-1/channels":
				_ = json.NewEncoder(w).Encode(chList)
			case strings.HasPrefix(r.URL.Path, "/api/v4/users/me/channels/") && strings.HasSuffix(r.URL.Path, "/unread"):
				id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v4/users/me/channels/"), "/unread")
				_ = json.NewEncoder(w).Encode(unread{TeamID: "team-1", ChannelID: id, MessageCount: 2, MentionCount: 1})
			case r.URL.Path == "/api/v4/channels/ch-0/posts":
				if r.URL.Query().Get("before") == "" {
					_ = json.NewEncoder(w).Encode(postList{
						Order:      []string{"p-del-1", "p-del-2"},
						Posts:      map[string]post{"p-del-1": {ID: "p-del-1", DeleteAt: 1}, "p-del-2": {ID: "p-del-2", DeleteAt: 1}},
						PrevPostID: "p-live-3",
					})
					return
				}
				_ = json.NewEncoder(w).Encode(postList{
					Order: []string{"p-live-3"},
					Posts: map[string]post{"p-live-3": {ID: "p-live-3", UserID: "u-adv", Message: "live after deleted \u202e"}},
				})
			case r.URL.Path == "/api/v4/channels/ch-1/posts":
				_ = json.NewEncoder(w).Encode(postList{
					Order:      []string{"p-cyc-1"},
					Posts:      map[string]post{"p-cyc-1": {ID: "p-cyc-1", UserID: "u-adv", Message: "cycle \x1b[31mmsg\x1b[0m"}},
					PrevPostID: "p-cyc-prev",
				})
			case r.URL.Path == "/api/v4/channels/ch-2/posts":
				out := postList{Posts: map[string]post{}, PrevPostID: "p-more"}
				before := r.URL.Query().Get("before")
				prefix := "b0-"
				if before != "" {
					prefix = before + "-"
				}
				for i := range 30 {
					id := fmt.Sprintf("%s%d", prefix, i)
					out.Order = append(out.Order, id)
					out.Posts[id] = post{ID: id, UserID: "u-adv", Message: "l1\nl2\nl3\nl4\nl5\nl6\nl7\nl8\nl9\nl10"}
				}
				_ = json.NewEncoder(w).Encode(out)
			case strings.HasPrefix(r.URL.Path, "/api/v4/channels/") && strings.HasSuffix(r.URL.Path, "/posts"):
				out := postList{Posts: map[string]post{}}
				for i := range 5 {
					id := fmt.Sprintf("p-%d", i)
					out.Order = append(out.Order, id)
					uid := "u-adv"
					if i%2 == 1 {
						uid = "u-missing"
					}
					out.Posts[id] = post{ID: id, UserID: uid, Message: adversarialStrings[i%len(adversarialStrings)]}
				}
				_ = json.NewEncoder(w).Encode(out)
			case r.URL.Path == "/api/v4/users/u-adv":
				_ = json.NewEncoder(w).Encode(user{ID: "u-adv", Username: "adv", Nickname: strings.Repeat("N", 500) + "\n\u202e\x1b[31m"})
			case strings.HasPrefix(r.URL.Path, "/api/v4/users/peer"):
				_ = json.NewEncoder(w).Encode(user{ID: "peer", Username: "peeruser", Nickname: "Peer\n\u202e"})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(srv.Close)

		a := &app{client: newClient(srv.URL, testToken)}

		locale := localesList[rng.IntN(len(localesList))]
		uiVer := uiVersions[rng.IntN(len(uiVersions))]
		makeReq := func(state, action string, vals map[string]string) *ext.UIRequest {
			return &ext.UIRequest{UIParams: wire.UIParams{
				Locale:    locale,
				UIVersion: uiVer,
				State:     state,
				Action:    action,
				Values:    vals,
			}}
		}

		// 1. Inbox view (hits maxViewItems cap).
		vInbox, err := a.render(t.Context(), makeReq("", "", nil))
		if err != nil {
			t.Fatalf("seed=%d inbox: %v", seed, err)
		}
		assertViewSafe(t, vInbox, fmt.Sprintf("seed=%d inbox", seed))
		inboxViews++
		if len(vInbox.Sections[0].Items) == maxViewItems {
			capsHit++
		}

		// 2. Team -> channels view (hits maxViewItems cap).
		resCh, err := a.action(t.Context(), makeReq(vInbox.State, "team", map[string]string{"team_id": "team-1"}))
		if err != nil {
			t.Fatalf("seed=%d channels: %v", seed, err)
		}
		assertViewSafe(t, resCh.View, fmt.Sprintf("seed=%d channels", seed))
		channelViews++
		if len(resCh.View.Sections[0].Items) == maxViewItems {
			capsHit++
		}

		// 3. Filtered all-deleted channel ch-0 -> must offer More -> Load more yields live post.
		resFilt, err := a.action(t.Context(), makeReq(resCh.View.State, "channel", map[string]string{"channel_id": "ch-0"}))
		if err != nil {
			t.Fatalf("seed=%d ch-0: %v", seed, err)
		}
		assertViewSafe(t, resFilt.View, fmt.Sprintf("seed=%d ch-0 p0", seed))
		postViews++
		if resFilt.View.Sections[0].More == nil {
			t.Fatalf("seed=%d ch-0 filtered page dropped More", seed)
		}
		filteredPagesWithMore++
		resFilt2, err := a.action(t.Context(), makeReq(resFilt.View.State, "more", resFilt.View.Sections[0].More.Action.Values))
		if err != nil {
			t.Fatalf("seed=%d ch-0 more: %v", seed, err)
		}
		assertViewSafe(t, resFilt2.View, fmt.Sprintf("seed=%d ch-0 p1", seed))
		moreSteps++

		// 4. Cursor cycle channel ch-1 -> second page must stop offering More.
		resCyc, err := a.action(t.Context(), makeReq(resCh.View.State, "channel", map[string]string{"channel_id": "ch-1"}))
		if err != nil {
			t.Fatalf("seed=%d ch-1: %v", seed, err)
		}
		assertViewSafe(t, resCyc.View, fmt.Sprintf("seed=%d ch-1 p0", seed))
		postViews++
		if resCyc.View.Sections[0].More == nil {
			t.Fatalf("seed=%d ch-1 expected More on page 0", seed)
		}
		resCyc2, err := a.action(t.Context(), makeReq(resCyc.View.State, "more", resCyc.View.Sections[0].More.Action.Values))
		if err != nil {
			t.Fatalf("seed=%d ch-1 more: %v", seed, err)
		}
		assertViewSafe(t, resCyc2.View, fmt.Sprintf("seed=%d ch-1 p1", seed))
		moreSteps++
		if resCyc2.View.Sections[0].More != nil {
			t.Fatalf("seed=%d ch-1 cursor cycle still offered More", seed)
		}
		cyclesStopped++

		// 5. Dense multiline channel ch-2 -> hits maxViewItems cap and hides More.
		resCap, err := a.action(t.Context(), makeReq(resCh.View.State, "channel", map[string]string{"channel_id": "ch-2"}))
		if err != nil {
			t.Fatalf("seed=%d ch-2: %v", seed, err)
		}
		assertViewSafe(t, resCap.View, fmt.Sprintf("seed=%d ch-2", seed))
		postViews++
		if resCap.View.Sections[0].More != nil {
			t.Fatalf("seed=%d ch-2 exceeded cap yet still offered More", seed)
		}
		capsHit++

		// 6. Back action returns cleanly to empty inbox state.
		resBack, err := a.action(t.Context(), makeReq(resCap.View.State, "back", nil))
		if err != nil {
			t.Fatalf("seed=%d back: %v", seed, err)
		}
		assertViewSafe(t, resBack.View, fmt.Sprintf("seed=%d back", seed))
		backSteps++
	}

	if viewsChecked < 28 || inboxViews < 4 || channelViews < 4 || postViews < 12 ||
		moreSteps < 8 || backSteps < 4 || filteredPagesWithMore < 4 ||
		cyclesStopped < 4 || capsHit < 12 || sanitizedInputs < 100 {
		t.Fatalf("anti-vacuity failure: views=%d inbox=%d channels=%d posts=%d more=%d back=%d filtered=%d cycles=%d caps=%d sanitized=%d",
			viewsChecked, inboxViews, channelViews, postViews, moreSteps, backSteps,
			filteredPagesWithMore, cyclesStopped, capsHit, sanitizedInputs)
	}
}
