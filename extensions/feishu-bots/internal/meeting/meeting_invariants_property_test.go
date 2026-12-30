package meeting

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/hub"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
)

var propertySubActivities = []string{
	"share_started", "share_ended", "screen_share_started", "screen_share_ended",
	"presenter_changed", "magic_share_started", "magic_share_ended",
	"recording_started", "recording_ended", "transcript_started", "transcript_ended",
	"subtitle_ended", "caption_ended", "breakout_room_ended", "whiteboard_updated",
}

func newCountingHub(t *testing.T, reply func(int) string) (*httptest.Server, *atomic.Int32, *atomic.Int32) {
	t.Helper()
	var (
		starts, sends atomic.Int32
		msgMu         sync.Mutex
		lastClientMsg string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/assistant/conversations":
			n := starts.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m1", "session_id": fmt.Sprintf("prop-sess-%d", n)})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/messages"):
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			msgMu.Lock()
			lastClientMsg, _ = body["client_msg_id"].(string)
			msgMu.Unlock()
			sends.Add(1)
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/info"):
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "done"})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/items"):
			n := int(starts.Load() + sends.Load())
			text := "Property answer."
			if reply != nil {
				text = reply(n)
			}
			msgMu.Lock()
			cid := lastClientMsg
			msgMu.Unlock()
			items := make([]map[string]any, 0, 2)
			if cid != "" {
				items = append(items, map[string]any{"role": "user", "kind": "text", "text": "q", "client_msg_id": cid})
			}
			items = append(items, map[string]any{"role": "assistant", "kind": "text", "text": text})
			_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &starts, &sends
}

func TestNonTerminalImmunityProperty(t *testing.T) {
	const seedCount = 5
	for seed := int64(0); seed < seedCount; seed++ {
		seed := seed
		t.Run(fmt.Sprintf("seed_%02d", seed), func(t *testing.T) {
			var (
				leaveCalls atomic.Int32
				pollCalls  atomic.Int32
			)
			fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/open-apis/auth/v3/tenant_access_token/internal":
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_nti", "expire": 7200})
				case "/open-apis/vc/v1/bots/join":
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "vc_nti"}})
				case "/open-apis/vc/v1/bots/events":
					n := pollCalls.Add(1)
					kind := propertySubActivities[int(n)%len(propertySubActivities)]
					items := []any{
						map[string]any{"event_id": fmt.Sprintf("poll_sub_%d", n), "event_type": kind, "ended": true},
						map[string]any{"event_id": "poll_live_fixed", "event_type": "transcript", "speaker_name": "Carol", "content": "live line"},
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
						"meeting": map[string]any{"status": "ongoing"},
						"items":   items,
					}})
				case "/open-apis/vc/v1/bots/leave":
					leaveCalls.Add(1)
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
				default:
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
				}
			}))
			t.Cleanup(fakeFeishu.Close)
			fakeHub, hubStarts, _ := newCountingHub(t, nil)

			st := newHardeningStore(t)
			mgr := NewManager(st, hub.New(fakeHub.URL, "hub-tok"), nil)
			mgr.pollInterval = 4 * time.Millisecond
			mgr.pollEndConfirmDelay = 4 * time.Millisecond
			mgr.summaryPollEvery = 5 * time.Millisecond
			bot := newHardeningBot(fmt.Sprintf("nti-bot-%d", seed))
			client := feishu.NewClient(bot.AppID, bot.AppSecret, "feishu").WithBaseURL(fakeFeishu.URL)
			t.Cleanup(func() { mgr.StopBot(bot.ID) })
			rec, err := mgr.JoinByNumber(context.Background(), bot, client, fmt.Sprintf("%09d", 500000000+seed), "", "NonTerminal Property")
			if err != nil {
				t.Fatal(err)
			}
			rng := rand.New(rand.NewSource(seed*104729 + 7))
			for i := 0; i < 24; i++ {
				kind := propertySubActivities[rng.Intn(len(propertySubActivities))]
				switch rng.Intn(4) {
				case 0:
					// Push end enters EndingConfirming; a following sub-activity must clear it.
					mgr.OnMeetingEndedForBot(bot.ID, rec.MeetingID)
					mgr.OnMeetingActivity(bot.ID, "ou_bot", "Bot", feishu.MeetingActivityEvent{
						EventID:       fmt.Sprintf("push_sub_clear_%d", i),
						MeetingID:     rec.MeetingID,
						ActivityType:  kind,
						IsSubActivity: true,
						Source:        "push",
					})
				case 1:
					mgr.OnMeetingActivity(bot.ID, "ou_bot", "Bot", feishu.MeetingActivityEvent{
						EventID:       fmt.Sprintf("push_sub_misended_%d", i),
						MeetingID:     rec.MeetingID,
						ActivityType:  kind,
						IsSubActivity: true,
						IsEnded:       true,
						Source:        "push",
						Text:          "sub text",
					})
				case 2:
					mgr.OnMeetingActivity(bot.ID, "ou_bot", "Bot", feishu.MeetingActivityEvent{
						EventID:      fmt.Sprintf("push_sub_type_%d", i),
						MeetingID:    rec.MeetingID,
						ActivityType: kind,
						Source:       "push",
						Text:         "share title",
					})
				default:
					mgr.OnMeetingActivity(bot.ID, "ou_bot", "Bot", feishu.MeetingActivityEvent{
						EventID:       fmt.Sprintf("push_live_%d", i),
						MeetingID:     rec.MeetingID,
						SpeakerName:   "Alice",
						SpeakerOpenID: "ou_alice",
						Text:          fmt.Sprintf("human line %d", i),
						Source:        "push",
					})
				}
				cur, ok := st.FindMeeting(bot.ID, rec.ID)
				if !ok || cur.Status != "active" {
					t.Fatalf("seed %d op %d: subactivity ended meeting: ok=%v rec=%+v", seed, i, ok, cur)
				}
				if sess := sessionForTest(mgr, rec.MeetingID); sess == nil {
					t.Fatalf("seed %d op %d: subactivity removed session", seed, i)
				}
			}
			waitUntil(t, 2*time.Second, func() bool { return pollCalls.Load() >= 5 })
			time.Sleep(25 * time.Millisecond)
			cur, _ := st.FindMeeting(bot.ID, rec.ID)
			if cur.Status != "active" || leaveCalls.Load() != 0 || hubStarts.Load() != 0 {
				t.Fatalf("seed %d: non-terminal events finalized meeting: status=%q leave=%d summary=%d",
					seed, cur.Status, leaveCalls.Load(), hubStarts.Load())
			}
			// Only the unique live human lines should be in the transcript; no subactivity text.
			sess := sessionForTest(mgr, rec.MeetingID)
			if sess == nil {
				t.Fatalf("seed %d: session missing", seed)
			}
			sess.mu.Lock()
			for _, entry := range sess.transcript {
				if strings.Contains(entry.Text, "sub text") || strings.Contains(entry.Text, "share title") {
					sess.mu.Unlock()
					t.Fatalf("seed %d: subactivity text polluted transcript: %+v", seed, entry)
				}
			}
			sess.mu.Unlock()
		})
	}
}

