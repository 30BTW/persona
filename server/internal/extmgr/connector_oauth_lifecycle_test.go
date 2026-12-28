package extmgr

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/extwire"
	"pgregory.net/rapid"
)

func TestConnectorOAuthInFlightCallbackSurvivesDeadlineAndRetainsResult(t *testing.T) {
	h := &Manager{}
	state := strings.Repeat("c", 43)
	started := make(chan struct{})
	release := make(chan struct{})

	// Register a session with a short authorization deadline, then claim its callback
	// before expiry and hold the token exchange until after the original deadline passes.
	if err := h.connectorOAuth.register(&connectorOAuthSession{
		id:      "extension:slow-oauth",
		actor:   "owner",
		state:   state,
		step:    "authorize",
		expires: time.Now().Add(time.Minute),
		prompt:  connector.Prompt{Kind: "oauth2", Step: "authorize"},
		complete: func(_ context.Context, _ map[string]string) (connector.Prompt, error) {
			close(started)
			<-release
			return connector.Prompt{Done: true, Account: "alice"}, nil
		},
	}); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	var cbRes extwire.LoopbackAuthCallbackResult
	var cbFound bool
	wg.Add(1)
	go func() {
		defer wg.Done()
		cbRes, cbFound = h.completeConnectorOAuth(context.Background(), extwire.LoopbackAuthCallbackParams{
			Token: state,
			State: wire.AuthPromptState(state),
			Code:  "code-123",
		})
	}()

	<-started

	// Simulate wall clock passing the original authorization deadline while the token exchange is still in flight.
	h.connectorOAuth.mu.Lock()
	h.connectorOAuth.sessions[state].expires = time.Now().Add(-5 * time.Second)
	h.connectorOAuth.mu.Unlock()

	// Polling while in flight must NOT prematurely mark the session expired or return an error prompt.
	inFlightPrompt, ok := h.connectorOAuth.poll("extension:slow-oauth", "owner", "authorize")
	if !ok {
		t.Fatal("in-flight session disappeared on poll past original deadline")
	}
	if inFlightPrompt.Error != "" {
		t.Fatalf("in-flight session was prematurely expired while token exchange was running: %+v", inFlightPrompt)
	}

	// Let the token exchange complete.
	close(release)
	wg.Wait()

	if !cbFound || cbRes.Outcome != extwire.LoopbackOutcomeCompleted {
		t.Fatalf("callback result = (%+v, %v), want completed", cbRes, cbFound)
	}

	// Polling immediately after completion must observe the completed result (retained for post-completion polling
	// instead of being pruned because the original authorization deadline passed during exchange).
	donePrompt, ok := h.connectorOAuth.poll("extension:slow-oauth", "owner", "authorize")
	if !ok || !donePrompt.Done || donePrompt.Account != "alice" || donePrompt.Error != "" {
		t.Fatalf("completed session lost or corrupted after crossing original deadline: prompt=%+v ok=%v", donePrompt, ok)
	}
}

func TestConnectorOAuthRejectsEmptyStateAndReplacesSameIDAtCapacity(t *testing.T) {
	store := &connectorOAuthStore{}
	if err := store.register(&connectorOAuthSession{
		id:      "empty-state",
		actor:   "owner",
		state:   "   ",
		step:    "authorize",
		expires: time.Now().Add(time.Minute),
	}); err == nil {
		t.Fatal("register accepted blank state")
	}

	for i := range 64 {
		if err := store.register(&connectorOAuthSession{
			id:      fmt.Sprintf("conn-%d", i),
			actor:   "owner",
			state:   fmt.Sprintf("%043d", i),
			step:    "authorize",
			expires: time.Now().Add(time.Minute),
		}); err != nil {
			t.Fatalf("register %d: %v", i, err)
		}
	}
	// Re-registering an already-present connector ID at capacity should replace its prior session rather than failing.
	if err := store.register(&connectorOAuthSession{
		id:      "conn-0",
		actor:   "owner",
		state:   strings.Repeat("r", 43),
		step:    "authorize",
		expires: time.Now().Add(time.Minute),
	}); err != nil {
		t.Fatalf("replacing existing connector at capacity failed: %v", err)
	}
}

func TestRapidConnectorOAuthLifecycleInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		clock := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
		var clockMu sync.Mutex
		nowFn := func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return clock
		}
		advance := func(d time.Duration) {
			clockMu.Lock()
			clock = clock.Add(d)
			clockMu.Unlock()
		}

		h := &Manager{}
		h.connectorOAuth.now = nowFn

		// Model tracks active in-flight sessions so we verify in-flight sessions
		// are never prematurely expired or dropped by prune/poll.
		type inflight struct {
			id      string
			state   string
			release chan struct{}
			done    chan struct{}
		}
		active := map[string]*inflight{}
		seq := 0
		steps := rapid.IntRange(1, 20).Draw(rt, "steps")
		for range steps {
			op := rapid.IntRange(0, 4).Draw(rt, "op")
			switch op {
			case 0: // register a session
				seq++
				id := fmt.Sprintf("conn-%d", rapid.IntRange(0, 3).Draw(rt, "id"))
				state := fmt.Sprintf("state-%037d", seq)
				ttl := time.Duration(rapid.IntRange(10, 120).Draw(rt, "ttl")) * time.Second
				err := h.connectorOAuth.register(&connectorOAuthSession{
					id:      id,
					actor:   "owner",
					state:   state,
					step:    "authorize",
					expires: nowFn().Add(ttl),
					prompt:  connector.Prompt{Kind: "oauth2", Step: "authorize"},
				})
				if err != nil {
					rt.Fatalf("register valid session failed: %v", err)
				}
				if old, ok := active[id]; ok {
					close(old.release)
					<-old.done
					delete(active, id)
				}
			case 1: // start an in-flight callback that blocks until released
				seq++
				id := fmt.Sprintf("conn-%d", rapid.IntRange(0, 3).Draw(rt, "inflight_id"))
				if old, ok := active[id]; ok {
					close(old.release)
					<-old.done
					delete(active, id)
				}
				state := fmt.Sprintf("cbst-%038d", seq)
				started := make(chan struct{})
				release := make(chan struct{})
				done := make(chan struct{})
				if err := h.connectorOAuth.register(&connectorOAuthSession{
					id:      id,
					actor:   "owner",
					state:   state,
					step:    "authorize",
					expires: nowFn().Add(30 * time.Second),
					prompt:  connector.Prompt{Kind: "oauth2", Step: "authorize"},
					complete: func(_ context.Context, _ map[string]string) (connector.Prompt, error) {
						close(started)
						<-release
						return connector.Prompt{Done: true, Account: "user-" + id}, nil
					},
				}); err != nil {
					rt.Fatalf("register inflight session failed: %v", err)
				}
				go func() {
					defer close(done)
					h.completeConnectorOAuth(context.Background(), extwire.LoopbackAuthCallbackParams{
						Token: state,
						State: wire.AuthPromptState(state),
						Code:  "code",
					})
				}()
				<-started
				active[id] = &inflight{id: id, state: state, release: release, done: done}
			case 2: // advance clock (possibly past original authorization deadlines) and poll
				advance(time.Duration(rapid.IntRange(1, 90).Draw(rt, "advance_sec")) * time.Second)
				for id := range active {
					pr, ok := h.connectorOAuth.poll(id, "owner", "authorize")
					if !ok {
						rt.Fatalf("in-flight session %s disappeared after clock advance", id)
					}
					if pr.Error != "" {
						rt.Fatalf("in-flight session %s was expired while token exchange ran: %+v", id, pr)
					}
				}
			case 3: // complete one in-flight callback and verify post-completion retention
				for id, inf := range active {
					close(inf.release)
					<-inf.done
					delete(active, id)
					pr, ok := h.connectorOAuth.poll(id, "owner", "authorize")
					if !ok || !pr.Done || pr.Account != "user-"+id || pr.Error != "" {
						rt.Fatalf("completed session %s missing or wrong immediately after finish: prompt=%+v ok=%v", id, pr, ok)
					}
					break
				}
			case 4: // cancel a connector ID
				id := fmt.Sprintf("conn-%d", rapid.IntRange(0, 3).Draw(rt, "cancel_id"))
				h.connectorOAuth.cancel(id)
				if old, ok := active[id]; ok {
					close(old.release)
					<-old.done
					delete(active, id)
				}
				if _, ok := h.connectorOAuth.poll(id, "owner", "authorize"); ok {
					rt.Fatalf("canceled session %s still visible via poll", id)
				}
			}

			// Invariant: store never exceeds loopbackAuthMaxSessions and never holds blank state.
			h.connectorOAuth.mu.Lock()
			if len(h.connectorOAuth.sessions) > loopbackAuthMaxSessions {
				n := len(h.connectorOAuth.sessions)
				h.connectorOAuth.mu.Unlock()
				rt.Fatalf("session count %d exceeded cap %d", n, loopbackAuthMaxSessions)
			}
			for key := range h.connectorOAuth.sessions {
				if strings.TrimSpace(key) == "" {
					h.connectorOAuth.mu.Unlock()
					rt.Fatal("store contains blank state key")
				}
			}
			h.connectorOAuth.mu.Unlock()
		}

		for _, inf := range active {
			close(inf.release)
			<-inf.done
		}
	})
}
