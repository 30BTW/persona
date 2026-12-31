package extwire

import (
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

const FeatureUIConversation = "extension_ui_conversation_v1"

type UIConversationRef struct {
	Machine wireids.MachineID `json:"mid"`
	Session wireids.SessionID `json:"sid"`
}

type UIConversationStatus string

func (s UIConversationStatus) Valid() bool {
	switch s {
	case "active", "unbound", "replaced", "invalidated", "archived":
		return true
	}
	return false
}

// StartUnavailableReason explains why the host cannot start a workspace discussion.
type StartUnavailableReason string

const (
	StartLauncherUnsupported StartUnavailableReason = "launcher_unsupported"
	StartMachineOffline      StartUnavailableReason = "machine_offline"
	StartNodeReconnecting    StartUnavailableReason = "node_reconnecting"
	StartNoDevice            StartUnavailableReason = "no_device"
	StartLauncherUnavailable StartUnavailableReason = "launcher_unavailable"
)

func (r StartUnavailableReason) Valid() bool {
	switch r {
	case StartLauncherUnsupported, StartMachineOffline, StartNodeReconnecting, StartNoDevice, StartLauncherUnavailable:
		return true
	}
	return false
}

// UIConversationSpaceID identifies the Assistant space (session.space) verified by the host.
type UIConversationSpaceID string

type UIConversationBinding struct {
	Status                 UIConversationStatus   `json:"status"`
	Revision               int64                  `json:"revision"`
	Conversation           *UIConversationRef     `json:"conversation,omitempty"`
	StartAvailable         proto.OptionalBool     `json:"start_available,omitzero"`
	StartUnavailableReason StartUnavailableReason `json:"start_unavailable_reason,omitzero"`
	TurnID                 proto.StartOpID        `json:"turn_id,omitempty"`
	SpaceID                UIConversationSpaceID  `json:"space_id,omitempty"`
}
