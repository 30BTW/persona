package assistantwire

import "github.com/nwverse/persona/server/internal/wireids"

// NodeGoalWait is the legacy node-to-manager query for a structured task wait. New managers push
// NodeGoalSync after a task's wait state changes; the query stays for rolling-upgrade nodes.
const NodeGoalWait = "agent.goal_wait"

// NodeGoalSync is the manager-to-node reconciliation of one Agent's task wait. The node makes at most
// one transition for a new generation and does not retry a failed generation on repeated syncs.
const NodeGoalSync = "agent.goal_sync"

// ManagerFeatureGoalSync advertises that the manager pushes NodeGoalSync and answers NodeGoalWait.
const ManagerFeatureGoalSync = "goal_sync_v1"

type GoalWaitQuery struct {
	SessionID wireids.SessionID `json:"session_id"`
}

type GoalWaitReply struct {
	Waiting bool `json:"waiting"`
}

// GoalSyncParams is the desired task-wait state for one session. Generation changes only when a new
// wait begins. Clearing uses the generation of the wait that ended; an empty generation is accepted
// for a reconnect reconciliation after an upgrade.
type GoalSyncParams struct {
	SessionID  wireids.SessionID `json:"session_id"`
	Waiting    bool              `json:"waiting"`
	Generation string            `json:"generation,omitempty"`
	// Reconcile asks the node to compare its own pause ownership with Waiting after a reconnect.
	// It never resumes a goal the user paused.
	Reconcile bool `json:"reconcile,omitempty"`
}

// GoalSyncReply reports what the node did. Failed is true after the one attempt for this generation;
// the manager records it once and does not send the same generation again except for reconciliation.
type GoalSyncReply struct {
	Action string        `json:"action,omitempty"` // pause, resume, unchanged, failed
	Error  GoalSyncError `json:"error,omitempty"`
}

// GoalSyncError is why a failed goal sync failed, as the node or the manager's call reported it; empty unless Action
// is failed.
type GoalSyncError string

const (
	GoalSyncUnchanged = "unchanged"
	GoalSyncPaused    = "paused"
	GoalSyncResumed   = "resumed"
	GoalSyncFailed    = "failed"
)
