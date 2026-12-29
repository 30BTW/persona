package idlecompact

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/settingshape"
)

// Settings says when an idle conversation is compacted and its process released: a segment of the flat assistant profile.
type Settings struct{ v stored }

// stored is the persisted shape; a member that was never set is left out. It stays unnamed (an alias), so a decode error
// names only the member.
type stored = struct {
	IdleAutoCompact              *bool `json:"idle_auto_compact,omitempty"`
	IdleAutoCompactMinutes       *int  `json:"idle_auto_compact_minutes,omitempty"`
	IdleAutoCompactTokens        *int  `json:"idle_auto_compact_tokens,omitempty"`
	IdleAutoCompactMainLeadsOnly *bool `json:"idle_auto_compact_main_leads_only,omitempty"`
	AgyIdleAutoCompact           *bool `json:"agy_idle_auto_compact,omitempty"`
	AgyIdleAutoCompactMinutes    *int  `json:"agy_idle_auto_compact_minutes,omitempty"`
	AgyIdleAutoCompactTokens     *int  `json:"agy_idle_auto_compact_tokens,omitempty"`
	IdleReleaseMinutes           *int  `json:"idle_release_minutes,omitempty"` // #12008
}

// The settings by their member name, which persona_settings prefixes with "assistant.".
const (
	OnKey            = "idle_auto_compact"
	MinutesKey       = "idle_auto_compact_minutes"
	TokensKey        = "idle_auto_compact_tokens"
	MainLeadsOnlyKey = "idle_auto_compact_main_leads_only"
	AgyOnKey         = "agy_idle_auto_compact"
	AgyMinutesKey    = "agy_idle_auto_compact_minutes"
	AgyTokensKey     = "agy_idle_auto_compact_tokens"
	ReleaseKey       = "idle_release_minutes"
)

var _ settingshape.Segment = (*Settings)(nil)

func (s Settings) MarshalJSON() ([]byte, error)     { return json.Marshal(s.v) }
func (s *Settings) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &s.v) }
func (*Settings) SegmentKeys() []string             { return settingshape.Keys[stored]() }

// On is the effective switch key names.
func (s Settings) On(key string) bool {
	switch key {
	case AgyOnKey:
		return agyEnabled(s.v.AgyIdleAutoCompact)
	case MainLeadsOnlyKey:
		return mainLeadsOnly(s.v.IdleAutoCompactMainLeadsOnly)
	case OnKey:
		return autoEnabled(s.v.IdleAutoCompact)
	}
	panic("no idle compaction setting " + key)
}

// Int is the effective number key names.
func (s Settings) Int(key string) int {
	switch key {
	case TokensKey:
		return tokens(s.v.IdleAutoCompactTokens)
	case AgyMinutesKey:
		return agyMinutes(s.v.AgyIdleAutoCompactMinutes)
	case AgyTokensKey:
		return agyTokens(s.v.AgyIdleAutoCompactTokens)
	case ReleaseKey:
		return releaseMinutes(s.v.IdleReleaseMinutes)
	case MinutesKey:
		return minutes(s.v.IdleAutoCompactMinutes)
	}
	panic("no idle compaction setting " + key)
}

// Accepts reports whether n may be saved under key.
func Accepts(key string, n int) bool {
	switch key {
	case TokensKey:
		return n >= MinTokens && n <= MaxTokens
	case AgyMinutesKey:
		return assistantwire.AgyIdleMinutesValid(n)
	case AgyTokensKey:
		return assistantwire.AgyIdleTokensValid(n)
	case ReleaseKey:
		return assistantwire.ReleaseMinutesValid(n)
	case MinutesKey:
		return n >= MinMinutes && n <= MaxMinutes
	}
	panic("no idle compaction setting " + key)
}

// Invalid returns the first of keys whose number in this patch may not be saved, or "".
func (s Settings) Invalid(keys ...string) string {
	for _, key := range keys {
		if n := *s.number(key); n != nil && !Accepts(key, *n) {
			return key
		}
	}
	return ""
}

