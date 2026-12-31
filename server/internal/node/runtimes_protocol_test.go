//go:build !node_shard || node_runtime

package node

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func listedRuntime(t *testing.T, n *Node, id string) (*fakeRuntime, *runtimeConn) {
	t.Helper()
	rt := dialRuntime(t, n, dshHello())
	if err := rt.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{{"session_id": id}}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "runtime listed", func() bool { return n.runtimes.ownerOf(id) != nil })
	return rt, n.runtimes.ownerOf(id)
}

func TestRuntimeSessionPublishesCoalesce(t *testing.T) {
	n, hub := runtimeNode(t)
	_, h := listedRuntime(t, n, "coalesce")
	waitFor(t, "initial list", func() bool { return len(hub.lastList()) > 0 })
	waitFor(t, "initial build finished", func() bool {
		return !n.listPush.Building()
	})
	before := n.listPush.Pushed()
	offlineCache.Lock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range 20 {
			raw := json.RawMessage(fmt.Sprintf(`{"sessions":[{"session_id":"coalesce","title":"title-%d"}]}`, i))
			n.runtimeHost.event(h, "runtime.sessions", raw)
		}
	}()
	returned := false
	select {
	case <-done:
		returned = true
	case <-time.After(time.Second):
	}
	offlineCache.Unlock()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("session events did not finish")
	}
	if !returned {
		t.Fatal("runtime.sessions blocked on session list construction")
	}
	waitFor(t, "latest list", func() bool {
		for _, s := range hub.lastList() {
			if s.SessionID == "coalesce" && s.Title == "title-19" {
				return true
			}
		}
		return false
	})
	waitFor(t, "coalesced builds finished", func() bool {
		return !n.listPush.Building()
	})
	builds := n.listPush.Pushed() - before
	if builds != 2 {
		t.Fatalf("burst built %d lists, want 2", builds)
	}
}

func TestRuntimeSessionPublishWaitsForBotmuxConfig(t *testing.T) {
	old := botmuxBin
	botmuxBin = func() string { return "/opt/botmux/bin/botmux" }
	t.Cleanup(func() { botmuxBin = old })
	w := &wireRec{}
	n, _ := runtimeNodeTapped(t, nil, w)
	_, h := listedRuntime(t, n, "configured")
	waitFor(t, "initial runtime build", func() bool {
		return n.listPush.Pushed() > 0 && !n.listPush.Building()
	})
	if got := len(w.changed()); got != 0 {
		t.Fatalf("published %d incomplete lists before botmux configuration", got)
	}
	configureNode(t, n, map[string]any{"botmux": false})
	n.runtimeHost.event(h, "runtime.sessions", json.RawMessage(`{"sessions":[{"session_id":"configured","title":"ready"}]}`))
	waitFor(t, "configured runtime list", func() bool { return len(w.changed()) > 0 })
	waitFor(t, "configured build finished", func() bool {
		return !n.listPush.Building()
	})
}

func TestRuntimeSessionPublishUsesRevs(t *testing.T) {
	w := &wireRec{}
	n, _ := runtimeNodeTapped(t, nil, w)
	_, h := listedRuntime(t, n, "revision")
	waitFor(t, "initial runtime build", func() bool {
		return n.listPush.Pushed() > 0 && !n.listPush.Building()
	})
	before := len(w.changed())
	n.runtimeHost.event(h, "runtime.sessions", json.RawMessage(`{"sessions":[{"session_id":"revision","rev":5}]}`))
	waitFor(t, "revision build finished", func() bool {
		return !n.listPush.Building()
	})
	if got := len(w.changed()); got != before {
		t.Fatalf("revision-only update sent a full list: %d -> %d", before, got)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, line := range w.lines {
		var msg struct {
			Event  string `json:"event"`
			Params struct {
				Revs map[string]int64 `json:"revs"`
			} `json:"params"`
		}
		if err := json.Unmarshal(line, &msg); err != nil {
			t.Fatal(err)
		}
		if msg.Event == "sessions.revs" && msg.Params.Revs["revision"] == 5 {
			return
		}
	}
	t.Fatal("revision-only update did not send sessions.revs")
}

func TestRuntimePublishSharesNotifyQueue(t *testing.T) {
	w := &wireRec{}
	n, _ := runtimeNodeTapped(t, nil, w)
	_, h := listedRuntime(t, n, "mixed")
	waitFor(t, "initial runtime build", func() bool {
		return n.listPush.Pushed() > 0 && !n.listPush.Building()
	})
	before := len(w.changed())
	offlineCache.Lock()
	n.publishSessionsSoon()
	n.runtimeHost.event(h, "runtime.sessions", json.RawMessage(`{"sessions":[{"session_id":"mixed","rev":5}]}`))
	n.notifySessionsSoon()
	done := n.publishSessionsSoon()
	offlineCache.Unlock()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("mixed list requests did not finish")
	}
	if got := len(w.changed()); got != before+1 {
		t.Fatalf("full-list notification lost behind runtime revisions: %d -> %d", before, got)
	}
	if n.listPush.Pushed() != 3 || n.listPush.Building() {
		t.Fatalf("mixed requests built %d lists, building=%v", n.listPush.Pushed(), n.listPush.Building())
	}
}

