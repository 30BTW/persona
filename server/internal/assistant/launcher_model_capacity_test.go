//go:build !assistant_shard || assistant_launcher

package assistant

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/readiness"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAGYCapacityCooldownIsShortModelScopedAndDoesNotPoisonHealthOrQuota(t *testing.T) {
	s, f := launcherHealthHub(t)
	f.launcherList = append(f.launcherList, agyRuntimeLauncher)
	ctx := context.Background()
	t0 := time.Now().UTC()

	const errText = "API error (attempt 1): transport error (Unavailable, HTTP 503): No capacity available for model gemini-4-neon-high"
	// Bounded exponential backoff: 30s -> 60s -> 2m -> 4m -> 5m -> 5m.
	for i, want := range []time.Duration{
		30 * time.Second,
		60 * time.Second,
		2 * time.Minute,
		4 * time.Minute,
		5 * time.Minute,
		5 * time.Minute,
	} {
		turnAt := t0.Add(time.Duration(i) * time.Second)
		until, ok := s.models().RecordModelCapacityCooldownAt(ctx, "l4", "agy", "", "gemini-4-neon-high", "s1", errText, turnAt, turnAt)
		if !ok {
			t.Fatalf("failure %d: cooldown not recorded", i+1)
		}
		if got := until.Sub(turnAt); got != want {
			t.Fatalf("failure %d: cooldown = %s, want %s", i+1, got, want)
		}
		// Re-observing the exact same turn must not escalate the backoff.
		dupUntil, dupOK := s.models().RecordModelCapacityCooldownAt(ctx, "l4", "agy", "", "gemini-4-neon-high", "s1", errText, turnAt, turnAt.Add(time.Second))
		if !dupOK || !dupUntil.Equal(until) {
			t.Fatalf("duplicate observation escalated cooldown: got (%v, %v), want (%v, true)", dupUntil, dupOK, until)
		}
	}

	// Capacity cooldown never marks launcher health as failing or hard ErrKindUsageLimit.
	if h, ok := s.models().LauncherHealth(ctx, "l4", "agy"); ok && h.State != models.HealthOK {
		t.Fatalf("capacity cooldown poisoned launcher health: %+v", h)
	}
	if _, bad := s.models().LauncherUnusable(ctx, "l4", "agy"); bad {
		t.Fatal("capacity cooldown disabled whole agy launcher")
	}

	// Cooldown is strictly per-model: sibling model remains available.
	avail := s.models().AvailabilityOn("l4")
	if got := avail.CheckQuota(ctx, "agy", "gemini-4-neon-high"); got.Available || got.Reset.IsZero() {
		t.Fatalf("cooling model was admitted: %+v", got)
	}
	if got := avail.CheckQuota(ctx, "agy", "gemini-4-carbon"); !got.Available {
		t.Fatalf("sibling healthy model blocked by another model's capacity cooldown: %+v", got)
	}

	// Cooldown auto-expires without needing a probe once its deadline passes.
	if _, cooling := s.models().ModelCapacityCooldown(ctx, "l4", "agy", "", "gemini-4-neon-high", t0.Add(10*time.Minute)); cooling {
		t.Fatal("capacity cooldown did not expire automatically")
	}

	// A real successful settled reply clears the model's capacity cooldown without wiping a separate model's hard quota limit.
	reset := time.Now().Add(2 * time.Hour)
	s.models().RecordHealth(ctx, "l4", "agy", models.HealthResult{
		Agent: "agy", Model: "gemini-4-carbon", Kind: models.ErrKindUsageLimit,
		Err: "Individual quota reached. Resets in 2h.", ResetsAt: &reset, Source: models.HealthSourceSession,
	})
	d := newFleetDevs()
	d.add("l4", "l4")
	s.devs = d
	d.setSessions("l4", []proto.Session{{
		SessionID: "neon-ok", Launcher: "agy", Agent: "agy", Model: "gemini-4-neon-high",
		Status: proto.StatusDone, LastText: "Completed", UpdatedAt: t0.Add(20 * time.Second),
	}})
	s.models().LauncherLimitTurnSettled(ctx, "l4", "neon-ok")
	if _, cooling := s.models().ModelCapacityCooldown(ctx, "l4", "agy", "", "gemini-4-neon-high", t0.Add(21*time.Second)); cooling {
		t.Fatal("successful settled turn did not clear model capacity cooldown")
	}
	if h := healthState(s, "l4", "agy"); h.Kind != models.ErrKindUsageLimit {
		t.Fatalf("clearing capacity cooldown disturbed hard quota record: %+v", h)
	} else if _, blocked := h.AgyModelQuota("gemini-4-carbon"); !blocked {
		t.Fatalf("clearing capacity cooldown erased unrelated hard quota on gemini-4-carbon: %+v", h)
	}
}

