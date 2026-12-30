//go:build unix

package assistant

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit"
	"github.com/nwverse/persona/server/internal/proto"
)

func checkQueueReports(t *testing.T, path string, want ...string) {
	t.Helper()
	j, err := tuisubmit.OpenInputJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	retry, _, err := j.Recover(t.Context())
	j.Close()
	if err != nil || len(retry) != 0 {
		t.Fatalf("unexpected replay %d, error %v", len(retry), err)
	}
	var ids []string
	send := func(_ context.Context, r devicewire.ModelInputReport) error {
		if r.State != devicewire.ModelInputUnconfirmed {
			t.Fatalf("unexpected report %+v", r)
		}
		ids = append(ids, string(r.ClientMsgID))
		return nil
	}
	for range 2 {
		if _, err := tuisubmit.FlushInputReports(t.Context(), path, send); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(ids, want) {
		t.Fatalf("reported %v, want %v once", ids, want)
	}
}

func TestClaudeQueueExitBeforeRewrite(t *testing.T) {
	const child = "PERSONA_TEST_QUEUE_EXIT_PATH"
	if path := os.Getenv(child); path != "" {
		q := failureQueueOf(agentexec.ProcessInput{DeliveryID: "photo", Content: tagged("A"), Images: []proto.Image{{Mime: "image/png", Data: "iVBORw0KGgo="}}},
			agentexec.ProcessInput{Text: "B", DeliveryID: "B", Content: tagged("B")})
		q.path = path
		q.again = func(string) {
			if len(q.tags) == 0 { // all cancelled, none rewritten
				os.Exit(17)
			}
		}
		err := q.edit(t.Context(), []int{1, 0}, nil)
		t.Fatalf("did not exit before rewrite: %v", err)
	}
	path := filepath.Join(t.TempDir(), "inputs.json")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestClaudeQueueExitBeforeRewrite$")
	cmd.Env = []string{child + "=" + path}
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 17 {
		t.Fatalf("child %v: %s", err, out)
	}
	data, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), "iVBORw0KGgo=") {
		t.Fatalf("missing original image: %v", err)
	}
	checkQueueReports(t, path, "photo", "B")
}

func TestClaudeQueueReportsOnlyUnresolved(t *testing.T) {
	q := failureQueue("A", "C")
	q.path = filepath.Join(t.TempDir(), "inputs.json")
	q.failAt = "C"
	err := q.urgent(t.Context())
	if !UrgentAccepted(err) || !slices.Equal(q.queued(), []string{"U", "A"}) {
		t.Fatalf("queue %v, error %v", q.queued(), err)
	}
	checkQueueReports(t, q.path, "C")
}