func TestSingleAuthoritativeFinalizationProperty(t *testing.T) {
	const seedCount = 5
	for seed := int64(0); seed < seedCount; seed++ {
		seed := seed
		t.Run(fmt.Sprintf("seed_%02d", seed), func(t *testing.T) {
			var (
				leaveCalls atomic.Int32
				pollCalls  atomic.Int32
				endedMode  atomic.Bool
			)
			fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/open-apis/auth/v3/tenant_access_token/internal":
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_saf", "expire": 7200})
				case "/open-apis/vc/v1/bots/join":
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "vc_saf"}})
				case "/open-apis/vc/v1/bots/events":
					pollCalls.Add(1)
					status := "ongoing"
					if endedMode.Load() {
						status = "ended"
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
						"meeting": map[string]any{"status": status},
						"items":   []any{},
					}})
				case "/open-apis/vc/v1/bots/leave":
					leaveCalls.Add(1)
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
				default:
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
				}
			}))
			t.Cleanup(fakeFeishu.Close)
			fakeHub, hubStarts, _ := newCountingHub(t, func(int) string { return "Property summary." })

			st := newHardeningStore(t)
			mgr := NewManager(st, hub.New(fakeHub.URL, "hub-tok"), nil)
			mgr.pollInterval = 5 * time.Millisecond
			mgr.pollEndConfirmCount = 2
			mgr.pollEndConfirmDelay = 4 * time.Millisecond
			mgr.summaryPollEvery = 5 * time.Millisecond
			bot := newHardeningBot(fmt.Sprintf("saf-bot-%d", seed))
			client := feishu.NewClient(bot.AppID, bot.AppSecret, "feishu").WithBaseURL(fakeFeishu.URL)
			t.Cleanup(func() { mgr.StopBot(bot.ID) })
			rec, err := mgr.JoinByNumber(context.Background(), bot, client, fmt.Sprintf("%09d", 600000000+seed), "", "SingleAuth Property")
			if err != nil {
				t.Fatal(err)
			}
			mgr.OnMeetingActivity(bot.ID, "ou_bot", "Bot", feishu.MeetingActivityEvent{
				EventID: "ev_saf_line", MeetingID: rec.MeetingID, SpeakerName: "Alice", SpeakerOpenID: "ou_alice",
				Text: "line for summary", Source: "push",
			})
			token, _ := mgr.LeaseToken(bot.ID, rec.MeetingID)
			rng := rand.New(rand.NewSource(seed*7919 + 3))

			// Phase 1: live authority + repeated push ends/live activity never finalize.
			for i := 0; i < 12; i++ {
				switch rng.Intn(3) {
				case 0:
					mgr.OnMeetingEndedForBot(bot.ID, rec.MeetingID)
				case 1:
					mgr.OnMeetingEndedLease(token)
				case 2:
					mgr.OnMeetingActivity(bot.ID, "ou_bot", "Bot", feishu.MeetingActivityEvent{
						EventID: fmt.Sprintf("ev_saf_live_%d", i), MeetingID: rec.MeetingID,
						SpeakerName: "Bob", SpeakerOpenID: "ou_bob", Text: fmt.Sprintf("live %d", i), Source: "push",
					})
				}
			}
			waitUntil(t, 2*time.Second, func() bool { return pollCalls.Load() >= 4 })
			time.Sleep(20 * time.Millisecond)
			cur, _ := st.FindMeeting(bot.ID, rec.ID)
			if cur.Status != "active" || leaveCalls.Load() != 0 || hubStarts.Load() != 0 {
				t.Fatalf("seed %d: live authority finalized meeting: status=%q leave=%d summary=%d",
					seed, cur.Status, leaveCalls.Load(), hubStarts.Load())
			}

			// Phase 2: authoritative ended + concurrent duplicate signals finalize once.
			endedMode.Store(true)
			var wg sync.WaitGroup
			for i := 0; i < 8; i++ {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					switch i % 4 {
					case 0:
						mgr.OnMeetingEndedForBot(bot.ID, rec.MeetingID)
					case 1:
						mgr.OnMeetingEndedLease(token)
					case 2:
						_ = mgr.Leave(context.Background(), bot.ID, rec.MeetingID)
					case 3:
						mgr.OnMeetingActivity(bot.ID, "ou_bot", "Bot", feishu.MeetingActivityEvent{
							EventID: fmt.Sprintf("ev_saf_race_%d", i), MeetingID: rec.MeetingID,
							SpeakerName: "Carol", SpeakerOpenID: "ou_carol", Text: "race live", Source: "push",
						})
					}
				}(i)
			}
			wg.Wait()
			final := waitRecordStatus(t, st, bot.ID, rec.ID, "ended")
			waitBotSessionIdle(t, mgr, bot.ID)
			time.Sleep(40 * time.Millisecond)
			if leaveCalls.Load() != 1 || hubStarts.Load() != 1 {
				t.Fatalf("seed %d: finalization counts leave=%d summary=%d, want 1/1",
					seed, leaveCalls.Load(), hubStarts.Load())
			}
			if final.EndReason != "manual_leave" && final.EndReason != "event:vc.bot.meeting_ended_v1" && !strings.HasPrefix(final.EndReason, "poll:") {
				t.Fatalf("seed %d: unexpected EndReason %q", seed, final.EndReason)
			}
		})
	}
}

