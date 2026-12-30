package prompts_test

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
)

func TestQuestionAskedLaterAndReleasedWithdrawGuidance(t *testing.T) {
	normal := prompts.QuestionAskedLater{ID: "ix_0a1b2c", Until: "11-08 17:04"}
	cases := []struct {
		name string
		got  string
	}{
		{"asked_later", prompts.RenderQuestionAskedLater(normal)},
		{"released", prompts.RenderQuestionReleased(normal)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, want := range []string{
				"ix_0a1b2c",
				"keep the card open",
				"clarifying question",
				"ask_user_withdraw",
				"tool search",
				"do not guess the answer",
			} {
				if !strings.Contains(tc.got, want) {
					t.Errorf("%s result missing %q:\n%s", tc.name, want, tc.got)
				}
			}
		})
	}

	internal := prompts.RenderQuestionReleased(prompts.QuestionAskedLater{
		ID:       "ix_0a1b2c",
		Until:    "11-08 17:04",
		Internal: true,
	})
	if strings.Contains(internal, "clarifying question") {
		t.Errorf("internal released prompt unexpectedly carries owner-chat guidance:\n%s", internal)
	}
}
