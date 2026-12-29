package urgentcall

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// The call ID arrives after the upgrade. Project only the fields needed to
// match the first start and speak its opening, never the whole call record.
type answerableCall struct {
	ID           string     `json:"call_id"`
	Conversation string     `json:"conversation_id"`
	AnsweredAt   *time.Time `json:"answered_at,omitempty"`
	Purpose      string     `json:"purpose,omitempty"`
	Title        string     `json:"title,omitempty"`
	OpeningLine  string     `json:"opening_line,omitempty"`
	Reason       string     `json:"reason,omitempty"`
	Body         string     `json:"body,omitempty"`
	Severity     string     `json:"severity,omitempty"`
}

// AnswerableCalls binds the manager's voice handshake to its own assistant and clock.
func AnswerableCalls(s *Component, database *db.DB, now func() time.Time,
	visible func(context.Context, string, []string) map[string]bool) func(context.Context, string, bool) string {
	return func(ctx context.Context, extensionID string, hasHubCredential bool) string {
		rows, err := db.UrgentCallsForAnswer(ctx, database, CallRinging, CallAnswered, now().Add(-5*time.Minute))
		if err != nil || len(rows) == 0 {
			return ""
		}
		if !hasHubCredential {
			ids := make([]string, len(rows))
			for i := range rows {
				ids[i] = strings.TrimSpace(rows[i].Conversation)
			}
			allowed := visible(ctx, extensionID, ids)
			rows = slices.DeleteFunc(rows, func(row db.UrgentCall) bool {
				return !allowed[strings.TrimSpace(row.Conversation)]
			})
			if len(rows) == 0 {
				return ""
			}
		}
		rt, _ := s.loadRuntime(ctx) // As in the app view, a missing packet can be built from the call.
		calls := make([]answerableCall, 0, len(rows))
		for _, row := range rows {
			p, ok := rt.Packets[row.ID]
			if !ok {
				p = s.buildPacketForCall(ctx, row, assistantwire.OutboundPurposeUrgent, "", "")
			}
			calls = append(calls, answerableCall{
				ID: row.ID, Conversation: strings.TrimSpace(row.Conversation), AnsweredAt: row.AnsweredAt,
				Purpose: string(p.Purpose), Severity: string(p.Severity), Title: textfmt.Cut(p.Title, 80),
				OpeningLine: textfmt.Cut(p.OpeningLine, openingMaxRunes), Reason: textfmt.Cut(p.Reason, reasonMaxRunes),
				Body: textfmt.Cut(p.Body, 400),
			})
		}
		return encodeCalls(calls)
	}
}

func encodeCalls(calls []answerableCall) string {
	// Budget the encoded bytes, including JSON escaping. All calls keep their
	// identity even when several simultaneous calls need shorter descriptions.
	for limit := 400; ; limit /= 2 {
		raw, err := json.Marshal(calls)
		if err != nil {
			return ""
		}
		if base64.RawURLEncoding.EncodedLen(len(raw)) <= 8192 {
			return base64.RawURLEncoding.EncodeToString(raw)
		}
		if limit == 0 {
			return "" // even the identities would not fit
		}
		for i := range calls {
			c := &calls[i]
			for _, field := range []*string{&c.Purpose, &c.Title, &c.OpeningLine, &c.Reason, &c.Body, &c.Severity} {
				*field = textfmt.Cut(*field, limit/2)
			}
		}
	}
}
