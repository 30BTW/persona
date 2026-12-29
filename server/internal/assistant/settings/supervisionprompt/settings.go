// Package supervisionprompt keeps the owner's own wording for two supervision prompts.
//
//persona:layer library
package supervisionprompt

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/settingshape"
)

// Settings are the two texts: a segment of the flat assistant profile. An empty text is the built-in instructions.
type Settings struct{ v stored }

// stored is the persisted shape. It stays unnamed (an alias), so a decode error names only the member.
type stored = struct {
	LeaderAcceptancePrompt string `json:"leader_acceptance_prompt,omitempty"`
	AutoReviewFocusPrompt  string `json:"auto_review_focus_prompt,omitempty"`
}

// The settings by their member name, which persona_settings prefixes with "assistant.".
const (
	LeaderAcceptanceKey = "leader_acceptance_prompt"
	AutoReviewFocusKey  = "auto_review_focus_prompt"
)

// MaxBytes is the longest text either takes.
const MaxBytes = 2048

var _ settingshape.Segment = (*Settings)(nil)

func (s Settings) MarshalJSON() ([]byte, error)     { return json.Marshal(s.v) }
func (s *Settings) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &s.v) }
func (*Settings) SegmentKeys() []string             { return settingshape.Keys[stored]() }

// LeaderAcceptance is how a direction leader is told to accept work.
func (s Settings) LeaderAcceptance() string { return s.v.LeaderAcceptancePrompt }

// AutoReviewFocus is what an automatic review is told to look at.
func (s Settings) AutoReviewFocus() string { return s.v.AutoReviewFocusPrompt }

// Text is the saved text of key.
func (s Settings) Text(key string) string { return *s.text(key) }

// SetText saves text, one Clean returned, under key.
func (s *Settings) SetText(key, text string) { *s.text(key) = text }

func (s *Settings) text(key string) *string {
	switch key {
	case LeaderAcceptanceKey:
		return &s.v.LeaderAcceptancePrompt
	case AutoReviewFocusKey:
		return &s.v.AutoReviewFocusPrompt
	}
	panic("no supervision prompt setting " + key)
}

// Entry is what persona_settings lists for key.
func Entry(key string, actions []string) assistantwire.Setting {
	e := assistantwire.Setting{Key: "assistant." + key, Actions: actions,
		Value: fmt.Sprintf("plain text, up to %d bytes; empty text restores the built-in instructions", MaxBytes)}
	switch key {
	case LeaderAcceptanceKey:
		e.Title = "Lead acceptance guidance"
		e.About = "how direction leads divide verification work; acceptance and delivery requirements still apply"
	case AutoReviewFocusKey:
		e.Title = "Automatic code review focus"
		e.About = "what automatic code reviewers should pay extra attention to when reviewing the task's changes"
	default:
		panic("no supervision prompt setting " + key)
	}
	return e
}

// Clean is the text raw asks to save, trimmed and with one kind of line end. It is refused when it is not a string, is
// longer than MaxBytes or has a control character other than a line end or tab.
func Clean(raw json.RawMessage) (string, bool) {
	var text *string
	if !utf8.Valid(raw) || json.Unmarshal(raw, &text) != nil || text == nil {
		return "", false
	}
	normalized := strings.ReplaceAll(*text, "\r\n", "\n")
	clean := strings.TrimSpace(normalized)
	return clean, len(clean) <= MaxBytes && !strings.ContainsFunc(normalized, func(r rune) bool {
		return unicode.IsControl(r) && r != '\n' && r != '\t'
	})
}
