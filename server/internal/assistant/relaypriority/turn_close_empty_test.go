package relaypriority

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/proto"
)

// A task turn that already got its native close but produced no reply must end
// as a failure even when a later episode follows it in the transcript. The
// non-current segment used to fall through to the wait-for-newer-turn branch
// with no timeout, leaving the task stuck in "working" forever after a
// restart or a delayed observation.
func TestObserveTaskClosedEmptyTurnAfterLaterBoundaryFails(t *testing.T) {
	idle := proto.Session{Status: proto.StatusIdle}
	attempted := time.Now().Add(-time.Hour)

	for _, suffix := range []struct {
		name  string
		items []proto.Item
	}{
		{
			name: "later owner message",
			items: []proto.Item{
				{ID: "u1", Role: "user", Kind: proto.KindText, ClientMsgID: "input-1", Text: "run it"},
				{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "Opening.", CodexHeartbeatQuiet: true},
				{ID: "end1", Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{TurnID: "t1", UserItemID: "u1"}},
				{ID: "u2", Role: "user", Kind: proto.KindText, Text: "a later owner message"},
				{ID: "a2", Role: "assistant", Kind: proto.KindText, Text: "later answer"},
			},
		},
		{
			name: "synthetic wake after close",
			items: []proto.Item{
				{ID: "u1", Role: "user", Kind: proto.KindText, ClientMsgID: "input-1", Text: "run it"},
				{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "Opening.", CodexHeartbeatQuiet: true},
				{ID: "end1", Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{TurnID: "t1", UserItemID: "u1"}},
				{ID: "w1", Role: "system", Kind: proto.KindNotice, Wake: true, Text: "background update"},
			},
		},
	} {
		t.Run(suffix.name, func(t *testing.T) {
			state, text, _, _, _ := ObserveTask(
				"working", "task-1", "input-1", suffix.items, idle, attempted,
				false, "", time.Time{}, false, nil, 10*time.Minute)
			if state != "failed" || !strings.Contains(text, "without a result") {
				t.Fatalf("ObserveTask = (%q, %q), want failed without-a-result", state, text)
			}
		})
	}
}

// TestObserveTaskClosedEmptyTurnProperty randomizes the trailing episode that
// follows a closed empty task turn. The boundary kind and a trailing answer
// alternate deterministically so every run covers both shapes; rapid varies
// the number of later assistant entries and the elapsed attempt age.
func TestObserveTaskClosedEmptyTurnProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		idle := proto.Session{Status: proto.StatusIdle}
		rounds := rapid.IntRange(4, 10).Draw(rt, "rounds")
		kinds := map[int]int{}
		withAnswer := 0

		for round := range rounds {
			kind := round % 2
			hasAnswer := round%2 == 1
			if hasAnswer {
				withAnswer++
			}
			kinds[kind]++

			var tail []proto.Item
			if kind == 0 {
				tail = []proto.Item{{ID: "u2", Role: "user", Kind: proto.KindText, Text: "later message"}}
			} else {
				tail = []proto.Item{{ID: "w1", Role: "system", Kind: proto.KindNotice, Wake: true, Text: "wake"}}
			}
			if hasAnswer {
				for i := range rapid.IntRange(1, 3).Draw(rt, "later answers") {
					tail = append(tail, proto.Item{
						ID:   "a2-" + strconv.Itoa(i),
						Role: "assistant", Kind: proto.KindText, Text: "later answer",
					})
				}
			}
			items := []proto.Item{
				{ID: "u1", Role: "user", Kind: proto.KindText, ClientMsgID: "input-1", Text: "run it"},
				{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "Opening.", CodexHeartbeatQuiet: true},
				{ID: "end1", Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{TurnID: "t1", UserItemID: "u1"}},
			}
			items = append(items, tail...)

			attempted := time.Now().Add(-time.Duration(rapid.IntRange(1, 60).Draw(rt, "minutes")) * time.Minute)
			state, text, _, _, _ := ObserveTask(
				"working", "task-1", "input-1", items, idle, attempted,
				false, "", time.Time{}, false, nil, 10*time.Minute)
			if state != "failed" || !strings.Contains(text, "without a result") {
				rt.Fatalf("round %d boundary=%d answer=%v: state=%q text=%q, want failed without-a-result", round, kind, hasAnswer, state, text)
			}
		}

		if len(kinds) != 2 || kinds[0] == 0 || kinds[1] == 0 {
			rt.Fatalf("both boundary kinds must be covered, got %v", kinds)
		}
		if withAnswer == 0 {
			rt.Fatal("no round appended a trailing assistant reply")
		}
	})
}
