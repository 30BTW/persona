package assistantwire

import "github.com/nwverse/persona/server/internal/wireids"

const (
	RoutePinConversation    = "POST /api/v1/assistant/conversations/{id}/pin"
	RouteUnpinConversation  = "DELETE /api/v1/assistant/conversations/{id}/pin"
	RouteEndAndPinDirection = "POST /api/v1/assistant/directions/{id}/end-and-pin"
	ConversationPinsHeader  = "X-Persona-Conversation-Pins"
)

func init() {
	Routes = append(Routes, RoutePinConversation, RouteUnpinConversation, RouteEndAndPinDirection)
}

type ConversationPin struct {
	ConversationID wireids.ConversationID `json:"conversation_id"`
	MachineID      wireids.MachineID      `json:"machine_id"`
}

type ConversationPinReceipt struct {
	ConversationID wireids.ConversationID `json:"conversation_id"`
	Pinned         bool                   `json:"pinned"`
	Changed        bool                   `json:"changed"`
}

type EndAndPinReceipt struct {
	ConversationPinReceipt
	Ended bool `json:"ended"`
}
