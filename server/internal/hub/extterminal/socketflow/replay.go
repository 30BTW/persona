package socketflow

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Replay owns the numbered broadcast stream and the process-local conversation
// deletion tombstones. It has no lock of its own: the hub keeps its existing
// Hub.mu critical section around every call, and broadcast ordering is still
// held through the audience broadcast lock by the hub.
type Replay struct {
	current *Stream
	deleted map[[2]string]bool
}

// Stream is one numbered broadcast log. It is mutated only while the hub holds
// Hub.mu; callers receive detached copies through Resume and Handover.
type Stream struct {
	stream string
	seq    int64
	events []loggedEvent
	bytes  int
}

type loggedEvent struct {
	Seq            int64     `json:"seq"`
	At             time.Time `json:"at"`
	Elicitation    bool      `json:"elicitation,omitempty"`
	ApprovalMirror bool      `json:"approval_mirror,omitempty"`
	// Body is as sent, event_seq included. Once stored it is never mutated in place; frames are only replaced as whole items.
	Body []byte `json:"body"`
}

type savedEventLog struct {
	Stream  string        `json:"stream"`
	Seq     int64         `json:"seq"`
	Events  []loggedEvent `json:"events"`
	SavedAt time.Time     `json:"saved_at"`
}

// Handover is the frozen stream state taken while Hub.mu is held and saved
// outside the lock.
type Handover struct {
	saved savedEventLog
}

// ReplayStore is the settings store the hub hands over to.
type ReplayStore interface {
	TakeSetting(ctx context.Context, key string, dst any) (bool, error)
	PutSetting(ctx context.Context, key string, value any) error
}

// ReplaySource supplies the stream id, the saved-update projection and logging
// without the socketflow package importing the hub.
type ReplaySource interface {
	NewStreamID() string
	ProjectSavedUpdate(raw []byte) ([]byte, bool, error)
	Logf(format string, args ...any)
}

const (
	eventLogMax    = 2000             // events kept
	eventLogBytes  = 8 << 20          // and at most this much of them
	eventLogAge    = 15 * time.Minute // and none older
	eventReplayMax = 400              // more than this to catch up on (a client queue holds 512): start over
	eventLogKey    = "hub.event_log"
	eventLogStale  = 10 * time.Minute // a handover older than this is not continued
)

var eventSeqKey = []byte(`"event_seq"`)

// NewStream starts a stream with the given id and zero sequence/counts.
func NewStream(id string) Stream { return Stream{stream: id} }

// Rotate replaces the active stream and keeps the deletion tombstones.
func (r *Replay) Rotate(next Stream) {
	r.current = &next
}

// Append numbers, stores and returns the event body. A body whose conversation
// is deleted is rejected before a stream is created or a sequence is used.
func (r *Replay) Append(kind string, raw []byte, elicitation, approvalMirror bool, now time.Time, newID func(int) string) (body []byte, accepted bool) {
	if r.deletedEvent(kind, raw) {
		return nil, false
	}
	if r.current == nil {
		r.Rotate(NewStream(newID(8)))
	}
	if kind == "interaction" {
		r.current.leaveToOrca(raw)
	}
	return r.current.addApprovalMirror(raw, elicitation, approvalMirror, now), true
}

// leaveToOrca takes the words of a card out of the events kept, when raw tells it as one of a bot in a blocked folder (#51007): an app
// that was away gets those events too. The card is in each event as raw has it. In what the Fleet activity showed, the rows of the card
// and of its chat keep their place and say nothing. Sequence numbers stay.
func (l *Stream) leaveToOrca(raw []byte) {
	type card struct {
		ID        string        `json:"id"`
		Manager   string        `json:"manager"`
		MachineID string        `json:"machine_id"`
		SessionID string        `json:"session_id"`
		Bot       *proto.BotRef `json:"bot"`
	}
	var told struct {
		Interaction card `json:"interaction"`
	}
	if json.Unmarshal(raw, &told) != nil || told.Interaction.Bot == nil || !told.Interaction.Bot.Blocked {
		return
	}
	now := told.Interaction
	for i := range l.events {
		e := &l.events[i]
		var was struct {
			Type        string                     `json:"type"`
			Interaction card                       `json:"interaction"`
			Fleet       map[string]json.RawMessage `json:"fleet"`
		}
		if !bytes.Contains(e.Body, []byte(now.ID)) && !bytes.Contains(e.Body, []byte(now.SessionID)) || json.Unmarshal(e.Body, &was) != nil {
			continue
		}
		body := raw
		switch {
		case was.Type == "interaction" && was.Interaction.ID == now.ID && was.Interaction.Manager == now.Manager:
		case was.Type == "fleet":
			if body = withoutFleetWords(e.Body, was.Fleet, now.ID, now.MachineID+"/"+now.SessionID); body == nil {
				continue
			}
		default:
			continue
		}
		body = stampEvent(body, e.Seq)
		l.bytes += len(body) - len(e.Body)
		e.Body = body
	}
}

