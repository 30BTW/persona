package selfcheck

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestIsValidPRURLAndContainsPRURL(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want bool
	}{
		{"github_pull", "https://github.com/nwverse/persona/pull/42", true},
		{"github_pull_files", "https://github.com/nwverse/persona/pull/42/files", true},
		{"github_pull_commit_sha", "https://github.com/nwverse/persona/pull/42/commits/abcdef123456", true},
		{"github_pull_check_id", "https://github.com/nwverse/persona/pull/42/checks/987654", true},
		{"github_pull_query_and_punct", "https://github.com/nwverse/persona/pull/42?w=1).", true},
		{"github_pull_cjk_punct", "https://github.com/nwverse/persona/pull/99\u3002", true},
		{"gitlab_dash_mr", "https://gitlab.example.com/group/sub/project/-/merge_requests/108", true},
		{"gitlab_dash_mr_diffs", "https://gitlab.example.com/group/project/-/merge_requests/108/diffs", true},
		{"gitlab_plain_mr", "https://git.example.com/org/repo/merge_requests/17", true},
		{"gitea_pulls", "https://gitea.example.com/org/repo/pulls/7", true},
		{"bitbucket_pull_requests", "https://bitbucket.example.com/org/repo/pull-requests/15", true},
		{"reject_github_issue", "https://github.com/nwverse/persona/issues/42", false},
		{"reject_zero_number", "https://github.com/nwverse/persona/pull/0", false},
		{"reject_non_numeric", "https://github.com/nwverse/persona/pull/abc", false},
		{"reject_missing_owner_repo", "https://example.com/pull/42", false},
		{"reject_bare_relative", "pull/42", false},
		{"reject_unknown_subpath", "https://git.example.com/org/repo/pull/42/arbitrary/extra", false},
		{"reject_multi_segment_files_tail", "https://github.com/org/repo/pull/42/files/arbitrary/extra", false},
		{"reject_two_segment_files_tail", "https://github.com/org/repo/pull/42/files/extra", false},
		{"reject_bad_commit_sha", "https://github.com/org/repo/pull/42/commits/not-a-sha", false},
		{"reject_bad_check_id", "https://github.com/org/repo/pull/42/checks/not-a-number", false},
		{"reject_non_http_scheme", "ftp://github.com/org/repo/pull/42", false},
		{"reject_empty", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsValidPRURL(tc.raw); got != tc.want {
				t.Fatalf("IsValidPRURL(%q) = %v, want %v", tc.raw, got, tc.want)
			}
		})
	}

	if !ContainsPRURL("Shipped fix in https://github.com/org/app/pull/123, ready.") {
		t.Fatal("ContainsPRURL missed valid PR URL in prose")
	}
	for _, cjkCase := range []string{
		"\u5df2\u5408\u5165 https://github.com/org/repo/pull/42\uff0c\u5df2\u5b8c\u6210\u56de\u5f52\u6d4b\u8bd5",
		"\uff08https://github.com/org/repo/pull/42\uff09\u5df2\u9a8c\u8bc1",
		"https://github.com/org/repo/pull/42\u3002\u6b21\u306e\u30bf\u30b9\u30af\u3078",
	} {
		if !ContainsPRURL(cjkCase) {
			t.Fatalf("ContainsPRURL missed CJK mid-sentence PR URL: %q", cjkCase)
		}
	}
	if ContainsPRURL("Tracked in https://github.com/org/app/issues/123 and pull/456") {
		t.Fatal("ContainsPRURL matched non-PR issue or bare text")
	}
}

