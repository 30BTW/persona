package channel

import (
	"context"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// ReadReceipt checks a previously accepted request by its original message IDs.
// It never sends input. A newer turn can own the status, failure and background
// work. Only the requested turn's own completion can override that state.
// A deadline still returns its final notice if the transcript is unavailable.
func ReadReceipt(ctx context.Context, src ItemSource, run Run, look Look, step Step) (*Result, error) {
	run.Probe, run.FollowContinuations, run.ReceiptPending = "", false, true
	rd, err := ReadTurn(ctx, src, &run)
	if err == nil && rd.Found && len(run.MsgIDs) > 0 {
		words := rd.Words && strings.TrimSpace(rd.Answer) != "" && !Placeholder(rd.Answer)
		idle := step.Do == Read && !look.Failed && !look.Offline
		if words && (rd.Completed || idle) || rd.Stopped != "" && step.Do == Read {
			look.Failed, look.Background = false, 0
			if result := run.Decide(rd, look); result != nil {
				return result, nil
			}
		}
	}
	if step.Do != Finish {
		return nil, err
	}
	if step.End == EndGaveUp {
		step.Note = i18n.T(look.Lang, "assistant-channels_runs.not_delivered")
	}
	return &Result{Note: step.Note, End: step.End}, err
}

// LocateItemsByMsgID scans from seq 0 for the first item carrying one of msgIDs and returns the slice from that item
// to the end of the transcript (nil if not found or unreadable).
func LocateItemsByMsgID(ctx context.Context, src ItemSource, msgIDs []string) []proto.Item {
	if len(msgIDs) == 0 {
		return nil
	}
	var kept []proto.Item
	found := false
	after := 0
	for range readPagesMost {
		items, more, to, _, err := src.ItemsAfter(ctx, after)
		if err != nil {
			return nil
		}
		if !found {
			if i := slices.IndexFunc(items, func(it proto.Item) bool {
				return it.ClientMsgID != "" && slices.Contains(msgIDs, it.ClientMsgID)
			}); i >= 0 {
				kept, found = slices.Clone(items[i:]), true
			}
		} else {
			kept = append(kept, items...)
		}
		next := to
		if len(items) > 0 && items[len(items)-1].Seq > next {
			next = items[len(items)-1].Seq
		}
		if next > after {
			after = next
		} else if more {
			break
		}
		if !more {
			break
		}
	}
	return kept
}
