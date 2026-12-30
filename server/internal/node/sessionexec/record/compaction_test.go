package record

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestFinishRunningCompactionTerminalOnce(t *testing.T) {
	started := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	now := started.Add(time.Minute)
	c := &proto.Compaction{State: proto.CompactionRunning, StartedAt: started}

	if !FinishRunningCompaction(&c, now, "") {
		t.Fatal("first ending should write the terminal record")
	}
	if c.State != proto.CompactionDone || c.Error != "" || !c.StartedAt.Equal(started) || c.FinishedAt == nil {
		t.Fatalf("done record = %+v", c)
	}
	firstFinished := c.FinishedAt

	// A later failure must not overwrite the done result.
	if FinishRunningCompaction(&c, now.Add(time.Minute), "later failure") {
		t.Fatal("second ending wrote again")
	}
	if c.State != proto.CompactionDone || c.Error != "" || c.FinishedAt == nil || !c.FinishedAt.Equal(*firstFinished) {
		t.Fatalf("second ending overwrote the first: %+v", c)
	}

	failed := &proto.Compaction{State: proto.CompactionRunning, StartedAt: started}
	if !FinishRunningCompaction(&failed, now, "first failure") || failed.State != proto.CompactionFailed || failed.Error != "first failure" {
		t.Fatalf("failure record = %+v", failed)
	}
	if FinishRunningCompaction(&failed, now.Add(time.Minute), "") {
		t.Fatal("a failure ending was overwritten by a later success")
	}
	if failed.Error != "first failure" {
		t.Fatalf("error overwritten: %+v", failed)
	}

	var nilCompaction *proto.Compaction
	if FinishRunningCompaction(&nilCompaction, now, "x") || nilCompaction != nil {
		t.Fatal("nil compaction must not be written")
	}
	done := &proto.Compaction{State: proto.CompactionDone}
	if FinishRunningCompaction(&done, now, "x") {
		t.Fatal("non-running compaction must not be written")
	}
}

func TestStartRunningCompactionAndCwd(t *testing.T) {
	at := time.Now()
	c := StartRunningCompaction(at)
	if c.State != proto.CompactionRunning || !c.StartedAt.Equal(at) {
		t.Fatalf("record = %+v", c)
	}
	if got := FillEmptyCwd("", "/fallback"); got != "/fallback" {
		t.Fatalf("empty cwd = %q", got)
	}
	if got := FillEmptyCwd("/kept", "/fallback"); got != "/kept" {
		t.Fatalf("non-empty cwd = %q", got)
	}
}
