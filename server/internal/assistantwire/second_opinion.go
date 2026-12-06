package assistantwire

import (
	"time"

	"github.com/nwverse/persona/server/internal/wireids"
)

// SecondOpinionPath is the second-opinion module's manager-local route prefix.
const SecondOpinionPath = "/api/v1/modules/second-opinion"

// SecondOpinionDirectionID identifies the direction bucket used for per-direction daily quota accounting.
type SecondOpinionDirectionID string

func init() {
	Routes = append(Routes,
		"POST "+SecondOpinionPath+"/review",
		"GET "+SecondOpinionPath+"/status",
		"GET "+SecondOpinionPath+"/policy",
		"PUT "+SecondOpinionPath+"/policy",
	)
}

// SecondOpinionPlanTaskInput is the server-authoritative snapshot of one TaskPlan task.
type SecondOpinionPlanTaskInput struct {
	Title         string
	Prompt        string
	Context       string
	Machine       string
	Cwd           string
	Repo          string
	Launcher      string
	Model         string
	Effort        string
	Permission    string
	Readonly      bool
	Goal          string
	DoneWhen      string
	Supervisor    string
	WritePrefixes []string
	ChangedFiles  []string
	WorkspaceHint string
}

// SecondOpinionPlanInput is the server-authoritative TaskPlan plus direction/user goal context.
type SecondOpinionPlanInput struct {
	PlanID        PlanID
	DirectionID   SecondOpinionDirectionID
	DirectionName string
	DirectionGoal string
	UserGoal      string
	Tasks         []SecondOpinionPlanTaskInput
}

// SecondOpinionDecisionOptionInput is one option on a pending decision ask.
type SecondOpinionDecisionOptionInput struct {
	Label   string
	LeadsTo string
}

// SecondOpinionDecisionReviewInput is one supervision review entry attached to a todo.
type SecondOpinionDecisionReviewInput struct {
	Verdict string
	Note    string
	Reason  string
	At      time.Time
}

// SecondOpinionDecisionInput is the server-authoritative Todo + TodoAsk + Supervision.Reviews + Direction context.
type SecondOpinionDecisionInput struct {
	TodoID          wireids.TodoID
	Title           string
	Notes           string
	DirectionID     SecondOpinionDirectionID
	DirectionName   string
	DirectionGoal   string
	AskedAt         time.Time
	Question        string
	Headline        string
	Detail          string
	Verdict         string
	Summary         string
	Recommend       string
	WhyOwner        string
	CostOfWaiting   string
	Risk            string
	Stands          string
	Background      string
	FollowUpPreview string
	Options         []SecondOpinionDecisionOptionInput
	Reviews         []SecondOpinionDecisionReviewInput
}

// SecondOpinionSessionWorktree identifies the machine and working directory of an MCP caller session.
type SecondOpinionSessionWorktree struct {
	MachineID wireids.MachineID
	Cwd       string
}
