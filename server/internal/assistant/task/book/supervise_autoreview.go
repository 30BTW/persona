package book

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/codereview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

const AutoRunning = "running"

// SourceReview is the todo_agents source of a reviewer.
const SourceReview = "review"

// AutoReview is one independent review run, as the ledger keeps it and the apps get it.
type AutoReview struct {
	ID               string                          `json:"id"` // rv_<hex>: the reviewer's todo_agents via
	State            string                          `json:"state"`
	Work             string                          `json:"work"`
	Round            int                             `json:"round"`
	Judged           string                          `json:"judged,omitempty"`
	MachineID        string                          `json:"machine_id"`
	Cwd              string                          `json:"cwd"`
	RepoRoot         string                          `json:"repo_root,omitempty"`
	OtherRepos       []string                        `json:"other_repos,omitempty"`
	SessionID        string                          `json:"session_id,omitempty"`
	Worktree         string                          `json:"worktree,omitempty"`
	Launcher         string                          `json:"launcher,omitempty"`
	Model            string                          `json:"model,omitempty"`
	Effort           string                          `json:"effort,omitempty"`
	WorkerLauncher   string                          `json:"worker_launcher,omitempty"`
	WorkerModel      string                          `json:"worker_model,omitempty"`
	SameModelWarning bool                            `json:"same_model_warning,omitempty"`
	StartedAt        time.Time                       `json:"started_at"`
	DeadlineAt       time.Time                       `json:"deadline_at,omitzero"`
	EndedAt          *time.Time                      `json:"ended_at,omitempty"`
	Outcome          assistantwire.AutoReviewOutcome `json:"outcome,omitempty"`
	Findings         string                          `json:"findings,omitempty"`
	Count            int                             `json:"count"`
	Blocking         int                             `json:"blocking"`
	ReworkRound      int                             `json:"rework_round,omitempty"`
	assistantwire.ReworkState
	Turns       int    `json:"turns,omitempty"`
	ToolCalls   int    `json:"tool_calls,omitempty"`
	DedupJoined bool   `json:"dedup_joined,omitempty"`
	Error       string `json:"error,omitempty"`

	WorkerSessionID string `json:"-"`
}

func (a *AutoReview) ViewInput(todoID string, now time.Time) assistantwire.AutoReviewViewInput {
	if a == nil {
		return assistantwire.AutoReviewViewInput{}
	}
	return assistantwire.AutoReviewViewInput{
		TodoID: wireids.TodoID(todoID), RunState: assistantwire.AutoReviewRunState(a.State),
		Outcome: a.Outcome, Launcher: a.Launcher, Model: a.Model,
		WorkerLauncher: a.WorkerLauncher, WorkerModel: a.WorkerModel, SameModelWarning: a.SameModelWarning,
		ReviewID: assistantwire.AutoReviewID(a.ID), StartedAt: a.StartedAt, DeadlineAt: a.DeadlineAt, Now: now, ReworkStartedAt: a.ReworkStartedAt,
		Count: a.Count, Blocking: a.Blocking, ReworkRound: a.ReworkRound,
		Turns: a.Turns, ToolCalls: a.ToolCalls, FailureText: a.Error, Findings: a.Findings, FindingsTruncated: codereview.FindingsHaveCutMarker(a.Findings), DedupJoined: a.DedupJoined,
	}
}

// StoredAutoReview adds the internal source session to the existing ledger JSON.
type StoredAutoReview struct {
	AutoReview
	WorkerSessionID string `json:"worker_session_id,omitempty"`
}
