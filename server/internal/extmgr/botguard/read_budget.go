package botguard

import (
	"encoding/json"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/lazyre"
)

const (
	// ReadReplyWindow bounds keyed /read reply-budget slot reuse to Lark's 1-hour message uuid dedup window.
	ReadReplyWindow = time.Hour
	// ReadRepliesMax is how many reply slots a /read source may use.
	ReadRepliesMax = 8
)

// feishuKeyRE is what a caller's key (feishu.post / feishu.text uuid) may be made of: letters, digits, ":", "_" and "-".
var feishuKeyRE = lazyre.New(`^[A-Za-z0-9:_-]+$`)

// CallerKey returns key truncated to max bytes when it consists solely of valid Lark key characters, or "" otherwise.
func CallerKey(key string, max int) string {
	if !feishuKeyRE.MatchString(key) {
		return ""
	}
	return CutUTF8(key, max)
}

// ExactReadReplyKey returns uuid when it is non-empty, valid under feishuKeyRE, and fits within MaxUUID-4 without truncation.
func ExactReadReplyKey(uuid string) string {
	if uuid == "" {
		return ""
	}
	if k := CallerKey(uuid, MaxUUID-4); k == uuid {
		return k
	}
	return ""
}

// ReadReplySlot records one keyed reply-budget reservation under a /read source.
type ReadReplySlot struct {
	key      string
	inThread bool
	at       time.Time
}

type readReplySlotWire struct {
	Key      string    `json:"key"`
	InThread bool      `json:"in_thread,omitempty"`
	At       time.Time `json:"at"`
}

func (s ReadReplySlot) MarshalJSON() ([]byte, error) {
	return json.Marshal(readReplySlotWire{Key: s.key, InThread: s.inThread, At: s.at})
}

func (s *ReadReplySlot) UnmarshalJSON(data []byte) error {
	var w readReplySlotWire
	if err := json.Unmarshal(data, &w); err != nil {
		return err
	}
	*s = ReadReplySlot{key: w.Key, inThread: w.InThread, at: w.At}
	return nil
}

// CloneReadReplies returns an independent copy of slots.
func CloneReadReplies(slots []ReadReplySlot) []ReadReplySlot {
	return slices.Clone(slots)
}

func readReplyActive(at, now time.Time) bool {
	if at.IsZero() {
		return false
	}
	age := now.Sub(at)
	return age >= 0 && age < ReadReplyWindow
}

// ReserveReadReply checks whether (key, inThread) already holds an unexpired reservation in slots;
// if so, it returns (slots, replies, true, true) without consuming a new slot even when replies >= limit.
// Otherwise, if replies < limit, it returns a cloned slice with expired entries pruned and the new
// reservation appended (capped at limit entries), replies+1, reused=false, ok=true.
// If key is empty or replies >= limit, it returns (slots, replies, false, false).
func ReserveReadReply(slots []ReadReplySlot, replies, limit int, key string, inThread bool, now time.Time) (next []ReadReplySlot, nextReplies int, reused, ok bool) {
	if key == "" {
		return slots, replies, false, false
	}
	now = now.UTC()
	for _, s := range slots {
		if s.key == key && s.inThread == inThread && readReplyActive(s.at, now) {
			return slots, replies, true, true
		}
	}
	if replies >= limit {
		return slots, replies, false, false
	}
	next = make([]ReadReplySlot, 0, min(len(slots)+1, limit))
	for _, s := range slots {
		if readReplyActive(s.at, now) {
			next = append(next, s)
		}
	}
	next = append(next, ReadReplySlot{key: key, inThread: inThread, at: now})
	if limit > 0 && len(next) > limit {
		next = next[len(next)-limit:]
	}
	return next, replies + 1, false, true
}

// MatchReadCommand reports whether ev is a non-forwarded text/post message that @-mentions the bot
// (resolved lazily via botOpenID only after cheap text pre-filtering) and starts with /read.
func MatchReadCommand(ev botcard.MessageEvent, botOpenID func() string) bool {
	msg := ev.Message
	if msg.MessageType != "text" && msg.MessageType != "post" || msg.MessageID == "" || msg.ChatID == "" {
		return false
	}
	content := botcard.ParseContent(msg.MessageType, msg.Content, msg.Mentions)
	if content.Forward {
		return false
	}
	if _, ok := botcard.ReadCommand(content.StripLeadingMentions(msg.Mentions, nil)); !ok {
		return false
	}
	botID := botOpenID()
	if botID == "" {
		return false
	}
	isBot := func(m botcard.Mention) bool { return m.ID.OpenID == botID }
	if !slices.ContainsFunc(msg.Mentions, isBot) {
		return false
	}
	_, ok := botcard.ReadCommand(content.StripLeadingMentions(msg.Mentions, isBot))
	return ok
}
