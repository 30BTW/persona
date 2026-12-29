package topics

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/settingshape"
)

// TopicSettings are the conversation topics switches: a segment of the flat assistant profile.
type TopicSettings struct{ v stored }

// stored is the persisted shape; a member that was never set is left out. It stays unnamed (an alias), so a decode error
// names only the member.
type stored = struct {
	ConversationTopicsContext *bool `json:"conversation_topics_context,omitempty"`
	ConversationTopicsAuto    *bool `json:"conversation_topics_auto,omitempty"`
}

// The settings by their member name, which persona_settings prefixes with "assistant.".
const (
	ContextKey = "conversation_topics_context"
	AutoKey    = "conversation_topics_auto"
)

var _ settingshape.Segment = (*TopicSettings)(nil)

func (s TopicSettings) MarshalJSON() ([]byte, error)     { return json.Marshal(s.v) }
func (s *TopicSettings) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &s.v) }
func (*TopicSettings) SegmentKeys() []string             { return settingshape.Keys[stored]() }

// Context adds the conversation's open topics to <persona-context> and to compaction recovery (#24589). The topic board
// itself does not depend on it. Off unless saved on.
func (s TopicSettings) Context() bool {
	return s.v.ConversationTopicsContext != nil && *s.v.ConversationTopicsContext
}

// Auto organizes topics after settled turns. Off unless saved on.
func (s TopicSettings) Auto() bool {
	return s.v.ConversationTopicsAuto != nil && *s.v.ConversationTopicsAuto
}

// Turn saves the switch key names.
func (s *TopicSettings) Turn(key string, on bool) { *s.toggle(key) = &on }

// Apply takes every member patch sets.
func (s *TopicSettings) Apply(patch TopicSettings) {
	for _, key := range []string{ContextKey, AutoKey} {
		settingshape.Take(s.toggle(key), *patch.toggle(key))
	}
}

// Saved reports whether key was ever set, or sent when s is a request's.
func (s TopicSettings) Saved(key string) bool { return *s.toggle(key) != nil }

// Image is the saved value of key as an undo compares it: null tells "never set" from a saved default.
func (s TopicSettings) Image(key string) json.RawMessage { return settingshape.Image(*s.toggle(key)) }

func (s *TopicSettings) toggle(key string) **bool {
	switch key {
	case ContextKey:
		return &s.v.ConversationTopicsContext
	case AutoKey:
		return &s.v.ConversationTopicsAuto
	}
	panic("no topics setting " + key)
}