// Turn saves the switch key names.
func (s *Settings) Turn(key string, on bool) { *s.toggle(key) = &on }

// SetInt saves n, a number Accepts allowed, under key.
func (s *Settings) SetInt(key string, n int) { *s.number(key) = &n }

// Apply takes every member patch sets.
func (s *Settings) Apply(patch Settings) {
	for _, key := range []string{OnKey, MainLeadsOnlyKey, AgyOnKey} {
		settingshape.Take(s.toggle(key), *patch.toggle(key))
	}
	for _, key := range []string{MinutesKey, TokensKey, AgyMinutesKey, AgyTokensKey, ReleaseKey} {
		settingshape.Take(s.number(key), *patch.number(key))
	}
}

// Saved reports whether key was ever set.
func (s Settings) Saved(key string) bool { return string(s.Image(key)) != "null" }

// Image is the saved value of key as an undo compares it: null tells "never set" from a saved default.
func (s Settings) Image(key string) json.RawMessage {
	switch key {
	case OnKey, MainLeadsOnlyKey, AgyOnKey:
		return settingshape.Image(*s.toggle(key))
	}
	return settingshape.Image(*s.number(key))
}

func (s *Settings) toggle(key string) **bool {
	switch key {
	case AgyOnKey:
		return &s.v.AgyIdleAutoCompact
	case MainLeadsOnlyKey:
		return &s.v.IdleAutoCompactMainLeadsOnly
	case OnKey:
		return &s.v.IdleAutoCompact
	}
	panic("no idle compaction setting " + key)
}

func (s *Settings) number(key string) **int {
	switch key {
	case TokensKey:
		return &s.v.IdleAutoCompactTokens
	case AgyMinutesKey:
		return &s.v.AgyIdleAutoCompactMinutes
	case AgyTokensKey:
		return &s.v.AgyIdleAutoCompactTokens
	case ReleaseKey:
		return &s.v.IdleReleaseMinutes
	case MinutesKey:
		return &s.v.IdleAutoCompactMinutes
	}
	panic("no idle compaction setting " + key)
}

// MainPolicy is what the main conversation's sends carry (idle_compaction). The release fields go only once saved, so a
// hub where neither was set keeps the node's own release rule: 20 minutes, and compaction first at 75% of the window. A
// saved idle_auto_compact_tokens is also the release-time threshold, whatever idle_auto_compact says: that switch turns
// off only the compaction before unattended messages, and compaction before a release ran before it.
func (s Settings) MainPolicy() assistantwire.IdleCompaction {
	c := assistantwire.IdleCompaction{Enabled: s.On(OnKey), IdleMinutes: s.Int(MinutesKey), ContextTokens: s.Int(TokensKey)}
	if v := s.v.IdleReleaseMinutes; v != nil && assistantwire.ReleaseMinutesValid(*v) {
		c.ReleaseMinutes = *v
	}
	if tokens, ok := releaseTokens(s.v.IdleAutoCompactTokens); ok {
		c.ReleaseTokens = tokens
	}
	return c
}

// AgyPolicy is what node.configure carries (agy_idle_compaction). The agy_idle_auto_compact_* settings hold the task
// Agents to their thresholds; Antigravity assistant conversations (the main chat and the leaders' among them) follow the
// assistant's own idle_auto_compact_* settings, as Claude Code main chats do (#17260), and the agy switch still turns all
// of it off. The main and lead chats also have a shorter trigger at window, main_compact_window.
func (s Settings) AgyPolicy(window int) assistantwire.AgyIdleCompaction {
	return assistantwire.AgyIdleCompaction{
		Enabled: s.On(AgyOnKey), IdleMinutes: s.Int(AgyMinutesKey), ContextTokens: s.Int(AgyTokensKey),
		AssistantOff: !s.On(OnKey), AssistantIdleMinutes: s.Int(MinutesKey), AssistantContextTokens: s.Int(TokensKey),
		MainCompactWindow: window, AssistantMainLeadsOnly: s.On(MainLeadsOnlyKey),
	}
}
