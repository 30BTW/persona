package rulebooks

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type materializeTestHost struct {
	fakeHost
	mu      sync.Mutex
	nodeErr error
	calls   []assistantwire.ViewMaterializeRequest
}

func (h *materializeTestHost) Running() bool { return true }

func (h *materializeTestHost) NodeCall(_ context.Context, _ string, _ string, params any, _ any) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.nodeErr != nil {
		return h.nodeErr
	}
	if req, ok := params.(assistantwire.ViewMaterializeRequest); ok {
		h.calls = append(h.calls, req)
	}
	return nil
}

func (h *materializeTestHost) callCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.calls)
}

func TestRulebookViewChangedTimerDoesNotDeleteReplacedTimer(t *testing.T) {
	old := rulebookViewDebounce
	rulebookViewDebounce = 15 * time.Millisecond
	t.Cleanup(func() { rulebookViewDebounce = old })

	h := &materializeTestHost{fakeHost: fakeHost{FakeBase: platformtest.NewBase(t)}}
	c := New(h)
	pushes := make(chan string, 4)
	c.UseViewPush(func(_ context.Context, slug, reason string, _ bool) {
		pushes <- slug + ":" + reason
	})

	c.rulebookViewChanged("team-rules")

	// Hold views.mu across the first timer's expiry so its callback blocks on v.mu.Lock(),
	// then replace v.timers["team-rules"] with a newer timer (as materializeRulebookNow + a new write do).
	c.views.mu.Lock()
	waitFired := time.NewTimer(35 * time.Millisecond)
	<-waitFired.C
	waitFired.Stop()
	replacement := time.NewTimer(time.Hour)
	defer replacement.Stop()
	c.views.timers["team-rules"] = replacement
	c.views.mu.Unlock()

	waitSettle := time.NewTimer(30 * time.Millisecond)
	<-waitSettle.C
	waitSettle.Stop()

	c.views.mu.Lock()
	current := c.views.timers["team-rules"]
	c.views.mu.Unlock()
	if current != replacement {
		t.Fatalf("stale debounce callback deleted replacement timer: got %v, want %v", current, replacement)
	}
	select {
	case got := <-pushes:
		t.Fatalf("stale debounce callback pushed after replacement: %s", got)
	default:
	}

	// A follow-up rulebookViewChanged stops the replacement timer and delivers exactly one debounced push.
	c.rulebookViewChanged("team-rules")
	select {
	case got := <-pushes:
		if got != "team-rules:change" {
			t.Fatalf("push = %q, want team-rules:change", got)
		}
	case <-time.After(time.Second):
		t.Fatal("replacement debounced push did not fire")
	}
}

func TestSendRulebookViewClearsPendingOnSuccessAndSentOnFailure(t *testing.T) {
	cfg := exampleRulebook()
	cfg.Slug = "team-rules"
	cfg.Materialize = assistantwire.RulebookMaterialize{Enabled: true, MachineID: "box-1", TargetSlug: "team-view"}

	h := &materializeTestHost{
		fakeHost: fakeHost{
			FakeBase:  platformtest.NewBase(t),
			installed: true,
			rulebooks: []assistantwire.RulebookConfig{cfg},
		},
	}
	c := New(h)
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	entries := []proto.AssistantEntry{exampleRule("e-1", "style", "concise", 1, "Be concise.")}

	// 1. Initial push succeeds and records v.sent["team-rules"].
	c.sendRulebookView(t.Context(), cfg, entries, now, rulebookViewChange, true)
	if h.callCount() != 1 {
		t.Fatalf("initial call count = %d, want 1", h.callCount())
	}

	// 2. Subsequent forced push fails offline: must queue pending AND clear stale v.sent[slug].
	h.mu.Lock()
	h.nodeErr = apierr.ErrOffline
	h.mu.Unlock()
	c.sendRulebookView(t.Context(), cfg, entries, now, rulebookViewChange, true)

	c.views.mu.Lock()
	_, sentStillSet := c.views.sent["team-rules"]
	_, pendingBox1 := c.views.pending["box-1"]["team-rules"]
	c.views.mu.Unlock()
	if sentStillSet {
		t.Fatal("offline sendRulebookView must clear stale views.sent[slug]")
	}
	if !pendingBox1 {
		t.Fatal("offline sendRulebookView must record views.pending[box-1][team-rules]")
	}

	// 3. Node comes back online and ViewLoop/sendRulebookView succeeds (even on a new target machine):
	// must clear stale pending entries across machines so a subsequent reconnect does not redundantly push.
	h.mu.Lock()
	h.nodeErr = nil
	h.mu.Unlock()
	cfgMoved := cfg
	cfgMoved.Materialize.MachineID = "box-2"
	c.sendRulebookView(t.Context(), cfgMoved, entries, now, rulebookViewExpiry, false)
	if h.callCount() != 2 {
		t.Fatalf("recovery call count = %d, want 2", h.callCount())
	}

	c.views.mu.Lock()
	pendingLen := len(c.views.pending)
	c.views.mu.Unlock()
	if pendingLen != 0 {
		t.Fatalf("successful sendRulebookView left stale pending entries: %+v", c.views.pending)
	}
}
