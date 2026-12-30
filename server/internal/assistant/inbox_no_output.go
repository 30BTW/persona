package assistant

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/inboxlink"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/turns"
	"github.com/nwverse/persona/server/internal/assistant/turnread"
	"github.com/nwverse/persona/server/internal/proto"
)

func inboxUnhandledSignal(e turns.TaskInboxEvent) superviseSignal {
	in := e.Inbox
	in.ToAgent = "unhandled"
	return superviseSignal{Todo: e.Todo, Kind: sigInbox, Key: e.ID, Machine: e.Machine, Session: e.Session,
		Detail: e.Failure + " Source event: " + e.Key, Inbox: &in}
}

// The normal sweep also restores an unconfirmed retry's source-bearing notice
// after a restart. It never blindly repeats a send whose outcome is unknown.
func (s *Service) recoverTaskInboxEvents(ctx context.Context) {
	for _, e := range s.tasks.turns.UnresolvedInboxEvents(ctx) {
		s.raiseInboxEventFailure(ctx, e)
	}
}

// taskInboxTurnEnded handles only server-recorded deliveries to this recipient,
// not a task's unrelated owner input, an old answer, or a user's explicit stop.
func (s *Service) taskInboxTurnEnded(ctx context.Context, t Todo, last proto.Session, items []proto.Item, silent bool) bool {
	_, items = splitLastTurn(items)
	for _, it := range items {
		if it.Kind == proto.KindNotice && it.Text == userStoppedNotice {
			return false // an explicit stop neither acknowledges nor retries its event
		}
	}
	if !s.tasks.turns.HasInboxEvents(ctx) {
		return false
	}
	if silent {
		// Recovery also sees turns stopped by their conversation, before their
		// receipt or after its Stop was consumed and its verdict restored.
		_, stopped := s.tasks.quiet.StopFor(last.MachineID, last.SessionID, s.taskStretch(t))
		if quietTurnKind(items, stopped) == proto.TurnErrorStopped {
			return false
		}
		if m, ok := s.tasks.quiet.ForMachine(last.MachineID)[last.SessionID]; ok && m.Kind() == proto.TurnErrorStopped && m.Holds(last) {
			return false
		}
	}
	ask, _ := turnread.Exchange(items)
	if ask == "" {
		return false
	}
	end, _ := turnEndOf(items)
	turn := end.Key
	if turn == "" {
		turn = taskapp.TurnOpenItemID(items)
	}
	if turn == "" {
		turn = fmt.Sprintf("rev:%d@%s", last.Rev, last.UpdatedAt.UTC().Format(time.RFC3339Nano))
	}
	matched, sources, retry, failed, err := s.tasks.turns.EndInboxTurn(ctx, t.ID, last.MachineID, last.SessionID, ask, turn, silent)
	if err != nil {
		s.logf("task %s: external-event completion: %v", t.ID, err)
		if silent {
			for _, e := range sources {
				e.Failure = "External event unhandled: its retry state could not be saved: " + clip(oneLine(err.Error()), 200)
				s.signal(inboxUnhandledSignal(e))
			}
		}
		return matched
	}
	for _, e := range retry {
		current, ok := s.todoNow(t.ID)
		var sendErr error
		switch {
		case !ok || !taskOpen(current):
			sendErr = errors.New("the task is no longer open")
		case current.Supervision != nil && current.Supervision.StateOf(current) == todobook.ReviewNeedsUser:
			sendErr = errors.New("the task now waits for the owner")
		case !slices.ContainsFunc(current.Agents, func(a TodoAgent) bool {
			return a.MachineID == e.Machine && a.SessionID == e.Session && a.ReleasedAt == nil && a.DismissedAt == nil
		}):
			sendErr = errors.New("the event's agent is no longer assigned to the task")
		case s.inboxForeignPR(ctx, current, e.Inbox.Item, s.inboxLinks().PRsNow(e.Inbox.Item, e.Inbox.URL, e.Inbox.PRs...)):
			sendErr = errors.New("the task no longer delivers the event's pull request")
		default:
			_, sendErr = s.sendTaskInput(ctx, current, e.Prompt, true, &e, false, nil)
		}
		failedEvent, saveErr := s.tasks.turns.FinishInboxRetry(ctx, e, sendErr)
		if saveErr != nil {
			s.logf("task %s: external-event redelivery outcome: %v", t.ID, saveErr)
		}
		if failedEvent != nil {
			failed = append(failed, *failedEvent)
		}
	}
	for _, e := range failed {
		s.raiseInboxEventFailure(ctx, e)
	}
	return matched
}

// raiseInboxEventFailure retires read-only PR events without waking the supervisor; blocking events escalate (#draft-pr-noise).
func (s *Service) raiseInboxEventFailure(ctx context.Context, e turns.TaskInboxEvent) {
	t, ok := s.todoNow(e.Todo)
	if !ok {
		s.signal(inboxUnhandledSignal(e))
		return
	}
	wait, _ := todobook.InboxForwardWait(t)
	if !s.inboxLinks().FailedEventRetire(e.Inbox.Item, s.inboxLinks().KindOf(e.Inbox.Item), e.Inbox.URL, e.Inbox.PRs,
		needsUserWakeEligible(t), func(u string) bool { return inboxlink.PRStatusUrgent(todobook.PrFacts(t, u)) }, wait) {
		s.signal(inboxUnhandledSignal(e))
		return
	}
	if _, err := s.tasks.turns.RemoveInboxEvent(ctx, e.ID); err != nil {
		s.logf("task %s: retire read-only inbox event: %v", t.ID, err)
	}
}