func TestRuntimeRewindResetsRewatchCursor(t *testing.T) {
	for _, tc := range []struct {
		name, payload string
		want          int
	}{
		{"history change", `"from_seq":20,"to_seq":5,"history":"new"`, 5},
		{"full replacement", `"from_seq":0,"to_seq":5,"history":"old"`, 5},
		{"empty replacement", `"from_seq":0,"to_seq":0,"history":"old"`, 0},
		{"omitted start", `"to_seq":5,"history":"old"`, 20},
		{"older batch", `"from_seq":5,"to_seq":6,"history":"old"`, 20},
		{"empty history", `"from_seq":5,"to_seq":6,"history":""`, 20},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, hub := runtimeNode(t)
			rt, _ := listedRuntime(t, n, "rewind")
			if _, err := nodeCall(t, n, "session.watch", map[string]any{"session_id": "rewind", "since_seq": 20}); err != nil {
				t.Fatal(err)
			}
			if err := rt.peer.Notify("session.items", json.RawMessage(`{"session_id":"rewind","from_seq":0,"to_seq":20,"history":"old","items":[]}`)); err != nil {
				t.Fatal(err)
			}
			if err := rt.peer.Notify("session.items", json.RawMessage(`{"session_id":"rewind","items":[],`+tc.payload+`}`)); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "replacement forwarded", func() bool {
				hub.mu.Lock()
				defer hub.mu.Unlock()
				return len(hub.items) == 2
			})
			if got := n.runtimes.watches.Load().Cursor("rewind"); got != tc.want {
				t.Fatalf("cursor after rewrite = %d, want %d", got, tc.want)
			}
			_ = rt.conn.Close()
			waitFor(t, "runtime gone", func() bool {
				return n.runtimes.ownerOf("rewind") == nil
			})
			next, _ := listedRuntime(t, n, "rewind")
			waitFor(t, "runtime rewatched", func() bool { return len(next.got("session.watch")) == 1 })
			var p struct {
				SinceSeq int `json:"since_seq"`
			}
			if err := json.Unmarshal(next.got("session.watch")[0], &p); err != nil {
				t.Fatal(err)
			}
			if p.SinceSeq != tc.want {
				t.Fatalf("rewatch cursor = %d, want %d", p.SinceSeq, tc.want)
			}
		})
	}
}

func TestRuntimeLatestFoldKeepsCurrentNarration(t *testing.T) {
	n, _ := runtimeNode(t)
	rt, _ := listedRuntime(t, n, "fold")
	items := []proto.Item{
		{ID: "u", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Build it"},
		{ID: "t1", Seq: 2, Role: "assistant", Kind: proto.KindThinking, Text: "First"},
		{ID: "t2", Seq: 3, Role: "assistant", Kind: proto.KindThinking, Text: "Second"},
		{ID: "t3", Seq: 4, Role: "assistant", Kind: proto.KindThinking, Text: "Third"},
		{ID: "n", Seq: 5, Role: "assistant", Kind: proto.KindText, Narration: true, Text: "Still working"},
	}
	rt.mu.Lock()
	rt.answer = func(method string, params json.RawMessage) (any, error) {
		return map[string]any{"items": items, "history": "h", "to_seq": 5}, nil
	}
	rt.mu.Unlock()
	for _, before := range []int{0, 10} {
		t.Run(fmt.Sprintf("before_%d", before), func(t *testing.T) {
			raw, err := nodeCall(t, n, "session.items", map[string]any{"session_id": "fold", "fold_work": true, "before_seq": before})
			if err != nil {
				t.Fatal(err)
			}
			var page struct {
				Items   []proto.Item `json:"items"`
				History string       `json:"history"`
				ToSeq   int          `json:"to_seq"`
			}
			if err := json.Unmarshal(raw, &page); err != nil {
				t.Fatal(err)
			}
			narration, folds := 0, 0
			for _, it := range page.Items {
				if it.Narration {
					narration++
				}
				if it.Kind == proto.KindFold {
					folds++
				}
			}
			want := 0
			if before == 0 {
				want = 1
			}
			if narration != want || folds != 1 || page.History != "h" || page.ToSeq != 5 {
				t.Fatalf("folded page = %s; want narration=%d, one fold and preserved span", raw, want)
			}
		})
	}
}

func TestRuntimeDeltaWaitsForPendingDelta(t *testing.T) {
	n, hub := runtimeNode(t)
	_, h := listedRuntime(t, n, "delta")
	n.deltaOrder.Lock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		n.runtimeEvent(h, "session.delta", json.RawMessage(`{"session_id":"delta","text":"current"}`))
	}()
	early := false
	select {
	case <-done:
		early = true
	case <-time.After(100 * time.Millisecond):
	}
	n.deltaOrder.Unlock()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("delta did not finish")
	}
	if early {
		t.Fatal("runtime delta bypassed a pending delta")
	}
	waitFor(t, "delta forwarded", func() bool {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		return len(hub.deltas) == 1
	})
}

