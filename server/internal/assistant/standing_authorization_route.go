package assistant

import (
	"context"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook"
	"github.com/nwverse/persona/server/internal/assistant/settings/standing"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type standingResolution struct {
	grantID       string
	decision      db.TodoDecisionRow
	taskUpdatedAt time.Time
}

type standingInteractionStore interface {
	FinishStandingInteraction(context.Context, string, string, proto.Interaction, proto.Resolution, db.TodoDecisionRow, time.Time) error
	GetTodo(context.Context, string) (*db.TodoRow, error)
}

type standingAnswer struct {
	s       *Service
	ix      proto.Interaction
	task    Todo
	updated time.Time
}

func (a standingAnswer) TaskAllows(ctx context.Context, action string) bool {
	return standingTaskAllows(ctx, a.s, a.task, action)
}

func (a standingAnswer) CommitStanding(id string, r proto.Resolution, grantID, question, answer, reason string) (time.Time, error) {
	at := decisionNow()
	decision := db.TodoDecisionRow{
		ID:            "dec_" + randomHex(8),
		TodoID:        a.task.ID,
		Question:      decisionText(question),
		Choice:        decisionText(answer),
		Reason:        decisionText(reason),
		Source:        db.DecisionAgent,
		SourceMachine: a.ix.MachineID,
		SourceSession: a.ix.SessionID,
		SourceMessage: a.ix.ID,
		CreatedAt:     at,
	}
	resolution := &standingResolution{grantID: grantID, decision: decision, taskUpdatedAt: a.updated}
	err := a.s.resolveAnswerAt(context.Background(), id, r, false, resolution, nil, nil)
	return at, err
}

// approveStandingInteraction answers card ix under one of the owner's standing authorizations, or tells the owner a
// card the judge could not decide; false leaves ix to the other routes.
func (s *Service) approveStandingInteraction(ix proto.Interaction) bool {
	if !cardpolicy.StandingCardCandidate(ix) {
		return false
	}
	// Runtime-owned local dialogs cannot atomically persist their node-side effect with the manager's decision.
	if !s.fleet.cards.StandingFor(ix) {
		return false
	}
	store, ok := s.store().(standingInteractionStore)
	if !ok {
		return false
	}
	judgeWait := s.fleet.judgeWait
	if judgeWait <= 0 {
		judgeWait = 5 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), judgeWait)
	defer cancel()
	_, guest, err := s.guestOf(ctx, ix.MachineID, ix.SessionID)
	if err != nil || guest {
		return false
	}
	session, ok := s.session(ctx, ix.MachineID, ix.SessionID)
	if !ok || session.Assistant {
		return false
	}
	cwd := session.Cwd
	if session.WorkspaceCwd != "" {
		cwd = session.WorkspaceCwd
	}
	// A to-do-less Agent a party dispatched (an A2A sub-agent) is read through its custody: its title and directory are the task's.
	task, hasTask := s.taskOf(ctx, ix.MachineID, ix.SessionID)
	taskRow, taskCwd := &db.TodoRow{Title: session.Title}, cwd
	if hasTask {
		if taskRow, err = store.GetTodo(ctx, task.ID); err != nil || taskRow.DoneAt != nil {
			return false
		}
		taskCwd = ""
	} else if !s.dispatchedAgent(ctx, ix.MachineID, ix.SessionID) {
		return false
	}
	task.Title, task.Notes, task.PlanID = taskRow.Title, taskRow.Notes, taskRow.PlanID
	// The interaction's cwd is supplied by the agent; the node's current session directory is authoritative.
	grants, err := standing.ForDirectory(ctx, s, ix.MachineID, cwd)
	if err != nil {
		s.logf("standing authorization lookup: %v", err)
		return false
	}
	for _, binding := range task.Agents {
		if binding.MachineID == ix.MachineID && binding.SessionID == ix.SessionID && binding.ReleasedAt == nil && binding.DismissedAt == nil {
			taskCwd = binding.Cwd
			break
		}
	}
	if len(grants) == 0 {
		return false
	}
	directories := []string{cwd}
	for _, grant := range grants {
		directories = append(directories, grant.Directory)
	}
	assessment, err := s.assessStandingInteraction(ctx, ix, task.Title+"\n"+task.Notes, directories...)
	if err != nil {
		if _, _, _, plain := cardpolicy.StandingInteractionAction(ix); !plain {
			// The judge could not decide: the card is the owner's, as the grant promised, and counts as escalated to
			// them (#21628). It waits on no supervisor's ladder (which parks a plan until ask_escalate) and no assistant.
			s.tell(ix)
			return true
		}
		return false
	}

	answerer := standingAnswer{s: s, ix: ix, task: task, updated: taskRow.UpdatedAt}
	id, at, commitErr := s.standing.Approve(ctx, s, answerer, ix, cwd, taskCwd, grants,
		assessment.WithinTask, assessment.Complete, assessment.Proceed, assessment.Actions, assessment.Answers)
	if id == "" {
		return false
	}
	if commitErr != nil {
		s.logf("standing authorization %s, interaction %s: %v", id, ix.ID, commitErr)
		return false
	}
	if task.ID != "" {
		s.decisionsChanged(ctx, task.ID, at)
	}
	s.workEvent(ix.MachineID, ix.SessionID, "standing_authorized", map[string]any{"todo": task.ID, "authorization": id, "actions": assessment.Actions, "interaction": ix.ID})
	return true
}

func (s *Service) persistStandingInteraction(card *cardbook.Card, ix proto.Interaction, r proto.Resolution, a *standingResolution) error {
	st, ok := s.store().(standingInteractionStore)
	var err error
	if !ok {
		err = fmt.Errorf("standing authorization outcome store unavailable")
	} else {
		ctx, cancel := context.WithTimeout(context.Background(), historyTimeout)
		defer cancel()
		err = st.FinishStandingInteraction(ctx, standing.Key, a.grantID, ix, r, a.decision, a.taskUpdatedAt)
	}
	s.fleet.cards.Saved(card, err)
	return err
}

func standingTaskAllows(ctx context.Context, s *Service, task Todo, action string) bool {
	if cardpolicy.StandingTaskForbids(task.Title+"\n"+task.Notes, action) {
		return false
	}
	st := s.todoDB()
	if task.ID == "" || st == nil { // a dispatched Agent without a to-do has no decisions or plan to narrow it
		return task.ID == ""
	}
	decisions, err := st.ListTodoDecisions(ctx, task.ID, false)
	if err != nil {
		return false
	}
	for _, decision := range decisions {
		if cardpolicy.StandingTaskForbids(decision.Question+"\n"+decision.Choice+"\n"+decision.Reason, action) {
			return false
		}
	}
	if task.PlanID == "" {
		return true
	}
	plan, err := s.loadPlan(ctx, task.PlanID)
	if err != nil || plan == nil {
		return false
	}
	for _, entry := range plan.Tasks {
		if entry.TodoID == task.ID {
			return !entry.Readonly
		}
	}
	return false
}