// withoutFleetWords is body, a fleet event with state, without what the rows of card id and of the chat at place say; nil when it has none.
func withoutFleetWords(body []byte, state map[string]json.RawMessage, id, place string) []byte {
	var items []map[string]any
	if json.Unmarshal(state["items"], &items) != nil {
		return nil
	}
	found := false
	for _, item := range items {
		if item["interaction"] == id || item["id"] == place {
			found, item["title"], item["detail"] = true, "", ""
		}
	}
	var event map[string]json.RawMessage
	if !found || json.Unmarshal(body, &event) != nil {
		return nil
	}
	state["items"], _ = json.Marshal(items)
	event["fleet"], _ = json.Marshal(state)
	body, _ = json.Marshal(event)
	return body
}

// DeleteConversation records the tombstone and rewrites matching historical
// frames in place (body replacement only, same sequence and byte delta).
func (r *Replay) DeleteConversation(owner, machine, id string) {
	if r.deleted == nil {
		r.deleted = map[[2]string]bool{}
	}
	r.deleted[[2]string{owner, id}] = true
	if r.current == nil {
		return
	}
	for i := range r.current.events {
		e := &r.current.events[i]
		var v struct {
			Type         string `json:"type"`
			Conversation string `json:"conversation"`
			Manager      string `json:"manager"`
		}
		_ = json.Unmarshal(e.Body, &v)
		if v.Manager == "" {
			v.Manager = assistantwire.AssistantID
		}
		if v.Conversation != id || v.Manager != owner || !r.deletedEvent(v.Type, e.Body) {
			continue
		}
		replacement, _ := json.Marshal(proto.NewConversationDeletedEvent(wireids.MachineID(machine), wireids.SessionID(id)))
		replacement = stampEvent(replacement, e.Seq)
		r.current.bytes += len(replacement) - len(e.Body)
		e.Body = replacement
	}
}

// Resume reports the current stream and the missing suffix. It creates a new
// stream when none exists; a stale, unknown or over-long request gets
// resumed=false and no frames.
func (r *Replay) Resume(stream string, after int64, resuming bool, newID func(int) string) (current string, seq int64, resumed bool, missed []loggedEvent) {
	if r.current == nil {
		r.Rotate(NewStream(newID(8)))
	}
	l := r.current
	current, seq = l.stream, l.seq
	if !resuming {
		return current, seq, false, nil
	}
	events, ok := l.since(stream, after)
	if !ok {
		return current, seq, false, nil
	}
	missed = slices.Clone(events)
	return current, seq, true, missed
}

// Handover freezes a copy of the active stream for Save outside Hub.mu.
func (r *Replay) Handover(now time.Time) Handover {
	if r.current == nil {
		return Handover{}
	}
	l := r.current
	return Handover{saved: savedEventLog{
		Stream:  l.stream,
		Seq:     l.seq,
		Events:  slices.Clone(l.events),
		SavedAt: now,
	}}
}

// Save persists the handover under the fixed settings key. A handover with no
// stream id means the hub never reached loadEventLog (for example shutdown
// raced startup); do not overwrite the previous process's continuation record.
// A created stream with zero frames still has its id and is saved.
func (x Handover) Save(ctx context.Context, s ReplayStore) error {
	if x.saved.Stream == "" {
		return nil
	}
	return s.PutSetting(ctx, eventLogKey, x.saved)
}

// TakeStream loads a fresh stream from the settings store, continuing a valid
// recent handover or starting a new random stream on any problem.
func TakeStream(ctx context.Context, s ReplayStore, source ReplaySource) Stream {
	next := NewStream(source.NewStreamID())
	if s == nil {
		return next
	}
	var saved savedEventLog
	ok, err := s.TakeSetting(ctx, eventLogKey, &saved)
	switch {
	case err != nil:
		source.Logf("event log: take over: %v (a new stream: apps refresh)", err)
	case ok && saved.Stream != "" && time.Since(saved.SavedAt) < eventLogStale:
		l := NewStream(saved.Stream)
		l.seq = saved.Seq
		l.events = saved.Events
		for i := range l.events {
			e := &l.events[i]
			if !bytes.Contains(e.Body, []byte(`"hub_update"`)) {
				l.bytes += len(e.Body)
				continue
			}
			projected, matched, perr := source.ProjectSavedUpdate(e.Body)
			if perr != nil {
				// Preserve the resume invariant: a stream cannot have a hole.
				source.Logf("event log: project saved update: %v (a new stream)", perr)
				return NewStream(source.NewStreamID())
			}
			if matched {
				e.Body = stampEvent(projected, e.Seq)
			}
			l.bytes += len(e.Body)
		}
		l.trim(time.Now())
		source.Logf("event log: continuing stream %s at %d (%d events kept)", l.stream, l.seq, len(l.events))
		return l
	}
	return next
}

