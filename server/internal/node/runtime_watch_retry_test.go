//go:build !node_shard || node_runtime

package node

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/runtimereg"
	"github.com/nwverse/persona/server/internal/proto"
)

const runtimeRetrySession = "watch-retry"

func runtimeRetryList(id string) map[string]any {
	return map[string]any{"sessions": []map[string]any{{"session_id": id, "status": "working"}}}
}

// pushRuntimeRetryList waits until the runtime has taken the list in. The watch RPC itself is asynchronous.
func pushRuntimeRetryList(t *testing.T, host *fakeRuntime, list map[string]any) {
	t.Helper()
	_ = host.peer.Notify("runtime.sessions", list)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = host.peer.Call(ctx, "runtime.package", map[string]any{"name": "-"}, &struct{}{})
}

func runtimeRetryConn(n *Node) *runtimeConn {
	n.runtimes.mu.Lock()
	defer n.runtimes.mu.Unlock()
	return n.runtimes.byRuntime("dsh")
}

// automaticRetryWatch establishes a hub watch on one real runtime connection, then replaces that connection. Its next
// list makes takeSessionList start an automatic watch on the new connection.
func automaticRetryWatch(t *testing.T) (*Node, *runtimeHub, *fakeRuntime) {
	t.Helper()
	n, hub := runtimeNode(t)
	first := dialRuntime(t, n, dshHello())
	pushRuntimeRetryList(t, first, runtimeRetryList(runtimeRetrySession))
	runtimeSessionCall(t, hub, "session.watch", map[string]any{"session_id": runtimeRetrySession, "since_seq": 7})
	if got := len(first.got("session.watch")); got != 1 {
		t.Fatalf("initial watch calls = %d, want 1", got)
	}
	_ = first.conn.Close()
	waitFor(t, "the first runtime to leave", func() bool { return runtimeGone(n, "dsh") })
	second := dialRuntime(t, n, dshHello())
	return n, hub, second
}

// waitForAutomaticWatchFailure waits until the asynchronous caller has cleared the failed attempt. The old implementation
// never clears it, so the next list exposes the bug.
func waitForAutomaticWatchFailure(t *testing.T, n *Node, h *runtimeConn, id string) {
	waitFor(t, "the automatic watch failure to clear its registration", func() bool { return !n.runtimes.watches.Load().On(h.serial, id) })
}

type watchFailureLog chan struct{}

func (c watchFailureLog) Write(line []byte) (int, error) {
	if strings.Contains(string(line), ": watch ") {
		c <- struct{}{}
	}
	return len(line), nil
}

// runtimeRetryWatchFailed tells when the next failed automatic watch is dealt with: the node logs it once it has
// released the attempt.
func runtimeRetryWatchFailed(n *Node) <-chan struct{} {
	failed := make(watchFailureLog, 1)
	n.logger.SetOutput(failed)
	return failed
}

func TestRuntimeWatchRetriesAfterTransientError(t *testing.T) {
	n, hub, host := automaticRetryWatch(t)
	var calls atomic.Int32
	host.mu.Lock()
	host.answer = func(method string, params json.RawMessage) (any, error) {
		if method == "session.watch" && calls.Add(1) == 1 {
			return nil, errors.New("transient watch failure")
		}
		return map[string]any{"ok": true}, nil
	}
	host.mu.Unlock()
	h := runtimeRetryConn(n)

	pushRuntimeRetryList(t, host, runtimeRetryList(runtimeRetrySession))
	waitFor(t, "the failed automatic watch", func() bool { return len(host.got("session.watch")) == 1 })
	waitForAutomaticWatchFailure(t, n, h, runtimeRetrySession)
	pushRuntimeRetryList(t, host, runtimeRetryList(runtimeRetrySession))
	waitFor(t, "exactly one retry after the next list", func() bool { return len(host.got("session.watch")) == 2 })

	// A successful retry changes no registration state, so an unchanged list does not start a third call.
	pushRuntimeRetryList(t, host, runtimeRetryList(runtimeRetrySession))
	if got := len(host.got("session.watch")); got != 2 {
		t.Fatalf("watch calls after the successful retry and an unchanged list = %d, want 2", got)
	}
	for _, raw := range host.got("session.watch") {
		var p struct {
			SinceSeq int `json:"since_seq"`
		}
		_ = json.Unmarshal(raw, &p)
		if p.SinceSeq != 7 {
			t.Fatalf("watch resumed from %d, want 7", p.SinceSeq)
		}
	}

	_ = host.peer.Notify("session.items", map[string]any{"session_id": runtimeRetrySession, "to_seq": 8,
		"items": []proto.Item{{ID: "retry-live", Seq: 8, Role: "assistant", Kind: proto.KindText, Text: "live after retry"}}})
	waitFor(t, "a live item after the retry", func() bool {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		for _, raw := range hub.items {
			if strings.Contains(string(raw), "live after retry") {
				return true
			}
		}
		return false
	})
}

