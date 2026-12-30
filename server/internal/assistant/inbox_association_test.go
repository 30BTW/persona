//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestInboxAssociationWaitLinkWakesAgent(t *testing.T) {
	for _, tc := range []struct {
		name, source, event, mode string
	}{
		{"terminal", "https://github.com/example/app/pull/42", "#issuecomment-17", "terminal"},
		{"terminal or review", "https://github.com/example/app/pull/42", "#issuecomment-18", "terminal_or_review"},
		{"external runtime wait", "https://forge.example.org/team/app/merge_requests/42", "#note-17", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := newQuietService(t)
			ctx := t.Context()
			forwardInbox(t, s, f, nil)
			todo := agentTask(t, s, f)
			now := time.Now().UTC()
			s.todos.mu.Lock()
			row := s.todos.todos[todo.ID]
			if tc.mode == "" {
				row.Phase, row.RuntimeAt = assistantwire.TaskPhaseWaiting, now.Add(-time.Minute)
				row.WaitState = &assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitExternal,
					Target: assistantwire.TaskWaitTarget{Ref: tc.source}, Reason: "Waiting for a change"}
			} else {
				row.Supervision = &Supervision{Supervisor: "conv1", State: todobook.ReviewParked,
					Reviews: []TaskReview{{At: now.Add(-time.Minute), Verdict: todobook.ReviewParked, Until: now.Add(time.Hour),
						WaitingOn: todobook.ParkExternalEvent, Evidence: &ParkEvidence{Kind: todobook.ParkExternalEvent, URL: tc.source, PREvent: tc.mode}}}}
			}
			s.todos.mu.Unlock()

			it := &record.InboxItem{ID: "test:comment", Kind: KindBot, Sender: "maintainer-bot", Last: "event-17",
				UpdatedAt: now, Connector: &InboxConnector{URL: tc.source + tc.event}}
			s.inbox.Hold()
			s.inbox.look().Items()[it.ID] = it
			s.inbox.Release()
			before := len(sentToAgent(f))
			s.forwardInboxToTodos(ctx)
			s.forwardInboxToTodos(ctx)
			got := len(sentToAgent(f)) - before
			if tc.mode != "" {
				// The PR poll wakes a wait on a PR event on that event alone (park_external_pr.go): a comment on the PR
				// reaches neither the worker nor the supervisor, and the park stays (#33392).
				if got != 0 || it.TodoForward != nil || todoNow(s, todo.ID).Supervision.Parking() == nil {
					t.Fatalf("a comment on the waited PR was forwarded: %d to the worker, receipt %+v", got, it.TodoForward)
				}
				return
			}
			if got != 1 {
				t.Fatalf("worker got %d messages, want one", got)
			}
			if it.TodoForward == nil || it.TodoForward.TodoID != todo.ID || it.TodoForward.Status != TodoForwardSent {
				t.Fatalf("missing worker delivery receipt: %+v", it.TodoForward)
			}
		})
	}
}
