package assistant

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/proto"
)

// A live switch or a resume keeps the epoch it ran on; a handoff, and an item saved before levels, begins the next one:
// the limit fallback's return and its ownership check read the epoch a switch left this way.
func TestEpochAfterFollowsTheLevel(t *testing.T) {
	for level, want := range map[proto.SwitchLevel]int64{models.SwitchLive: 4, models.SwitchResume: 4, models.SwitchHandoff: 5, "": 5} {
		if got := (conversationSwitchItem{ExpectedEpoch: 4, Level: level}).epochAfter(); got != want {
			t.Errorf("level %q: epochAfter = %d, want %d", level, got, want)
		}
	}
	st := &conversationSwitchState{Batches: []conversationSwitchBatch{{ID: "f", Fallback: &conversationSwitchFallback{},
		Items: []conversationSwitchItem{{ExpectedEpoch: 4, Level: models.SwitchResume, Outcome: conversationSwitchSwitched}}}}}
	if !limitFallbackOwnsEpoch(st, "f", 4) || limitFallbackOwnsEpoch(st, "f", 5) {
		t.Fatal("a resumed fallback does not own the epoch it kept")
	}
}