func (r *Replay) deletedEvent(kind string, raw []byte) bool {
	switch kind {
	case "assistant_feed", "assistant_view", "assistant_view_action", "assistant_view_block",
		string(assistantwire.ConversationTopicsChanged),
		string(assistantwire.TimelineHighlightsChanged),
		string(assistantwire.ConversationTrayChanged):
	default:
		return false
	}
	var event struct {
		Conversation string `json:"conversation"`
		Manager      string `json:"manager"`
	}
	if json.Unmarshal(raw, &event) != nil {
		return false
	}
	if event.Manager == "" {
		event.Manager = assistantwire.AssistantID
	}
	return r.deleted[[2]string{event.Manager, event.Conversation}]
}

func (l *Stream) addApprovalMirror(b []byte, elicitation, approvalMirror bool, now time.Time) []byte {
	l.seq++
	body := stampEvent(b, l.seq)
	l.events = append(l.events, loggedEvent{
		Seq:            l.seq,
		At:             now,
		Elicitation:    elicitation,
		ApprovalMirror: approvalMirror,
		Body:           body,
	})
	l.bytes += len(body)
	l.trim(now)
	return body
}

func (l *Stream) trim(now time.Time) {
	drop := 0
	for drop < len(l.events) && (len(l.events)-drop > eventLogMax || l.bytes > eventLogBytes || now.Sub(l.events[drop].At) > eventLogAge) {
		l.bytes -= len(l.events[drop].Body)
		drop++
	}
	if drop > 0 {
		// Copying what is kept into a new array on every add cost a full log's worth (2000 events) per broadcast, under
		// Hub.mu. Slicing the front off lets append move the kept events only when the array is full, every few
		// hundred adds; clearing the dropped slots lets their bodies go now, not at that move.
		clear(l.events[:drop])
		l.events = l.events[drop:]
	}
}

// since is what a client that last saw (stream, after) missed; ok is false when
// that cannot be told (another stream, fallen out of the log, too much).
func (l *Stream) since(stream string, after int64) (missed []loggedEvent, ok bool) {
	if stream == "" || stream != l.stream || after < 0 || after > l.seq {
		return nil, false
	}
	if after == l.seq {
		return nil, true
	}
	if len(l.events) == 0 || l.events[0].Seq > after+1 || l.seq-after > eventReplayMax {
		return nil, false
	}
	i := len(l.events) - int(l.seq-after)
	return l.events[i:], true
}

// stampEvent puts "event_seq" first in the JSON object b.
func stampEvent(b []byte, seq int64) []byte {
	if len(b) < 2 || b[0] != '{' {
		return b
	}
	b = withoutEventSeq(b)
	head := `{"event_seq":` + strconv.FormatInt(seq, 10)
	out := make([]byte, 0, len(b)+len(head)+1)
	out = append(out, head...)
	if rest := b[1:]; len(rest) > 0 && rest[0] != '}' {
		out = append(out, ',')
	}
	return append(out, b[1:]...)
}

// withoutEventSeq is the JSON object b without a top-level "event_seq". Every body comes from Go's encoder, which
// writes that key as it is: one without the name anywhere has none and is not decoded (most bodies, under Hub.mu);
// one with it only deeper down or as text comes back byte for byte. Only one that has it at the top level is written
// again, from a map as relayBroadcastFrom writes a manager's message, so its other keys keep their order. A case
// variant ("Event_seq") stays: the apps read exact keys, it is the sender's own field to them.
func withoutEventSeq(b []byte) []byte {
	if !hasEventSeq(b) {
		return b
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(b, &m) != nil {
		return b
	}
	if _, ok := m["event_seq"]; !ok {
		return b
	}
	delete(m, "event_seq")
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if enc.Encode(m) != nil {
		return b
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
}

// hasEventSeq: b has `"event_seq"`, quotes included, anywhere. bytes.Contains would look for its first byte, a quote,
// which every key and string has, and fall back to comparing at every byte: that added some 70% to
// BenchmarkEventLogAdd. A 'q' is rare in a body, so this finds each one with IndexByte and compares the key around it.
func hasEventSeq(b []byte) bool {
	const q = len(`"event_se`)
	for i := q; i < len(b); i++ {
		j := bytes.IndexByte(b[i:], 'q')
		if j < 0 {
			return false
		}
		i += j
		if i+2 <= len(b) && bytes.Equal(b[i-q:i+2], eventSeqKey) {
			return true
		}
	}
	return false
}
