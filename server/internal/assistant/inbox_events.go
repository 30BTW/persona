package assistant

import (
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
)

// Inbox events, phase 1 (docs/assistant/inbox.md "Events and handling chain"): an item is an event. Besides what it always had it
// keeps its handling chain (chain: the key calls in time order, recorded by the program where they happen; the sole exception is
// reported, a processing conversation's unverified statement that it or an Agent did something, drawn as "assistant says"), whether
// it is urgent, the manager's recap, the processing conversation bound to it (handling),
// at most one suggestion, and the items it is related to across atoms. Its section (status) is computed from those.

// Item statuses (InboxItem.Status, listed for open items only).
const (
	StatusAction  = "action"  // "Needs you"
	StatusWorking = "working" // "In progress"
	StatusFYI     = "fyi"     // "FYI"

)

// Chain entry kinds (InboxChainEntry.Kind).
const (
	ChainMerged = record.ChainMerged // rows merged by hand, or split again (inbox_merge.go)

	ChainHandling   = record.ChainHandling
	ChainSent       = record.ChainSent
	ChainAgent      = record.ChainAgent
	ChainConfirmed  = record.ChainConfirmed
	ChainRejected   = record.ChainRejected
	ChainInstructed = record.ChainInstructed

	ChainFailed = record.ChainFailed

	// Following up (docs/assistant/inbox.md "Following up"): drawn from text with a generic icon by apps from before.
	ChainReopened     = record.ChainReopened     // new messages reopened a handled event
	ChainWaiting      = record.ChainWaiting      // the processing conversation waits on the other side, until a time to look again
	ChainCheck        = record.ChainCheck        // it was looked at again when that time came
	ChainAgentStopped = record.ChainAgentStopped // an Agent started for it stopped, with its last words
	ChainReported     = record.ChainReported     // a step the assistant or an Agent says it took, which the program did not see
)

// Where a chain entry's step happened (InboxChainEntry.Via): a source's id (the item's Source, or another source's),
// or one of these. Absent on entries from before: the apps go by the kind.
const (
	ViaAgent = record.ViaAgent // an Agent session

	ViaUser = record.ViaUser // the user, in Persona
)

// DoneByMuted is a done chain entry's By value for filing by a mute. It is not a done_by value: muted items keep done_by "read".
const DoneByMuted = "muted"

const (
	chainMax         = record.ChainMax
	chainMessagesMax = 10  // messages a received entry carries
	chainMessageText = 200 // characters of one
)

// Link types of a chain entry.
const (
	LinkSession = record.LinkSession
	LinkItem    = "item"
	LinkTodo    = "todo" // a to-do the row was turned into (inbox_todo.go, #6480)
)

// InboxChainMessage is one message of a received batch.
type InboxChainMessage = assistantwire.InboxChainMessage

// doneByManager is done_by for an item the manager concluded needs nothing.
const doneByManager = record.DoneByManager

// InboxMention binds an exact @name in a reply suggestion or reply attempt to a verified external user ID.
type InboxMention = connector.InboxMention

// InboxSuggestionLink is one structured external artifact link shown on a suggestion card.
type InboxSuggestionLink = assistantwire.InboxSuggestionLink

// The processing conversation bound to an event (InboxItem.Handling) and the manager's suggestion on it
// (InboxItem.Suggestion), docs/assistant/inbox.md "Events and handling chain".

// Handling states.
const (
	HandlingFailed = record.HandlingFailed // failed or timed out: back to "Needs you" without a suggestion
)

// InboxHandling is the wire shape kept in assistantwire.
type InboxHandling = assistantwire.InboxHandling

// Suggestion kinds.
const (
	SuggestAgent      = record.SuggestAgent
	SuggestHandoff    = record.SuggestHandoff
	SuggestConclusion = record.SuggestConclusion // done: just read it
	SuggestTodo       = record.SuggestTodo
)

// InboxHandoff is the wire shape kept in assistantwire.
type InboxHandoff = assistantwire.InboxHandoff