func TestRuntimeWatchPendingAttemptFencesOlderFailure(t *testing.T) {
	n, hub, host := automaticRetryWatch(t)
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	host.mu.Lock()
	host.answer = func(method string, params json.RawMessage) (any, error) {
		if method != "session.watch" {
			return map[string]any{"ok": true}, nil
		}
		if calls.Add(1) == 1 {
			close(started)
			<-release
			return nil, errors.New("older attempt failed")
		}
		return map[string]any{"ok": true}, nil
	}
	host.mu.Unlock()
	h := runtimeRetryConn(n)

	pushRuntimeRetryList(t, host, runtimeRetryList(runtimeRetrySession))
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out holding the first automatic watch")
	}
	for range 3 {
		pushRuntimeRetryList(t, host, runtimeRetryList(runtimeRetrySession))
	}
	if got := len(host.got("session.watch")); got != 1 {
		t.Fatalf("lists while attempt A was pending produced %d calls, want 1", got)
	}

	// B is an explicit, newer watch. It completes before A fails, so A must not clear B's registration.
	runtimeSessionCall(t, hub, "session.watch", map[string]any{"session_id": runtimeRetrySession, "since_seq": 11})
	if got := len(host.got("session.watch")); got != 2 {
		t.Fatalf("newer explicit watch calls = %d, want 2", got)
	}
	failed := runtimeRetryWatchFailed(n)
	close(release)
	<-failed
	if !n.runtimes.watches.Load().On(h.serial, runtimeRetrySession) {
		t.Fatal("stale attempt A failure cleared successful attempt B")
	}
	pushRuntimeRetryList(t, host, runtimeRetryList(runtimeRetrySession))
	if got := len(host.got("session.watch")); got != 2 {
		t.Fatalf("stale attempt A failure scheduled %d total calls, want 2", got)
	}
}

func TestRuntimeWatchDirectFailureRetriesOnNextList(t *testing.T) {
	for _, withTranscript := range []bool{false, true} {
		name := "ordinary"
		if withTranscript {
			name = "transcript"
		}
		t.Run(name, func(t *testing.T) {
			n, hub := runtimeNode(t)
			host := dialRuntime(t, n, paseoHello())
			row := map[string]any{"session_id": "direct-watch-retry", "status": "working"}
			if withTranscript {
				sdkTranscript(t, n, sdkSession, "before the watch")
				row["transcript"] = sdkSession
				row["agent"] = "claude"
			}
			pushRuntimeRetryList(t, host, map[string]any{"sessions": []map[string]any{row}})
			var fail atomic.Bool
			fail.Store(true)
			host.mu.Lock()
			host.answer = func(method string, params json.RawMessage) (any, error) {
				if method == "session.watch" && fail.CompareAndSwap(true, false) {
					return nil, errors.New("direct watch failure")
				}
				return map[string]any{"ok": true}, nil
			}
			host.mu.Unlock()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			err := hub.nodePeer.Call(ctx, "session.watch", map[string]any{"session_id": "direct-watch-retry", "since_seq": 3}, nil)
			cancel()
			if withTranscript && err != nil {
				t.Fatalf("a transcript watch keeps its transcript subscription after a runtime error: %v", err)
			}
			if !withTranscript && err == nil {
				t.Fatal("an ordinary direct watch did not report the runtime error")
			}
			if got := len(host.got("session.watch")); got != 1 {
				t.Fatalf("direct watch calls = %d, want 1", got)
			}
			pushRuntimeRetryList(t, host, map[string]any{"sessions": []map[string]any{row}})
			waitFor(t, "the direct watch retry", func() bool { return len(host.got("session.watch")) == 2 })
		})
	}
}

