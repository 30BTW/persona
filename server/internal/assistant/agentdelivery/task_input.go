package agentdelivery

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentpick"
	"github.com/nwverse/persona/server/internal/assistant/outboundonce"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// ReworkText rebuilds a retry from the saved review, never from replacement text.
func ReworkText(round, cap, maximum int, kind string, checks []assistantwire.ReviewCheck, note string, leader bool) string {
	if taskapp.IsStalledReworkKind(kind) && round <= cap {
		maximum = cap
	}
	if !leader {
		note = BoundDiagnosticExcerpt(note, "", "rework note", 4000)
	}
	return prompts.RenderSuperviseRework(prompts.SuperviseRework{Round: round, Max: maximum, Checks: taskapp.ReworkChecks(checks), Note: note})
}

// SendTaskInput leaves bounded sweeps on their existing deadline. Ordinary
// relays keep their independent lifetime. Manual reviews carry a task-owned
// cancellation signal and must never spawn an untracked send.
func SendTaskInput(ctx context.Context, offline, wait, rework, bounded bool, send func(context.Context) error, logFailure func(error)) (string, error) {
	receipt := "sent to the agent"
	if !bounded {
		budget := 90 * time.Second
		if !rework {
			ctx = context.WithoutCancel(ctx)
		}
		if offline {
			budget = 5 * time.Minute
			receipt = "sent to the agent after resuming it"
			if !rework && !wait {
				go func() {
					c, cancel := context.WithTimeout(ctx, budget)
					defer cancel()
					if err := send(c); err != nil {
						logFailure(err)
					}
				}()
				return "being sent: its agent was closed and is resuming first", nil
			}
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, budget)
		defer cancel()
	}
	if err := send(ctx); err != nil {
		return "", err
	}
	return receipt, nil
}

// TaskRecipient preserves the exact recipient of an inbox retry. Only a
// manual review can authorize resuming the returned stopped session.
func TaskRecipient(agents []proto.Session, retried bool, machine, session string) (proto.Session, bool, error) {
	if len(agents) == 0 {
		return proto.Session{}, false, errors.New("the task has no agent")
	}
	if retried {
		agents = slices.DeleteFunc(agents, func(c proto.Session) bool { return c.MachineID != machine || c.SessionID != session })
		if len(agents) == 0 {
			return proto.Session{}, false, errors.New("the event's agent is no longer available")
		}
	}
	live := slices.DeleteFunc(slices.Clone(agents), outboundonce.StoppedAgent)
	if len(live) > 0 {
		return agentpick.Pick(live), false, nil
	}
	if retried {
		return proto.Session{}, false, errors.New("the event's agent is stopped and read-only")
	}
	return agentpick.Pick(agents), true, nil
}
