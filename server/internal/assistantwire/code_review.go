package assistantwire

import (
	"time"

	"github.com/nwverse/persona/server/internal/wireids"
)

// SessionReviewRequest is POST /api/v1/sessions/{mid}/{sid}/review's optional request body.
// Both provider ("launcher.<name>") and launcher ("<name>") are accepted; when both are sent they must name the same
// launcher. An empty body keeps the default resolution order (review.code model-config, then the source session's launcher).
type SessionReviewRequest struct {
	Provider string `json:"provider,omitempty"`
	Launcher string `json:"launcher,omitempty"`
	Model    string `json:"model,omitempty"`
	Effort   string `json:"effort,omitempty"`
}

// SessionReviewOption is one read-only-capable reviewer launcher offered for a session's explicit review menu.
type SessionReviewOption struct {
	Launcher string `json:"launcher"`
	Label    string `json:"label"`
	Agent    string `json:"agent,omitempty"`
}

// SessionReviewStartResponse is POST /api/v1/sessions/{mid}/{sid}/review's response.
type SessionReviewStartResponse struct {
	Running           bool              `json:"running"`
	ReviewerSessionID wireids.SessionID `json:"reviewer_session_id"`
	StartedAt         string            `json:"started_at"`
}

// SessionReviewStateResponse is GET /api/v1/sessions/{mid}/{sid}/review's response.
type SessionReviewStateResponse struct {
	Running         bool                  `json:"running"`
	HasChanges      bool                  `json:"has_changes"`
	StartedAt       string                `json:"started_at"`
	DefaultLauncher string                `json:"default_launcher,omitempty"`
	DefaultModel    string                `json:"default_model,omitempty"`
	DefaultEffort   string                `json:"default_effort,omitempty"`
	Reviewers       []SessionReviewOption `json:"reviewers,omitempty"`
}

// SessionReviewTarget is the resolved launcher, model, and effort for one explicit session review.
type SessionReviewTarget struct {
	Launcher string
	Model    string
	Effort   string
}

// SessionReviewCardInput carries one finished explicit review's display facts into codereview.BuildInteraction.
type SessionReviewCardInput struct {
	ID                wireids.InteractionID
	MachineID         wireids.MachineID
	SessionID         wireids.SessionID
	ReviewerSessionID wireids.SessionID
	SessionTitle      string
	Cwd               string
	Launcher          string
	Model             string
	Language          string
	Findings          string
	FindingsCount     *int
	BlockingCount     *int
	CreatedAt         time.Time
}
