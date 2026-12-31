package record

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestRetryKeepPreservesLaterWrites(t *testing.T) {
	sw, queued := &proto.PendingSwitch{}, &recordwire.QueuedModel{}
	cur := decodeRow(wireRow{Tasks: []string{"task-written-during-restart"}, TaskID: "tid", WorkspaceID: "ws", WorkspaceHost: "host", WorkspaceLabel: "label",
		PendingSwitch: sw, PendingModel: queued})
	var v row
	v.keepDuringRetry(cur, row{})
	got := encodeRow(v)
	if !slices.Equal(got.Tasks, []string{"task-written-during-restart"}) {
		t.Fatalf("tasks = %v, want the later write", got.Tasks)
	}
	if got.TaskID != "tid" || got.WorkspaceID != "ws" || got.WorkspaceHost != "host" || got.WorkspaceLabel != "label" {
		t.Fatalf("placement = %q/%q/%q/%q", got.TaskID, got.WorkspaceID, got.WorkspaceHost, got.WorkspaceLabel)
	}
	if got.PendingSwitch != sw || got.PendingModel != queued {
		t.Fatal("pending pair was not preserved")
	}
	// What did not change since the snapshot stays as the start wrote it.
	var fresh row
	if fresh.keepDuringRetry(cur, cur); encodeRow(fresh).TaskID != "" || encodeRow(fresh).Tasks != nil || encodeRow(fresh).PendingModel != nil {
		t.Fatalf("an unchanged group was kept: %+v", encodeRow(fresh))
	}
}
