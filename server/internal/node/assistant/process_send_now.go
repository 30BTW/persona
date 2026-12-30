package assistant

import (
	"context"
	"encoding/json"
)

// SendWaitingNow asks Claude Code to take what waits in its queue at once. sent: it had something waiting.
func (p *Process) SendWaitingNow(ctx context.Context) (sent bool, err error) {
	if len(p.Queued()) == 0 {
		return false, queueRefusal("nothing_queued", "nothing is queued for the conversation any more", nil)
	}
	raw, err := p.ControlAnswer(ctx, map[string]any{"subtype": "interrupt", "send_now": true})
	if err != nil {
		return false, err
	}
	var a struct {
		SendNow string `json:"send_now"`
	}
	_ = json.Unmarshal(raw, &a)
	if a.SendNow == "nothing_waiting" {
		return false, queueRefusal("nothing_queued", "nothing is queued for the conversation any more", nil)
	}
	return true, nil
}
