//go:build unix

package assistant

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestClaudeQueueEditDuringReport(t *testing.T) {
	base := filepath.Join(t.TempDir(), "inputs.json")
	q := failureQueue("A", "B")
	q.path = tuisubmit.QueuePath(base)
	stage := func(id string) {
		t.Helper()
		c, err := stageChange(t.Context(), q.path, []agentexec.ProcessInput{{ID: agentexec.MessageID(id), DeliveryID: wireids.ClientMsgID(id), Text: id}})
		if err != nil {
			t.Fatal(err)
		}
		if err := c.finish([]string{id}); err != nil {
			t.Fatal(err)
		}
	}
	stage("old")
	calls := 0
	_, err := tuisubmit.FlushInputReports(t.Context(), base, func(ctx context.Context, r devicewire.ModelInputReport) error {
		if r.ClientMsgID != "old" {
			t.Fatalf("unexpected report %+v", r)
		}
		// Keep the RPC outstanding until the edits and new staging finish.
		ctx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		var deliveries sessionexec.Deliveries
		for range 2 {
			err := deliveries.OnceReplacing("U", nil, func() error {
				calls++
				return q.urgent(ctx)
			})
			if err != nil || !slices.Equal(q.queued(), []string{"U", "A", "B"}) {
				t.Errorf("queue %v, calls %d, uncertain %v: %v", q.queued(), calls, sessionexec.MaybeDelivered(err), err)
			}
		}
		if err := q.edit(ctx, []int{0, 2, 1}, nil); err != nil || !slices.Equal(q.queued(), []string{"U", "B", "A"}) {
			t.Fatalf("reorder during report: %v, %v", q.queued(), err)
		}
		stage("next")
		stage("old") // a later attempt under the same delivery ID
		return nil
	})
	if err != nil || calls != 1 {
		t.Fatalf("report %v, urgent writes %d", err, calls)
	}
	checkQueueReports(t, base, "next", "old")
}

func TestClaudeQueueContinuesAfterOneWriteFailure(t *testing.T) {
	for _, mode := range []string{"urgent", "reorder"} {
		t.Run(mode, func(t *testing.T) {
			urgent := mode == "urgent"
			base := filepath.Join(t.TempDir(), "inputs.json")
			queued, want := []string{"A", "C"}, []string{"U", "C"}
			if !urgent {
				queued, want = []string{"C", "A"}, []string{"C"}
			}
			q := failureQueue(queued...)
			q.path, q.failAt, q.once = tuisubmit.QueuePath(base), "A", true
			var err error
			if urgent {
				err = q.urgent(t.Context())
			} else {
				err = q.edit(t.Context(), []int{1, 0}, nil)
			}
			if err == nil || UrgentAccepted(err) != urgent || !slices.Equal(q.queued(), want) {
				t.Errorf("urgent %v: queue %v, error %v", urgent, q.queued(), err)
			}
			checkQueueReports(t, base, "A")
		})
	}
}

func TestClaudeQueueExitBeforeReportAck(t *testing.T) {
	const child = "PERSONA_TEST_QUEUE_REPORT_EXIT"
	if base := os.Getenv(child); base != "" {
		_, err := tuisubmit.FlushInputReports(t.Context(), base, func(_ context.Context, r devicewire.ModelInputReport) error {
			if r.ClientMsgID == "A" && r.State == devicewire.ModelInputUnconfirmed {
				os.Exit(19) // Report sent, local acknowledgement not committed.
			}
			return errors.New("unexpected report")
		})
		t.Fatalf("did not exit during report: %v", err)
	}
	base := filepath.Join(t.TempDir(), "inputs.json")
	q := failureQueue("A")
	q.path = tuisubmit.QueuePath(base)
	q.failAt = "A"
	if err := q.urgent(t.Context()); !UrgentAccepted(err) {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestClaudeQueueExitBeforeReportAck$")
	cmd.Env = []string{child + "=" + base}
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 19 {
		t.Fatalf("child %v: %s", err, out)
	}
	j, retry, _, err := tuisubmit.PrepareInputJournal(t.Context(), q.path)
	if err != nil {
		t.Fatal(err)
	}
	j.Close()
	if len(retry) != 0 {
		t.Fatalf("replayed %d messages", len(retry))
	}
	checkQueueReports(t, base, "A")
}
