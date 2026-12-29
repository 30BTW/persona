package prompts

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestQuestionChecksRouteUnknownEvidenceAfterLookup(t *testing.T) {
	for _, mine := range []bool{true, false} {
		s := Snapshot{Asked: []SnapshotAsked{{TodoID: "todo_ask_due", Mine: mine, NeedsRecheck: true, Question: "private question"}}}
		s.Omit.Asked = true
		scheduled := s.RenderQuestionChecks("Check")
		if strings.Contains(scheduled, "private question") {
			t.Fatal("the task input should request a lookup, not embed the question")
		}
		for _, text := range []string{RenderSnapshot(s), RenderSnapshotDirect(s, "English"), scheduled} {
			_, check, ok := strings.Cut(text, "todo_ask_due")
			if !ok {
				t.Fatalf("missing lookup ID: %s", text)
			}
			// The freshness reason and the reporter-only label both come from todo_get.
			_, gap, found := strings.Cut(check, "source_unknown")
			if !found || !strings.Contains(gap, "latest evidence gap") || !strings.Contains(gap, "ask_unknown") {
				t.Fatalf("missing evidence follow-up on the check: %s", check)
			}
		}
	}
}

func TestSnapshotCollaborationRoleContract(t *testing.T) {
	for _, lang := range []struct {
		language           string
		readonly, delegate string
	}{
		{"", "只读", "始终委派"},
		{"English", "read-only", "always delegate"},
		{"日本語", "読み取り専用", "常に委任"},
	} {
		t.Run(lang.language, func(t *testing.T) {
			snapshot := Snapshot{
				Now: time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC), Zone: "UTC", Language: lang.language,
				Roles: []SnapshotRole{{Handle: "guard", Readonly: true, DelegationMode: "always", BriefingStyle: "outcome", Launcher: "local"}},
			}
			got := RenderSnapshot(snapshot)
			want := "  - @guard · local · " + lang.readonly + " · " + lang.delegate + " · brief: outcome\n"
			if !strings.Contains(got, want) {
				t.Fatalf("snapshot missing %q:\n%s", want, got)
			}
		})
	}
}

func TestSnapshotBriefingHintsDirect(t *testing.T) {
	profile := assistantwire.ModelProfile{Tiers: map[string]assistantwire.ModelTier{
		"zebra":     {BriefingStyle: "guided"},
		"alpha":     {BriefingStyle: "outcome"},
		"plain":     {},
		"legacy":    {BriefingStyle: "Outcome"}, // not canonical: dropped
		"supervise": {BriefingStyle: "outcome"},
	}}
	var s Snapshot
	s.SetBriefingHints(profile)
	// Handle order, canonical styles only, system supervise and empty/default dropped.
	want := []BriefingHint{{Handle: "alpha", Style: "outcome"}, {Handle: "zebra", Style: "guided"}}
	if len(s.BriefingHints) != len(want) {
		t.Fatalf("hints = %+v, want %+v", s.BriefingHints, want)
	}
	for i := range want {
		if s.BriefingHints[i] != want[i] {
			t.Fatalf("hints = %+v, want %+v", s.BriefingHints, want)
		}
	}
	for _, lang := range []struct{ language, label string }{
		{"", "角色派活简报粒度（派给该角色时遵循）：@alpha outcome; @zebra guided"},
		{"English", "Role briefing granularity (apply when dispatching to that role): @alpha outcome; @zebra guided"},
		{"日本語", "ロール別 brief 粒度（そのロールへの派遣時に適用）: @alpha outcome; @zebra guided"},
	} {
		got := RenderSnapshotDirect(Snapshot{Now: time.Date(2026, 12, 9, 9, 30, 0, 0, time.UTC), Zone: "UTC", Language: lang.language, BriefingHints: want}, lang.language)
		if !strings.Contains(got, lang.label) {
			t.Fatalf("direct snapshot (%s) missing %q:\n%s", lang.language, lang.label, got)
		}
	}
	// No explicit styles: the hint line is absent entirely (zero noise).
	if got := RenderSnapshotDirect(Snapshot{Now: time.Date(2026, 12, 9, 9, 30, 0, 0, time.UTC), Zone: "UTC"}, "English"); strings.Contains(got, "brief") {
		t.Fatalf("empty hints must render no briefing line:\n%s", got)
	}
}

func TestSnapshotCollaborationRoles(t *testing.T) {
	for _, lang := range []struct {
		language       string
		heading        string
		missingProfile string
	}{
		{"", "协作角色（单角色选 `tier`，多阶段交接/独立复核用 `role_pipeline`）", "模型方案已不存在"},
		{"English", "Collaboration roles (choose `tier` for one worker, or `role_pipeline` for multi-stage handoffs)", "Missing model profile"},
		{"日本語", "協力ロール（単独実行は `tier`、複数段階の引き継ぎ・独立レビューは `role_pipeline`）", "モデルプロファイルが見つかりません"},
	} {
		t.Run(lang.language, func(t *testing.T) {
			snapshot := Snapshot{
				Now: time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC), Zone: "UTC",
				Language: lang.language, DefaultCodingAgent: "Legacy coding default",
				Roles: []SnapshotRole{{
					Handle: "review", Name: "Deep review", Launcher: "local", Model: "review-model",
					Effort: "high", Speed: "fast", Description: "Review changes with a clear checklist.",
				}},
			}
			for _, tc := range []struct {
				profile *SnapshotProfile
				suffix  string
			}{
				{nil, ""},
				{&SnapshotProfile{ID: "focus", Name: "Focus"}, " · Focus (focus)"},
				{&SnapshotProfile{ID: "focus", Gone: true}, " · " + lang.missingProfile + " (focus)"},
			} {
				snapshot.ModelProfile = tc.profile
				got := RenderSnapshot(snapshot)
				want := "- " + lang.heading + tc.suffix + "\n  - @review (Deep review) · local · review-model · high · fast — Review changes with a clear checklist.\n"
				if !strings.Contains(got, want) {
					t.Errorf("snapshot missing role section %q:\n%s", want, got)
				}
				if strings.Contains(got, snapshot.DefaultCodingAgent) {
					t.Error("snapshot rendered a Coding default alongside the role catalog")
				}
			}
		})
	}
}