func TestRuntimeWatchTakenOverFailureRetriesOnNextList(t *testing.T) {
	n, hub := runtimeNode(t)
	sdkTranscript(t, n, sdkSession, "where we left off")
	if err := n.useEngine(context.Background(), proto.EnginePaseo); err != nil {
		t.Fatal(err)
	}
	host := dialRuntime(t, n, paseoEngineHello())
	row := map[string]any{"session_id": sdkSession, "transcript": sdkSession, "agent": "claude", "status": "working", "cwd": "/w/app"}
	var fail atomic.Bool
	fail.Store(true)
	host.mu.Lock()
	host.answer = func(method string, params json.RawMessage) (any, error) {
		switch method {
		case "session.start":
			return map[string]any{"session": row}, nil
		case "session.watch":
			if fail.CompareAndSwap(true, false) {
				return nil, errors.New("takeover watch failure")
			}
		}
		return map[string]any{"ok": true}, nil
	}
	host.mu.Unlock()
	waitFor(t, "listed offline", func() bool { freshOffline(); return listed(t, n)[sdkSession].Status == proto.StatusOffline })
	runtimeSessionCall(t, hub, "session.watch", map[string]any{"session_id": sdkSession, "since_seq": 0})
	if _, err := nodeCall(t, n, "session.send", map[string]any{"session_id": sdkSession, "text": "carry on"}); err != nil {
		t.Fatal(err)
	}
	if got := len(host.got("session.watch")); got != 1 {
		t.Fatalf("takeover watch calls = %d, want 1", got)
	}
	pushRuntimeRetryList(t, host, map[string]any{"sessions": []map[string]any{row}})
	waitFor(t, "the takeover watch retry", func() bool { return len(host.got("session.watch")) == 2 })
}

func TestRuntimeWatchTranscriptMovedFailureRetriesOnNextList(t *testing.T) {
	n, hub := runtimeNode(t)
	host := dialRuntime(t, n, paseoHello())
	row := map[string]any{"session_id": "moved-watch-retry", "transcript": sdkSession, "agent": "claude", "status": "working"}
	list := map[string]any{"sessions": []map[string]any{row}}
	pushRuntimeRetryList(t, host, list)
	runtimeSessionCall(t, hub, "session.watch", map[string]any{"session_id": "moved-watch-retry", "since_seq": 0})
	if got := len(host.got("session.watch")); got != 1 {
		t.Fatalf("initial watch calls = %d, want 1", got)
	}
	n.runtimes.mu.Lock()
	h := n.runtimes.byRuntime("paseo")
	n.runtimes.mu.Unlock()

	sdkTranscript(t, n, sdkSession, "the transcript exists now")
	var fail atomic.Bool
	fail.Store(true)
	host.mu.Lock()
	host.answer = func(method string, params json.RawMessage) (any, error) {
		if method == "session.watch" && fail.CompareAndSwap(true, false) {
			return nil, errors.New("moved transcript watch failure")
		}
		return map[string]any{"ok": true}, nil
	}
	host.mu.Unlock()
	pushRuntimeRetryList(t, host, list)
	waitFor(t, "the moved transcript watch", func() bool { return len(host.got("session.watch")) == 2 })
	waitForAutomaticWatchFailure(t, n, h, "moved-watch-retry")
	pushRuntimeRetryList(t, host, list)
	waitFor(t, "the moved transcript watch retry", func() bool { return len(host.got("session.watch")) == 3 })
	calls := host.got("session.watch")
	var p map[string]any
	_ = json.Unmarshal(calls[len(calls)-1], &p)
	if p["transcript"] != true {
		t.Fatalf("retry did not preserve transcript mode: %v", p)
	}
}

func TestReviewRuntimeWatchFailureDuringOwnershipGap(t *testing.T) {
	n, _, host := automaticRetryWatch(t)
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	host.mu.Lock()
	host.answer = func(method string, params json.RawMessage) (any, error) {
		if method == "session.watch" && calls.Add(1) == 1 {
			close(started)
			<-release
			return nil, errors.New("watch failed while unlisted")
		}
		return map[string]any{"ok": true}, nil
	}
	host.mu.Unlock()

	pushRuntimeRetryList(t, host, runtimeRetryList(runtimeRetrySession))
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out holding automatic watch")
	}
	// The session can briefly disappear while its automatic watch is still pending. The failed RPC belongs to this
	// same live connection, so listing the session again must retry it even though ownership was empty at the error.
	pushRuntimeRetryList(t, host, map[string]any{"sessions": []map[string]any{}})
	failed := runtimeRetryWatchFailed(n)
	close(release)
	<-failed
	pushRuntimeRetryList(t, host, runtimeRetryList(runtimeRetrySession))
	waitFor(t, "retry when the same connection lists the session again", func() bool {
		return len(host.got("session.watch")) == 2
	})
}

