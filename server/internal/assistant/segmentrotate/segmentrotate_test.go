package segmentrotate

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func TestConfigDefaultsOverridesAndValidation(t *testing.T) {
	// Zero config is disabled.
	var zero Config
	if err := zero.Validate(); err != nil {
		t.Fatalf("zero config validate: %v", err)
	}
	if p := zero.Resolve(); p.Enabled() {
		t.Fatalf("zero config should be disabled: %+v", p)
	}

	// Enabled with defaults.
	var cfg Config
	if err := json.Unmarshal([]byte(`{"enabled":true}`), &cfg); err != nil {
		t.Fatalf("unmarshal defaults: %v", err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("validate defaults: %v", err)
	}
	p := cfg.Resolve()
	if !p.Enabled() || p.IdleMinutes() != DefaultIdleMinutes || p.MinCompactions() != DefaultMinCompactions ||
		p.MaxItems() != DefaultMaxItems || p.CooldownMinutes() != DefaultCooldownMinutes ||
		p.FailureCooldown() != time.Duration(DefaultFailureCooldownMinutes)*time.Minute ||
		!p.IncludeMain() || !p.IncludeLeaders() {
		t.Fatalf("unexpected defaults: %+v", p)
	}

	// Explicit overrides including disabling one trigger.
	var custom Config
	raw := `{"enabled":true,"idle_minutes":15,"min_compactions":0,"max_items":250,"cooldown_minutes":45,"failure_cooldown_minutes":10,"include_main":false,"include_leaders":true}`
	if err := json.Unmarshal([]byte(raw), &custom); err != nil {
		t.Fatalf("unmarshal custom: %v", err)
	}
	if err := custom.Validate(); err != nil {
		t.Fatalf("validate custom: %v", err)
	}
	cp := custom.Resolve()
	if !cp.Enabled() || cp.IdleMinutes() != 15 || cp.MinCompactions() != 0 || cp.MaxItems() != 250 ||
		cp.CooldownMinutes() != 45 || cp.FailureCooldown() != 10*time.Minute || cp.IncludeMain() || !cp.IncludeLeaders() {
		t.Fatalf("unexpected custom policy: %+v", cp)
	}

	// Invalid configs fail closed.
	invalid := []string{
		`{"enabled":true,"idle_minutes":0}`,
		`{"enabled":true,"idle_minutes":20000}`,
		`{"enabled":true,"min_compactions":-1}`,
		`{"enabled":true,"max_items":-5}`,
		`{"enabled":true,"cooldown_minutes":0}`,
		`{"enabled":true,"failure_cooldown_minutes":0}`,
		`{"enabled":true,"min_compactions":0,"max_items":0}`,
		`{"enabled":true,"include_main":false,"include_leaders":false}`,
	}
	for _, s := range invalid {
		var bad Config
		if err := json.Unmarshal([]byte(s), &bad); err != nil {
			t.Fatalf("unmarshal %s: %v", s, err)
		}
		if err := bad.Validate(); err == nil {
			t.Fatalf("expected validation error for %s", s)
		}
	}
}

type fakeHost struct {
	mu         sync.Mutex
	ready      bool
	policy     Policy
	targets    []Ref
	eligible   map[Ref]ActiveSegment
	metrics    map[Ref][2]int
	probeErr   map[Ref]bool
	probeCalls map[Ref]int
	started    []string
	startHook  func(ref Ref, reason string) bool
}

func (h *fakeHost) Ready(context.Context) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.ready
}

func (h *fakeHost) Policy() Policy {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.policy
}

func (h *fakeHost) Targets(context.Context, Policy) []Ref {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]Ref(nil), h.targets...)
}

func (h *fakeHost) Eligible(_ context.Context, logical Ref, _ time.Time, _ Policy) (ActiveSegment, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	seg, ok := h.eligible[logical]
	return seg, ok
}

func (h *fakeHost) ProbeMetrics(_ context.Context, seg ActiveSegment, _ Policy) (int, int, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.probeCalls == nil {
		h.probeCalls = map[Ref]int{}
	}
	h.probeCalls[seg.Physical()]++
	if h.probeErr[seg.Physical()] {
		return 0, 0, false
	}
	m := h.metrics[seg.Physical()]
	return m[0], m[1], true
}

func (h *fakeHost) StartRotation(_ context.Context, logical Ref, _ time.Time, _ Policy, reason string) bool {
	h.mu.Lock()
	hook := h.startHook
	h.mu.Unlock()
	if hook != nil {
		return hook(logical, reason)
	}
	h.mu.Lock()
	h.started = append(h.started, logical.Session()+":"+reason)
	h.mu.Unlock()
	return true
}

