package inboxlink

import (
	"fmt"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Mark projects the same receipt onto the Inbox row for display.
func (r ForwardRecord) Mark(title, kind string) record.InboxTodoForward {
	return record.InboxTodoForward{
		TodoID: r.TodoID.String(), TodoTitle: textfmt.Clip(textfmt.OneLine(title), 120),
		CanonicalURL: r.CanonicalURL, MatchKind: kind, Status: r.Status,
		MachineID: r.MachineID.String(), SessionID: r.SessionID.String(), Reason: r.Reason,
		ForwardedAt: r.ForwardedAt, Last: r.Last,
	}
}

func (r ForwardRecord) Audit(sender, from string) map[string]string {
	summary := fmt.Sprintf("Inbox auto-forward (%s): %s from %s (%s)", r.Status, r.CanonicalURL, textfmt.OneLine(sender), r.InboxItemID)
	if r.Reason != "" {
		summary += " — " + r.Reason
	}
	body := map[string]string{"text": summary, "from": from, "inbox_item": r.InboxItemID.String(), "canonical_url": r.CanonicalURL, "todo_forward_status": r.Status}
	if r.MachineID != "" {
		body["machine_id"] = r.MachineID.String()
	}
	if r.SessionID != "" {
		body["session_id"] = r.SessionID.String()
	}
	if r.Reason != "" {
		body["reason"] = r.Reason
	}
	return body
}
