package inboxreconcile

// GroupReadAction is the outcome of a read-only source state report on an open grouped Inbox item.
type GroupReadAction struct{ kind uint8 }

const (
	groupReadRecordOnly uint8 = iota + 1
	groupReadWake
	groupReadFile
)

// GroupReadRecordOnly records Read without waking the handling conversation or filing the item.
func GroupReadRecordOnly() GroupReadAction { return GroupReadAction{kind: groupReadRecordOnly} }

// GroupReadWake queues a waking self_read note on the item's handling conversation.
func GroupReadWake() GroupReadAction { return GroupReadAction{kind: groupReadWake} }

// GroupReadFile archives the item with done_by=read and closes handling.
func GroupReadFile() GroupReadAction { return GroupReadAction{kind: groupReadFile} }

func (a GroupReadAction) String() string {
	switch a.kind {
	case groupReadRecordOnly:
		return "record_only"
	case groupReadWake:
		return "wake"
	case groupReadFile:
		return "file"
	default:
		return "invalid"
	}
}

// DecideGroupReadAction selects the state transition for a read-only source state report on an open
// grouped Inbox item (when the report is not a reply and the item is not yet marked Read).
//
// Priority order:
//  1. Persona's own send or a reply already recorded at this position -> record Read only.
//  2. Pending suggestion (any kind, including a legacy draft or an FYI conclusion) -> record Read
//     only so reading the source never wakes or archives a ready decision.
//  3. Active handling (looking, waiting, agent, an active running slot, or a legacy running agent)
//     -> record Read only so an in-flight or waiting turn is neither woken again nor archived mid-flight.
//  4. Non-active FYI or noise without a follow-up or pending wake -> file with done_by=read
//     whether or not a handling conversation exists or the AI twin is enabled.
//  5. Non-active open Action or untriaged item with a handling conversation and the AI twin on ->
//     queue a waking self_read note.
//  6. Otherwise -> record Read only.
func DecideGroupReadAction(ownOrSelfReplied, hasSuggestion, handlingActive, hasConversation, twinEnabled, hasFollow, hasPendingWake bool, tier string) GroupReadAction {
	switch {
	case ownOrSelfReplied:
		return GroupReadRecordOnly()
	case hasSuggestion:
		return GroupReadRecordOnly()
	case handlingActive:
		return GroupReadRecordOnly()
	case (tier == "fyi" || tier == "noise") && !hasFollow && !hasPendingWake:
		return GroupReadFile()
	case hasConversation && twinEnabled && (tier == "action" || tier == ""):
		return GroupReadWake()
	default:
		return GroupReadRecordOnly()
	}
}