func TestLeaseGenerationFenceProperty(t *testing.T) {
	const seedCount = 5
	for seed := int64(0); seed < seedCount; seed++ {
		seed := seed
		t.Run(fmt.Sprintf("seed_%02d", seed), func(t *testing.T) {
			var joinCalls atomic.Int32
			fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/open-apis/auth/v3/tenant_access_token/internal":
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_lgf", "expire": 7200})
				case "/open-apis/vc/v1/bots/join":
					joinCalls.Add(1)
					var body struct {
						JoinIdentify struct {
							MeetingNo string `json:"meeting_no"`
						} `json:"join_identify"`
					}
					_ = json.NewDecoder(r.Body).Decode(&body)
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "vc_" + body.JoinIdentify.MeetingNo}})
				case "/open-apis/vc/v1/bots/events":
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"status": "ongoing"}, "items": []any{}}})
				case "/open-apis/vc/v1/bots/leave":
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
				default:
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
				}
			}))
			t.Cleanup(fakeFeishu.Close)

			st := newHardeningStore(t)
			shutdownCtx, shutdownCancel := context.WithCancel(context.Background())
			defer shutdownCancel()
			mgr := NewManager(st, nil, nil)
			mgr.SetShutdownContext(shutdownCtx)
			mgr.pollInterval = time.Hour
			bots := []store.BotConfig{
				newHardeningBot(fmt.Sprintf("lgf-a-%d", seed)),
				newHardeningBot(fmt.Sprintf("lgf-b-%d", seed)),
			}
			clients := make([]*feishu.Client, 2)
			for i := range bots {
				clients[i] = feishu.NewClient(bots[i].AppID, bots[i].AppSecret, "feishu").WithBaseURL(fakeFeishu.URL)
				t.Cleanup(func(i int) func() { return func() { mgr.StopBot(bots[i].ID) } }(i))
			}
			meetingNos := []string{fmt.Sprintf("%09d", 700000000+int(seed)*10), fmt.Sprintf("%09d", 700000000+int(seed)*10+1)}
			type heldLease struct {
				token LeaseToken
				recID string
			}
			held := map[string]heldLease{} // key botID|meetingNo
			var staleTokens []LeaseToken
			rng := rand.New(rand.NewSource(seed*15485863 + 11))

			activeSessions := func() map[string]int {
				mgr.mu.Lock()
				defer mgr.mu.Unlock()
				seen := map[*activeSession]bool{}
				counts := map[string]int{}
				for _, sess := range mgr.activeByMeeting {
					if seen[sess] {
						continue
					}
					seen[sess] = true
					counts[sess.record.MeetingID]++
				}
				return counts
			}

			for step := 0; step < 20; step++ {
				botIdx := rng.Intn(2)
				no := meetingNos[rng.Intn(len(meetingNos))]
				key := bots[botIdx].ID + "|" + no
				switch rng.Intn(4) {
				case 0, 1:
					rec, err := mgr.JoinByNumber(context.Background(), bots[botIdx], clients[botIdx], no, "", "Lease Property")
					if err == nil {
						token, ok := mgr.LeaseToken(bots[botIdx].ID, rec.MeetingID)
						if !ok || token.Generation == 0 {
							t.Fatalf("seed %d step %d: join succeeded without lease token: %+v", seed, step, token)
						}
						if prev, exists := held[key]; exists && token.Generation <= prev.token.Generation {
							t.Fatalf("seed %d step %d: generation did not advance: prev=%d new=%d", seed, step, prev.token.Generation, token.Generation)
						}
						held[key] = heldLease{token: token, recID: rec.ID}
					} else {
						// A held meeting by another bot must not yield a lease for this bot.
						if _, ok := mgr.LeaseToken(bots[botIdx].ID, "vc_"+no); ok {
							// Only valid if this bot itself holds the meeting.
							if h, exists := held[key]; !exists || h.token.BotID != bots[botIdx].ID {
								t.Fatalf("seed %d step %d: failed join yielded lease: %+v", seed, step, h)
							}
						}
					}
				case 2:
					if h, exists := held[key]; exists {
						if err := mgr.Leave(context.Background(), bots[botIdx].ID, "vc_"+no); err != nil {
							t.Fatalf("seed %d step %d: leave failed: %v", seed, step, err)
						}
						staleTokens = append(staleTokens, h.token)
						delete(held, key)
					}
				default:
					if len(staleTokens) > 0 {
						stale := staleTokens[rng.Intn(len(staleTokens))]
						if mgr.OnMeetingEndedLease(stale) {
							t.Fatalf("seed %d step %d: stale token accepted: %+v", seed, step, stale)
						}
						if err := mgr.LeaveLease(context.Background(), stale); !errors.Is(err, errStaleMeetingLease) {
							t.Fatalf("seed %d step %d: stale LeaveLease err=%v, want errStaleMeetingLease", seed, step, err)
						}
						if mgr.OnMeetingActivityLease(stale, feishu.MeetingActivityEvent{
							EventID: fmt.Sprintf("stale_%d_%d", seed, step), MeetingID: stale.MeetingID,
							SpeakerName: "Alice", SpeakerOpenID: "ou_alice", Text: "stale", Source: "push",
						}) {
							t.Fatalf("seed %d step %d: stale activity accepted: %+v", seed, step, stale)
						}
					}
				}
				for meetingID, count := range activeSessions() {
					if count > 1 {
						t.Fatalf("seed %d step %d: %d active sessions share meeting %s", seed, step, count, meetingID)
					}
				}
				// Cross-bot end must always be rejected.
				if len(held) > 0 {
					for _, h := range held {
						other := bots[0]
						if h.token.BotID == bots[0].ID {
							other = bots[1]
						}
						if mgr.OnMeetingEndedForBot(other.ID, h.token.MeetingID) {
							t.Fatalf("seed %d step %d: cross-bot end accepted: %+v", seed, step, h.token)
						}
					}
				}
			}
			// Release all remaining leases and verify stale fencing.
			for _, h := range held {
				if err := mgr.LeaveLease(context.Background(), h.token); err != nil {
					t.Fatalf("seed %d: cleanup LeaveLease failed: %v", seed, err)
				}
				if mgr.OnMeetingEndedLease(h.token) {
					t.Fatalf("seed %d: released token accepted", seed)
				}
			}
			waitUntil(t, 2*time.Second, func() bool {
				mgr.mu.Lock()
				defer mgr.mu.Unlock()
				return len(mgr.activeByBot) == 0
			})
		})
	}
}