func TestComputeEfficiencyWindowingDedupAutoReviewAndZeroSafety(t *testing.T) {
	until := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	win24h := until.Add(-24 * time.Hour)
	win7d := until.Add(-7 * 24 * time.Hour)

	samples := []TodoSample{
		// 1. Completed in 24h with TWO PR URLs (PRURL + notes) -> deduplicated to 1 deliverable.
		NewTodoSample(false).
			WithCompleted(until.Add(-2*time.Hour)).
			WithURLs("https://github.com/org/repo/pull/10").
			WithTexts("Follow-up https://gitlab.example.com/org/repo/-/merge_requests/11").
			WithAutoReview(until.Add(-3*time.Hour), false, assistantwire.AutoReviewRunStateClean, assistantwire.AutoReviewOutcomeClean, 0),
		// 2. Completed at exact win24hStart (INCLUDED in 24h and 7d), issue URL only (NOT a PR deliverable).
		NewTodoSample(false).
			WithCompleted(win24h).
			WithTexts("Closed https://github.com/org/repo/issues/99").
			WithAutoReview(win24h, false, assistantwire.AutoReviewRunStateBlocking, assistantwire.AutoReviewOutcomeBlocking, 2),
		// 3. Completed in 7d (outside 24h) at exact win7dStart (INCLUDED in 7d) with known stored PR link.
		NewTodoSample(false).
			WithCompleted(win7d).
			WithKnownPR(true).
			WithAutoReview(win7d, false, assistantwire.AutoReviewRunStateClean, "", 0),
		// 4. Completed in 7d (3d ago) with prose GitLab MR URL; review failed (permission blocked).
		NewTodoSample(false).
			WithCompleted(until.Add(-72*time.Hour)).
			WithTexts("Merged https://git.example.com/team/app/merge_requests/55").
			WithAutoReview(until.Add(-70*time.Hour), false, assistantwire.AutoReviewRunStateFailed, assistantwire.AutoReviewOutcomePermissionBlocked, 0),
		// 5. Completed at exact until -> EXCLUDED by half-open [start, until)!
		NewTodoSample(false).
			WithCompleted(until).
			WithURLs("https://github.com/org/repo/pull/77").
			WithAutoReview(until, false, assistantwire.AutoReviewRunStateClean, assistantwire.AutoReviewOutcomeClean, 0),
		// 6. Completed before win7dStart -> EXCLUDED.
		NewTodoSample(false).
			WithCompleted(win7d.Add(-time.Second)).
			WithURLs("https://github.com/org/repo/pull/78").
			WithAutoReview(win7d.Add(-time.Second), false, assistantwire.AutoReviewRunStateClean, assistantwire.AutoReviewOutcomeClean, 0),
		// 7. ProbeDir todo -> EXCLUDED from both completed todos and auto-reviews.
		NewTodoSample(true).
			WithCompleted(until.Add(-1*time.Hour)).
			WithURLs("https://github.com/org/repo/pull/79").
			WithAutoReview(until.Add(-1*time.Hour), false, assistantwire.AutoReviewRunStateClean, assistantwire.AutoReviewOutcomeClean, 0),
		// 8. Open todo with probeDir auto-review -> EXCLUDED from auto-review counts.
		NewTodoSample(false).
			WithAutoReview(until.Add(-1*time.Hour), true, assistantwire.AutoReviewRunStateFailed, assistantwire.AutoReviewOutcomeTimedOut, 0),
		// 9. Open todo with in-progress / skipped / cancelled auto-reviews -> NOT counted as terminal clean/blocking/failed.
		NewTodoSample(false).
			WithAutoReview(until.Add(-30*time.Minute), false, assistantwire.AutoReviewRunStateRunning, "", 0),
		NewTodoSample(false).
			WithAutoReview(until.Add(-40*time.Minute), false, assistantwire.AutoReviewRunStateSkipped, assistantwire.AutoReviewOutcomeSkipped, 0),
		NewTodoSample(false).
			WithAutoReview(until.Add(-50*time.Minute), false, assistantwire.AutoReviewRunStateCancelled, assistantwire.AutoReviewOutcomeCancelled, 0),
		// 10. Open todo with fallback StartedAt timestamp (no EndedAt) and Outcome-only failed timeout.
		NewTodoSample(false).
			WithAutoReview(until.Add(-4*time.Hour), false, "", assistantwire.AutoReviewOutcomeTimedOut, 0),
		// 11. Open todo with clean state + blocking > 0 -> counted as blocking defensively.
		NewTodoSample(false).
			WithAutoReview(until.Add(-5*time.Hour), false, assistantwire.AutoReviewRunStateClean, "", 1),
	}

	eff := ComputeEfficiency(samples, win7d, win24h, until, 4_000_000, false)
	if eff.Unknown {
		t.Fatalf("expected Unknown=false, got %+v", eff)
	}
	if eff.TodosCompleted24h != 2 || eff.TodosCompleted7d != 4 {
		t.Fatalf("completed = (%d, %d), want (2, 4)", eff.TodosCompleted24h, eff.TodosCompleted7d)
	}
	if eff.PRDeliverables24h != 1 || eff.PRDeliverables7d != 3 {
		t.Fatalf("pr deliverables = (%d, %d), want (1, 3)", eff.PRDeliverables24h, eff.PRDeliverables7d)
	}
	if eff.AutoReviewClean7d != 2 || eff.AutoReviewBlocking7d != 2 || eff.AutoReviewFailed7d != 2 {
		t.Fatalf("auto reviews = clean:%d blocking:%d failed:%d, want 2/2/2",
			eff.AutoReviewClean7d, eff.AutoReviewBlocking7d, eff.AutoReviewFailed7d)
	}
	if math.Abs(eff.AutoReviewCleanRate7d-0.5) > 1e-9 {
		t.Fatalf("clean rate = %v, want 0.5", eff.AutoReviewCleanRate7d)
	}
	if eff.TokensPerCompletedTodo7d != 1_000_000 {
		t.Fatalf("tokens/todo = %d, want 1000000", eff.TokensPerCompletedTodo7d)
	}

	// UsageUnknown MUST force TokensPerCompletedTodo7d == 0 even when TotalTokens7d > 0.
	effUnknownUsage := ComputeEfficiency(samples, win7d, win24h, until, 4_000_000, true)
	if effUnknownUsage.TokensPerCompletedTodo7d != 0 {
		t.Fatalf("expected tokens/todo = 0 when usageUnknown=true, got %d", effUnknownUsage.TokensPerCompletedTodo7d)
	}

	// Zero-denominator safety: empty samples -> strictly 0 rate & 0 tokens/todo, finite JSON.
	empty := ComputeEfficiency(nil, win7d, win24h, until, 500_000, false)
	if empty.AutoReviewCleanRate7d != 0 || empty.TokensPerCompletedTodo7d != 0 {
		t.Fatalf("expected zeros on empty samples, got %+v", empty)
	}
	raw, err := json.Marshal(empty)
	if err != nil {
		t.Fatalf("marshal empty efficiency: %v", err)
	}
	if strings.Contains(string(raw), "NaN") || strings.Contains(string(raw), "Inf") {
		t.Fatalf("non-finite JSON output: %s", raw)
	}
	if HasEfficiencySignal(empty) || HasEfficiencyDisplay(empty) {
		t.Fatalf("empty efficiency should have no signal/display: %+v", empty)
	}
	unknownEff := &assistantwire.SelfCheckEfficiency{Unknown: true}
	if !HasEfficiencySignal(unknownEff) || HasEfficiencyDisplay(unknownEff) {
		t.Fatalf("unknown efficiency should signal true and display false")
	}
}

func TestFormatCompactTokens(t *testing.T) {
	cases := []struct {
		in   int64
		want string
	}{
		{-5, "0"},
		{0, "0"},
		{950, "950"},
		{1_000, "1K"},
		{12_500, "12.5K"},
		{1_000_000, "1M"},
		{2_340_000, "2.3M"},
		{3_400_000_000, "3.4B"},
	}
	for _, tc := range cases {
		if got := FormatCompactTokens(tc.in); got != tc.want {
			t.Errorf("FormatCompactTokens(%d) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
