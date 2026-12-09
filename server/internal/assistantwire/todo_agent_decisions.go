package assistantwire

import "time"

// TodoAgentDecisionID identifies one decision in an Agent snapshot.
type TodoAgentDecisionID string

// TodoAgentBlockerID identifies one blocker edge in an Agent snapshot.
type TodoAgentBlockerID string

// TodoAgentDecisionView is one decision as todo_decisions presents it to an assigned Agent.
type TodoAgentDecisionView struct {
	ID               TodoAgentDecisionID `json:"id"`
	Question         string              `json:"question"`
	Choice           string              `json:"choice"`
	Reason           string              `json:"reason,omitempty"`
	By               string              `json:"by"`
	Supersedes       TodoAgentDecisionID `json:"supersedes,omitempty"`
	At               string              `json:"at"`
	PhaseCompletedAt *time.Time          `json:"phase_completed_at,omitempty"`
	SourceSession    string              `json:"source_session,omitempty"`
	Historical       bool                `json:"historical,omitempty"`
}

// TodoAgentBlockerView is the hashed blocker projection exposed to an assigned Agent.
type TodoAgentBlockerView struct {
	ID            TodoAgentBlockerID `json:"id"`
	Kind          string             `json:"kind"`
	TargetRef     string             `json:"target_ref"`
	ConditionJSON string             `json:"condition_json,omitempty"`
	State         string             `json:"state"`
	ResolvedAt    *time.Time         `json:"resolved_at,omitempty"`
	EdgeEpoch     int64              `json:"edge_epoch"`
	LegacyAfter   bool               `json:"legacy_after,omitempty"`
}
