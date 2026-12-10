package schedule

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/proto"
)

// SendAgentWaitWake uses the existing node message ID and confirms queued attempts from their transcript receipt.
func SendAgentWaitWake(ctx context.Context, host platform.Base, target proto.Session, id, text string, retry bool) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 90*time.Second)
	defer cancel()
	if retry {
		var history struct{ Items []proto.Item }
		if err := host.Call(ctx, target.MachineID, "session.items", map[string]any{"session_id": target.SessionID, "turns": 3, "lazy_images": true}, &history); err != nil {
			return err
		}
		queued := false
		for _, item := range history.Items {
			if item.Role == "user" && item.ClientMsgID == id {
				if !item.Queued {
					return nil
				}
				queued = true
			}
		}
		if queued {
			return errors.New("wake is queued; delivery is not confirmed yet")
		}
	}
	var receipt struct {
		OK               bool `json:"ok"`
		Queued           bool `json:"queued"`
		CompactAfterTurn bool `json:"compact_after_turn"`
		WaitsOnComputer  bool `json:"waits_on_computer"`
	}
	if err := host.Call(ctx, target.MachineID, "session.send", map[string]any{"session_id": target.SessionID, "text": text, "client_msg_id": id}, &receipt); err != nil {
		return err
	}
	if !receipt.OK || receipt.Queued || receipt.CompactAfterTurn || receipt.WaitsOnComputer {
		return errors.New("node did not confirm wake delivery")
	}
	return nil
}
