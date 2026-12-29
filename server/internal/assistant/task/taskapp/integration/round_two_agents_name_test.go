package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"testing/synctest"
	"time"
)

// TestAnInterruptionOnAnotherComputerNamesThatComputer: the first agent rests on Box with its turn from the round
// before; the second agent, on Box2, starts the next round and is interrupted. The receipt names the computer of the
// run it is about (#10465), Box2, also when the turn that stands for the round was chosen after another one's: with
// Box2's clock behind, the first agent is the one whose row was updated last, and its earlier turn yields to the
// interruption only once the settlement has looked at it (#42817).
//
// What the supervisor is told is not checked here: its message names the agent whose row changed last, not the run
// of the receipt, so in the first case it names Box (#48429).
func TestAnInterruptionOnAnotherComputerNamesThatComputer(t *testing.T) {
	roundTimings(t)
	judge := newRoundJudge(t)
	for _, tc := range []struct {
		name    string
		skew    time.Duration
		stopped bool
	}{
		{"heard, with the other computer's clock behind", -time.Hour, false},
		{"heard, with the clocks alike", 0, false},
		{"found by the sweep, the runtime gone", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				store := newResumeFakeStore()
				w := newRoundWorld(t, judge, store, "box2", tc.skew)
				defer func() { w.end() }()
				w.starts(1)
				w.spend(roundStep)
				w.ends(1, false, tc.stopped, !tc.stopped)
				w.spend(roundStep)
				w.sweeps()
				var receipts []string
				rows, _ := store.Feed(context.Background(), "", time.Time{}, 0)
				for _, row := range rows {
					var body struct{ State, Machine string }
					if row.Kind == "receipt" && row.Ref == w.todoID && json.Unmarshal(row.Body, &body) == nil && body.State == "interrupted" {
						receipts = append(receipts, body.Machine)
					}
				}
				if fmt.Sprint(receipts) != "[Box2]" {
					t.Errorf("the interruption's receipts name %v, want the second agent's computer once: [Box2]", receipts)
				}
			})
		})
	}
}
