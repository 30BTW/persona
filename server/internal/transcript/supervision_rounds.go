package transcript

import (
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// SupervisionRoundVisibility is one input round's user-visibility disposition.
// Silent is true only for a supervision round with a successful, paired silent
// supervision_finish and no explicit user promotion. End is display metadata for
// seen_at comparison; it never participates in the classification.
type SupervisionRoundVisibility struct {
	StartSeq int
	End      time.Time
	Silent   bool
	Closed   bool // the runtime closed this round; a trailing input, reply or tool call means still live
}

// SupervisionRoundVisibilities splits items at genuine input boundaries and
// applies the same paired tool/result rules as FoldWork. A partial prefix before
// the first input is ignored: a paged reader must fetch the preceding page
// rather than guessing which round it belongs to.
func SupervisionRoundVisibilities(items []proto.Item) []SupervisionRoundVisibility {
	rounds := supervisionRounds(items)
	out := make([]SupervisionRoundVisibility, 0, len(rounds))
	for _, round := range rounds {
		v := SupervisionRoundVisibility{StartSeq: round[0].Seq, Silent: CompletedSilentSupervisionRound(round), Closed: supervisionRoundClosed(round)}
		for _, it := range round {
			if it.TS.After(v.End) {
				v.End = it.TS
			}
			if it.Fold != nil && it.Fold.Until.After(v.End) {
				v.End = it.Fold.Until
			}
		}
		out = append(out, v)
	}
	return out
}

func supervisionRounds(items []proto.Item) [][]proto.Item {
	var starts []int
	for i := range items {
		if !supervisionRoundInput(items, i) {
			continue
		}
		starts = append(starts, i)
	}
	rounds := make([][]proto.Item, 0, len(starts))
	for i, start := range starts {
		end := len(items)
		if i+1 < len(starts) {
			end = starts[i+1]
		}
		rounds = append(rounds, items[start:end])
	}
	return rounds
}

// AssistantReplyDelivery finds a visible final reply after the task result in an
// ordinary owner turn, or a reply to the task's exact result wake.
// Any open owner or supervision round in the same conversation can deliver an explicit result
// notice via reason or note because the committed notice itself names the task and
// carries its result, even when that round was woken by a sibling task or a digest
// without a turn ID.
func AssistantReplyDelivery(items []proto.Item, after time.Time, conversation string, turn proto.TaskResultTurnID) (messageID string, supervising bool) {
	rounds := supervisionRounds(items)
	for i, round := range slices.Backward(rounds) {
		opening := supervisionRoundOpeningInput(round)
		if len(opening) == 0 {
			continue
		}
		source := supervisionRoundSource(opening)
		inputTS := opening[0].TS
		wake, queued := false, false
		for _, it := range opening {
			wake = wake || it.Wake
			queued = queued || it.Queued
			if it.TS.After(inputTS) {
				inputTS = it.TS
			}
		}
		ordinary := !wake && (source == nil || source.Kind == proto.SourceConversation &&
			(source.ConversationID == "" || source.ConversationID == conversation))
		supervision := source != nil && source.Kind == proto.SourceSupervision && inputTS.After(after)
		if queued || !ordinary && !supervision || CompletedSilentSupervisionRound(round) {
			continue
		}
		matches := ordinary || turn != "" && source.TaskResultTurnID == turn && source.ConversationID == conversation
		if !supervisionRoundClosed(round) {
			if i == len(rounds)-1 && (ordinary || source.ConversationID == "" || source.ConversationID == conversation) {
				supervising = true
			}
			continue
		}
		if matches {
			if id := finalAssistantReplyID(round[len(opening):], after); id != "" {
				return id, supervising
			}
		}
	}
	return "", supervising
}

func finalAssistantReplyID(afterOpening []proto.Item, after time.Time) string {
	for _, it := range slices.Backward(afterOpening) {
		switch {
		case it.IsError || it.ModelRefusal != nil || it.Kind == proto.KindNotice && it.Text == InterruptedNotice:
			return ""
		case it.Kind == proto.KindToolUse || it.Kind == proto.KindThinking || it.Kind == proto.KindFold:
			return "" // older runtimes also emit ordinary text before their next tool
		case it.Role == "assistant" && it.Kind == proto.KindText:
			if !it.TS.After(after) || it.Narration || it.CodexHeartbeatQuiet || strings.TrimSpace(it.Text) == "" ||
				it.FullSize == 0 && ReplyPlaceholder(it.Text) || assistantwire.CutOff(it.Text) {
				return ""
			}
			return it.ID
		}
	}
	return ""
}

// IsSupervisionRoundInput reports whether items[i] opens a supervision round.
func IsSupervisionRoundInput(items []proto.Item, i int) bool {
	return supervisionRoundInput(items, i)
}

func isSupervisionInputItem(it proto.Item) bool {
	if it.Role != "user" || it.ToolUseID != "" {
		return false
	}
	return it.Kind == proto.KindText || it.Kind == proto.KindImage || it.Wake
}

func sameSupervisionInputRecord(prev, cur proto.Item) bool {
	if !isSupervisionInputItem(prev) || !isSupervisionInputItem(cur) || prev.Queued != cur.Queued {
		return false
	}
	if cur.Seq > 0 || prev.Seq > 0 {
		return cur.Seq > 0 && cur.Seq == prev.Seq
	}
	prefix := settledInputPrefix(cur.ID)
	return prefix != "" && prefix == settledInputPrefix(prev.ID) && cur.ID != prev.ID
}

func supervisionRoundInput(items []proto.Item, i int) bool {
	if !isSupervisionInputItem(items[i]) {
		return false
	}
	if i > 0 && sameSupervisionInputRecord(items[i-1], items[i]) {
		return false
	}
	return true
}

func supervisionRoundOpeningInput(round []proto.Item) []proto.Item {
	if len(round) == 0 || !isSupervisionInputItem(round[0]) {
		return nil
	}
	end := 1
	for end < len(round) && sameSupervisionInputRecord(round[end-1], round[end]) {
		end++
	}
	return round[:end]
}

func supervisionRoundSource(opening []proto.Item) *proto.MessageSource {
	for _, it := range opening {
		if src := prompts.ItemSource(it); src != nil {
			return src
		}
	}
	return nil
}

func supervisionRoundMatchesUserItemID(opening []proto.Item, userItemID string) bool {
	if userItemID == "" {
		return true
	}
	for _, it := range opening {
		if it.ID == userItemID {
			return true
		}
	}
	return false
}

// supervisionRoundClosed follows the runtime's own end record, not a timestamp
// or a finished-looking tool receipt. Anything written after that record belongs
// to a later, still-open stretch of work.
func supervisionRoundClosed(round []proto.Item) bool {
	opening := supervisionRoundOpeningInput(round)
	for i := len(round) - 1; i >= 0; i-- {
		it := round[i]
		switch {
		case it.Kind == "turn_duration":
			if end := it.TurnDuration; end != nil && !supervisionRoundMatchesUserItemID(opening, end.UserItemID) {
				continue // a previous input can close after another one arrives
			}
			return true
		case it.Kind == proto.KindNotice && it.Text == InterruptedNotice:
			return true
		case it.Kind == proto.KindText, it.Kind == proto.KindToolUse, it.Kind == proto.KindToolResult, it.Kind == proto.KindThinking,
			it.Kind == proto.KindImage, it.Role == "user", it.Wake, it.Task != nil, it.Injected != nil:
			return false
		}
	}
	return false
}
