package assistantwire

// RouteConversationRelaysDeliver promotes kept relays to delivery at the owner's request.
const RouteConversationRelaysDeliver = "POST /api/v1/assistant/conversations/{id}/relays/deliver"

func init() { Routes = append(Routes, RouteConversationRelaysDeliver) }

// RelaysDeliverReply counts kept messages admitted to delivery, not completed turns.
type RelaysDeliverReply struct {
	QueuedCount int `json:"queued_count"`
}
