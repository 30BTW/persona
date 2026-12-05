//go:build !assistant_shard || assistant_models

package assistant

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestTierDispatchMatchesAccountInsteadOfLauncherName(t *testing.T) {
	s, f := pickerService(t, map[string]ModelTier{"dev": {Candidates: []TierCandidate{
		{Launcher: "first-account"}, {Launcher: "second-account"},
	}}})
	f.launcherList = append(f.launcherList,
		proto.Launcher{Name: "first-account", Agent: "codex", QuotaScope: "account-a"},
		proto.Launcher{Name: "second-account", Agent: "codex", QuotaScope: "account-b"})
	d := newFleetDevs()
	d.add("server", "server")
	s.devs = d
	ctx := context.Background()
	now := time.Now().UTC()
	limit := func(id, launcher, account string, reset time.Time) proto.Session {
		row := proto.Session{SessionID: id, Launcher: launcher, UpdatedAt: now.Add(-time.Minute),
			TurnError: "You've hit your usage limit.", TurnErrorKind: proto.TurnErrorUsageLimit, TurnErrorResetsAt: &reset}
		row.SetQuotaScope(account)
		return row
	}

	// A renamed alias still has the first account's limit. The same launcher name's older account
	// and an expired observation for the active second account cannot stop its dispatch.
	first := limit("first", "old-first-alias", "account-a", now.Add(3*time.Hour))
	stale := limit("stale", "second-account", "retired-account", now.Add(8*time.Hour))
	expired := limit("expired", "second-account", "account-b", now.Add(-time.Second))
	d.setSessions("server", []proto.Session{first, stale, expired})
	pick, err := s.pickTierCandidate(ctx, "dev", tierFacts{Machine: "server", taskDispatch: true})
	if err != nil || pick.Tier.Launcher != "second-account" || pick.Checks[0].Available || !pick.Checks[1].Available {
		t.Fatalf("pick with one account exhausted: %+v, %v", pick, err)
	}
	d.setSessions("server", nil)
	pick, err = s.pickTierCandidate(ctx, "dev", tierFacts{Machine: "server", taskDispatch: true})
	if err != nil || pick.Tier.Launcher != "second-account" {
		t.Fatalf("closing the exhausted session released its account: %+v, %v", pick, err)
	}
	d.setSessions("server", []proto.Session{limit("second", "second-account", "account-b", now.Add(time.Hour))})
	pick, err = s.pickTierCandidate(ctx, "dev", tierFacts{Machine: "server", taskDispatch: true})
	if err != nil || !pick.quotaBlocked {
		t.Fatalf("all accounts exhausted: %+v, %v", pick, err)
	}
	if text, _ := pick.quotaExplanation(i18n.En, now); !strings.Contains(text, "1 hr") || strings.Contains(text, "3 hr") {
		t.Fatalf("wrong earliest recovery: %q", text)
	}
}

func TestQuotaDispatchExplanationSurvivesCardAndReceiptProjection(t *testing.T) {
	now := time.Now().UTC()
	pick := tierPick{Candidate: 1, Of: 2, Tier: ModelTier{Launcher: "backup"}, Reason: tierReasonUnavailable,
		Checks: []tierCandidateCheck{{Launcher: "preferred", quotaReset: now.Add(2 * time.Hour)}, {Launcher: "backup", Available: true}}}
	pick.quotaNote, pick.quotaBlocked = pick.quotaExplanation(i18n.En, now)
	const want = "Using backup instead. preferred is expected to recover in about 2 hr."
	card := PlanTask{Title: "Check the files", Dispatch: pick.dispatch()}
	raw, err := json.Marshal(card)
	if err != nil {
		t.Fatal(err)
	}
	var restored PlanTask
	if err := json.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}
	if restored.Dispatch == nil || restored.Dispatch.QuotaNote != want {
		t.Fatalf("card lacks quota note: %s", raw)
	}
	if receipt := taskPlanRoutingNotes([]PlanTask{restored}); !strings.Contains(receipt, want) {
		t.Fatalf("receipt lacks quota note: %q", receipt)
	}
	if receipt := quotaPreviewNotes(i18n.En, []PlanTask{{Title: card.Title}}, []string{want}); !strings.Contains(receipt, "Current route estimate. "+want) {
		t.Fatalf("queued receipt lacks estimated route: %q", receipt)
	}
}

