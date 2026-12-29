// Package processpolicy keeps the settings for how a conversation's process runs and takes messages.
//
//persona:layer library
package processpolicy

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/settingshape"
)

// Settings is a segment of the flat assistant profile.
type Settings struct{ v stored }

// stored is the persisted shape; a member that was never set is left out. It stays unnamed (an alias), so a decode error
// names only the member.
type stored = struct {
	// InterjectBackground is opt-in: a message the user sends while Claude is still answering moves what runs in the
	// foreground to the background.
	InterjectBackground *bool `json:"interject_background,omitempty"`
	// ClaudeInteractive is opt-in: a Claude assistant conversation runs in interactive Claude Code instead of `claude -p`.
	ClaudeInteractive *bool `json:"claude_interactive,omitempty"`
	// TUISubmitConfirm is on unless set to false: the bridge confirms each paste's submission from two pieces of evidence.
	TUISubmitConfirm *bool `json:"tui_submit_confirm,omitempty"`
}

// The settings by their member name, which persona_settings prefixes with "assistant.".
const (
	InterjectKey     = "interject_background"
	InteractiveKey   = "claude_interactive"
	SubmitConfirmKey = "tui_submit_confirm"
)

var _ settingshape.Segment = (*Settings)(nil)

func (s Settings) MarshalJSON() ([]byte, error)     { return json.Marshal(s.v) }
func (s *Settings) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &s.v) }
func (*Settings) SegmentKeys() []string             { return settingshape.Keys[stored]() }

// On is the effective switch key names.
func (s Settings) On(key string) bool {
	if v := *s.toggle(key); v != nil {
		return *v
	}
	return key == SubmitConfirmKey
}

// Turn saves the switch key names.
func (s *Settings) Turn(key string, on bool) { *s.toggle(key) = &on }

// Image is the saved switch as an undo compares it: null tells "never set" from a saved default.
func (s Settings) Image(key string) json.RawMessage {
	return settingshape.Image(*s.toggle(key))
}

// Apply takes the switches PUT /api/v1/assistant may change; tui_submit_confirm changes through persona_settings alone.
func (s *Settings) Apply(patch Settings) {
	for _, key := range []string{InterjectKey, InteractiveKey} {
		settingshape.Take(s.toggle(key), *patch.toggle(key))
	}
}

func (s *Settings) toggle(key string) **bool {
	switch key {
	case InterjectKey:
		return &s.v.InterjectBackground
	case InteractiveKey:
		return &s.v.ClaudeInteractive
	case SubmitConfirmKey:
		return &s.v.TUISubmitConfirm
	}
	panic("no process setting " + key)
}

// putInteractive attaches the interactive-TUI process policies the
// manager attests on every send/warm: whether Claude runs in interactive mode
// and whether the bridge confirms each paste's submission. A caller-set value
// for claude_interactive wins (the manager never overwrites it); the confirm
// flag is always the manager's effective value.
func (s Settings) putInteractive(p map[string]any) {
	if _, set := p["claude_interactive"]; !set && s.On(InteractiveKey) {
		p["claude_interactive"] = true
	}
	p["tui_submit_confirm"] = s.On(SubmitConfirmKey)
}

// PutSession additionally attaches the follows-setting marker
// used for direction leads and the background supervisor's recovery.
func (s Settings) PutSession(supervisor bool, p map[string]any) {
	s.putInteractive(p)
	p["follows_setting"] = supervisor
}

// PutSend attaches what the manager attests on every send and warm into conversation id: the
// interactive policies and follows_setting (supervisor: the conversation is a direction's lead or the background
// supervisor; for a start with no id yet, the role the start was authorized for). follows_setting is in the node's
// process key, so a relay, a supervision digest, a resumed turn and a supervisor's first start carry it as the owner's
// message does (sendModel), or the next turn on another path restarts the conversation on the same model. Any other
// start keeps what it put.
func (s Settings) PutSend(id string, supervisor bool, p map[string]any) {
	if id != "" || supervisor {
		s.PutSession(supervisor, p)
		return
	}
	s.putInteractive(p)
}
