package mcpcatalog

import "github.com/nwverse/persona/server/internal/node/sessionexec/record"

// KeepsOpeningList reports whether the conversation recorded as v advertises a tool list of its own, the one in its
// opening record. Only the owner's own conversations do: a guest's or visitor's tools are decided at each request.
func KeepsOpeningList(v record.View) bool { return v.Guest() == nil && !v.Visitor() }

// RecordsOpeningList reports whether the list v's conversation was just given goes into its opening record: it is
// settled (pinned), a first message was sent, and the record has none yet.
func RecordsOpeningList(v record.View, pinned bool) bool {
	return pinned && !v.AwaitingFirstMessage() && v.Opening().LacksTools()
}