func TestBoundedLivenessProperty(t *testing.T) {
	const seedCount = 4
	for seed := int64(0); seed < seedCount; seed++ {
		seed := seed
		t.Run(fmt.Sprintf("seed_%02d", seed), func(t *testing.T) {
			scenario := int(seed % 4)
			switch scenario {
			case 0: // true end converges within bounded polls
				var (
					leaveCalls atomic.Int32
					pollCalls  atomic.Int32
				)
				fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/open-apis/auth/v3/tenant_access_token/internal":
						_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_bl0", "expire": 7200})
					case "/open-apis/vc/v1/bots/join":
						_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "vc_bl0"}})
					case "/open-apis/vc/v1/bots/events":
						pollCalls.Add(1)
						_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"status": "ended"}, "items": []any{}}})
					case "/open-apis/vc/v1/bots/leave":
						leaveCalls.Add(1)
						_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
					default:
						_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
					}
				}))
				t.Cleanup(fakeFeishu.Close)
				st := newHardeningStore(t)
				mgr := NewManager(st, nil, nil)
				mgr.pollInterval = 5 * time.Millisecond
				mgr.pollEndConfirmCount = 2
				mgr.pollEndConfirmDelay = 4 * time.Millisecond
				bot := newHardeningBot("bl0-bot")
				client := feishu.NewClient(bot.AppID, bot.AppSecret, "feishu").WithBaseURL(fakeFeishu.URL)
				t.Cleanup(func() { mgr.StopBot(bot.ID) })
				rec, err := mgr.JoinByNumber(context.Background(), bot, client, "800000001", "", "Bounded End")
				if err != nil {
					t.Fatal(err)
				}
				final := waitRecordStatus(t, st, bot.ID, rec.ID, "ended")
				if leaveCalls.Load() != 1 || !strings.HasPrefix(final.EndReason, "poll:") {
					t.Fatalf("seed %d: true end leave=%d reason=%q", seed, leaveCalls.Load(), final.EndReason)
				}
				if polls := pollCalls.Load(); polls > 6 {
					t.Fatalf("seed %d: true end took %d polls, want <= 6", seed, polls)
				}

			case 1: // only bot remains converges within bounded grace
				var (
					leaveCalls atomic.Int32
					pollCalls  atomic.Int32
				)
				fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch {
					case r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal":
						_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_bl1", "expire": 7200})
					case r.URL.Path == "/open-apis/vc/v1/bots/join":
						_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "vc_bl1"}})
					case r.URL.Path == "/open-apis/vc/v1/bots/events":
						pollCalls.Add(1)
						_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"status": "ongoing"}, "items": []any{}}})
					case r.URL.Path == "/open-apis/vc/v1/bots/leave":
						leaveCalls.Add(1)
						_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
					case strings.HasPrefix(r.URL.Path, "/open-apis/vc/v1/meetings/"):
						_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"participants": []any{
							map[string]any{"id": "ou_bot_self", "user_name": "Bot", "sender_type": "bot"},
						}}}})
					default:
						_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
					}
				}))
				t.Cleanup(fakeFeishu.Close)
				st := newHardeningStore(t)
				mgr := NewManager(st, nil, nil)
				mgr.pollInterval = 5 * time.Millisecond
				mgr.emptyRoomGrace = 25 * time.Millisecond
				mgr.emptyRoomProbeEvery = 2 * time.Millisecond
				bot := newHardeningBot("bl1-bot")
				client := feishu.NewClient(bot.AppID, bot.AppSecret, "feishu").WithBaseURL(fakeFeishu.URL)
				t.Cleanup(func() { mgr.StopBot(bot.ID) })
				rec, err := mgr.JoinByNumber(context.Background(), bot, client, "800000002", "", "Bounded Empty")
				if err != nil {
					t.Fatal(err)
				}
				final := waitRecordStatus(t, st, bot.ID, rec.ID, "ended")
				if final.EndReason != "empty_room_grace" || leaveCalls.Load() != 1 {
					t.Fatalf("seed %d: empty room reason=%q leave=%d", seed, final.EndReason, leaveCalls.Load())
				}
				if polls := pollCalls.Load(); polls > 30 {
					t.Fatalf("seed %d: empty room took %d polls, want <= 30", seed, polls)
				}

			case 2: // host disconnect recovery converges to takeover and finalization
				var (
					leaveCalls atomic.Int32
					pollCalls  atomic.Int32
				)
				fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/open-apis/auth/v3/tenant_access_token/internal":
						_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_bl2", "expire": 7200})
					case "/open-apis/vc/v1/bots/join":
						_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "vc_bl2"}})
					case "/open-apis/vc/v1/bots/events":
						pollCalls.Add(1)
						_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"status": "ended"}, "items": []any{}}})
					case "/open-apis/vc/v1/bots/leave":
						leaveCalls.Add(1)
						_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
					default:
						_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
					}
				}))
				t.Cleanup(fakeFeishu.Close)
				st := newHardeningStore(t)
				ctx1, cancel1 := context.WithCancel(context.Background())
				mgr1 := NewManager(st, nil, nil)
				mgr1.SetShutdownContext(ctx1)
				mgr1.pollInterval = time.Hour
				bot := newHardeningBot("bl2-bot")
				client := feishu.NewClient(bot.AppID, bot.AppSecret, "feishu").WithBaseURL(fakeFeishu.URL)
				t.Cleanup(func() { mgr1.StopBot(bot.ID) })
				rec, err := mgr1.JoinByNumber(context.Background(), bot, client, "800000003", "", "Bounded Recover")
				if err != nil {
					t.Fatal(err)
				}
				cancel1()
				waitUntil(t, 2*time.Second, func() bool {
					mgr1.mu.Lock()
					defer mgr1.mu.Unlock()
					return len(mgr1.activeByBot) == 0
				})
				ctx2, cancel2 := context.WithCancel(context.Background())
				defer cancel2()
				mgr2 := NewManager(st, nil, nil)
				mgr2.SetShutdownContext(ctx2)
				mgr2.pollInterval = 5 * time.Millisecond
				mgr2.pollEndConfirmCount = 2
				mgr2.pollEndConfirmDelay = 4 * time.Millisecond
				t.Cleanup(func() { mgr2.StopBot(bot.ID) })
				if resumed := mgr2.RecoverActiveMeetings(ctx2, []store.BotConfig{bot}, func(store.BotConfig) *feishu.Client { return client }); resumed != 1 {
					t.Fatalf("seed %d: recovery resumed=%d, want 1", seed, resumed)
				}
				final := waitRecordStatus(t, st, bot.ID, rec.ID, "ended")
				if leaveCalls.Load() != 1 || !strings.HasPrefix(final.EndReason, "poll:") {
					t.Fatalf("seed %d: recovery finalize leave=%d reason=%q", seed, leaveCalls.Load(), final.EndReason)
				}
				if polls := pollCalls.Load(); polls > 5 {
					t.Fatalf("seed %d: recovery took %d polls, want <= 5", seed, polls)
				}

			default: // replayed history never instantly ends; true end still converges
				var (
					leaveCalls atomic.Int32
					pollCalls  atomic.Int32
					liveMode   atomic.Bool
				)
				liveMode.Store(true)
				fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/open-apis/auth/v3/tenant_access_token/internal":
						_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_bl3", "expire": 7200})
					case "/open-apis/vc/v1/bots/join":
						_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "vc_bl3"}})
					case "/open-apis/vc/v1/bots/events":
						pollCalls.Add(1)
						status := "ended"
						if liveMode.Load() {
							status = "ongoing"
						}
						_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"status": status}, "items": []any{}}})
					case "/open-apis/vc/v1/bots/leave":
						leaveCalls.Add(1)
						_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
					default:
						_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
					}
				}))
				t.Cleanup(fakeFeishu.Close)
				st := newHardeningStore(t)
				mgr := NewManager(st, nil, nil)
				mgr.pollInterval = 5 * time.Millisecond
				mgr.pollEndConfirmCount = 2
				mgr.pollEndConfirmDelay = 4 * time.Millisecond
				bot := newHardeningBot("bl3-bot")
				client := feishu.NewClient(bot.AppID, bot.AppSecret, "feishu").WithBaseURL(fakeFeishu.URL)
				t.Cleanup(func() { mgr.StopBot(bot.ID) })
				rec, err := mgr.JoinByNumber(context.Background(), bot, client, "800000004", "", "Bounded Replay")
				if err != nil {
					t.Fatal(err)
				}
				for i := 0; i < 3; i++ {
					mgr.OnMeetingEndedForBot(bot.ID, rec.MeetingID)
				}
				waitUntil(t, 2*time.Second, func() bool { return pollCalls.Load() >= 3 })
				time.Sleep(20 * time.Millisecond)
				if cur, _ := st.FindMeeting(bot.ID, rec.ID); cur.Status != "active" || leaveCalls.Load() != 0 {
					t.Fatalf("seed %d: replayed end finalized against live authority: status=%q leave=%d", seed, cur.Status, leaveCalls.Load())
				}
				liveMode.Store(false)
				final := waitRecordStatus(t, st, bot.ID, rec.ID, "ended")
				if leaveCalls.Load() != 1 || (!strings.HasPrefix(final.EndReason, "poll:") && final.EndReason != "event:vc.bot.meeting_ended_v1") {
					t.Fatalf("seed %d: final convergence leave=%d reason=%q", seed, leaveCalls.Load(), final.EndReason)
				}
				if polls := pollCalls.Load(); polls > 12 {
					t.Fatalf("seed %d: replay convergence took %d polls, want <= 12", seed, polls)
				}
			}
		})
	}
}