func TestRuntimeItemsCommittedWatermarkCapsCursor(t *testing.T) {
	n, hub := runtimeNode(t)
	rt, _ := listedRuntime(t, n, "committed")
	if _, err := nodeCall(t, n, "session.watch", map[string]any{"session_id": "committed", "since_seq": 0}); err != nil {
		t.Fatal(err)
	}
	if err := rt.peer.Notify("session.items", json.RawMessage(`{"session_id":"committed","items":[],"to_seq":5,"committed_to_seq":4}`)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "committed push forwarded", func() bool {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		return len(hub.items) == 1
	})
	if got := n.hubWatches().Cursor("committed"); got != 4 {
		t.Fatalf("cursor after committed push = %d, want 4", got)
	}
	_ = rt.conn.Close()
	waitFor(t, "runtime gone", func() bool { return n.runtimes.ownerOf("committed") == nil })
	next, _ := listedRuntime(t, n, "committed")
	waitFor(t, "runtime rewatched", func() bool { return len(next.got("session.watch")) == 1 })
	var watch struct {
		SinceSeq int `json:"since_seq"`
	}
	if err := json.Unmarshal(next.got("session.watch")[0], &watch); err != nil {
		t.Fatal(err)
	}
	if watch.SinceSeq != 4 {
		t.Fatalf("rewatch since_seq = %d, want 4", watch.SinceSeq)
	}
	if err := next.peer.Notify("session.items", json.RawMessage(`{"session_id":"committed","items":[],"to_seq":5}`)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "persisted push forwarded", func() bool {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		return len(hub.items) == 2
	})
	if got := n.hubWatches().Cursor("committed"); got != 5 {
		t.Fatalf("cursor after persisted push = %d, want 5", got)
	}
}

func TestRuntimeItemsCommittedWatermarkZero(t *testing.T) {
	n, hub := runtimeNode(t)
	rt, _ := listedRuntime(t, n, "zero")
	if _, err := nodeCall(t, n, "session.watch", map[string]any{"session_id": "zero", "since_seq": 0}); err != nil {
		t.Fatal(err)
	}
	if err := rt.peer.Notify("session.items", json.RawMessage(`{"session_id":"zero","items":[],"to_seq":5,"committed_to_seq":0}`)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "zero-watermark push forwarded", func() bool {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		return len(hub.items) == 1
	})
	if got := n.hubWatches().Cursor("zero"); got != 0 {
		t.Fatalf("cursor after committed_to_seq 0 = %d, want 0", got)
	}
}

// A push read before another connection took the session over must not move the cursor its successor is asked from.
func TestRuntimeWatchReplacedConnectionCannotMoveTheCursor(t *testing.T) {
	n, _ := runtimeNode(t)
	_, old := listedRuntime(t, n, "handover")
	gen, _ := n.runtimes.ownsGen(old, "handover") // where the old connection's push was when the new one listed
	next, _ := listedRuntime(t, n, "other")
	pushRuntimeRetryList(t, next, runtimeRetryList("handover"))
	book := n.runtimes.watches.Load()
	book.Watch(n.runtimes.ownerOf("handover").serial, "handover", 20, "new", t.Context())
	if n.runtimes.acceptItems(book, old, "handover", gen, 99, "old", false) || book.Cursor("handover") != 20 {
		t.Fatalf("the replaced connection moved the cursor to %d", book.Cursor("handover"))
	}
}
