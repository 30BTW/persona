package assistantwire

import (
	"time"

	"github.com/nwverse/persona/server/internal/wireids"
)

// CapabilityAgentSessionVisibility advertises manager-owned per-session visibility
// (hiding/unhiding coding-agent sessions from default lists without archiving or closing them).
const CapabilityAgentSessionVisibility = "agent_session_visibility"

const (
	RouteAgentHiddenList = "GET /api/v1/sessions/hidden"
	RouteAgentHide       = "POST /api/v1/sessions/{mid}/{sid}/hide"
	RouteAgentUnhide     = "POST /api/v1/sessions/{mid}/{sid}/unhide"
)

// SessionHideRequest carries optional metadata when hiding a coding-agent session.
type SessionHideRequest struct {
	Reason string `json:"reason,omitempty"`
}

// SessionVisibilityResponse is returned by POST /api/v1/sessions/{mid}/{sid}/hide and /unhide.
type SessionVisibilityResponse struct {
	OK        bool              `json:"ok"`
	MachineID wireids.MachineID `json:"machine_id"`
	SessionID wireids.SessionID `json:"session_id"`
	Hidden    bool              `json:"hidden"`
	HiddenAt  time.Time         `json:"hidden_at,omitzero"`
	Reason    string            `json:"reason,omitempty"`
	Source    string            `json:"source,omitempty"`
}

// HiddenSessionEntry describes one individually hidden coding-agent session.
type HiddenSessionEntry struct {
	MachineID wireids.MachineID `json:"machine_id"`
	SessionID wireids.SessionID `json:"session_id"`
	HiddenAt  time.Time         `json:"hidden_at"`
	Reason    string            `json:"reason,omitempty"`
	Source    string            `json:"source,omitempty"`
}

// HiddenSessionsResponse is returned by GET /api/v1/sessions/hidden.
type HiddenSessionsResponse struct {
	Sessions []HiddenSessionEntry `json:"sessions"`
}

func init() {
	Routes = append(Routes,
		RouteAgentHiddenList,
		RouteAgentHide,
		RouteAgentUnhide,
	)
}