func TestBookSweepThresholdsCacheCooldownBackoffAndRace(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	cRef := NewRef("server", "lead-compact")
	iRef := NewRef("server", "lead-items")
	bRef := NewRef("server", "lead-below")
	busyRef := NewRef("server", "lead-busy")
	emptyRef := NewRef("server", "lead-empty")
	errRef := NewRef("server", "lead-probe-err")

	host := &fakeHost{
		ready:   true,
		policy:  NewPolicy(true, 30, 3, 400, 60, 30, true, true),
		targets: []Ref{cRef, iRef, bRef, busyRef, emptyRef, errRef},
		eligible: map[Ref]ActiveSegment{
			cRef:     NewActiveSegment(cRef, 10, now.Add(-40*time.Minute)),
			iRef:     NewActiveSegment(iRef, 20, now.Add(-40*time.Minute)),
			bRef:     NewActiveSegment(bRef, 30, now.Add(-40*time.Minute)),
			emptyRef: NewActiveSegment(emptyRef, 40, now.Add(-40*time.Minute)),
			errRef:   NewActiveSegment(errRef, 50, now.Add(-40*time.Minute)),
		},
		metrics: map[Ref][2]int{
			cRef:     {3, 80},
			iRef:     {0, 450},
			bRef:     {1, 50},
			emptyRef: {0, 0},
		},
		probeErr: map[Ref]bool{errRef: true},
	}

	var book Book
	if got := book.Sweep(context.Background(), host, now); got != 2 {
		t.Fatalf("expected 2 rotations started, got %d (%v)", got, host.started)
	}
	if len(host.started) != 2 || host.started[0] != "lead-compact:compactions=3/3" || host.started[1] != "lead-items:items=450/400" {
		t.Fatalf("unexpected started rotations: %v", host.started)
	}

	// Probe cache prevents redundant probes for unchanged idle conversations and backs off probe errors.
	book.NoteSuccess(cRef, now, host.policy.Cooldown())
	book.NoteSuccess(iRef, now, host.policy.Cooldown())
	if got := book.Sweep(context.Background(), host, now.Add(time.Minute)); got != 0 {
		t.Fatalf("expected 0 rotations during cooldown, got %d", got)
	}
	if host.probeCalls[bRef] != 1 || host.probeCalls[errRef] != 1 {
		t.Fatalf("expected cached/backed-off probes=1, got below=%d err=%d", host.probeCalls[bRef], host.probeCalls[errRef])
	}

	// Success cooldown expires at +61m; iRef moved to a fresh empty segment, while cRef accumulated new compactions.
	newPhys := NewRef("server", "prepared-seg-2")
	host.eligible[cRef] = NewActiveSegment(newPhys, 21, now.Add(20*time.Minute))
	host.metrics[newPhys] = [2]int{4, 120}
	freshItemsPhys := NewRef("server", "prepared-seg-3")
	host.eligible[iRef] = NewActiveSegment(freshItemsPhys, 22, now.Add(20*time.Minute))
	host.metrics[freshItemsPhys] = [2]int{0, 0}
	if got := book.Sweep(context.Background(), host, now.Add(61*time.Minute)); got != 1 {
		t.Fatalf("expected 1 rotation after cooldown expiry, got %d", got)
	}

	// Exponential failure backoff: 30m -> 60m -> 120m -> ... capped at 6h.
	d1 := book.NoteFailure(cRef, now, 30*time.Minute)
	d2 := book.NoteFailure(cRef, now.Add(31*time.Minute), 30*time.Minute)
	d3 := book.NoteFailure(cRef, now.Add(92*time.Minute), 30*time.Minute)
	d4 := book.NoteFailure(cRef, now.Add(220*time.Minute), 30*time.Minute)
	d5 := book.NoteFailure(cRef, now.Add(500*time.Minute), 30*time.Minute)
	if d1 != 30*time.Minute || d2 != 60*time.Minute || d3 != 120*time.Minute || d4 != 240*time.Minute || d5 != MaxFailureBackoff {
		t.Fatalf("unexpected exponential failure backoff sequence: %v %v %v %v %v", d1, d2, d3, d4, d5)
	}
	if !book.CoolingDown(cRef, now.Add(500*time.Minute+5*time.Hour)) {
		t.Fatal("expected failure backoff to hold before expiry")
	}
	// Success resets consecutive failures back to 30m base on a later failure.
	book.NoteSuccess(cRef, now.Add(1000*time.Minute), 60*time.Minute)
	if dReset := book.NoteFailure(cRef, now.Add(1100*time.Minute), 30*time.Minute); dReset != 30*time.Minute {
		t.Fatalf("expected reset failure backoff 30m, got %v", dReset)
	}

	// Disabled policy does zero work.
	host.policy = Policy{}
	beforeCalls := host.probeCalls[bRef]
	if got := book.Sweep(context.Background(), host, now.Add(2000*time.Minute)); got != 0 || host.probeCalls[bRef] != beforeCalls {
		t.Fatalf("disabled policy must do zero work")
	}

	// Concurrent sweeps under -race with attempt fencing start at most once.
	raceRef := NewRef("server", "lead-race")
	var raceBook Book
	var startMu sync.Mutex
	starts := 0
	raceHost := &fakeHost{
		ready:    true,
		policy:   NewPolicy(true, 30, 2, 300, 60, 30, false, true),
		targets:  []Ref{raceRef},
		eligible: map[Ref]ActiveSegment{raceRef: NewActiveSegment(raceRef, 1, now.Add(-time.Hour))},
		metrics:  map[Ref][2]int{raceRef: {3, 50}},
		startHook: func(ref Ref, _ string) bool {
			startMu.Lock()
			defer startMu.Unlock()
			if raceBook.CoolingDown(ref, now) {
				return false
			}
			raceBook.NoteAttempt(ref, now, 30*time.Minute)
			starts++
			return true
		},
	}
	gate := make(chan struct{})
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-gate
			raceBook.Sweep(context.Background(), raceHost, now)
		}()
	}
	close(gate)
	wg.Wait()
	if starts != 1 {
		t.Fatalf("expected exactly 1 rotation start under concurrent sweeps, got %d", starts)
	}
}

