//go:build !assistant_shard || assistant_cards_views

package assistant

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/ownconfig"
	"github.com/nwverse/persona/server/internal/assistant/privacy"
)

// infoTagExitBudget resolves the manager.json override carried by the hello, falling back to the mutable package
// budget (the built-in default tests compress). Out-of-range or absent values keep the fallback.
func TestInfoTagExitBudgetResolution(t *testing.T) {
	ctx := context.Background()
	orig := infoTagExitTimeout
	t.Cleanup(func() { infoTagExitTimeout = orig })
	infoTagExitTimeout = defaultInfoTagExitTimeout

	if got := (&Service{}).infoTagExitBudget(ctx); got != defaultInfoTagExitTimeout {
		t.Fatalf("nil hub budget = %s, want default %s", got, defaultInfoTagExitTimeout)
	}

	f := newFakeHub()
	s := &Service{hub: f}
	if got := s.infoTagExitBudget(ctx); got != defaultInfoTagExitTimeout {
		t.Fatalf("unset hello budget = %s, want default %s", got, defaultInfoTagExitTimeout)
	}

	f.setHello(func(h *Hello) { h.Assistant.InfoTagExitTimeoutSeconds = ptr(12) })
	if got := s.infoTagExitBudget(ctx); got != 12*time.Second {
		t.Fatalf("hello override budget = %s, want 12s", got)
	}

	for _, secs := range []int{0, -1, ownconfig.InfoTagExitTimeoutMinSeconds - 1, ownconfig.InfoTagExitTimeoutMaxSeconds + 1} {
		f.setHello(func(h *Hello) { h.Assistant.InfoTagExitTimeoutSeconds = ptr(secs) })
		if got := s.infoTagExitBudget(ctx); got != defaultInfoTagExitTimeout {
			t.Fatalf("out-of-range hello value %d resolved to %s, want default %s", secs, got, defaultInfoTagExitTimeout)
		}
	}

	// A valid boundary value is honoured.
	f.setHello(func(h *Hello) { h.Assistant.InfoTagExitTimeoutSeconds = ptr(ownconfig.InfoTagExitTimeoutMaxSeconds) })
	if got := s.infoTagExitBudget(ctx); got != time.Duration(ownconfig.InfoTagExitTimeoutMaxSeconds)*time.Second {
		t.Fatalf("max boundary budget = %s", got)
	}
}

// The built-in default is unchanged at 3s: shipping the knob must not alter behavior unless manager.json sets it.
// It also stays under ai.MinNormalTimeoutBudget so a default-budget deadline is still logged timeout_fallback and
// exempt from failure/circuit accounting.
func TestDefaultInfoTagExitTimeoutStaysThreeSeconds(t *testing.T) {
	if defaultInfoTagExitTimeout != 3*time.Second || infoTagExitTimeout != 3*time.Second {
		t.Fatalf("default must stay 3s for a zero-behavior-change rollout, got const=%s var=%s", defaultInfoTagExitTimeout, infoTagExitTimeout)
	}
	if defaultInfoTagExitTimeout >= ai.MinNormalTimeoutBudget {
		t.Fatalf("default %s must be < %s to keep timeout_fallback accounting", defaultInfoTagExitTimeout, ai.MinNormalTimeoutBudget)
	}
}

type infoTagTimeoutProbe struct{ timedOut bool }

func (p *infoTagTimeoutProbe) VisitTagged()   { p.timedOut = false }
func (p *infoTagTimeoutProbe) VisitTimedOut() { p.timedOut = true }

// A slow fake model: a compressed package budget times out, while the hello's manager.json override extends the
// budget enough for the same call to tag successfully. This pins the config wiring end to end.
func TestInfoTagExitBudgetConfigChangesOutcome(t *testing.T) {
	orig := infoTagExitTimeout
	t.Cleanup(func() { infoTagExitTimeout = orig })
	infoTagExitTimeout = 80 * time.Millisecond

	t.Run("compressed default times out", func(t *testing.T) {
		s, f, _ := infoUseService(t)
		f.mu.Lock()
		f.infoTagModelDelay = 250 * time.Millisecond
		f.mu.Unlock()
		_, tag := s.exitUseTagged(context.Background(), "unique slow text alpha", "qa-plain-1", "qa-plain")
		p := &infoTagTimeoutProbe{}
		tag.Accept(p)
		if !p.timedOut {
			t.Fatal("the 80ms budget should time out against a 250ms model")
		}
	})

	t.Run("hello override lets it complete", func(t *testing.T) {
		s, f, _ := infoUseService(t)
		f.mu.Lock()
		f.infoTagModelDelay = 250 * time.Millisecond
		f.mu.Unlock()
		f.setHello(func(h *Hello) { h.Assistant.InfoTagExitTimeoutSeconds = ptr(1) })
		_, tag := s.exitUseTagged(context.Background(), "unique slow text beta", "qa-plain-1", "qa-plain")
		p := &infoTagTimeoutProbe{}
		tag.Accept(p)
		if p.timedOut {
			t.Fatal("the 1s hello budget should let the 250ms model answer")
		}
	})
}

var _ privacy.TagVisitor = (*infoTagTimeoutProbe)(nil)
