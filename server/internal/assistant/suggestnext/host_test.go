package suggestnext

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// fakeModelsHost adapts platformtest.FakeBase to models.Host for PurposeSuggestNext tests.
type fakeModelsHost struct {
	models.Host
	base *platformtest.FakeBase
}

func (h *fakeModelsHost) Store() platform.Store                         { return h.base.Store() }
func (h *fakeModelsHost) Hello(ctx context.Context) assistantwire.Hello { return h.base.Hello(ctx) }
func (h *fakeModelsHost) Lang(ctx context.Context) i18n.Lang            { return h.base.Lang(ctx) }
func (h *fakeModelsHost) Logf(format string, args ...any)               { h.base.Logf(format, args...) }
func (h *fakeModelsHost) Push(ctx context.Context, n assistantwire.Notification) {
	h.base.Push(ctx, n)
}
func (h *fakeModelsHost) Settings(context.Context) models.SettingsView {
	return models.SettingsView{}
}

// fakeHost is the suggestion's Host on the platform's fake: configurable watched / nextSuggestionsOn / models so both
// explicit closeout proposals and Hub fallback model transitions can be verified directly.
type fakeHost struct {
	*platformtest.FakeBase
	mu        sync.Mutex
	published []string
	mc        *models.Component
	watched   bool
	suggestOn bool
}

var _ Host = (*fakeHost)(nil)

// DeliveryCloseout takes a reply's record from its last "<closeout" on; the root reads the record's ownership rules.
func (h *fakeHost) DeliveryCloseout(text string) string {
	if i := strings.LastIndex(text, "<closeout"); i >= 0 {
		return text[i:]
	}
	return ""
}

func (h *fakeHost) FullItem(context.Context, string, string, string) (proto.Item, error) {
	return proto.Item{}, errors.New("no whole item in this fake")
}

func (h *fakeHost) LastTurn(items []proto.Item) []proto.Item { return items }

func (h *fakeHost) Models() *models.Component {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.mc
}

func (h *fakeHost) NextSuggestionsOn(context.Context) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.suggestOn
}

func (h *fakeHost) PublishSessions(machine string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.published = append(h.published, machine)
}

func (h *fakeHost) SessionWatched(string, string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.watched
}

func (h *fakeHost) TurnFailed(sess proto.Session) bool { return sess.TurnError != "" }

func writeOpenAISSE(w http.ResponseWriter, text string) {
	w.Header().Set("Content-Type", "text/event-stream")
	chunk, _ := json.Marshal(map[string]any{
		"choices": []map[string]any{{
			"delta":         map[string]any{"content": text},
			"finish_reason": "stop",
		}},
	})
	_, _ = w.Write([]byte("data: " + string(chunk) + "\n\ndata: [DONE]\n\n"))
}

func newModelHost(t *testing.T, handler http.HandlerFunc) (*fakeHost, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		handler(w, r)
	}))
	// Cleanup runs LIFO: CloseClientConnections runs first to unblock any handler stuck on a half-open HTTP/1.1 conn.
	t.Cleanup(srv.Close)
	t.Cleanup(srv.CloseClientConnections)

	base := platformtest.NewBase(t)
	hello := base.Hello(context.Background())
	hello.Models.AI = ai.Config{BaseURL: srv.URL, APIKey: "k", Model: "small-suggest", API: "chat"}
	base.SetHello(hello)
	h := &fakeHost{
		FakeBase:  base,
		mc:        models.New(&fakeModelsHost{base: base}),
		watched:   true,
		suggestOn: true,
	}
	return h, &hits
}

