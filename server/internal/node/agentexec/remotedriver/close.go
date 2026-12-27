package remotedriver

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/node/agentexec"
)

// closeWire is the flat session.close request, the one place in the node that knows its field names. The fields are
// declared in the same byte order a sorted map used to encode them, so a request is byte-identical to the old map.
// Every field except session_id is omitted when the request does not say it; ExpectedRev is a pointer so a revision of
// 0 is still sent.
type closeWire struct {
	ExpectedRev       *int64   `json:"expected_rev,omitempty"`
	ExpectedUpdatedAt string   `json:"expected_updated_at,omitempty"`
	Force             bool     `json:"force,omitempty"`
	IdleRetire        bool     `json:"idle_retire,omitempty"`
	InteractionID     string   `json:"interaction_id,omitempty"`
	InteractionIDs    []string `json:"interaction_ids,omitempty"`
	Reason            string   `json:"reason,omitempty"`
	SessionID         string   `json:"session_id"`
	Source            string   `json:"source,omitempty"`
}

func newCloseWire(b agentexec.Binding, r agentexec.CloseRequest) closeWire {
	w := closeWire{SessionID: string(b.SessionID), Source: r.Source, Reason: r.Reason}
	// The question ids and force flag belong to a forced close only; the idle-recycle fields belong to an idle one.
	// The caller has already decided the idle recycle is allowed, so Idle is the allowed result.
	if r.Force {
		w.Force = true
		w.ExpectedRev = r.ExpectedRev
		if r.InteractionID != "" {
			w.InteractionID = string(r.InteractionID)
		}
		if len(r.InteractionIDs) > 0 {
			w.InteractionIDs = make([]string, 0, len(r.InteractionIDs))
			for _, id := range r.InteractionIDs {
				w.InteractionIDs = append(w.InteractionIDs, string(id))
			}
		}
	}
	if r.Idle {
		w.IdleRetire = true
		w.ExpectedRev = r.ExpectedRev
		w.ExpectedUpdatedAt = r.ExpectedUpdatedAt
	}
	return w
}

// Close implements agentexec.Closer. Like Send and Interrupt it neither checks the capability nor classifies the
// error: the callers already gate the capability and each decides what the connection's own error means. It asks
// once; a close is not deduplicated, so asking again asks the owner again.
func (d *Driver) Close(ctx context.Context, b agentexec.Binding, req agentexec.CloseRequest) (agentexec.CloseAnswer, error) {
	var answer json.RawMessage
	if err := d.conn.Call(ctx, methodClose, newCloseWire(b, req), &answer); err != nil {
		return agentexec.CloseAnswer{}, err
	}
	return closeAnswer(answer), nil
}

// closeAnswer reads the optional retirement token, trimmed as the old map helper trimmed it. An answer that cannot be
// read simply has no token; the close itself was accepted.
func closeAnswer(answer json.RawMessage) agentexec.CloseAnswer {
	if len(answer) == 0 {
		return agentexec.CloseAnswer{}
	}
	var res struct {
		Token string `json:"retirement_token"`
	}
	if json.Unmarshal(answer, &res) != nil {
		return agentexec.CloseAnswer{}
	}
	return agentexec.CloseAnswer{RetirementToken: strings.TrimSpace(res.Token)}
}
