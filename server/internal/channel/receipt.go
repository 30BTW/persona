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
		// Check applies the deadline before inspecting session activity.
		// A clean, idle tail can still confirm the answer on that last read.
		deadline := step.Do == Finish && step.End == EndGaveUp
		idle := (step.Do == Read || deadline) && look.Exists && !look.Working && !look.Waiting && !look.Failed && !look.Offline
		if words && (rd.Completed || idle) || rd.Stopped != "" && step.Do == Read {
			look.Failed, look.Background = false, 0
			if result := run.Decide(rd, look); result != nil {
				result.ReceiptOnly = !rd.receiptTail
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
	return &Result{Note: step.Note, End: step.End, ReceiptOnly: !rd.receiptTail}, err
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

// Drives reports which run may receive approvals. Hub approvals with no
// session can be attributed only to a live run on the same machine.
func (r *Run) Drives(machine, session string) bool {
	return !r.ReceiptPending && r.MachineID == machine && (session == "" || r.SessionID == session)
}

// ApprovalReplyTo selects the original chat message only for a live run
// on this conversation. An explicit subscription can also receive an ask.
func ApprovalReplyTo(runs []Run, machine, session string) string {
	for i := len(runs) - 1; i >= 0; i-- {
		if r := &runs[i]; r.Drives(machine, session) && r.SessionID == session {
			return r.ReplyTo
		}
	}
	return ""
}

// WatchedInput keeps an unconfirmed answer on its original route, without
// suppressing a later app turn just because it uses the same conversation.
func WatchedInput(items []proto.Item, runs []Run, machine, session string) bool {
	start, end := lastTurnInputGroup(items)
	if start < 0 {
		return false
	}
	for i := range runs {
		r := &runs[i]
		if r.ReceiptPending && r.MachineID == machine && r.SessionID == session {
			for _, it := range items[start:end] {
				if it.ClientMsgID != "" && slices.Contains(r.MsgIDs, it.ClientMsgID) {
					return true
				}
			}
		}
	}
	return false
}

// ActiveAnswers counts only runs that can still drive the channel's typing
// indicator. A passive watch may later deliver a receipt on its own route.
func ActiveAnswers(runs []*Run, id string) int {
	n := 0
	for _, r := range runs {
		if r.Channel == id && !r.ReceiptPending {
			n++
		}
	}
	return n
}