func TestAGYCapacityFailoverAcrossAccountsCandidatesAndHighWatermarkContinuation(t *testing.T) {
	ctx := context.Background()
	s, f := pickerService(t, map[string]models.ModelTier{
		"high": {
			Candidates: []models.TierCandidate{
				{Launcher: "agy", Model: "gemini-4-neon-high"},
				{Launcher: "agy-backup", Model: "gemini-4-neon-high"},
				{Launcher: "agy", Model: "gemini-4-carbon"},
			},
			CandidatePolicy: models.CandidatePolicyOrdered,
		},
	})
	f.launcherList = []proto.Launcher{
		{Name: "agy", Agent: "agy", Source: "agy", QuotaScope: proto.RuntimeQuotaScope("agy", "agy")},
		{Name: "agy-backup", Agent: "agy"},
	}
	d := newFleetDevs()
	d.add("server", "server")
	s.devs = d
	now := time.Now().UTC()

	// 1. Primary AGY hits 503 No capacity on gemini-4-neon-high -> picks agy-backup with capacity detour note.
	const errText = "API error (attempt 1): transport error (Unavailable, HTTP 503): No capacity available for model gemini-4-neon-high"
	s.models().RecordModelCapacityCooldownAt(ctx, "server", "agy", proto.RuntimeQuotaScope("agy", "agy"), "gemini-4-neon-high", "s1", errText, now, now)
	pick, err := s.models().PickTierCandidate(ctx, "high", models.TierFacts{Machine: "server", TaskDispatch: true})
	if err != nil {
		t.Fatalf("PickTierCandidate: %v", err)
	}
	if pick.Tier.Launcher != "agy-backup" || pick.Tier.Model != "gemini-4-neon-high" {
		t.Fatalf("expected failover to agy-backup/gemini-4-neon-high, got %s/%s", pick.Tier.Launcher, pick.Tier.Model)
	}
	if pick.QuotaBlocked || !strings.Contains(pick.QuotaNote, "agy-backup") || !strings.Contains(pick.QuotaNote, "agy") {
		t.Fatalf("unexpected capacity detour note: blocked=%v note=%q", pick.QuotaBlocked, pick.QuotaNote)
	}
	if switched, _ := pick.Args["capacity_switched"].(bool); !switched {
		t.Fatalf("expected capacity_switched=true in args, got %+v", pick.Args)
	}

	// 2. Secondary AGY also hits 503 on gemini-4-neon-high -> falls over to sibling model gemini-4-carbon on agy.
	s.models().RecordModelCapacityCooldownAt(ctx, "server", "agy-backup", "", "gemini-4-neon-high", "s2", errText, now, now)
	pick, err = s.models().PickTierCandidate(ctx, "high", models.TierFacts{Machine: "server", TaskDispatch: true})
	if err != nil {
		t.Fatalf("PickTierCandidate sibling model: %v", err)
	}
	if pick.Tier.Launcher != "agy" || pick.Tier.Model != "gemini-4-carbon" {
		t.Fatalf("expected failover to agy/gemini-4-carbon, got %s/%s", pick.Tier.Launcher, pick.Tier.Model)
	}

	// 3. All candidates in capacity cooldown -> surfaces capacity-queued block with earliest retry ETA.
	s.models().RecordModelCapacityCooldownAt(ctx, "server", "agy", proto.RuntimeQuotaScope("agy", "agy"), "gemini-4-carbon", "s3", errText, now, now)
	pick, err = s.models().PickTierCandidate(ctx, "high", models.TierFacts{Machine: "server", TaskDispatch: true})
	if err != nil {
		t.Fatalf("PickTierCandidate all cooling: %v", err)
	}
	if !pick.QuotaBlocked {
		t.Fatalf("expected QuotaBlocked when all candidates are cooling down: %+v", pick)
	}
	if queued, _ := pick.Args["capacity_queued"].(bool); !queued {
		t.Fatalf("expected capacity_queued=true in args, got %+v", pick.Args)
	}
	if note, blocked := pick.QuotaExplanation(i18n.En, now); !blocked || !strings.Contains(note, "Queued for capacity") {
		t.Fatalf("unexpected all-cooling English note: blocked=%v note=%q", blocked, note)
	}

	// 4. Clear capacity cooldowns; simulate usage/windows.json 5h Gemini window at 90.3% used (reset in 1h < 2h)
	// on primary agy while agy-backup has fresh Gemini capacity -> continuation rotates to agy-backup!
	s.models().ClearModelCapacityCooldown(ctx, "server", "agy", proto.RuntimeQuotaScope("agy", "agy"), "gemini-4-neon-high", time.Time{})
	s.models().ClearModelCapacityCooldown(ctx, "server", "agy-backup", "", "gemini-4-neon-high", time.Time{})
	s.models().ClearModelCapacityCooldown(ctx, "server", "agy", proto.RuntimeQuotaScope("agy", "agy"), "gemini-4-carbon", time.Time{})
	d.accounts = []proto.UsageAccount{
		{
			Provider: "antigravity", Local: true, Origin: "server/source/runtime:agy:primary", CodexAccountKey: "primary", SampledAt: now,
			Windows: []proto.UsageWindow{
				paceAt(now, "5h", 300, time.Hour, 90.3, "Gemini models"),
			},
		},
		{
			Provider: "antigravity", Local: true, Origin: "server/source/" + proto.AgyLauncherUsageSource("agy-backup"), SampledAt: now,
			Windows: []proto.UsageWindow{
				paceAt(now, "5h", 300, 4*time.Hour, 10.0, "Gemini models"),
			},
		},
	}
	contPick, err := s.models().PickTierCandidate(ctx, "high", models.TierFacts{
		Machine: "server", TaskDispatch: true,
		Keep: &models.TierKeep{
			Prev: models.TaskDispatch{Tier: "high", Candidate: 0, Launcher: "agy", Model: "gemini-4-neon-high"},
		},
	})
	if err != nil {
		t.Fatalf("continuation PickTierCandidate: %v", err)
	}
	if contPick.Tier.Launcher != "agy-backup" || contPick.Reason != models.DispatchSwitched {
		t.Fatalf("expected high-watermark continuation to switch to agy-backup, got launcher=%s reason=%s args=%+v", contPick.Tier.Launcher, contPick.Reason, contPick.Args)
	}
	if hw, _ := contPick.Args["high_watermark"].(bool); !hw {
		t.Fatalf("expected high_watermark=true in switch args, got %+v", contPick.Args)
	}
}

