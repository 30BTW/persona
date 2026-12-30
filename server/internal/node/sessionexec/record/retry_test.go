package record

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestRetryKeepPreservesLaterWrites(t *testing.T) {
	var tasks []string
	id, ws, host, label := "", "", "", ""
	sw := &proto.PendingSwitch{}
	queued := &recordwire.QueuedModel{}

	before := NewRetryGroup(nil, "", "", "", "", nil, nil)
	cur := NewRetryGroup([]string{"task-written-during-restart"}, "tid", "ws", "host", "label", sw, queued)

	NewRetryFieldSet(&tasks, &id, &ws, &host, &label, &sw, &queued).Keep(cur, before)

	if !slices.Equal(tasks, []string{"task-written-during-restart"}) {
		t.Fatalf("tasks = %v, want the later write", tasks)
	}
	if id != "tid" || ws != "ws" || host != "host" || label != "label" {
		t.Fatalf("placement = %q/%q/%q/%q", id, ws, host, label)
	}
	if sw == nil || queued == nil {
		t.Fatal("pending pair was not preserved")
	}
}

func TestRetryResetUnchangedClearsSameSnapshotGroups(t *testing.T) {
	tasks := []string{"old-task"}
	sw := &proto.PendingSwitch{}
	queued := &recordwire.QueuedModel{}

	before := NewRetryGroup(tasks, "tid", "ws", "host", "label", sw, queued)
	// The row still equals the snapshot: the new conversation resets them.
	NewRetryFieldSet(&tasks, new(string), new(string), new(string), new(string), &sw, &queued).
		ResetUnchanged(before, before)

	if tasks != nil {
		t.Fatalf("tasks = %v, want nil after reset", tasks)
	}
	if sw != nil || queued != nil {
		t.Fatal("pending pair was not cleared")
	}
}
