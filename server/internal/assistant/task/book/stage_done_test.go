package book

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/stages"
)

// Closed with nothing left to deploy, the strip ends with Done; deployed, held, cancelled, failed or general work does not.
func TestStageDone(t *testing.T) {
	done := time.Now()
	pr := "https://github.com/o/r/pull/7"
	for _, tc := range []struct {
		name string
		todo Todo
		want bool
	}{
		{"accepted at develop", Todo{DoneAt: &done, DoneBy: "review", Stage: "develop", StageKind: "code"}, true},
		{"closed by the judge at develop", Todo{DoneAt: &done, DoneBy: "auto", Stage: "develop", StageKind: "code"}, true},
		{"kind from an older hub", Todo{DoneAt: &done, Stage: "develop"}, true},
		{"nothing to ship after a merge", Todo{DoneAt: &done, Stage: "merge", StageKind: "code", PRURL: pr,
			Delivery: &stages.TodoDelivery{State: stages.DeliveryNone}}, true},
		{"still open", Todo{Stage: "develop", StageKind: "code"}, false},
		{"general", Todo{DoneAt: &done, Stage: "develop", StageKind: "general"}, false},
		{"no stage", Todo{DoneAt: &done, StageKind: "code"}, false},
		{"cancelled", Todo{DoneAt: &done, DoneBy: "cancelled", Stage: "develop", StageKind: "code"}, false},
		{"cancelled, with its time", Todo{DoneAt: &done, CancelledAt: &done, Stage: "develop", StageKind: "code"}, false},
		{"failed start", Todo{DoneAt: &done, StartError: "offline", Stage: "develop", StageKind: "code"}, false},
		{"deployed", Todo{DoneAt: &done, Stage: "deploy", StageKind: "code", PRURL: pr}, false},
		{"verified", Todo{DoneAt: &done, Stage: "verify", StageKind: "code", PRURL: pr}, false},
		{"held at merge", Todo{DoneAt: &done, Stage: "merge", StageKind: "code", PRURL: pr,
			Delivery: &stages.TodoDelivery{State: stages.DeliveryMerged}}, false},
		{"merged, delivery not said", Todo{DoneAt: &done, Stage: "merge", StageKind: "code", PRURL: pr}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := StageDone(tc.todo); got != tc.want {
				t.Fatalf("StageDone = %v, want %v", got, tc.want)
			}
		})
	}
}
