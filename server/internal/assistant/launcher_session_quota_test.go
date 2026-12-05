//go:build !assistant_shard || assistant_launcher

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestTierSkipsCachedSessionQuotaUntilReset(t *testing.T) {
	for _, launcher := range []string{"agy", "codex"} {
		t.Run(launcher, func(t *testing.T) {
			s, f := pickerService(t, map[string]ModelTier{"dev": {Candidates: []TierCandidate{{Launcher: launcher, Model: "gemini-4-carbon"}, {Launcher: "fast"}}}})
			f.launcherList = append(f.launcherList, proto.Launcher{Name: launcher})
			d := newFleetDevs()
			d.add("server", "server")
			s.devs = d
			now := time.Now().UTC()
			reset := now.Add(72 * time.Hour)
			sess := proto.Session{SessionID: "limited", Launcher: launcher, Agent: launcher, Model: "gemini-4-carbon", UpdatedAt: now.Add(-time.Hour), TurnError: "Individual quota reached. Resets in 72h.", TurnErrorKind: proto.TurnErrorUsageLimit, TurnErrorResetsAt: &reset}
			d.setSessions("server", []proto.Session{sess})
			ctx := context.Background()
			pick, err := s.pickTierCandidate(ctx, "dev", tierFacts{Machine: "server"})
			if err != nil || pick.Tier.Launcher != "fast" {
				t.Fatalf("limited launcher selected: %+v %v", pick, err)
			}
			raw, _ := json.Marshal(pick.dispatch())
			var restored TaskDispatch
			if err := json.Unmarshal(raw, &restored); err != nil {
				t.Fatal(err)
			}
			note := taskPlanRoutingNotes([]PlanTask{{Title: "Check", Dispatch: &restored}})
			if !strings.Contains(note, "usage_limit") || !strings.Contains(note, reset.Format(time.RFC3339)) {
				t.Fatalf("task_plan receipt lacks skip/reset: %s", note)
			}
			if !strings.Contains(string(raw), "usage_limit") || !strings.Contains(string(raw), reset.Format(time.RFC3339)) {
				t.Fatalf("receipt lacks skip/reset: %s", raw)
			}
			// A pace-ranked tier may put the healthy fallback first; the later exhausted candidate still needs a reason.
			prof := ModelProfile{ID: "reverse", Tiers: map[string]ModelTier{"dev": {Candidates: []TierCandidate{{Launcher: "fast"}, {Launcher: launcher, Model: "gemini-4-carbon"}}}}}
			reverse, err := s.pickTierCandidate(ctx, "dev", tierFacts{Machine: "server", Profile: &prof})
			if err != nil || reverse.Tier.Launcher != "fast" || !strings.Contains(taskPlanRoutingNotes([]PlanTask{{Dispatch: reverse.dispatch()}}), "usage_limit") {
				t.Fatalf("later exhausted candidate has no receipt: %+v %v", reverse, err)
			}
			if len(f.checked) != 0 {
				t.Fatalf("known limit probed: %v", f.checked)
			}
			// The reset releases the launcher even if the stopped session is still listed.
			past := now.Add(-time.Minute)
			sess.TurnErrorResetsAt = &past
			d.setSessions("server", []proto.Session{sess})
			editHealth(s, "server", launcher, func(r *LauncherHealth) {
				r.ResetsAt = &past
				r.LimitResets = map[string]time.Time{"model:gemini-4-carbon": past}
			})
			if _, bad := s.launcherUnusable(ctx, "server", launcher); bad {
				t.Fatal("expired limit blocks start")
			}
			// An old stopped session cannot undo a successful check made after its turn.
			sess.TurnErrorResetsAt = &reset
			d.setSessions("server", []proto.Session{sess})
			s.recordHealth(ctx, "server", launcher, healthResult{ok: true, source: healthSourceCheck})
			if _, bad := s.launcherUnusable(ctx, "server", launcher); bad {
				t.Fatal("old session erased newer success")
			}
		})
	}
}

func TestHealthRecognizesIndividualQuota(t *testing.T) {
	s, _ := launcherHealthHubOn(t, newStorelessService)
	r := s.recordHealth(context.Background(), "box", "agy", healthResult{err: "API Error: Individual quota reached. Resets in 72h.", source: healthSourceCheck})
	if r.Kind != errKindUsageLimit || !r.unusable() || r.repairNow() || r.ResetsAt == nil || time.Until(*r.ResetsAt) < 71*time.Hour {
		t.Fatalf("quota treated as repairable failure: %+v", r)
	}
	if classifyLauncherError("API Error: 429 quota reached") == errKindUsageLimit {
		t.Fatal("generic gateway quota misclassified")
	}
}

func TestUsageLimitResetTextStates(t *testing.T) {
	at := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		text   string
		offset time.Duration // offset from at when a reset is expected
		ok     bool
	}{
		{name: "CLI quota line", text: "⚠ RESOURCE_EXHAUSTED (code 429): Individual quota reached. Resets in 2h30m.", offset: 2*time.Hour + 30*time.Minute, ok: true},
		{name: "CLI quota line without the word quota", text: "⚠ RESOURCE_EXHAUSTED (code 429): Account budget exhausted. Resets in 30m.", offset: 30 * time.Minute, ok: true},
		{name: "non-CLI individual quota line", text: "API Error: Individual quota reached. Resets in 72h.", offset: 72 * time.Hour, ok: true},
		{name: "ordinary text with resets in is not a limit", text: "The test environment resets in 15m while it restarts.", ok: false},
		{name: "non-quota CLI line with resets in is not a limit", text: "⚠ UNAVAILABLE (code 503): Slow down. Resets in 15m.", ok: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := usageLimitResetText(tc.text, at)
			if ok != tc.ok {
				t.Fatalf("usageLimitResetText ok = %v, want %v (reset %s)", ok, tc.ok, got)
			}
			if !tc.ok {
				if !got.IsZero() {
					t.Fatalf("rejected text returned a reset %s", got)
				}
				return
			}
			if want := at.Add(tc.offset).UTC(); !got.Equal(want) {
				t.Fatalf("reset = %s, want %s anchored to the turn timestamp", got, want)
			}
		})
	}
	if _, ok := usageLimitResetText("API Error: Individual quota reached. Resets in 72h.", time.Time{}); ok {
		t.Fatal("a zero turn timestamp must not anchor a relative reset")
	}
}