func TestNoEchoLoopProperty(t *testing.T) {
	const seedCount = 5
	for seed := int64(0); seed < seedCount; seed++ {
		seed := seed
		t.Run(fmt.Sprintf("seed_%02d", seed), func(t *testing.T) {
			var (
				mu          sync.Mutex
				meetingMsgs []string
				leaveCalls  atomic.Int32
			)
			fakeHub, hubStarts, hubSends := newCountingHub(t, func(n int) string {
				return fmt.Sprintf("Read-only answer number %d with enough detail.", n)
			})
			fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/open-apis/auth/v3/tenant_access_token/internal":
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_necho", "expire": 7200})
				case "/open-apis/vc/v1/bots/join":
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "vc_necho"}})
				case "/open-apis/vc/v1/bots/message":
					var body map[string]string
					_ = json.NewDecoder(r.Body).Decode(&body)
					mu.Lock()
					meetingMsgs = append(meetingMsgs, body["content"])
					mu.Unlock()
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
				case "/open-apis/vc/v1/bots/events":
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"status": "ongoing"}, "items": []any{}}})
				case "/open-apis/vc/v1/bots/leave":
					leaveCalls.Add(1)
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
				default:
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
				}
			}))
			t.Cleanup(fakeFeishu.Close)

			st := newHardeningStore(t)
			var nowMu sync.Mutex
			curTime := time.Date(2026, 12, 29, 16, 0, 0, 0, time.UTC)
			mgr := NewManager(st, hub.New(fakeHub.URL, "hub-tok"), nil)
			mgr.now = func() time.Time {
				nowMu.Lock()
				defer nowMu.Unlock()
				return curTime
			}
			mgr.pollInterval = time.Hour
			mgr.qaPollInterval = 5 * time.Millisecond
			bot := store.BotConfig{
				ID: fmt.Sprintf("necho-bot-%d", seed), Name: "NechoBot", Enabled: true,
				AppID: "cli_necho", AppSecret: "sec_necho",
				Meeting: store.MeetingConfig{Greeting: "小助已入会，静默待命。", QAEnabled: true, WakeKeywords: []string{"小助"}, QACooldownSec: 1},
			}
			client := feishu.NewClient(bot.AppID, bot.AppSecret, "feishu").WithBaseURL(fakeFeishu.URL)
			t.Cleanup(func() { mgr.StopBot(bot.ID) })
			rec, err := mgr.JoinByNumber(context.Background(), bot, client, fmt.Sprintf("%09d", 900000000+int(seed)), "", "NoEcho Property")
			if err != nil {
				t.Fatal(err)
			}
			mgr.SetBotIdentity(bot.ID, "ou_bot_self", "NechoBot")
			rng := rand.New(rand.NewSource(seed*31337 + 19))
			humanAsks := 0
			for step := 0; step < 16; step++ {
				mu.Lock()
				beforeMsgs := len(meetingMsgs)
				mu.Unlock()
				beforeStarts := int(hubStarts.Load())
				beforeSends := int(hubSends.Load())
				sess := sessionForTest(mgr, rec.MeetingID)
				if sess == nil {
					t.Fatalf("seed %d step %d: session disappeared", seed, step)
				}
				sess.mu.Lock()
				beforeLines := len(sess.transcript)
				sess.mu.Unlock()

				switch rng.Intn(4) {
				case 0:
					// Human wake question triggers at most one reply.
					humanAsks++
					nowMu.Lock()
					curTime = curTime.Add(20 * time.Second)
					nowMu.Unlock()
					mgr.OnMeetingActivity(bot.ID, "ou_bot_self", "NechoBot", feishu.MeetingActivityEvent{
						EventID: fmt.Sprintf("human_ask_%d_%d", seed, step), MeetingID: rec.MeetingID,
						SpeakerName: "Alice", SpeakerOpenID: "ou_alice", IsChat: true,
						Text: fmt.Sprintf("小助，问题 %d", step), Source: "push",
					})
					mgr.waitActiveQA(rec.MeetingID)
					mu.Lock()
					afterMsgs := len(meetingMsgs)
					mu.Unlock()
					if afterMsgs != beforeMsgs+1 {
						t.Fatalf("seed %d step %d: human ask produced %d outbound msgs, want 1 (starts=%d sends=%d beforeStarts=%d beforeSends=%d)",
							seed, step, afterMsgs-beforeMsgs, hubStarts.Load(), hubSends.Load(), beforeStarts, beforeSends)
					}
					if int(hubStarts.Load()) > beforeStarts+1 || int(hubSends.Load()) > beforeSends+1 {
						t.Fatalf("seed %d step %d: human ask started unexpected extra hub work", seed, step)
					}
				default:
					// Bot-authored echo (message/card/receipt/truncated) must not change any state.
					texts := []string{
						"小助已入会，静默待命。",
						"小助 echo wake keyword",
						"Read-only answer number",
						`{"header":{"title":{"content":"会议纪要"}}}`,
					}
					text := texts[rng.Intn(len(texts))]
					ev := feishu.MeetingActivityEvent{
						EventID:   fmt.Sprintf("echo_%d_%d", seed, step),
						MeetingID: rec.MeetingID,
						IsChat:    true,
						Text:      text,
						Source:    "push",
					}
					switch rng.Intn(4) {
					case 0:
						ev.IsBot = true
						ev.SpeakerName = "NechoBot"
					case 1:
						ev.SenderType = "app"
						ev.SpeakerName = "Unknown"
					case 2:
						ev.SpeakerOpenID = "ou_bot_self"
						ev.SpeakerName = "Unknown"
					default:
						ev.SpeakerName = "NechoBot"
					}
					mgr.OnMeetingActivity(bot.ID, "ou_bot_self", "NechoBot", ev)
					mu.Lock()
					afterMsgs := len(meetingMsgs)
					mu.Unlock()
					sess.mu.Lock()
					afterLines := len(sess.transcript)
					sess.mu.Unlock()
					if afterMsgs != beforeMsgs || int(hubStarts.Load()) != beforeStarts || int(hubSends.Load()) != beforeSends || afterLines != beforeLines {
						t.Fatalf("seed %d step %d: echo loop changed state msgs %d->%d starts %d->%d sends %d->%d lines %d->%d",
							seed, step, beforeMsgs, afterMsgs, beforeStarts, hubStarts.Load(), beforeSends, hubSends.Load(), beforeLines, afterLines)
					}
				}
			}
			if humanAsks == 0 {
				t.Fatalf("seed %d: vacuous coverage, no human asks", seed)
			}
			if leaveCalls.Load() != 0 {
				t.Fatalf("seed %d: echo handling triggered leave=%d", seed, leaveCalls.Load())
			}
		})
	}
}
