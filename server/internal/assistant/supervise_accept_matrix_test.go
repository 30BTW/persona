//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/acceptlanding"
)

// Keep the complete owner review matrix together at both the production predicate
// and real task_review boundary; an otherwise-met check must not hide a gap.
func TestGoalAcceptanceMatrix(t *testing.T) {
	for _, tc := range []struct {
		text string
		gap  bool
	}{
		{"待验证", true}, {"仍缺截图", true}, {"Checks passed\nmissing screenshots", true}, // i18n-ignore: literal agent evidence
		{"pending", true}, {"not yet", true}, {"not yet done", true}, {"CI pending", true},
		{"待执行", true}, {"未完成", true}, {"测试尚未完成", true}, {"线上未验证", true}, // i18n-ignore: literal agent evidence
		{"待办已全部完成", false}, {"未发现错误", false}, {"No pending work remains", false}, // i18n-ignore: literal completed/negative agent evidence
		{"Pending checks are complete", false}, {"Verified the missing-field regression", false},
		{"No pending work remains; 待执行", true}, // i18n-ignore: negation does not settle a later gap
		{"Pending checks are complete; CI pending", true},
		{"CI pending; Pending checks are complete", true},
		{"Pending checks are complete; No pending work remains", false},
		{"Pending checks are incomplete", true},
		{"Pending checks are complete but CI is pending", true},
	} {
		t.Run(tc.text, func(t *testing.T) {
			if got := acceptlanding.EvidenceHasGap(tc.text); got != tc.gap {
				t.Errorf("gap=%v, want %v", got, tc.gap)
			}
			for _, policy := range []string{orchestrationGuided, orchestrationAutonomous} {
				t.Run(policy, func(t *testing.T) {
					s, _, todo := acceptanceGapTask(t, "The analysis is ready.")
					setSettings(t, s, func(v *Settings) { v.OrchestrationPolicy = policy })
					checks := metChecks()
					checks[0].Evidence = tc.text
					before := len(todoNow(s, todo.ID).Supervision.Reviews)
					_, err := s.runTool(t.Context(), "server", "conv1", "task_review", reviewRaw(t, todo.ID, map[string]any{
						"verdict": reviewAccepted, "note": "Verified result", "checks": checks,
					}))
					current := todoNow(s, todo.ID)
					if tc.gap {
						if err == nil || !strings.Contains(err.Error(), "outstanding acceptance gap") {
							t.Errorf("bare accepted did not refuse: %v", err)
						}
						if current.DoneAt != nil || len(current.Supervision.Reviews) != before {
							t.Error("refusal changed completion or review history")
						}
					} else {
						if err != nil {
							t.Errorf("completed/negative evidence refused: %v", err)
						}
						if current.DoneAt == nil {
							t.Error("completed evidence did not close the task")
						}
					}
				})
			}
		})
	}
}
