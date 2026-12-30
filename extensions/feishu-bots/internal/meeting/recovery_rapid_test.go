package meeting

import (
	"context"
	"encoding/json"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/hub"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
)

// TestRecoveryRapidRandomInterleaving exercises concurrent recovery calls with
// partial/full unlock and bot deletion. Invariants: a locked bot's active
// meeting record is never finalized, and each meeting is recovered at most
// once (sum of resumed counts equals distinct session additions).
func TestRecoveryRapidRandomInterleaving(t *testing.T) {
	dir, err := os.MkdirTemp("", "recovery-rapid-*")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if kr, kerr := store.NewKeyRing(testKeyA); kerr == nil {
		_ = st.SetKeyRing(kr)
	}
	bots := []string{"b1", "b2", "b3"}
	for _, id := range bots {
		if _, err := st.UpsertBot(store.BotConfig{
			ID: id, Name: id, Enabled: true, AppID: "cli_" + id, AppSecret: "plain-" + id,
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"b1", "b2"} {
		if err := st.SaveMeeting(store.MeetingRecord{
			ID: "mt-" + id, BotID: id, MeetingID: "vc-" + id, MeetingNo: "10000000" + id[1:],
			Topic: id, Status: "active", JoinedAt: now.Add(-10 * time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
	}

	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
	}))
	defer fake.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mgr := NewManager(st, hub.New("http://127.0.0.1:1", "tok"), nil)
	mgr.now = func() time.Time { return now }

	var unlocked [3]atomic.Bool
	unlocked[0].Store(true)
	unlocked[1].Store(true)
	clientOf := func(b store.BotConfig) *feishu.Client {
		return feishu.NewClient(b.AppID, b.AppSecret, "feishu").WithBaseURL(fake.URL)
	}

	var totalResumed atomic.Int64
	var wg sync.WaitGroup
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func(seed int64) {
			defer wg.Done()
			r := rand.New(rand.NewSource(seed))
			for i := 0; i < 120; i++ {
				// Randomly flip lock state (the manager sees sealed vs plaintext).
				unlocked[r.Intn(2)].Store(r.Intn(2) == 1)
				list := st.ListBots()
				passed := make([]store.BotConfig, 0, len(list))
				for _, b := range list {
					idx := b.ID[1] - '0' - 1
					if idx >= 0 && idx < 2 && !unlocked[idx].Load() {
						b.AppSecret = "sealed:v1:locked"
					}
					passed = append(passed, b)
				}
				n := mgr.RecoverActiveMeetings(ctx, passed, clientOf)
				if n > 0 {
					totalResumed.Add(int64(n))
				}
			}
		}(int64(w + 1))
	}

	// Delete the disposable bot concurrently; it has no meeting record.
	wg.Add(1)
	go func() {
		defer wg.Done()
		time.Sleep(20 * time.Millisecond)
		_, _ = st.DeleteBot("b3")
	}()
	wg.Wait()

	// Final state: lock both meeting bots and run once more; records untouched.
	unlocked[0].Store(false)
	unlocked[1].Store(false)
	lockedBots := st.ListBots()
	for i := range lockedBots {
		if lockedBots[i].ID == "b1" || lockedBots[i].ID == "b2" {
			lockedBots[i].AppSecret = "sealed:v1:locked"
		}
	}
	if n := mgr.RecoverActiveMeetings(ctx, lockedBots, clientOf); n != 0 {
		t.Fatalf("locked final pass must resume nothing, got %d", n)
	}
	for _, id := range []string{"b1", "b2"} {
		got, ok := st.FindMeeting(id, "mt-"+id)
		if !ok || got.Status != "active" || got.EndReason != "" {
			t.Fatalf("locked %s meeting changed: ok=%v %+v", id, ok, got)
		}
	}

	mgr.mu.Lock()
	defer mgr.mu.Unlock()
	for meetingID, sess := range mgr.activeByMeeting {
		if sess == nil {
			t.Fatalf("nil session for %s", meetingID)
		}
	}
	// Two meetings exist; each can be added at most once, so resumed additions
	// can never exceed two distinct sessions.
	if totalResumed.Load() > 2 {
		t.Fatalf("same meeting recovered multiple times: resumed=%d", totalResumed.Load())
	}
	for botID, sessions := range mgr.activeByBot {
		if len(sessions) > 1 {
			t.Fatalf("bot %s has %d recovery sessions for one record set", botID, len(sessions))
		}
	}
	if len(mgr.activeByBot["b1"]) > 1 || len(mgr.activeByBot["b2"]) > 1 {
		t.Fatal("same meeting recovered more than once")
	}
}