func TestAGY503CapacityQueuedStatusProjectionAndReadiness(t *testing.T) {
	const errText = "API error (attempt 1): transport error (Unavailable, HTTP 503): No capacity available for model gemini-4-neon-high"
	ft := newUpstreamFleetTest(t)
	now := time.Now().UTC()
	row := proto.Session{
		SessionID:     "agy-cap-1",
		Title:         "agy-worker",
		Cwd:           "/work/app",
		Agent:         "agy",
		Launcher:      "agy",
		Model:         "gemini-4-neon-high",
		Status:        proto.StatusDone,
		UpdatedAt:     now,
		Rev:           1,
		TurnError:     errText,
		TurnErrorKind: proto.TurnErrorTransient,
		TurnErrorCode: proto.TurnErrorCapacityUnavailable,
	}
	ft.sessions("mac", row)

	// Listed row preserves transient + capacity_unavailable and records per-model cooldown immediately.
	sess := listed(t, ft.s, "mac", "agy-cap-1")
	if sess.TurnErrorKind != proto.TurnErrorTransient || sess.TurnErrorCode != proto.TurnErrorCapacityUnavailable {
		t.Fatalf("listed capacity row: kind=%q code=%q", sess.TurnErrorKind, sess.TurnErrorCode)
	}
	if _, cooling := ft.s.models().ModelCapacityCooldown(context.Background(), "mac", "agy", "", "gemini-4-neon-high", now.Add(time.Second)); !cooling {
		t.Fatal("fleet ingestion did not record short per-model capacity cooldown")
	}

	// Triage + actOn schedules bounded backoff and projects a clean localized "Queued for model capacity" line with ETA.
	s, f := workService(t)
	f.setSessions("box", row)
	triage(t, s, "agy-cap-1")
	e := entryOf(t, s, "agy-cap-1")
	if e.WakeAt == nil || e.Work.On != proto.WaitTransient || e.Work.Phase != proto.WorkBlocked {
		t.Fatalf("expected WaitTransient with WakeAt, got %+v", e)
	}
	if !strings.Contains(e.Work.Line, "Queued for model capacity") && !strings.Contains(e.Work.Line, "容量排队等待中") {
		t.Fatalf("expected capacity-queued line, got %q", e.Work.Line)
	}
	if strings.Contains(e.Work.Line, "HTTP 503") {
		t.Fatalf("user-facing work line leaked raw 503 error: %q", e.Work.Line)
	}
	// Default capacity backoff uses AgyCapacityCooldownInitial (30s -> equal jitter [15s, 30s]).
	if wait := e.WakeAt.Sub(now); wait < 10*time.Second || wait > 35*time.Second {
		t.Fatalf("unexpected initial capacity retry backoff %s", wait)
	}

	// Readiness stays non-blocking and localized in en, zh-Hans, ja.
	if readiness.Blocks(readiness.ReadinessStep{State: readiness.StepProblem, Code: proto.TurnErrorCapacityUnavailable}) {
		t.Fatal("capacity_unavailable must not block readiness or lock composer")
	}
	rs := withKnowledge(&Service{})
	titles := map[string]bool{}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		st := rs.readiness().StepFor(lang, readiness.StepModel, readiness.StepProblem, proto.TurnErrorCapacityUnavailable, "mac", "agy", "test_assistant")
		if st.Title == "" || strings.Contains(st.Title, "capacity_unavailable") || st.Detail == "" || st.Action == nil || st.Action.ID != "test_assistant" {
			t.Fatalf("%s readiness step invalid: %+v", lang, st)
		}
		titles[st.Title] = true
	}
	if len(titles) != 3 {
		t.Fatalf("expected 3 distinct localized readiness titles, got %v", titles)
	}
}
