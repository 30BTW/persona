package assistant

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentwait"
	"github.com/nwverse/persona/server/internal/proto"
)

var agentWaitPoll = time.Second

type agentWaitTarget func(context.Context) (string, string, error)

func fixedWaitTarget(machine, session string) agentWaitTarget {
	return func(context.Context) (string, string, error) { return machine, session, nil }
}

type agentWaitResult struct {
	State       string `json:"state"`
	AgentState  string `json:"agent_state,omitempty"`
	InputID     string `json:"input_id"`
	Machine     string `json:"machine,omitempty"`
	Session     string `json:"session_id,omitempty"`
	Link        string `json:"link,omitempty"`
	Reply       string `json:"reply,omitempty"`
	Question    string `json:"question,omitempty"`
	Interaction string `json:"interaction_id,omitempty"`
	Detail      string `json:"detail,omitempty"`
}

func (s *Service) waitAgentReply(ctx context.Context, receipt, inputID string, wait time.Duration, target agentWaitTarget) string {
	text, _ := s.waitAgentReplyWithOutcome(ctx, receipt, inputID, wait, target)
	return text
}

func (s *Service) waitAgentReplyWithOutcome(ctx context.Context, receipt, inputID string, wait time.Duration, target agentWaitTarget) (string, *agentWaitResult) {
	if wait <= 0 || inputID == "" {
		return receipt, nil
	}
	result := agentWaitResult{State: "timeout", InputID: inputID}
	loggedListErr := false
	var gate agentwait.PollGate
	var lastInputTS time.Time
	fallback := agentwait.FallbackPollMultiplier * agentWaitPoll
	matchQuestion := func(pollCtx context.Context, machine, session string, since time.Time) (proto.Interaction, bool) {
		if since.IsZero() {
			return proto.Interaction{}, false
		}
		var pending struct {
			Interactions []proto.Interaction `json:"interactions"`
		}
		if err := s.call(pollCtx, DeviceAll, DeviceInteractionsList, map[string]any{}, &pending); err != nil {
			if !loggedListErr && pollCtx.Err() == nil {
				loggedListErr = true
				s.logf("assistant: agent_wait %s/%s: %s: %v", machine, session, DeviceInteractionsList, err)
			}
			return proto.Interaction{}, false
		}
		return agentwait.MatchQuestion(pending.Interactions, machine, session, since)
	}
	// pollOnce runs one bounded observation round against the node and reports (decided, stop).
	pollOnce := func(pollCtx context.Context, force bool) (bool, bool) {
		machine, session, failure := target(pollCtx)
		if failure != nil {
			result.State, result.Detail = "failed", failure.Error()
			return pollCtx.Err() == nil, true
		}
		if machine == "" || session == "" {
			return false, false
		}
		result.Machine, result.Session = machine, session
		result.Link = sessionLink(s.webBase(pollCtx), machine, session, false)
		if !force && gate.HasRead() {
			if pre, ok := s.session(pollCtx, machine, session); ok {
				result.AgentState = pre.Status
				if !gate.ShouldRead(machine, session, time.Now(), fallback, pre) {
					if _, matched := matchQuestion(pollCtx, machine, session, lastInputTS); !matched {
						return false, false
					}
				}
			}
		}
		var page struct {
			Items []proto.Item `json:"items"`
		}
		// Read bounded recent exchanges, without folding away the input correlator.
		// If an older input has fallen outside this window, report unknown/timeout,
		// never substitute the most recent reply.
		err := s.call(pollCtx, machine, DeviceSessionItems, map[string]any{"session_id": session, "turns": 10, "lazy_images": true}, &page)
		if err != nil {
			result.State, result.Detail = "unavailable", "The dispatched input was not resent; read the agent before trying again."
			return pollCtx.Err() == nil, true
		}
		c, ok := s.session(pollCtx, machine, session)
		if ok {
			result.AgentState = c.Status
			if observed, found := agentWaitObservation(page.Items, inputID, c); found {
				observed.InputID, observed.Machine, observed.Session, observed.Link = inputID, machine, session, result.Link
				observed.AgentState = c.Status
				result = observed
				return true, true
			}
			// Only this input's transcript line can open the question path. A question
			// from the previous turn must not satisfy a send still in the runtime queue.
			if at, found := agentWaitInput(page.Items, inputID); found {
				lastInputTS = at.TS
				if ix, matched := matchQuestion(pollCtx, machine, session, at.TS); matched {
					result.State, result.Question, result.Interaction = "question", questionSummary(ix), ix.ID
					if result.Question == "" {
						result.Question = ix.Summary
					}
					return true, true
				}
			} else {
				lastInputTS = time.Time{}
			}
		}
		gate.Record(machine, session, time.Now(), c, ok)
		return false, false
	}
	if endState := agentwait.RunLoop(ctx, wait, agentWaitPoll, pollOnce); endState != "" {
		result.State = endState
	}
	raw, _ := json.Marshal(result)
	return receipt + "\n\nInline observation (normal supervision and task_review still apply):\n" + string(raw), &result
}

// agentWaitInput and agentWaitObservation are the root-facing wrappers around the pure
// correlation rules in internal/assistant/agentwait; the root wire result type stays here.
func agentWaitInput(items []proto.Item, inputID string) (proto.Item, bool) {
	return agentwait.FindInput(items, inputID)
}

func agentWaitObservation(items []proto.Item, inputID string, c proto.Session) (agentWaitResult, bool) {
	state, reply, detail, ok := agentwait.Observe(items, inputID, c)
	if !ok {
		return agentWaitResult{}, false
	}
	return agentWaitResult{State: state, Reply: reply, Detail: detail}, true
}
