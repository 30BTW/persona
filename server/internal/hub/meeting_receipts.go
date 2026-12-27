package hub

import "github.com/nwverse/persona/server/internal/assistantwire"

// Just me and the follow-up derive operation receipts from the body's id (clientop.BodyIDReceipt); the digest covers
// the recording path and whole body (docs/assistant/meeting-minutes.md "Retries").

const (
	meetingJustMeOp   = "meeting_just_me"
	meetingFollowupOp = "meeting_followup"
)

// meetingReceiptRoutes are the relayed routes with a receipt, and the receipt's kind.
var meetingReceiptRoutes = map[string]string{
	assistantwire.RecordingJustMeRoute:   meetingJustMeOp,
	assistantwire.RecordingFollowupRoute: meetingFollowupOp,
}

// meetingMayRerun lets an unknown follow-up run again after a restart: its creation record and followup-<id> prevent
// duplicates.
func meetingMayRerun(kind string) bool { return kind == meetingFollowupOp }