func TestClaudeQueueStageFailureBeforeCancel(t *testing.T) {
	q := failureQueue("A", "C")
	q.path = filepath.Join(t.TempDir(), "file", "inputs.json")
	if err := os.WriteFile(filepath.Dir(q.path), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := q.urgent(t.Context()); err == nil || !slices.Equal(q.queued(), []string{"A", "C"}) {
		t.Fatalf("queue %v, error %v", q.queued(), err)
	}
}

func TestClaudeQueueWithdrawalDuringRewrite(t *testing.T) {
	q := failureQueue("A", "C")
	var writes sync.Mutex // the lock the node holds around an edit
	entered, paused, resume := make(chan struct{}), make(chan struct{}), make(chan struct{})
	q.again = func(tag string) {
		if tag == "C" {
			close(paused)
			<-resume
		}
	}
	q.path = filepath.Join(t.TempDir(), "inputs.json")
	move, withdraw := make(chan error, 1), make(chan error, 1)
	edit := func(keep []int, result chan error) {
		entered <- struct{}{}
		writes.Lock()
		defer writes.Unlock()
		result <- q.edit(t.Context(), keep, []string{"A", "C"})
	}
	go edit([]int{1, 0}, move)
	<-entered
	<-paused
	go edit([]int{1}, withdraw)
	<-entered
	close(resume)
	if err := <-move; err != nil {
		t.Fatal(err)
	}
	if err := <-withdraw; refusalCode(err) != "queue_changed" || !slices.Equal(q.queued(), []string{"C", "A"}) {
		t.Fatalf("stale withdrawal %v, queue %v", err, q.queued())
	}
	checkQueueReports(t, q.path)
}

func TestClaudeUrgentWriteFailureSkipsTaken(t *testing.T) {
	q := failureQueue("A", "B", "C")
	q.path = filepath.Join(t.TempDir(), "inputs.json")
	q.taken, q.urgentErr = "B", errors.New("lost write receipt") // Claude consumed B before the request arrived.
	err := q.urgent(t.Context())
	if err == nil || UrgentAccepted(err) || !strings.Contains(err.Error(), "urgent input write unconfirmed") || !slices.Equal(q.queued(), []string{"A", "C"}) {
		t.Fatalf("queue %v, error %v", q.queued(), err)
	}
	checkQueueReports(t, q.path)
}

func TestClaudeQueueMissingCancellationReceipt(t *testing.T) {
	for _, raw := range []string{"", "{}", "null", `{"cancelled":null}`} {
		if ok, err := CancellationResult([]byte(raw), nil); ok || err == nil {
			t.Fatalf("accepted missing receipt %q", raw)
		}
	}
}

// A bridge that fell back to print mode keeps its interactive journal open
// until the child exits. All queue operations must work under that lock.
func TestClaudeQueueWhileFallbackOwnsJournal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inputs.json")
	bridge, _, _, err := tuisubmit.PrepareInputJournal(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer bridge.Close()
	q := failureQueue("A", "C")
	q.path = tuisubmit.QueuePath(path)
	if err := q.edit(t.Context(), []int{1, 0}, nil); err != nil || !slices.Equal(q.queued(), []string{"C", "A"}) {
		t.Fatalf("move: queue %v, error %v", q.queued(), err)
	}
	if err := q.urgent(t.Context()); err != nil || !slices.Equal(q.queued(), []string{"U", "C", "A"}) {
		t.Fatalf("urgent: queue %v, error %v", q.queued(), err)
	}
	if err := q.edit(t.Context(), []int{0, 2}, nil); err != nil || !slices.Equal(q.queued(), []string{"U", "A"}) {
		t.Fatalf("withdraw: queue %v, error %v", q.queued(), err)
	}
	q.failAt = "A"
	if err := q.urgent(t.Context()); !UrgentAccepted(err) {
		t.Fatalf("restore: %v", err)
	}
	checkQueueReports(t, q.path, "A")
}

func TestClaudeQueueBrokenPipeAtEachRestore(t *testing.T) {
	for _, tc := range []struct {
		name, fail string
		urgent     bool
		queued     []string
		pending    []string
	}{
		{"move first", "C", false, nil, []string{"A", "C"}},
		{"move last", "A", false, []string{"C"}, []string{"A"}},
		{"urgent first", "A", true, []string{"U"}, []string{"A", "C"}},
		{"urgent last", "C", true, []string{"U", "A"}, []string{"C"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := failureQueue("A", "C")
			base := filepath.Join(t.TempDir(), "inputs.json")
			q.path = tuisubmit.QueuePath(base)
			q.failAt = tc.fail
			var err error
			if tc.urgent {
				err = q.urgent(t.Context())
			} else {
				err = q.edit(t.Context(), []int{1, 0}, nil)
			}
			if err == nil || UrgentAccepted(err) != tc.urgent || !slices.Equal(q.queued(), tc.queued) {
				t.Fatalf("queue %v, error %v", q.queued(), err)
			}
			checkQueueReports(t, base, tc.pending...)
		})
	}
}

func TestClaudeQueuePartialCancelReportsOnlyUnresolved(t *testing.T) {
	base := filepath.Join(t.TempDir(), "inputs.json")
	q := failureQueue("A", "B", "C")
	q.path = tuisubmit.QueuePath(base)
	q.cancel = cancelTimesOutAt("B")
	err := q.edit(t.Context(), []int{1, 0, 2}, nil)
	if err == nil || !strings.Contains(err.Error(), `["B"]`) || !slices.Equal(q.queued(), []string{"B", "C", "A"}) {
		t.Errorf("queue %v, error %v, want only B unconfirmed", q.queued(), err)
	}
	checkQueueReports(t, base, "B")
}
