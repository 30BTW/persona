package channel

import (
	"context"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// One turn can take in messages from several places: two chats routed to one conversation, or a chat and the app. Its
// last words then answer all of them at once and belong to none, so they are never sent as one run's answer (#41287).
// Reading.Mixed says so; the span itself still runs to the end of the turn, which keeps #31323's answer in one piece.

// How far back OpenedElsewhere reads for the message that opened the turn, and how much of each request RequestTexts keeps.
const (
	openerWindow   = 200
	requestTextLen = 300
)

// SameDestination reports whether what answers o is read in the same place as what answers r, so one turn may speak to
// both. It is wider than SharesReplyDestination: a channel with threads gives each message its own reply scope, and two
// of them in one chat still have the same readers. A chat known only by its display name does not prove that.
func (r *Run) SameDestination(o *Run) bool {
	if r.Channel != o.Channel {
		return false
	}
	if r.SharesReplyDestination(o) {
		return true
	}
	if r.Ext["chat_id"] == "" || r.Ext["chat_id"] != o.Ext["chat_id"] {
		return false
	}
	if ChatKind(r.Ext["chat_kind"]) == ChatKindDirect && ChatKind(o.Ext["chat_kind"]) == ChatKindDirect {
		return true
	}
	perMessage := func(ext map[string]string) bool { return strings.HasPrefix(ext["reply_scope"], "message:") }
	return perMessage(r.Ext) && perMessage(o.Ext) && r.Ext["thread"] == o.Ext["thread"] && r.Ext["topic_id"] == o.Ext["topic_id"]
}

// elsewhere: it is somebody's message that r's destination did not send. What Persona writes itself (a supervision
// digest, a wake, a notice, another conversation's relay) has no destination of its own. An untagged message counts
// only when the transcript tags r's own messages, which older nodes do not.
func (r *Run) elsewhere(it proto.Item, tagged bool) bool {
	if it.Role != "user" || it.ToolUseID != "" || it.From != "" || it.Kind != proto.KindText && it.Kind != proto.KindImage {
		return false
	}
	if it.ClientMsgID == "" {
		if !tagged || it.Kind == proto.KindImage { // a picture is part of the message beside it
			return false
		}
		if slices.ContainsFunc(append([]string{r.Probe}, r.RelatedProbes...), func(p string) bool { return p != "" && strings.Contains(it.Text, p) }) {
			return false
		}
	} else if slices.Contains(r.MsgIDs, it.ClientMsgID) || slices.Contains(r.RelatedIDs, it.ClientMsgID) {
		return false
	}
	return !IsContinuationTurnStart(it) && it.Injected == nil && prompts.ItemSource(it) == nil && prompts.ParseInjected(it.Text) == nil
}

// TakesInElsewhere: it was absorbed into r's turn from another destination, so what the turn writes from here on is not
// for r alone and must not be shown as its progress.
func (r *Run) TakesInElsewhere(it proto.Item) bool { return it.Queued && r.elsewhere(it, true) }

// tagsOwn: items carry the client_msg_id of one of r's messages.
func (r *Run) tagsOwn(items []proto.Item) bool {
	return slices.ContainsFunc(items, func(it proto.Item) bool {
		return it.ClientMsgID != "" && slices.Contains(r.MsgIDs, it.ClientMsgID)
	})
}

// mixedSpan reports whether the turn that items[start:end] answers also took in a message from elsewhere: one absorbed
// inside the span, or one before it when the span's own message was absorbed into a turn already going. open: that turn
// began before items do, so what opened it is not known yet.
func (r *Run) mixedSpan(items []proto.Item, start, end int, tagged bool) (mixed, open bool) {
	for _, it := range items[start:end] {
		if it.Queued && r.elsewhere(it, tagged) {
			return true, false
		}
	}
	if start >= end || !items[start].Queued {
		return false, false
	}
	return r.mixedBefore(items[:start], tagged)
}

// mixedBefore walks back from a message absorbed right after before, to what opened its turn. A finished turn on the way
// is another one, except where an explicit continuation carries on a turn that ended without words. Unlike takenMidTurn
// it does not stop at words alone: a passing line can stand right before the absorbed message.
func (r *Run) mixedBefore(before []proto.Item, tagged bool) (mixed, open bool) {
	continued := false
	for end := len(before); ; {
		at := end - 1
		for at >= 0 && !(before[at].Role == "user" && before[at].ToolUseID == "" && (before[at].Kind == proto.KindText || before[at].Kind == proto.KindImage)) {
			at--
		}
		if between := before[max(at, 0):end]; continued && endsInWords(between) || !continued && hasTurnDuration(between) {
			return false, false
		}
		if at < 0 {
			return false, true
		}
		if before[at].Queued {
			if r.elsewhere(before[at], tagged) {
				return true, false
			}
			end, continued = at, false
			continue
		}
		first, last := turnInputGroupContaining(before, at)
		group := before[first:last]
		if !slices.ContainsFunc(group, IsContinuationTurnStart) {
			return slices.ContainsFunc(group, func(it proto.Item) bool { return r.elsewhere(it, tagged) }), false
		}
		end, continued = first, true
	}
}

// OpenedElsewhere completes rd.Mixed for a run whose message was absorbed into a turn that began before what ReadTurn
// read: it reads back to the message that opened the turn. Any other reading is left as it is, without reading. A turn
// too long to read up to openSeq counts as mixed: the part that was read says nothing about who is in the rest.
func OpenedElsewhere(ctx context.Context, src ItemSource, r *Run, rd *Reading) error {
	if rd.Mixed || rd.openSeq <= 1 {
		return nil
	}
	wantHistory := rd.History
	for window := openerWindow; ; window *= 10 {
		from := max(rd.openSeq-1-window, 0)
		var before []proto.Item
		whole := false
		for after, page := from, 0; page < readPagesMost && after < rd.openSeq-1; page++ {
			items, more, to, h, err := src.ItemsAfter(ctx, after)
			if err != nil {
				return err
			}
			if h != "" {
				if wantHistory != "" && h != wantHistory {
					return ErrHistoryChanged
				}
				wantHistory = h
			}
			for _, it := range items {
				if it.Seq < rd.openSeq {
					before = append(before, it)
				}
				to = max(to, it.Seq)
			}
			if whole = !more || to >= rd.openSeq-1; whole || to <= after {
				break
			}
			after = to
		}
		if !whole {
			rd.Mixed = true
			return nil
		}
		mixed, open := r.mixedBefore(before, true)
		if !open || from == 0 {
			rd.Mixed = mixed
			return nil
		}
	}
}

// requestTexts are r's own messages as their sender wrote them, shortened, to name them when asking for their answer.
func (r *Run) requestTexts(items []proto.Item) []string {
	var out []string
	for i, it := range items {
		if it.Role != "user" || it.Kind != proto.KindText || !slices.Contains(r.MsgIDs, it.ClientMsgID) && (i > 0 || it.ClientMsgID != "") {
			continue
		}
		text := []rune(strings.TrimSpace(transcript.DisplayUserPrompt(it)))
		if len(text) > requestTextLen {
			text = append(text[:requestTextLen], '…')
		}
		if len(text) > 0 {
			out = append(out, string(text))
		}
	}
	return out
}

// WithholdMixed replaces words written for several destinations by a neutral line, which says nothing of the others.
func (res *Result) WithholdMixed(lang i18n.Lang) {
	res.Answer = i18n.T(lang, "assistant-channels_runs.mixed_unanswered")
	res.Mixed, res.Withheld = false, true
	if res.End == EndDone {
		res.End = EndError
	}
}
