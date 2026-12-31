package assistant

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
)

func sweepDecision(base modelswitch.Execution, mutate func(*modelswitch.Execution)) modelswitch.Execution {
	current := base
	if mutate != nil {
		mutate(&current)
	}
	return current
}

func TestWarmCheckFollowsTheEffectiveExecution(t *testing.T) {
	base := modelswitch.Execution{
		Model:                   "example-model",
		Effort:                  "high",
		Fingerprint:             "fp-1",
		IsMain:                  true,
		Interactive:             true,
		SupervisionInstructions: "policy",
		StyleInstructions:       "card",
		StyleResolved:           true,
		SystemPrompt:            "prompt",
		SystemPromptResolved:    true,
		Origin:                  "user",
		CacheKeepalive:          &assistantwire.CacheKeepalive{Enabled: true, IntervalMinutes: 55, MaxRequests: 24},
	}

	for _, tc := range []struct {
		name       string
		launcher   string
		stamp      string
		decision   modelswitch.Execution
		wantForget bool
	}{
		{name: "effective decision reuses entry", launcher: "agy", stamp: "stamp-1", decision: base},
		{name: "deferred wording already effective", launcher: "agy", stamp: "stamp-1",
			decision: sweepDecision(base, func(e *modelswitch.Execution) { e.SupervisionInstructions = "policy" })},
		{name: "new supervision policy invalidates", launcher: "agy", stamp: "stamp-1",
			decision: sweepDecision(base, func(e *modelswitch.Execution) { e.SupervisionInstructions = "policy revised" }), wantForget: true},
		{name: "new model fingerprint invalidates", launcher: "agy", stamp: "stamp-1",
			decision: sweepDecision(base, func(e *modelswitch.Execution) { e.Fingerprint = "fp-2" }), wantForget: true},
		{name: "attested style card change invalidates", launcher: "agy", stamp: "stamp-1",
			decision: sweepDecision(base, func(e *modelswitch.Execution) { e.StyleInstructions = "new card" }), wantForget: true},
		{name: "unattested style change is ignored", launcher: "agy", stamp: "stamp-1",
			decision: sweepDecision(base, func(e *modelswitch.Execution) {
				e.StyleResolved = false
				e.StyleInstructions = ""
			})},
		{name: "attested system prompt change invalidates", launcher: "agy", stamp: "stamp-1",
			decision: sweepDecision(base, func(e *modelswitch.Execution) { e.SystemPrompt = "new prompt" }), wantForget: true},
		{name: "inbox origin class invalidates", launcher: "agy", stamp: "stamp-1",
			decision: sweepDecision(base, func(e *modelswitch.Execution) { e.Origin = modelswitch.OriginInbox }), wantForget: true},
		{name: "ordinary origin alias does not invalidate", launcher: "agy", stamp: "stamp-1",
			decision: sweepDecision(base, func(e *modelswitch.Execution) { e.Origin = "" })},
		{name: "visitor decision invalidates", launcher: "agy", stamp: "stamp-1",
			decision: sweepDecision(base, func(e *modelswitch.Execution) { e.Visitor = true }), wantForget: true},
		{name: "router decision invalidates", launcher: "agy", stamp: "stamp-1",
			decision: sweepDecision(base, func(e *modelswitch.Execution) { e.SessionProfile = assistantwire.SessionProfileRouter }), wantForget: true},
		{name: "launcher change invalidates", launcher: "other", stamp: "stamp-1", decision: base, wantForget: true},
		{name: "catalog stamp change invalidates", launcher: "agy", stamp: "stamp-2", decision: base, wantForget: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := NewWarmPool()
			pool.Put("s1", &fakeWarmProxy{}, "agy", base, tc.stamp)
			checks := pool.Checks()
			if len(checks) != 1 || len(pool.Checks()) != 0 {
				t.Fatal("a conversation is looked at once at a time")
			}
			if got := checks[0].Serves(tc.launcher, "stamp-1", tc.decision); got == tc.wantForget {
				t.Fatalf("serves %v", got)
			}
			checks[0].Done()
			if len(pool.Checks()) != 1 {
				t.Fatal("a look that ended keeps the next one out")
			}
		})
	}
}

// A proxy with nothing left to repeat goes with the look that finds it so; one put in its place meanwhile stays.
func TestWarmCheckLetsAnEmptyProxyGo(t *testing.T) {
	pool := NewWarmPool()
	pool.Put("s1", &fakeWarmProxy{discarded: true}, "agy", modelswitch.Execution{}, "stamp")
	check := pool.Checks()[0]
	next := &fakeWarmProxy{discarded: true}
	pool.Put("s1", next, "agy", modelswitch.Execution{}, "stamp")
	if check.Done(); pool.Proxy("s1") != WarmProxy(next) {
		t.Fatal("the look at the old proxy took the new one")
	}
	if pool.Checks()[0].Done(); pool.Proxy("s1") != nil {
		t.Fatal("an empty proxy stays")
	}
}

func TestEffectiveCacheWarmExecutionFoldsTurnValues(t *testing.T) {
	base := modelswitch.Execution{
		Model:                   "model",
		Fingerprint:             "fp",
		SupervisionInstructions: "request policy",
		StyleInstructions:       "request card",
		SystemPrompt:            "request prompt",
		StyleResolved:           true,
		SystemPromptResolved:    true,
		CacheKeepalive:          &assistantwire.CacheKeepalive{Enabled: true},
	}
	got := EffectiveCacheWarmExecution(base, "stored policy", "stored card", "resolved prompt")
	if got.SupervisionInstructions != "stored policy" ||
		got.StyleInstructions != "stored card" ||
		got.SystemPrompt != "resolved prompt" {
		t.Fatalf("effective layers not folded: %+v", got)
	}
	// Identity and dynamic fields survive; attestation stays as the request made it.
	if got.Model != base.Model || got.Fingerprint != base.Fingerprint ||
		got.CacheKeepalive != base.CacheKeepalive ||
		!got.StyleResolved || !got.SystemPromptResolved {
		t.Fatalf("unrelated execution fields changed: %+v", got)
	}
	// The folded execution compares equal to an entry bound with the same effective values.
	if !modelswitch.SameCacheWarmExecution(got, got) {
		t.Fatal("effective execution must match its own bound entry")
	}
}
