package supervisepure_test

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/supervisepure"
)

func TestDecisionPushGuidance(t *testing.T) {
	for _, background := range []bool{true, false} {
		for _, notice := range []string{"", " No device was available."} {
			reply := supervisepure.NeedsUserReviewReply("task", "", "owner only", "deadline", "", "", false, false, false, false, false, false, false, false, notice, false, true, background, 0, 0, 0)
			attempted := notice != ""
			if !strings.Contains(reply, notice) || strings.Contains(reply, "notify_user") == attempted || strings.Contains(reply, "Don't push it again") != attempted || strings.Contains(reply, "pushed as usual") {
				t.Errorf("background=%v, notice=%q: %s", background, notice, reply)
			}
		}
	}
}