func dialogueItems(assistantText string) map[string]any {
	return map[string]any{"items": []proto.Item{
		{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Please check the build."},
		{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: assistantText},
	}}
}

// newFake is the component on a fake Host whose machine "mac" answers session.items with an agent's final record that
// offers step, and the channel that gets every call's end.
func newFake(t *testing.T, step string) (*Component, *fakeHost, chan string) {
	t.Helper()
	h := &fakeHost{FakeBase: platformtest.NewBase(t)}
	h.HandleCalls(func(_ context.Context, device, method string, _ any) (any, error) {
		if device != "mac" || method != "session.items" {
			return nil, errors.New("unexpected call " + device + " " + method)
		}
		record := "Reviewed.\n<closeout status=\"done\">\nnext: " + step + "\n</closeout>"
		return map[string]any{"items": []proto.Item{{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: record}}}, nil
	})
	c := New(h)
	ended := make(chan string, 4)
	c.nextSug.done = func(_, _, text string) { ended <- text }
	return c, h, ended
}

func waitEnd(t *testing.T, ended chan string) string {
	t.Helper()
	select {
	case text := <-ended:
		return text
	case <-time.After(5 * time.Second):
		t.Fatal("no suggestion call ended")
		return ""
	}
}

func TestTurnEndedOffersTheReportedStepUntilDropped(t *testing.T) {
	const step = "Draft the summary."
	c, h, ended := newFake(t, step)
	sess := codexSession()
	sess.Status = proto.StatusDone
	if !c.TurnEnded("mac", sess) {
		t.Fatal("no suggestion started for a finished standalone turn")
	}
	if got := waitEnd(t, ended); got != step {
		t.Fatalf("offered %q, want %q", got, step)
	}
	h.mu.Lock()
	published := append([]string(nil), h.published...)
	h.mu.Unlock()
	if len(published) != 1 || published[0] != "mac" {
		t.Fatalf("session lists told again for %v, want once for mac", published)
	}
	shown := c.Suggestions("mac")
	if r := shown["cx1"]; r.text != step || !r.proposed {
		t.Fatalf("suggestions %+v", shown)
	}
	if other := c.Suggestions("another-machine"); len(other) != 0 {
		t.Fatalf("another machine got %+v", other)
	}
	Decorate(&sess, shown, pushRisky)
	if sess.Suggestion != step || sess.SuggestionRisky {
		t.Fatalf("listed %q risky=%v", sess.Suggestion, sess.SuggestionRisky)
	}
	if !c.Drop("mac", "cx1") {
		t.Fatal("Drop found no suggestion to drop")
	}
	if len(c.Suggestions("mac")) != 0 || c.Drop("mac", "cx1") {
		t.Fatal("the dropped suggestion is still kept")
	}
}

func TestTurnEndedStartsNothingWhereTheRulesSayNo(t *testing.T) {
	failed := codexSession()
	failed.TurnError = "API Error: 500"
	sub := codexSession()
	sub.IsSubagent = true
	waiting := codexSession()
	waiting.PendingInteractions = 1
	for name, sess := range map[string]proto.Session{"failed turn": failed, "subagent": sub, "card waiting": waiting} {
		t.Run(name, func(t *testing.T) {
			c, h, ended := newFake(t, "Fix both.")
			if c.TurnEnded("mac", sess) {
				t.Fatal("a suggestion started")
			}
			select {
			case text := <-ended:
				t.Fatalf("a call ended with %q", text)
			case <-time.After(50 * time.Millisecond):
			}
			h.mu.Lock()
			published := len(h.published)
			h.mu.Unlock()
			if len(c.Suggestions("mac")) != 0 || published != 0 {
				t.Fatal("something was offered")
			}
		})
	}
}

func TestObserveSessionDefersFallbackWhileNativePendingAndCancelsOnNativeArrival(t *testing.T) {
	t.Run("native arrival while explicit closeout probe is in flight preserves explicit proposal", func(t *testing.T) {
		const step = "Publish the release notes."
		h, modelHits := newModelHost(t, func(w http.ResponseWriter, _ *http.Request) {
			writeOpenAISSE(w, "Hub fallback guess")
		})
		probeStarted := make(chan struct{}, 1)
		releaseProbe := make(chan struct{})
		h.HandleCalls(func(ctx context.Context, _, _ string, _ any) (any, error) {
			select {
			case probeStarted <- struct{}{}:
			default:
			}
			select {
			case <-releaseProbe:
				return dialogueItems("Done.\n<closeout status=\"done\">\nnext: " + step + "\n</closeout>"), nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		})
		c := New(h)
		ended := make(chan string, 4)
		c.nextSug.done = func(_, _, text string) { ended <- text }

		sess := codexSession()
		sess.Status = proto.StatusDone
		sess.SetNativeSuggestionPending(true)
		if !c.TurnEnded("mac", sess) {
			t.Fatal("TurnEnded did not start")
		}
		<-probeStarted

		// Native prediction arrives BEFORE the explicit-next read returns.
		sess.SetNativeSuggestionPending(false)
		sess.Suggestion = "Run go test"
		c.ObserveSession("mac", sess)

		// Explicit probe must NOT have been cancelled; releasing it publishes the explicit closeout offer.
		close(releaseProbe)
		if got := waitEnd(t, ended); got != step {
			t.Fatalf("explicit proposal lost when native arrived mid-probe: got %q, want %q", got, step)
		}
		if r := c.Suggestions("mac")["cx1"]; r.text != step || !r.proposed {
			t.Fatalf("stored suggestion = %+v, want proposed %q", r, step)
		}
		if modelHits.Load() != 0 {
			t.Fatalf("Hub fallback model called %d times, want 0", modelHits.Load())
		}
	})

	t.Run("native arrival while explicit probe finds no proposal skips fallback model and clears entry", func(t *testing.T) {
		h, modelHits := newModelHost(t, func(w http.ResponseWriter, _ *http.Request) {
			writeOpenAISSE(w, "Hub fallback guess")
		})
		probeStarted := make(chan struct{}, 1)
		releaseProbe := make(chan struct{})
		h.HandleCalls(func(ctx context.Context, _, _ string, _ any) (any, error) {
			select {
			case probeStarted <- struct{}{}:
			default:
			}
			select {
			case <-releaseProbe:
				return dialogueItems("All green."), nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		})
		c := New(h)
		ended := make(chan string, 4)
		c.nextSug.done = func(_, _, text string) { ended <- text }

		sess := codexSession()
		sess.Status = proto.StatusDone
		if !c.TurnEnded("mac", sess) {
			t.Fatal("TurnEnded did not start")
		}
		<-probeStarted

		sess.Suggestion = "Native prediction"
		c.ObserveSession("mac", sess)
		close(releaseProbe)
		if got := waitEnd(t, ended); got != "" {
			t.Fatalf("expected empty hub result after native arrived, got %q", got)
		}
		if len(c.Suggestions("mac")) != 0 {
			t.Fatalf("non-proposed hub entry remained: %+v", c.Suggestions("mac"))
		}
		if modelHits.Load() != 0 {
			t.Fatalf("Hub fallback model ran despite native arrival: %d hits", modelHits.Load())
		}
	})

	t.Run("native arrival cancels in-flight Hub fallback model phase", func(t *testing.T) {
		modelStarted := make(chan struct{}, 1)
		modelCanceled := make(chan struct{}, 1)
		h, modelHits := newModelHost(t, func(w http.ResponseWriter, r *http.Request) {
			// Consume the request body first so net/http's backgroundRead goroutine observes client TCP close
			// (HTTP/1.1 servers only cancel r.Context() after the body has been read).
			_, _ = io.Copy(io.Discard, r.Body)
			select {
			case modelStarted <- struct{}{}:
			default:
			}
			<-r.Context().Done()
			select {
			case modelCanceled <- struct{}{}:
			default:
			}
			w.WriteHeader(http.StatusRequestTimeout)
		})
		h.HandleCalls(func(_ context.Context, _, _ string, _ any) (any, error) {
			return dialogueItems("All green."), nil
		})
		c := New(h)
		ended := make(chan string, 4)
		c.nextSug.done = func(_, _, text string) { ended <- text }

		sess := codexSession()
		sess.Status = proto.StatusDone
		if !c.TurnEnded("mac", sess) {
			t.Fatal("TurnEnded did not start")
		}
		select {
		case <-modelStarted:
		case <-time.After(3 * time.Second):
			t.Fatal("Hub fallback model never started")
		}

		sess.Suggestion = "Run the tests"
		c.ObserveSession("mac", sess)
		if got := waitEnd(t, ended); got != "" {
			t.Fatalf("cancelled fallback published %q", got)
		}
		select {
		case <-modelCanceled:
		case <-time.After(3 * time.Second):
			t.Fatal("ObserveSession did not cancel in-flight Hub fallback model call")
		}
		if len(c.Suggestions("mac")) != 0 {
			t.Fatalf("non-proposed hub suggestion remained: %+v", c.Suggestions("mac"))
		}
		if modelHits.Load() != 1 {
			t.Fatalf("modelHits = %d, want 1", modelHits.Load())
		}
	})

	t.Run("native arrival preserves already-completed explicit closeout proposal", func(t *testing.T) {
		const step = "Draft the summary."
		c, _, ended := newFake(t, step)
		sess := codexSession()
		sess.Status = proto.StatusDone
		if !c.TurnEnded("mac", sess) {
			t.Fatal("TurnEnded did not start")
		}
		if got := waitEnd(t, ended); got != step {
			t.Fatalf("got %q, want %q", got, step)
		}
		sess.Suggestion = "Native guess"
		c.ObserveSession("mac", sess)
		if r := c.Suggestions("mac")["cx1"]; r.text != step || !r.proposed {
			t.Fatalf("explicit proposal lost after native arrived: %+v", r)
		}
	})

	t.Run("pending cleared without native suggestion triggers Hub fallback once and repeated ObserveSession does not retrigger", func(t *testing.T) {
		h, modelHits := newModelHost(t, func(w http.ResponseWriter, _ *http.Request) {
			writeOpenAISSE(w, "Run integration tests")
		})
		h.HandleCalls(func(_ context.Context, _, _ string, _ any) (any, error) {
			return dialogueItems("Build succeeded."), nil
		})
		c := New(h)
		ended := make(chan string, 4)
		c.nextSug.done = func(_, _, text string) { ended <- text }

		sess := codexSession()
		sess.Status = proto.StatusDone
		sess.SetNativeSuggestionPending(true)
		if !c.TurnEnded("mac", sess) {
			t.Fatal("TurnEnded did not start")
		}
		// Initial explicit-only probe finishes empty and keeps entry armed in awaitingNative.
		if got := waitEnd(t, ended); got != "" {
			t.Fatalf("pending turn offered %q", got)
		}
		if modelHits.Load() != 0 {
			t.Fatalf("model ran while native pending: %d hits", modelHits.Load())
		}

		// Still pending -> remains deferred.
		c.ObserveSession("mac", sess)
		if modelHits.Load() != 0 {
			t.Fatalf("model ran while still pending: %d hits", modelHits.Load())
		}

		// Pending clears with NO native suggestion -> Hub fallback triggers exactly once.
		sess.SetNativeSuggestionPending(false)
		sess.Suggestion = ""
		c.ObserveSession("mac", sess)
		if got := waitEnd(t, ended); got != "Run integration tests" {
			t.Fatalf("fallback suggestion = %q, want %q", got, "Run integration tests")
		}
		if r := c.Suggestions("mac")["cx1"]; r.text != "Run integration tests" || r.proposed {
			t.Fatalf("stored fallback = %+v", r)
		}
		if modelHits.Load() != 1 {
			t.Fatalf("modelHits = %d, want 1", modelHits.Load())
		}

		// Repeated ObserveSession calls with pending=false, Suggestion="" must NOT retrigger.
		c.ObserveSession("mac", sess)
		c.ObserveSession("mac", sess)
		if modelHits.Load() != 1 {
			t.Fatalf("repeated ObserveSession retriggered fallback: modelHits = %d", modelHits.Load())
		}
	})

	t.Run("pending cleared while explicit probe still running preserves explicit probe then falls back once if empty", func(t *testing.T) {
		for _, withExplicit := range []bool{true, false} {
			name := "empty_explicit_falls_back_once"
			if withExplicit {
				name = "explicit_wins_no_model"
			}
			t.Run(name, func(t *testing.T) {
				h, modelHits := newModelHost(t, func(w http.ResponseWriter, _ *http.Request) {
					writeOpenAISSE(w, "Fallback suggestion")
				})
				probeStarted := make(chan struct{}, 1)
				releaseProbe := make(chan struct{})
				h.HandleCalls(func(_ context.Context, _, _ string, params any) (any, error) {
					m, _ := params.(map[string]any)
					if turns, _ := m["turns"].(int); turns == 1 {
						select {
						case probeStarted <- struct{}{}:
						default:
						}
						<-releaseProbe
					}
					if withExplicit {
						return dialogueItems("Done.\n<closeout status=\"done\">\nnext: Explicit step\n</closeout>"), nil
					}
					return dialogueItems("Done."), nil
				})
				c := New(h)
				ended := make(chan string, 4)
				c.nextSug.done = func(_, _, text string) { ended <- text }

				sess := codexSession()
				sess.Status = proto.StatusDone
				sess.SetNativeSuggestionPending(true)
				if !c.TurnEnded("mac", sess) {
					t.Fatal("TurnEnded did not start")
				}
				<-probeStarted

				// Pending clears empty while explicit probe is still running.
				sess.SetNativeSuggestionPending(false)
				c.ObserveSession("mac", sess)
				close(releaseProbe)

				got := waitEnd(t, ended)
				if withExplicit {
					if got != "Explicit step" || !c.Suggestions("mac")["cx1"].proposed || modelHits.Load() != 0 {
						t.Fatalf("explicit case: got=%q stored=%+v modelHits=%d", got, c.Suggestions("mac")["cx1"], modelHits.Load())
					}
				} else {
					if got != "Fallback suggestion" || c.Suggestions("mac")["cx1"].proposed || modelHits.Load() != 1 {
						t.Fatalf("fallback case: got=%q stored=%+v modelHits=%d", got, c.Suggestions("mac")["cx1"], modelHits.Load())
					}
				}
			})
		}
	})
}

func TestObserveSessionFallbackEligibilityRejections(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(h *fakeHost, s *proto.Session)
	}{
		{"subagent (!standaloneSuggestion)", func(_ *fakeHost, s *proto.Session) { s.IsSubagent = true }},
		{"parent thread (!standaloneSuggestion)", func(_ *fakeHost, s *proto.Session) { s.ParentThreadID = "parent-1" }},
		{"at-sign child id (!standaloneSuggestion)", func(_ *fakeHost, s *proto.Session) { s.SessionID = "cx1@child" }},
		{"PendingInteractions > 0", func(_ *fakeHost, s *proto.Session) { s.PendingInteractions = 1 }},
		{"Starting", func(_ *fakeHost, s *proto.Session) { s.Starting = true }},
		{"TurnFailed", func(_ *fakeHost, s *proto.Session) { s.TurnError = "API Error: 500" }},
		{"claudeInTerminal", func(_ *fakeHost, s *proto.Session) { s.Agent = "claude"; s.PaneID = "p1" }},
		{"nonHumanSession WokeByTask", func(_ *fakeHost, s *proto.Session) { s.WokeByTask = true }},
		{"nonHumanSession origin=task", func(_ *fakeHost, s *proto.Session) { s.Origin = "task" }},
		{"nonHumanSession origin=inbox", func(_ *fakeHost, s *proto.Session) { s.Origin = "inbox" }},
		{"nonHumanSession origin=subagent", func(_ *fakeHost, s *proto.Session) { s.Origin = "subagent" }},
		{"nonHumanSession ScheduledRun", func(_ *fakeHost, s *proto.Session) {
			if s.Hierarchy == nil {
				s.Hierarchy = &proto.SessionHierarchy{}
			}
			s.Hierarchy.ScheduledRun = true
		}},
		{"nonHumanSession RuntimeDispatch", func(_ *fakeHost, s *proto.Session) {
			if s.Hierarchy == nil {
				s.Hierarchy = &proto.SessionHierarchy{}
			}
			s.Hierarchy.RuntimeDispatch = true
		}},
		{"!SessionWatched", func(h *fakeHost, _ *proto.Session) {
			h.mu.Lock()
			h.watched = false
			h.mu.Unlock()
		}},
		{"!NextSuggestionsOn", func(h *fakeHost, _ *proto.Session) {
			h.mu.Lock()
			h.suggestOn = false
			h.mu.Unlock()
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, modelHits := newModelHost(t, func(w http.ResponseWriter, _ *http.Request) {
				writeOpenAISSE(w, "Should never run")
			})
			h.HandleCalls(func(_ context.Context, _, _ string, _ any) (any, error) {
				return dialogueItems("Done."), nil
			})
			c := New(h)
			ended := make(chan string, 4)
			c.nextSug.done = func(_, _, text string) { ended <- text }

			// Arm awaitingNative with an initially eligible session.
			sess := codexSession()
			sess.Status = proto.StatusDone
			sess.SetNativeSuggestionPending(true)
			if !c.TurnEnded("mac", sess) {
				t.Fatal("TurnEnded did not start")
			}
			if got := waitEnd(t, ended); got != "" {
				t.Fatalf("unexpected initial offer %q", got)
			}

			// Mutate to become ineligible when NativeSuggestionPending clears.
			sess.SetNativeSuggestionPending(false)
			origID := sess.SessionID
			tc.mutate(h, &sess)
			if sess.SessionID != origID {
				// For @-id test, arm directly under the mutated id to verify ObserveSession's standalone guard.
				c.nextSug.mu.Lock()
				c.nextSug.m[[2]string{"mac", sess.SessionID}] = &nextSuggest{awaitingNative: true}
				c.nextSug.mu.Unlock()
			}
			c.ObserveSession("mac", sess)

			if modelHits.Load() != 0 {
				t.Fatalf("ineligible session (%s) invoked Hub fallback model %d times", tc.name, modelHits.Load())
			}
			if len(c.Suggestions("mac")) != 0 {
				t.Fatalf("ineligible session (%s) published suggestion: %+v", tc.name, c.Suggestions("mac"))
			}
			// Entry should have been cleaned up rather than staying stuck armed.
			c.nextSug.mu.Lock()
			_, kept := c.nextSug.m[[2]string{"mac", sess.SessionID}]
			c.nextSug.mu.Unlock()
			if kept {
				t.Fatalf("ineligible session (%s) leaked armed entry in book", tc.name)
			}
		})
	}
}
