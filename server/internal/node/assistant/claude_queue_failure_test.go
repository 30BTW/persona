package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/wireids"
)

// failedQueue is a CLI whose pipe can break: from the rewrite of failAt on, or for that one only.
type failedQueue struct {
	*queueCLI
	failAt       string
	once, failed bool
	path         string
	again        func(tag string)       // before a message is written again
	cancel       func(tag string) error // instead of taking the request
	taken        string                 // consumed before its cancellation arrives
	urgentErr    error
}

func failureQueue(ids ...string) *failedQueue {
	var items []agentexec.ProcessInput
	for _, id := range ids {
		items = append(items, agentexec.ProcessInput{Text: id, DeliveryID: wireids.ClientMsgID(id), Content: tagged(id)})
	}
	return failureQueueOf(items...)
}

func failureQueueOf(items ...agentexec.ProcessInput) *failedQueue {
	c := &queueCLI{}
	c.p = newProcess(agentexec.ProcessStart{Agent: "claude", Stdin: c})
	for _, in := range items {
		if err := c.p.writeInput(in); err != nil {
			panic(err)
		}
	}
	q := &failedQueue{queueCLI: c}
	c.p.stdin = q
	return q
}

func tagged(tag string) agentexec.MessageContent {
	return contentOf([]map[string]any{{"type": "text", "text": tag}})
}

func (q *failedQueue) Write(b []byte) (int, error) {
	var line struct {
		UUID    string
		Request struct {
			MessageUUID string `json:"message_uuid"`
		}
		Message struct{ Content []struct{ Text string } }
	}
	if err := json.Unmarshal(b, &line); err != nil {
		return 0, err
	}
	if line.UUID == "" {
		if i := slices.Index(q.queueCLI.ids, line.Request.MessageUUID); i >= 0 {
			if tag := q.tags[i]; tag == q.taken {
				q.queueCLI.ids, q.tags = slices.Delete(q.queueCLI.ids, i, i+1), slices.Delete(q.tags, i, i+1)
			} else if q.cancel != nil {
				if err := q.cancel(tag); err != nil {
					return 0, err
				}
			}
		}
		return q.queueCLI.Write(b)
	}
	tag := line.Message.Content[0].Text
	if tag == "U" {
		if q.urgentErr != nil {
			return 0, q.urgentErr
		}
		return q.queueCLI.Write(b)
	}
	if q.again != nil {
		q.again(tag)
	}
	if q.failed && !q.once || q.failAt == tag && !q.failed {
		q.failed = true
		return 0, errors.New("broken pipe")
	}
	return q.queueCLI.Write(b)
}

func (q *failedQueue) queued() []string { return slices.Clone(q.tags) }

func (q *failedQueue) urgent(ctx context.Context) error {
	_, err := q.p.writeUrgent(ctx, agentexec.ProcessInput{Text: "U", Content: tagged("U")}, q.path)
	return err
}

func (q *failedQueue) edit(ctx context.Context, keep []int, expected []string) error {
	_, _, err := q.p.EditQueue(ctx, keep, expected, q.path)
	return err
}

func cancelTimesOutAt(id string) func(string) error {
	return func(tag string) error {
		if tag == id {
			return context.DeadlineExceeded
		}
		return nil
	}
}

func TestClaudeReorderWriteFailure(t *testing.T) {
	q := failureQueue("A", "B")
	q.failAt = "B"
	err := q.edit(t.Context(), []int{1, 0}, []string{"A", "B"})
	if err == nil || !strings.Contains(err.Error(), "broken pipe") || !strings.Contains(err.Error(), `["A" "B"]`) {
		t.Fatalf("queue %v, error %v, want both original IDs identified as uncertain", q.queued(), err)
	}
}

func TestClaudeUrgentRestoreFailure(t *testing.T) {
	q := failureQueue("A", "C")
	q.failAt = "A"
	err := q.urgent(t.Context())
	if err == nil || !strings.Contains(err.Error(), "urgent input accepted") || !strings.Contains(err.Error(), `["A" "C"]`) || !slices.Equal(q.queued(), []string{"U"}) {
		t.Fatalf("queue %v, error %v, want U accepted once and both originals accounted for", q.queued(), err)
	}
}

func TestClaudeUrgentCancelTimeout(t *testing.T) {
	q := failureQueue("A", "B", "C")
	q.cancel = cancelTimesOutAt("B")
	err := q.urgent(t.Context())
	if !errors.Is(err, context.DeadlineExceeded) || !slices.Equal(q.queued(), []string{"A", "B", "C"}) {
		t.Fatalf("queue %v, error %v, want original order after timeout", q.queued(), err)
	}
}
