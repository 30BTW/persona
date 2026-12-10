package devices

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestUsageAccountLabelsSurviveMergeWithoutChangingCodexIdentity(t *testing.T) {
	now := time.Now()
	a := proto.UsageAccount{Provider: "codex", Name: "Codex Prolite", Plan: "prolite", AccountLabel: "seat@example.com", Local: true, CodexAccountKey: "account-a", Origin: "m1/source/a", SampledAt: now, Windows: []proto.UsageWindow{uw("5h", 300, 25, now.Add(time.Hour))}}
	older := a
	older.Origin = "m2/source/a"
	older.SampledAt = now.Add(-time.Minute)
	older.AccountLabel = ""
	other := a
	other.CodexAccountKey = "account-b"
	other.Origin = "m3/source/b"
	got := mergeUsageAccounts([]proto.UsageAccount{older, a, other}, now)
	if len(got) != 2 {
		t.Fatalf("display labels merged distinct account keys: %+v", got)
	}
	for _, row := range got {
		if row.AccountLabel != "seat@example.com" {
			t.Fatalf("label dropped: %+v", row)
		}
	}
}

func TestAntigravityTitlesDoNotReplaceAccountIdentity(t *testing.T) {
	now := time.Now()
	modern := proto.UsageAccount{Provider: "agy", Name: "Google AI Ultra", Plan: "Google AI Ultra", AccountLabel: "a@example.com", Local: true, Origin: "m1/0", SampledAt: now, Windows: []proto.UsageWindow{uw("5h", 300, 25, now.Add(time.Hour))}}
	legacy := modern
	legacy.Name = modern.AccountLabel
	legacy.AccountLabel = ""
	legacy.Origin = "m2/0"
	legacy.SampledAt = now.Add(-time.Minute)
	other := modern
	other.AccountLabel = "b@example.com"
	other.Origin = "m3/0"
	if !sameAntigravityAccountIdentity(modern, legacy) || sameAntigravityAccountIdentity(modern, other) {
		t.Fatal("legacy account identity changed")
	}
	unknown := modern
	unknown.AccountLabel = ""
	if antigravityAccountIdentity(unknown) != "" {
		t.Fatal("plan title became an account identity")
	}
	got := mergeUsageAccounts([]proto.UsageAccount{legacy, modern, other}, now)
	if len(got) != 2 {
		t.Fatalf("unexpected account count: %+v", got)
	}
	for _, row := range got {
		if row.AccountLabel == "" {
			t.Fatalf("label lost: %+v", row)
		}
	}
}

func TestUsageAccountLabelFallsBackToNewestLabeledMember(t *testing.T) {
	now := time.Now()
	newest := proto.UsageAccount{Provider: "codex", Name: "Codex Prolite", Plan: "prolite", Local: true, CodexAccountKey: "account-a", Origin: "m1/source/a", SampledAt: now, Windows: []proto.UsageWindow{uw("5h", 300, 25, now.Add(time.Hour))}}
	older := newest
	older.AccountLabel, older.Origin, older.SampledAt = "current@example.com", "m2/source/a", now.Add(-time.Minute)
	older.Windows = []proto.UsageWindow{uw("5h", 300, 60, now.Add(time.Hour))}
	oldest := older
	oldest.AccountLabel, oldest.Origin, oldest.SampledAt = "old@example.com", "m3/source/a", now.Add(-2*time.Minute)
	oldest.Windows = []proto.UsageWindow{uw("5h", 300, 80, now.Add(time.Hour))}
	other := newest
	other.CodexAccountKey, other.Origin = "account-b", "m4/source/b"
	for _, members := range [][]proto.UsageAccount{{oldest, newest, other, older}, {older, other, oldest, newest}} {
		got := mergeUsageAccounts(members, now)
		if len(got) != 2 {
			t.Fatalf("expected two distinct accounts, got %+v", got)
		}
		for _, row := range got {
			want := ""
			if row.CodexAccountKey == "account-a" {
				want = "current@example.com"
			}
			if row.AccountLabel != want {
				t.Fatalf("label = %q, want %q for %s", row.AccountLabel, want, row.CodexAccountKey)
			}
			if !row.SampledAt.Equal(now) || row.Windows[0].UsedPercent != 25 {
				t.Fatalf("label fallback changed newest quota: %+v", row)
			}
		}
	}
}

func TestUsageAccountDetailsClaudeTitleDoesNotRepeatProduct(t *testing.T) {
	for _, tc := range []struct{ plan, want string }{
		{"max", "Claude Max"}, {"Claude Max", "Claude Max"}, {"cLaUdE Pro", "Claude Pro"},
		{"  CLAUDE   Max 20x ", "Claude Max 20x"}, {"Claude", "Claude"}, {"", "Claude"},
	} {
		t.Run(tc.plan, func(t *testing.T) {
			a := proto.UsageAccount{Provider: "claude", Name: "Claude", Details: &proto.UsageAccountDetails{Email: "seat@example.com", Plan: tc.plan}}
			got := usageAccountDetails([]proto.UsageAccount{a})[0]
			if got.Name != tc.want || got.Plan != tc.plan || got.AccountLabel != "seat@example.com" {
				t.Fatalf("unexpected details: %+v", got)
			}
			if a.Name != "Claude" || a.AccountLabel != "" {
				t.Fatal("details projection mutated the source")
			}
		})
	}
}

func TestUsageAccountLabelFallbackDoesNotOverrideClaudeDetails(t *testing.T) {
	now := time.Now()
	newest := proto.UsageAccount{Provider: "claude", Name: "Claude", Local: true, Origin: "m1/0", SampledAt: now, Details: &proto.UsageAccountDetails{Email: "seat@example.com", Plan: "max"}, Windows: []proto.UsageWindow{uw("5h", 300, 25, now.Add(time.Hour))}}
	older := newest
	older.Origin, older.SampledAt, older.AccountLabel = "m2/0", now.Add(-time.Minute), "unrelated@example.com"
	got := mergeUsageAccounts([]proto.UsageAccount{older, newest}, now)
	if len(got) != 1 || got[0].AccountLabel != "" {
		t.Fatalf("private Claude details inherited a public label: %+v", got)
	}
	details := usageAccountDetails(got)
	if details[0].AccountLabel != "seat@example.com" {
		t.Fatalf("private label lost: %+v", details)
	}
}
