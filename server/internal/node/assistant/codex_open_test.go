package assistant

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/nodekit"
)

func TestCodexStartNeverReplaysAnArchivedFreshOpen(t *testing.T) {
	archived := &nodekit.CodexError{Code: -32600, Message: "thread is archived"}
	opens := 0
	err := OpenCodexThread(t.Context(), false, "", "", func() error {
		opens++
		return archived
	}, func(context.Context, string, any, any) error {
		t.Fatal("unexpected unarchive on fresh open")
		return nil
	}, t.Logf)
	if !errors.Is(err, archived) || opens != 1 {
		t.Fatalf("got %v after %d opens", err, opens)
	}
}

func TestAwaitListReportsDeadline(t *testing.T) {
	done := make(chan struct{})
	if AwaitList(done, 0) {
		t.Fatal("a timeout is not a release")
	}
	close(done)
	if !AwaitList(done, time.Minute) {
		t.Fatal("missed release")
	}
}
