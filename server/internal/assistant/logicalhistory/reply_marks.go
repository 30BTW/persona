package logicalhistory

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Live pushes carry raw items, and an app that folds automated rounds by itself (iOS 1.0.1) hides such a round as
// soon as its turn ends, the reply for the owner included (#38608). A page read marks those replies
// (transcript.MarkFormalReplies); this file does the same for pushes: it follows the last round of each conversation
// and, once the round has settled, sends its reply with supervision_user set. Apps merge an item by id, so a reply
// that went out before the round settled is replaced in place. Only the copy bound for the apps is marked: the
// manager's own event handling, history, attention and notifications read the raw items.

const (
	replyMarkRounds = 256  // conversations followed at once; settled ones are dropped beyond it
	replyMarkItems  = 4096 // items of one round; a longer round is left to the page read's marks
	replyMarkResult = 4096 // bytes of a tool's result; the receipts the rules read are far shorter
)

// replyMarkBook is the last round of each followed conversation, by machine and session.
type replyMarkBook struct {
	mu     sync.Mutex
	seq    uint64
	rounds map[[2]string]*replyMarkRound
}

type replyMarkRound struct {
	history string
	floor   json.RawMessage // the pushes' clear_floor_seq, nil without one
	items   []proto.Item
	idle    bool   // the session's row says no turn runs
	through int    // where the last push ended (its to_seq): an app's cursor is there
	touched uint64 // monotonic access order for bounded eviction
	sent    map[string]bool
}

// take adds a push's items to the conversation's last round and returns the replies to send marked with it, in order:
// those of settled rounds not marked before, and those the push itself carries again. The model requests
// also apply to streaming replies when background folding is off. to is the push's to_seq.
func (b *replyMarkBook) take(key [2]string, history string, floor json.RawMessage, to int, items []proto.Item) ([]proto.Item, []string, map[string]string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	r := b.rounds[key]
	if r == nil || r.history != history {
		if b.rounds == nil {
			b.rounds = map[[2]string]*replyMarkRound{}
		}
		if r == nil && len(b.rounds) >= replyMarkRounds {
			maps.DeleteFunc(b.rounds, func(_ [2]string, old *replyMarkRound) bool { return old.idle })
			if len(b.rounds) >= replyMarkRounds {
				var evictKey [2]string
				var evictTouch uint64
				first := true
				for k, old := range b.rounds {
					if first || old.touched < evictTouch || (old.touched == evictTouch && (k[0] < evictKey[0] || k[0] == evictKey[0] && k[1] < evictKey[1])) {
						evictKey, evictTouch, first = k, old.touched, false
					}
				}
				if !first {
					delete(b.rounds, evictKey)
				}
			}
		}
		r = &replyMarkRound{history: history, idle: r != nil && r.idle}
		b.rounds[key] = r
	}
	b.seq++
	r.touched = b.seq
	r.floor, r.through = bytes.Clone(floor), max(r.through, to)
	pushed := make(map[string]bool, len(items))
	at := make(map[string]int, len(r.items))
	fresh := map[string]bool{}
	for i, it := range r.items {
		if it.ID != "" {
			at[it.ID] = i
		}
	}
	for _, it := range items {
		r.through = max(r.through, it.Seq)
		if it.ID == "" {
			r.items = append(r.items, replyMarkItem(it))
			continue
		}
		pushed[it.ID] = true
		if i, ok := at[it.ID]; ok {
			r.items[i] = replyMarkItem(it)
			continue
		}
		at[it.ID], fresh[it.ID] = len(r.items), true
		r.items = append(r.items, replyMarkItem(it))
	}
	slices.SortStableFunc(r.items, func(a, b proto.Item) int { return cmp.Compare(a.Seq, b.Seq) })
	start := transcript.LastRoundStart(r.items)
	if start < len(r.items) && r.items[start].ID != "" && fresh[r.items[start].ID] {
		r.idle = false // the row still tells of the turn before this round's
	}
	models := transcript.ReplyTurnModels(r.items)
	out, newlySent := r.settled(pushed, models)
	r.items = slices.Clone(r.items[start:])
	if len(r.items) > replyMarkItems {
		r.items = nil
	}
	maps.DeleteFunc(r.sent, func(id string, _ bool) bool {
		return !slices.ContainsFunc(r.items, func(it proto.Item) bool { return it.ID == id })
	})
	return out, newlySent, models
}

// advance notes a push that brought nothing to show but still moved the apps' cursor.
func (b *replyMarkBook) advance(key [2]string, history string, to int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if r := b.rounds[key]; r != nil && r.history == history {
		b.seq++
		r.touched = b.seq
		r.through = max(r.through, to)
	}
}

// unmark reverts reply ids marked by a call whose push was suppressed before delivery.
func (b *replyMarkBook) unmark(key [2]string, history string, ids []string) {
	if len(ids) == 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if r := b.rounds[key]; r != nil && r.history == history {
		for _, id := range ids {
			delete(r.sent, id)
		}
	}
}

