package acceptlanding

import (
	"fmt"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// ReviewFacts is the root-owned delivery/review facts the landing guards judge.
// The root Service gathers these from its brief, review args, attribution and
// delivery refs; this package stays free of the root Service type.
type ReviewFacts struct {
	TaskID          string
	Goal            string
	CompletionMode  assistantwire.CompletionMode
	TaskPRURL       string
	Link            string
	Links           []string
	Checks          []assistantwire.ReviewCheck
	Note            string
	Reason          string
	DeferredScope   string
	FollowUpTodoID  string
	Report          string
	TurnItems       []proto.Item
	CodeContext     bool
	PRURLPattern    func(string) bool
	OtherReviewLink func(string) bool
	Clip            func(string, int) string
}

// G1Refusal implements the goal-vs-delivery alignment guard. It returns nil when
// the review may proceed. enabled is the owner setting (read by the root).
func G1Refusal(f ReviewFacts, enabled bool) error {
	if !enabled {
		return nil
	}
	demand, phrase := GoalDemand(f.Goal, f.CompletionMode)
	if !demand {
		return nil
	}
	if HasLandingEvidence(LandingEvidenceInput{
		TaskPRURL: f.TaskPRURL, Link: f.Link, Links: f.Links, Checks: f.Checks,
		PRURLPattern: f.PRURLPattern, OtherReview: f.OtherReviewLink,
	}) {
		return nil
	}
	if f.FollowUpTodoID != "" && f.DeferredScope != "" {
		return nil
	}
	return fmt.Errorf("accepted refused: goal landing not evidenced — the brief goal requires landing (%q) but the delivery has no pull request, merge or deploy evidence (only a local branch/commit or report). A local commit does not meet this goal. Either create a landing child to-do under this task and pass its id as follow_up_todo_id with deferred_scope, use verdict=rework to push the branch and open/finish the PR, or use verdict=needs_user to ask the owner whether the landing goal is dropped or changed. Nothing was written", f.Clip(phrase, 120))
}

// G2Refusal implements the unlanded-delivery follow-up requirement.
func G2Refusal(f ReviewFacts, enabled bool) error {
	if !enabled {
		return nil
	}
	if HasLandingEvidence(LandingEvidenceInput{
		TaskPRURL: f.TaskPRURL, Link: f.Link, Links: f.Links, Checks: f.Checks,
		PRURLPattern: f.PRURLPattern, OtherReview: f.OtherReviewLink,
	}) {
		return nil
	}
	if f.FollowUpTodoID != "" && f.DeferredScope != "" {
		return nil
	}
	if sig := LocalOnlySignal(f.Note, f.Reason, f.Report); sig != "" {
		return followupRefusal(f.TaskID, "local-only delivery ("+sig+")")
	}
	if weak, art := WeakCloseoutArtifact(f.Report, f.Clip); weak {
		return followupRefusal(f.TaskID, "weak closeout artifact ("+art+")")
	}
	if ok, phrase := ProposalSignal(f.Goal, f.Note, f.Reason, f.Report, f.CodeContext); ok {
		return followupRefusal(f.TaskID, "draft/proposal/report deliverable ("+phrase+")")
	}
	return nil
}

func followupRefusal(taskID, why string) error {
	return fmt.Errorf("accepted refused: unlanded delivery needs a follow-up — %s on task %s has no PR, merge or deploy evidence and no linked follow_up_todo_id. Create a landing child to-do (todo_create with part_of=%s or todo_split), then retry task_review with follow_up_todo_id and deferred_scope, use verdict=rework to finish pushing and opening the PR, or use verdict=needs_user to ask the owner. Nothing was written", why, taskID, taskID)
}

// G3Refusal implements the structured cross-conversation handoff guard.
func G3Refusal(f ReviewFacts, enabled bool) error {
	if !enabled {
		return nil
	}
	if f.FollowUpTodoID != "" && f.DeferredScope != "" {
		return nil
	}
	text := f.Note + "\n" + f.Reason + "\n" + f.Report
	phrase := HandoffPhrase(text)
	if phrase == "" {
		return nil
	}
	if TurnHasStructuredHandoff(f.TurnItems) {
		return nil
	}
	return fmt.Errorf("accepted refused: cross-conversation handoff is only a chat statement (%q). Closeout responsibility must be handed over structurally: create a linked landing child to-do (todo_create with part_of=%s or todo_split) and pass it as follow_up_todo_id with deferred_scope, call agent_transfer or todo_update with transfer_supervision=true to move supervision to the receiving conversation, or use agent_send with a handoff object. A sentence such as \"the main conversation handles PR/CI\" does not create a to-do and the work can be dropped. Nothing was written", f.Clip(phrase, 160), f.TaskID)
}
