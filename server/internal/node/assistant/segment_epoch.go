package assistant

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/i18n"
)

// segmentStaleError turns a stale fence into the original conversation_retired refusal; a current or missing record
// passes without an error.
func segmentStaleError(ctx context.Context, stale bool) error {
	if !stale {
		return nil
	}
	return queueRefusal("conversation_retired", i18n.T(i18n.From(ctx), "rpc-errors.conversation_retired"), nil)
}

// W122SegmentEpochRefusal loads the session fence from the record reader and applies it.
func W122SegmentEpochRefusal(ctx context.Context, rows SegmentReader, id string, epoch int64, restore bool) error {
	if epoch <= 0 || id == "" {
		return nil
	}
	st := rows.SegmentState(id)
	if !st.Found() {
		return nil
	}
	return segmentStaleError(ctx, st.Stale(epoch, restore))
}

// W122SegmentSendRefusal applies the fence to a send naming its segment epoch.
func W122SegmentSendRefusal(ctx context.Context, rows SegmentReader, params json.RawMessage) error {
	var p struct {
		SessionID    string `json:"session_id"`
		SegmentEpoch any    `json:"segment_epoch"`
	}
	if len(params) == 0 || json.Unmarshal(params, &p) != nil {
		return nil
	}
	return W122SegmentEpochRefusal(ctx, rows, p.SessionID, SegmentEpochParam(p.SegmentEpoch), false)
}

// W122SegmentMissingGeneration reports that a prepared segment wrote no
// durable generation.
func W122SegmentMissingGeneration(ctx context.Context) error {
	return queueRefusal("missing_generation", i18n.T(i18n.From(ctx), "assistant-conversation_segments.missing_generation"), nil)
}