// rest records whether the session runs a turn and returns the push for the replies its end settled, nil without any.
// The zero-width span sits where the pushes ended, so it moves no app's cursor: one behind it would make iOS 1.0.1
// read the whole page again.
func (b *replyMarkBook) rest(key [2]string, idle bool) (map[string]any, string, []string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	r := b.rounds[key]
	if r == nil {
		return nil, "", nil
	}
	b.seq++
	r.touched = b.seq
	r.idle = idle
	if !idle {
		return nil, "", nil
	}
	replies, newlySent := r.settled(nil, transcript.ReplyTurnModels(r.items))
	if len(replies) == 0 {
		return nil, "", nil
	}
	push := map[string]any{"session_id": key[1], "items": replies, "history": r.history, "from_seq": r.through, "to_seq": r.through}
	if r.floor != nil {
		push["clear_floor_seq"] = r.floor
	}
	return push, r.history, newlySent
}

func (r *replyMarkRound) settled(pushed map[string]bool, models map[string]string) ([]proto.Item, []string) {
	var out []proto.Item
	var newlySent []string
	for _, i := range transcript.FormalReplies(r.items, r.idle) {
		it := r.items[i]
		if it.ID == "" {
			continue
		}
		if r.sent[it.ID] && !pushed[it.ID] {
			continue
		}
		if r.sent == nil {
			r.sent = map[string]bool{}
		}
		if !r.sent[it.ID] {
			r.sent[it.ID] = true
			newlySent = append(newlySent, it.ID)
		}
		if model := models[it.ID]; model != "" {
			it.TurnModel = model
		}
		it.SupervisionUser = true
		out = append(out, it)
	}
	return out, newlySent
}

// replyMarkItem keeps what the round rules read: replies whole, short receipts, and only Persona's own calls with
// their arguments.
func replyMarkItem(it proto.Item) proto.Item {
	it.Image = nil
	if it.Kind == proto.KindThinking || it.Kind == proto.KindToolResult && len(it.Text) > replyMarkResult {
		it.Text = ""
	}
	if it.Kind == proto.KindToolUse && !compat.IsFoldMetaTool(it.ToolName) && transcript.PersonaToolName(it.ToolName) == "" {
		it.ToolInput = nil
	}
	return it
}

// marksReplies says whether the conversation's pushes are marked: one the apps fold rounds in (the main conversation
// or a leader), while the owner has folding on.
func (s *Component) marksReplies(id string) bool {
	if s.replyMarksOn == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return s.host.Supervises(ctx, id) && s.replyMarksOn(ctx)
}

// markLiveReplies returns the push for the apps: params with the marked replies in its items, or params unchanged.
func (s *Component) markLiveReplies(machine, session, history string, fields map[string]json.RawMessage, items []proto.Item, params json.RawMessage) json.RawMessage {
	if s.replyMarksOn == nil {
		return params
	}
	key := [2]string{machine, session}
	var to int
	_ = json.Unmarshal(fields["to_seq"], &to)
	if len(items) == 0 {
		s.replyMarks.advance(key, history, to)
		return params
	}
	marked, newlySent, models := s.replyMarks.take(key, history, fields["clear_floor_seq"], to, items)
	if len(marked) > 0 && !s.marksReplies(session) {
		s.replyMarks.unmark(key, history, newlySent)
		marked = nil
	}
	if len(marked) == 0 && len(models) == 0 {
		return params
	}
	out := slices.Clone(items)
	for i := range out {
		if out[i].ID != "" {
			if model := models[out[i].ID]; model != "" {
				out[i].TurnModel = model
			}
		}
	}
	for _, reply := range marked {
		if reply.ID != "" {
			if i := slices.IndexFunc(out, func(it proto.Item) bool { return it.ID == reply.ID }); i >= 0 {
				out[i].SupervisionUser = true
				continue
			}
		}
		out = append(out, reply)
	}
	slices.SortStableFunc(out, func(a, b proto.Item) int { return cmp.Compare(a.Seq, b.Seq) })
	raw, err := json.Marshal(out)
	if err != nil {
		return params
	}
	fields = maps.Clone(fields)
	fields["items"] = raw
	if raw, err = json.Marshal(fields); err != nil {
		return params
	}
	return raw
}

// settleReplyMarks sends the replies of rounds whose turn just ended, for runtimes that write no closing record.
func (s *Component) settleReplyMarks(machine string, list []proto.Session) {
	if s.replyMarksOn == nil {
		return
	}
	for _, row := range list {
		key := [2]string{machine, row.SessionID}
		push, history, newlySent := s.replyMarks.rest(key, row.Status != proto.StatusWorking && !row.Starting)
		if push == nil {
			continue
		}
		if !s.marksReplies(row.SessionID) {
			s.replyMarks.unmark(key, history, newlySent)
			continue
		}
		if raw, err := json.Marshal(push); err == nil {
			s.host.Hub().Tell(devicewire.EventNode, devicewire.NodeEvent{MachineID: machine, Event: "session.items", Params: raw})
		}
	}
}