func TestTaskPlanAccountQuotaReachesNodeAndCard(t *testing.T) {
	for _, allLimited := range []bool{false, true} {
		t.Run(map[bool]string{false: "fallback", true: "all_limited"}[allLimited], func(t *testing.T) {
			s, f, _ := newProfileTaskService(t)
			f.launcherList = []proto.Launcher{
				{Name: "primary", Agent: "codex", QuotaScope: "account-a"},
				{Name: "backup", Agent: "codex", QuotaScope: "account-b"},
			}
			putTierProfiles(t, s, "economy", map[string]ModelTier{
				"dev": {Candidates: []TierCandidate{{Launcher: "primary"}, {Launcher: "backup"}}},
			}, nil)
			now := time.Now()
			reset := now.Add(2 * time.Hour)
			row := proto.Session{SessionID: "exhausted", Launcher: "primary", UpdatedAt: now,
				TurnError: "You've hit your usage limit.", TurnErrorKind: proto.TurnErrorUsageLimit, TurnErrorResetsAt: &reset}
			row.SetQuotaScope("account-a")
			rows := []proto.Session{row}
			if allLimited {
				early := now.Add(time.Hour)
				row.SessionID, row.Launcher, row.TurnErrorResetsAt = "also-exhausted", "backup", &early
				row.SetQuotaScope("account-b")
				rows = append(rows, row)
			}
			s.devs.(*fleetDevs).setSessions("box", rows)
			task := profilePlanTask()
			task.Tier = "dev"
			res := profileMCPCall(t, s, "main", "task_plan", map[string]any{"tasks": []PlanTask{task}}, true, false)
			if res.IsError || len(res.Content) != 1 {
				t.Fatalf("task_plan: %+v", res)
			}
			receipt := res.Content[0].Text
			id := regexp.MustCompile(`plan_[0-9a-f]+`).FindString(receipt)
			if id == "" || !allLimited && (!strings.Contains(receipt, "backup") || !strings.Contains(receipt, "primary")) {
				t.Fatalf("unexpected route receipt: %s", receipt)
			}
			ctx := context.Background()
			if _, err := s.startPlan(ctx, id, nil, false); err != nil {
				t.Fatal(err)
			}
			var plan *TaskPlan
			waitFor(t, "quota dispatch on the plan card", func() bool {
				plan, _ = s.loadPlan(ctx, id)
				if plan == nil || plan.Tasks[0].Dispatch == nil {
					return false
				}
				return !allLimited || plan.Tasks[0].Error != ""
			})
			picked := plan.Tasks[0].Dispatch
			calls := profileNodeStarts(f)
			if allLimited {
				if len(calls) != 0 || !strings.Contains(picked.QuotaNote, "1") || picked.QuotaNote != plan.Tasks[0].Error {
					t.Fatalf("expected earliest reset and no node start, got %+v (%+v)", plan.Tasks[0], calls)
				}
			} else if len(calls) != 1 || picked.Launcher != "backup" || !strings.Contains(picked.QuotaNote, "backup") ||
				!strings.Contains(picked.QuotaNote, "primary") || !strings.Contains(picked.QuotaNote, "2") {
				t.Fatalf("expected one backup start and its recovery note: %+v (%+v)", picked, calls)
			}
		})
	}
}

func TestTierQuotaDoesNotReuseAProbeFromAnotherAccount(t *testing.T) {
	ctx := context.Background()
	s, _ := pickerService(t, map[string]ModelTier{})
	reset := time.Now().Add(time.Hour)
	s.recordHealth(ctx, "server", "same-launcher", healthResult{
		source: healthSourceCheck, scope: "account-a", kind: errKindUsageLimit, err: "usage limit reached", resetsAt: &reset,
	})
	if _, limited := s.candidateLauncherHealth(ctx, "server", "same-launcher", "account-a"); !limited {
		t.Fatal("the account with the failing check is still eligible")
	}
	if _, limited := s.candidateLauncherHealth(ctx, "server", "same-launcher", "account-b"); limited {
		t.Fatal("the same launcher's other account inherited a failing check")
	}
}

func TestScopedCandidateIsNotExcludedByProviderWideHeadroom(t *testing.T) {
	s, _ := pickerService(t, map[string]ModelTier{})
	ctx := context.Background()
	now := time.Now()
	s.recordHealth(ctx, "server", "codex", healthResult{ok: true, agent: "codex", source: healthSourceCheck})
	accounts := []proto.UsageAccount{{Provider: "codex", SampledAt: now, Windows: []proto.UsageWindow{
		paceAt(now, "5h", 300, time.Hour, 100, ""),
	}}}
	candidate := TierCandidate{Launcher: "codex"}
	unscoped := s.dispatchHeadroom(ctx, candidate, "", accounts, "server", now, candidatePolicyOrdered)
	if !unscoped.Known || unscoped.H != 0 {
		t.Fatalf("fixture did not report exhausted provider headroom: %+v", unscoped)
	}
	if scoped := s.dispatchHeadroom(ctx, candidate, "account-b", accounts, "server", now, candidatePolicyOrdered); scoped.Known {
		t.Fatalf("provider aggregate was applied to a known account: %+v", scoped)
	}
}
