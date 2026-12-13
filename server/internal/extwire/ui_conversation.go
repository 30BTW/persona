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

type UIConversationBinding struct {
	Status         string             `json:"status"`
	Revision       int64              `json:"revision"`
	Conversation   *UIConversationRef `json:"conversation,omitempty"`
	StartAvailable *bool              `json:"start_available,omitempty"`
	TurnID         proto.StartOpID    `json:"turn_id,omitempty"`
}
