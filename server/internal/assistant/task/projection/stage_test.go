package projection_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/task/projection"
	"pgregory.net/rapid"
)

func TestObservedTaskStage(t *testing.T) {
	type pr struct {
		state, review, checks string
		draft, conflicts      bool
	}
	ready := pr{state: "open", review: "approved", checks: "success"}
	merged := pr{state: "merged"}
	draft := pr{state: "open", draft: true}
	unapproved := pr{state: "open", review: "pending", checks: "success"}
	for _, tc := range []struct {
		name, recorded, delivery, want string
		unobserved                     bool
		prs                            []pr
	}{
		{name: "no evidence"},
		{name: "legacy stage", recorded: "review", want: "review"},
		{name: "legacy unknown stage", recorded: "future_stage", want: "future_stage"},
		{name: "draft", recorded: "plan", want: "develop", prs: []pr{draft}},
		{name: "open", want: "review", prs: []pr{unapproved}},
		{name: "approved with green checks", want: "merge", prs: []pr{ready}},
		{name: "approved without configured checks", want: "merge", prs: []pr{{state: "open", review: "approved", checks: "none"}}},
		{name: "changes requested", want: "review", prs: []pr{{state: "open", review: "changes_requested", checks: "success"}}},
		{name: "pending checks", want: "review", prs: []pr{{state: "open", review: "approved", checks: "pending"}}},
		{name: "failed checks", want: "review", prs: []pr{{state: "open", review: "approved", checks: "failure"}}},
		{name: "unknown checks", want: "review", prs: []pr{{state: "open", review: "approved", checks: "unknown"}}},
		{name: "conflict", want: "review", prs: []pr{{state: "open", review: "approved", checks: "success", conflicts: true}}},
		{name: "every open PR ready", want: "merge", prs: []pr{ready, merged, ready}},
		{name: "open earlier PR blocks merge", want: "review", prs: []pr{ready, unapproved}},
		{name: "draft earlier PR blocks merge", want: "develop", prs: []pr{ready, draft}},
		{name: "draft does not erase recorded review", recorded: "review", want: "review", prs: []pr{ready, draft}},
		{name: "new unobserved PR blocks earlier approval", want: "review", unobserved: true, prs: []pr{ready}},
		{name: "new unobserved PR blocks earlier merge", recorded: "develop", want: "develop", unobserved: true, prs: []pr{merged}},
		{name: "unknown PR state blocks promotion", want: "review", prs: []pr{ready, {state: "future_state"}}},
		{name: "old merge with open follow-up", want: "review", prs: []pr{merged, unapproved}},
		{name: "old merge hold with open follow-up", delivery: "merge", want: "review", prs: []pr{merged, unapproved}},
		{name: "old merge hold with unobserved follow-up", recorded: "develop", delivery: "merge", want: "develop", unobserved: true, prs: []pr{merged}},
		{name: "recorded merge with follow-up", recorded: "merge", want: "merge", prs: []pr{unapproved}},
		{name: "all observed work merged or closed", want: "merge", prs: []pr{merged, {state: "closed"}}},
		{name: "closed without merge", recorded: "develop", want: "develop", prs: []pr{{state: "closed"}}},
		{name: "delivery submitted", recorded: "develop", delivery: "review", want: "review"},
		{name: "delivery merged", recorded: "review", delivery: "merge", want: "merge"},
		{name: "delivery deployed", delivery: "deploy", want: "deploy", prs: []pr{merged}},
		{name: "stale facts cannot erase verification", recorded: "verify", delivery: "review", want: "verify", prs: []pr{unapproved}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var progress projection.PRProgress
			for _, p := range tc.prs {
				progress.Observe(p.state, p.review, p.checks, p.draft, p.conflicts)
			}
			if got := progress.Stage(tc.recorded, tc.delivery, tc.unobserved); got != tc.want {
				t.Errorf("stage = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestObservedTaskStageKeepsRecordedFloor(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		stages := []string{"plan", "develop", "review", "merge", "deploy", "verify"}
		recorded := rapid.SampledFrom(stages).Draw(t, "recorded")
		delivery := rapid.SampledFrom([]string{"", "review", "merge", "deploy"}).Draw(t, "delivery")
		unobserved := rapid.Bool().Draw(t, "unobserved links")
		count := rapid.IntRange(0, 20).Draw(t, "PR count")
		var progress projection.PRProgress
		for i := 0; i < count; i++ {
			state := rapid.SampledFrom([]string{"open", "closed", "merged", "unknown"}).Draw(t, "state")
			review := rapid.SampledFrom([]string{"approved", "changes_requested", "pending"}).Draw(t, "review")
			checks := rapid.SampledFrom([]string{"success", "pending", "failure", "none"}).Draw(t, "checks")
			progress.Observe(state, review, checks, rapid.Bool().Draw(t, "draft"), rapid.Bool().Draw(t, "conflicts"))
		}
		got := progress.Stage(recorded, delivery, unobserved)
		if projection.StageIndex(got) < projection.StageIndex(recorded) {
			t.Fatalf("recorded stage fell from %q to %q", recorded, got)
		}
		if (got == "verify") != (recorded == "verify") {
			t.Fatalf("recorded stage %q, observed stage %q: only recording verification should reach Verified", recorded, got)
		}
	})
}
