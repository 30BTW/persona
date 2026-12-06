package assistantwire

import "github.com/nwverse/persona/server/internal/wireids"

// NodeGoalWait looks up the current task wait for a session on the calling node.
const NodeGoalWait = "agent.goal_wait"

type GoalWaitQuery struct {
	SessionID wireids.SessionID `json:"session_id"`
}

type GoalWaitReply struct {
	Waiting bool `json:"waiting"`
}
