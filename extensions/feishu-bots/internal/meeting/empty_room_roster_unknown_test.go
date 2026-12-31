package meeting

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
)

// TestEmptyRoomGraceRosterUnknownResetsTimer is the regression test for the
// PR #49939 P2 divergence: TLA+ RosterUnknown resets emptyTicks, while the Go
// watchLoop used to leave emptySince armed across unknown/failed roster probes.
// After an explicit only-bot roster arms the grace timer, an unknown roster or
// a roster probe error must clear it so only an unbroken run of explicit
// only-bot rosters can end the meeting.
func TestEmptyRoomGraceRosterUnknownResetsTimer(t *testing.T) {
	const (
		grace     = 260 * time.Millisecond
		armWindow = 90 * time.Millisecond
		gapWindow = 70 * time.Millisecond
	)
	for _, tc := range []struct {
		name string
		mode int32 // 1 = known=false (no participants), 2 = probe error
	}{
		{name: "unknown_roster", mode: 1},
		{name: "roster_probe_error", mode: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var (
				rosterMode  atomic.Int32 // 0 only_bot, 1 unknown, 2 error
				rosterCalls atomic.Int32
				unknownSeen atomic.Int32
				leaveCalls  atomic.Int32
			)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal":
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_roster_reset", "expire": 7200})
				case r.URL.Path == "/open-apis/vc/v1/bots/join":
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "vc_roster_reset"}})
				case r.URL.Path == "/open-apis/vc/v1/bots/events":
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
						"meeting": map[string]any{"status": "ongoing"},
						"items":   []any{},
					}})
				case strings.HasPrefix(r.URL.Path, "/open-apis/vc/v1/meetings/"):
					rosterCalls.Add(1)
					switch rosterMode.Load() {
					case 1:
						unknownSeen.Add(1)
						// Explicit response with no participants array: known=false.
						_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{}}})
					case 2:
						unknownSeen.Add(1)
						_ = json.NewEncoder(w).Encode(map[string]any{"code": 500, "msg": "roster probe failed"})
					default:
						_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
							"meeting": map[string]any{"participants": []any{
								map[string]any{"id": "ou_bot_self", "user_name": "Bot", "sender_type": "bot"},
							}},
						}})
					}
				case r.URL.Path == "/open-apis/vc/v1/bots/leave":
					leaveCalls.Add(1)
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
				default:
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
				}
			}))
			t.Cleanup(server.Close)

			st := newHardeningStore(t)
			mgr := NewManager(st, nil, nil)
			mgr.pollInterval = 5 * time.Millisecond
			mgr.emptyRoomGrace = grace
			mgr.emptyRoomProbeEvery = 4 * time.Millisecond
			bot := newHardeningBot(fmt.Sprintf("roster-reset-%d", tc.mode))
			client := feishu.NewClient(bot.AppID, bot.AppSecret, "feishu").WithBaseURL(server.URL)
			t.Cleanup(func() { mgr.StopBot(bot.ID) })

			rec, err := mgr.JoinByNumber(context.Background(), bot, client, fmt.Sprintf("31%07d", tc.mode), "", "Roster Unknown Reset")
			if err != nil {
				t.Fatal(err)
			}
			// Phase 1: explicit only-bot roster arms emptySince.
			waitUntil(t, 2*time.Second, func() bool { return rosterCalls.Load() >= 1 })
			time.Sleep(armWindow)
			if cur, _ := st.FindMeeting(bot.ID, rec.ID); cur.Status != "active" {
				t.Fatalf("meeting ended before grace window: %+v", cur)
			}
			// Phase 2: unknown roster / probe error must clear emptySince.
			rosterMode.Store(tc.mode)
			waitUntil(t, 2*time.Second, func() bool { return unknownSeen.Load() >= 2 })
			time.Sleep(gapWindow)
			if cur, _ := st.FindMeeting(bot.ID, rec.ID); cur.Status != "active" {
				t.Fatalf("unknown/error roster ended meeting: %+v", cur)
			}
			// Phase 3: only-bot roster again; the full grace window must restart
			// from this point rather than reusing the pre-unknown timer.
			secondStart := time.Now()
			rosterMode.Store(0)
			final := waitRecordStatus(t, st, bot.ID, rec.ID, "ended")
			endedAt := time.Now()
			if final.EndReason != "empty_room_grace" || leaveCalls.Load() != 1 {
				t.Fatalf("unexpected final: reason=%q leave=%d", final.EndReason, leaveCalls.Load())
			}
			if elapsed := endedAt.Sub(secondStart); elapsed < grace*3/4 {
				t.Fatalf("empty-room grace did not reset after %s: ended %s after only-bot resumed (grace=%s)", tc.name, elapsed.Round(time.Millisecond), grace)
			}
		})
	}
}
