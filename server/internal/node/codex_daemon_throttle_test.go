//go:build !node_shard || node_codex

package node

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/proto"
)

// Rejoining hundreds of Codex panes against a shared app-server must bound concurrency
// and share a single paginated thread/loaded/list query instead of storming the daemon (#13578).
func TestCodexJoinThrottlesConcurrencyAndSharesLoadedList(t *testing.T) {
	const totalThreads = 300
	n := remoteTestNode(t)
	_ = withFakeHub(t, n)
	home := canonicalCodexHome(filepath.Join(n.home, ".codex"), n.home)

	ids := make([]string, totalThreads)
	for i := range totalThreads {
		ids[i] = fmt.Sprintf("019d0000-0000-7000-8000-%012d", i+1)
	}

	var inFlight atomic.Int32
	var maxInFlight atomic.Int32
	var resumed atomic.Int32
	var listCallsDuringJoin atomic.Int32
	var counting atomic.Bool

	gate := make(chan struct{})
	firstWave := make(chan struct{})
	var waveOnce sync.Once
	var writeMu sync.Mutex

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		sendReply := func(id json.RawMessage, result any) {
			b, _ := json.Marshal(map[string]any{"id": id, "result": result})
			writeMu.Lock()
			wctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
			_ = conn.Write(wctx, websocket.MessageText, b)
			cancel()
			writeMu.Unlock()
		}
		for {
			_, b, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			var m agentexec.CodexMessage
			if json.Unmarshal(b, &m) != nil || len(m.ID) == 0 {
				continue
			}
			var p map[string]any
			_ = json.Unmarshal(m.Params, &p)
			switch m.Method {
			case "initialize":
				sendReply(json.RawMessage(m.ID), map[string]any{"codexHome": home})
			case "thread/loaded/list":
				if counting.Load() {
					listCallsDuringJoin.Add(1)
				}
				const pageSize = 100
				start := 0
				if cur, _ := p["cursor"].(string); cur != "" {
					_, _ = fmt.Sscanf(cur, "p%d", &start)
				}
				end := min(start+pageSize, len(ids))
				res := map[string]any{"data": ids[start:end]}
				if end < len(ids) {
					res["nextCursor"] = fmt.Sprintf("p%d", end)
				}
				sendReply(json.RawMessage(m.ID), res)
			case "thread/read":
				tid, _ := p["threadId"].(string)
				sendReply(json.RawMessage(m.ID), map[string]any{"thread": map[string]any{
					"id": tid, "name": "review", "cwd": home,
					"status": map[string]any{"type": "idle", "activeFlags": []string{}},
				}})
			case "model/list":
				sendReply(json.RawMessage(m.ID), map[string]any{"data": []any{}})
			case "thread/resume":
				// Handle asynchronously so concurrent client RPCs truly overlap in flight.
				msgID := append(json.RawMessage(nil), m.ID...)
				tid, _ := p["threadId"].(string)
				go func() {
					cur := inFlight.Add(1)
					for {
						prev := maxInFlight.Load()
						if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
							break
						}
					}
					if cur >= 4 {
						waveOnce.Do(func() { close(firstWave) })
					}
					<-gate
					inFlight.Add(-1)
					resumed.Add(1)
					sendReply(msgID, map[string]any{"thread": map[string]any{
						"id": tid, "cwd": home,
						"status": map[string]any{"type": "idle", "activeFlags": []string{}},
					}})
				}()
			default:
				sendReply(json.RawMessage(m.ID), map[string]any{})
			}
		}
	}))
	t.Cleanup(srv.Close)

	_ = connectFixtureEndpoint(t, n, home, "daemon", "ws"+strings.TrimPrefix(srv.URL, "http"))

	for i, tid := range ids {
		seedLiveAgent(n, tid, host.Agent{
			Agent:       "codex",
			PaneID:      fmt.Sprintf("w1:p%d", i+1),
			Cwd:         home,
			AgentStatus: proto.StatusIdle,
		})
	}

	counting.Store(true)
	n.joinCodexPanes(context.Background())

	select {
	case <-firstWave:
	case <-time.After(5 * time.Second):
		close(gate)
		t.Fatal("timed out waiting for first wave of joins")
	}
	// Let any excess goroutines (in unthrottled code) hit thread/resume before releasing the gate,
	// without sleeping: wait until either >4 arrive or a single short timer expires on throttled code.
	release := time.NewTimer(25 * time.Millisecond)
	defer release.Stop()
	<-release.C
	close(gate)

	waitFor(t, "all 300 Codex panes joined", func() bool {
		return resumed.Load() == totalThreads
	})

	if got := maxInFlight.Load(); got > 4 {
		t.Fatalf("max concurrent background joins = %d, want <= 4", got)
	}
	// 300 threads with page size 100 is 3 RPC pages for one shared loaded-list query (allow at most 1 refresh overlap = 6).
	if lists := listCallsDuringJoin.Load(); lists > 6 {
		t.Fatalf("thread/loaded/list calls during 300 joins = %d, want <= 6 (shared paginated query)", lists)
	}
}

// Failed background joins back off and reset on success. The capped
// exponential-backoff arithmetic and deterministic jitter are covered black
// box by codexdaemon.TestBackoffCapsAndJitters.
func TestCodexDaemonJoinBackoffStateResetsOnSuccess(t *testing.T) {
	var cx codexCards
	now := time.Now()
	if !cx.joins.Start("t1", now, codexJoinRetry) {
		t.Fatal("initial Start returned false")
	}
	cx.joins.End("t1", context.DeadlineExceeded, now, codexJoinRetry, codexJoinRetryMax)
	if cx.joins.Start("t1", now, codexJoinRetry) {
		t.Fatal("Start succeeded immediately during backoff")
	}
	fails, busy, nextAt := cx.joins.State("t1")
	if fails != 1 || busy || nextAt.Sub(now) <= 10*time.Second {
		t.Fatalf("unexpected join state after first failure: fails=%d busy=%v wait=%v", fails, busy, nextAt.Sub(now))
	}
	retryAt := nextAt.Add(time.Second)
	if !cx.joins.Start("t1", retryAt, codexJoinRetry) {
		t.Fatal("Start did not retry after backoff elapsed")
	}
	cx.joins.End("t1", nil, retryAt, codexJoinRetry, codexJoinRetryMax)
	afterFails, afterBusy, afterNext := cx.joins.State("t1")
	if afterFails != 0 || afterBusy || !afterNext.IsZero() || cx.joins.Note("t1") != "" {
		t.Fatalf("successful join did not reset backoff state: fails=%d busy=%v nextAt=%v note=%q", afterFails, afterBusy, afterNext, cx.joins.Note("t1"))
	}
	if !cx.joins.Start("t1", retryAt, codexJoinRetry) {
		t.Fatal("immediate re-Start after reset failed")
	}
}