// The first list of a new connection may also say that the conversation is in a transcript now. That is one request,
// and it is made even when the hub connection the watch came from is gone.
func TestRuntimeWatchMovedOnFirstListAsksOnce(t *testing.T) {
	for _, gone := range []bool{false, true} {
		n, hub := runtimeNode(t)
		first := dialRuntime(t, n, paseoHello())
		row := map[string]any{"session_id": "moved-first", "agent": "claude", "status": "working"}
		list := map[string]any{"sessions": []map[string]any{row}}
		pushRuntimeRetryList(t, first, list)
		watch := map[string]any{"session_id": "moved-first", "since_seq": 7}
		if !gone {
			runtimeSessionCall(t, hub, "session.watch", watch)
		} else if _, err := nodeCall(t, n, "session.watch", watch); err != nil { // its context ends with the call
			t.Fatal(err)
		}
		_ = first.conn.Close()
		waitFor(t, "the first runtime to leave", func() bool { return runtimeGone(n, "paseo") })
		sdkTranscript(t, n, sdkSession, "written meanwhile")
		row["transcript"] = sdkSession
		next := dialRuntime(t, n, paseoHello())
		pushRuntimeRetryList(t, next, list)
		waitFor(t, "the new connection's watch", func() bool { return len(next.got("session.watch")) > 0 })
		pushRuntimeRetryList(t, next, list)
		if calls := next.got("session.watch"); len(calls) != 1 || !strings.Contains(string(calls[0]), `"transcript":true`) {
			t.Fatalf("hub connection gone %v: asked with %s, want one request for the live text", gone, calls)
		}
	}
}

// switchingEndpoint is a hub connection replaced while a list is taken in for it, once the list was bound to it.
type switchingEndpoint struct {
	*Node
	replace func()
}

func (e switchingEndpoint) foundTranscripts(m map[string]string) map[string]string {
	e.replace()
	return m
}

func TestRuntimeListForReplacedHubLeavesTheNextWatches(t *testing.T) {
	old, _ := testNode(t)
	next, _ := testNode(t)
	rh, h, _ := runtimePush(t, 0)
	var book *runtimereg.Watches
	var attempt runtimereg.Attempt
	rh.attach(switchingEndpoint{old, func() {
		rh.attach(next)
		book = rh.reg.watches.Load()
		attempt, _ = book.Watch(h.serial, "watched", 5, "", t.Context())
		book.ShowLive(h.serial, "watched", proto.SessionLive{Verb: "Working"})
		book.Watch(h.serial+1, "due", 6, "", t.Context()) // on another connection: h is still to be asked
	}})
	rh.event(h, "runtime.sessions", json.RawMessage(`{"sessions":[{"session_id":"watched","status":"done","transcript":"`+sdkSession+`"},{"session_id":"due"}]}`))
	if rh.reg.ownerOf("watched") != h {
		t.Fatal("the list's rows were not taken in")
	}
	if since, _, ok := attempt.Request(); !ok || since != 5 || book.LiveFrom()["watched"] != h.serial || book.On(h.serial, "due") {
		t.Fatalf("the replaced hub's list changed the next one's watches: request %d %v, live from %v, due asked %v", since, ok, book.LiveFrom(), book.On(h.serial, "due"))
	}
}

func TestRuntimeWatchMovedAfterItsHubWentIsNotAsked(t *testing.T) {
	n, _ := testNode(t)
	rh, h, _ := runtimePush(t, 0)
	rh.attach(n)
	parent, cancel := context.WithCancel(t.Context())
	book, rows := rh.reg.watches.Load(), []proto.Session{{SessionID: "moved"}}
	attempt, _ := book.Watch(h.serial, "moved", 7, "", parent)
	rewatch, _ := rh.reg.takeSessionList(h, rows, agyRowExtras{}, nil, book)
	cancel() // after the list was taken in, before what moved in it is followed
	n.publishRuntimeList(h, nil, rows, []string{"moved"}, rewatch, nil)
	if _, _, ok := attempt.Request(); !ok {
		t.Fatal("asked again for a hub connection that is gone")
	}
}