func TestBoundedCrossSegmentHandoffMultiRotationAntiSnowballUTF8(t *testing.T) {
	userMessage := "Please continue with the verification checklist and preserve multi-byte text 🚀."
	nestedNoise := `<persona-context kind="context" title="Conversation continuity">old nested block</persona-context>` +
		"\n" + `<persona-context kind="context" title="Compaction recovery" checkpoint="cp-9">old recovery</persona-context>` +
		"\n" + `&lt;persona-context kind="context" title="Escaped prior"&gt;escaped snowball&lt;/persona-context&gt;` +
		"\n" + `<system-reminder>internal reminder</system-reminder>` +
		"\n" + `<persona-view-errors>old view error</persona-view-errors>`

	summary := "Keep the <persona-context> documentation accurate. " + strings.Repeat("多字节状态摘要🚀", 1200)
	for hop := 1; hop <= 5; hop++ {
		var recent []prompts.HandoffTurn
		for i := 0; i < 14; i++ {
			recent = append(recent, prompts.HandoffTurn{
				Role: "user",
				Text: nestedNoise + fmt.Sprintf(" hop-%d turn-%d ", hop, i) + strings.Repeat("中文回复✅", 250),
			})
		}
		rendered := RenderBoundedHandoff("en", "gem-agy", "test-model", nestedNoise+"\n"+summary, recent, false, userMessage)
		if !utf8.ValidString(rendered) {
			t.Fatalf("hop %d produced invalid UTF-8", hop)
		}
		if !strings.HasSuffix(rendered, "\n"+userMessage) {
			t.Fatalf("hop %d altered or truncated the user's message", hop)
		}
		contextPrefix := strings.TrimSuffix(rendered, userMessage)
		if len(contextPrefix) > BlockMaxBytes {
			t.Fatalf("hop %d context block exceeded %d bytes: got %d", hop, BlockMaxBytes, len(contextPrefix))
		}
		if got := strings.Count(contextPrefix, "<persona-context"); got != 1 {
			t.Fatalf("hop %d nested context tags detected: count=%d", hop, got)
		}
		for _, forbidden := range []string{"old nested block", "old recovery", "escaped snowball", "internal reminder", "old view error"} {
			if strings.Contains(contextPrefix, forbidden) {
				t.Fatalf("hop %d leaked stripped block content %q", hop, forbidden)
			}
		}
		if !strings.Contains(contextPrefix, "documentation accurate") {
			t.Fatalf("hop %d lost legitimate inline prose", hop)
		}
		// Feed the entire rendered output back as the next segment's summary alongside new inline prose
		// to verify zero snowball growth while preserving new legitimate prose mentioning <persona-context>.
		summary = rendered + "\nKeep the <persona-context> documentation accurate. " + fmt.Sprintf("hop-%d conclusion: ", hop) + strings.Repeat("连续轮转结论🎯", 600)
	}
}

func TestIsCompactionItem(t *testing.T) {
	if !IsCompactionItem(proto.Item{Compact: &proto.Compact{Trigger: "auto"}}) {
		t.Fatal("expected Compact item to count as compaction")
	}
	if !IsCompactionItem(proto.Item{Kind: proto.KindNotice, Text: transcript.CompactedNotice}) {
		t.Fatal("expected CompactedNotice item to count as compaction")
	}
	if IsCompactionItem(proto.Item{Kind: proto.KindText, Text: "ordinary message"}) {
		t.Fatal("ordinary text must not count as compaction")
	}
}
