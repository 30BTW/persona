//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"strings"
	"testing"
)

func TestExternalEventParkWithoutWatchIsAcceptedWithAdvice(t *testing.T) {
	s, _, todo := newSupervisedService(t)
	answer, err := reviewErr(s, todo.ID, parkEvidenceArgs("external_event"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(answer, "add evidence.watch") {
		t.Fatalf("accepted receipt lacks watch advice: %s", answer)
	}
	current := todoNow(s, todo.ID)
	if current.Supervision.State != reviewParked || current.DoneAt != nil || current.Supervision.parking() == nil {
		t.Fatalf("advice must leave the accepted park open: %+v", current)
	}
}
