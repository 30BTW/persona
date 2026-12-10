package models

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestTierDispatchMatchesAccountInsteadOfLauncherName(t *testing.T) {
	s, f := pickerServiceL2(t, map[string]ModelTier{"dev": {Candidates: []TierCandidate{
		{Launcher: "first-account"}, {Launcher: "second-account"},
	}}})
	f.launcherList = append(f.launcherList,
		proto.Launcher{Name: "first-account", Agent: "codex", QuotaScope: "account-a"},
		proto.Launcher{Name: "second-account", Agent: "codex", QuotaScope: "account-b"})
	d := newFleetDevsT5()
	d.add("server", "server")
	f.setDevsT5(d)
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
	pick, err := s.PickTierCandidate(ctx, "dev", TierFacts{Machine: "server", TaskDispatch: true})
	if err != nil || pick.Tier.Launcher != "second-account" || pick.Checks[0].Available || !pick.Checks[1].Available {
		t.Fatalf("pick with one account exhausted: %+v, %v", pick, err)
	}
	d.setSessions("server", nil)
	pick, err = s.PickTierCandidate(ctx, "dev", TierFacts{Machine: "server", TaskDispatch: true})
	if err != nil || pick.Tier.Launcher != "second-account" {
		t.Fatalf("closing the exhausted session released its account: %+v, %v", pick, err)
	}
	d.setSessions("server", []proto.Session{limit("second", "second-account", "account-b", now.Add(time.Hour))})
	pick, err = s.PickTierCandidate(ctx, "dev", TierFacts{Machine: "server", TaskDispatch: true})
	if err != nil || !pick.QuotaBlocked {
		t.Fatalf("all accounts exhausted: %+v, %v", pick, err)
	}
	if text, _ := pick.QuotaExplanation(i18n.En, now); !strings.Contains(text, "1 hr") || strings.Contains(text, "3 hr") {
		t.Fatalf("wrong earliest recovery: %q", text)
	}
}

func TestTierQuotaDoesNotReuseAProbeFromAnotherAccount(t *testing.T) {
	ctx := context.Background()
	s, _ := pickerServiceL2(t, map[string]ModelTier{})
	reset := time.Now().Add(time.Hour)
	s.RecordHealth(ctx, "server", "same-launcher", HealthResult{
		Source: HealthSourceCheck, Scope: "account-a", Kind: ErrKindUsageLimit, Err: "usage limit reached", ResetsAt: &reset,
	})
	if _, limited := s.CandidateLauncherHealth(ctx, "server", "same-launcher", "account-a"); !limited {
		t.Fatal("the account with the failing check is still eligible")
	}
	if _, limited := s.CandidateLauncherHealth(ctx, "server", "same-launcher", "account-b"); limited {
		t.Fatal("the same launcher's other account inherited a failing check")
	}
}

func TestScopedCandidateIsNotExcludedByProviderWideHeadroom(t *testing.T) {
	s, _ := pickerServiceL2(t, map[string]ModelTier{})
	ctx := context.Background()
	now := time.Now()
	s.RecordHealth(ctx, "server", "codex", HealthResult{Ok: true, Agent: "codex", Source: HealthSourceCheck})
	accounts := []proto.UsageAccount{{Provider: "codex", SampledAt: now, Windows: []proto.UsageWindow{
		paceAt(now, "5h", 300, time.Hour, 100, ""),
	}}}
	candidate := TierCandidate{Launcher: "codex"}
	unscoped := s.DispatchHeadroom(ctx, candidate, "", accounts, "server", now, CandidatePolicyOrdered)
	if !unscoped.Known || unscoped.H != 0 {
		t.Fatalf("fixture did not report exhausted provider headroom: %+v", unscoped)
	}
	if scoped := s.DispatchHeadroom(ctx, candidate, "account-b", accounts, "server", now, CandidatePolicyOrdered); scoped.Known {
		t.Fatalf("provider aggregate was applied to a known account: %+v", scoped)
	}
}

func TestDispatchHeadroomSelectsLocalProfile(t *testing.T) {
	s, _ := pickerServiceL2(t, nil)
	ctx := context.Background()
	now := time.Now()
	s.RecordHealth(ctx, "server", "work", HealthResult{Ok: true, Agent: "codex", Source: HealthSourceCheck})
	accounts := []proto.UsageAccount{
		{Local: true, Origin: "server/source/first", Provider: "codex", Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 100, "")}},
		{Local: true, Origin: "server/source/second", Provider: "codex", Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 5, "")}},
	}
	for _, tc := range []struct {
		scope   string
		known   bool
		percent float64
	}{
		{"codex:first", true, 0}, {"codex:second", true, 80}, {"codex:other", false, 0}, {"", false, 0},
	} {
		h := s.DispatchHeadroom(ctx, TierCandidate{Launcher: "work"}, tc.scope, accounts, "server", now, CandidatePolicyOrdered)
		if h.Known != tc.known || h.Percent != tc.percent {
			t.Errorf("scope %q: got %+v, want known=%v percent=%g", tc.scope, h, tc.known, tc.percent)
		}
	}
}
