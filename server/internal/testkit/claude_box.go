package testkit

import (
	"context"
	"strings"
	"sync"
)

var claudeBoxRule = strings.Repeat("─", 120)

// ClaudeBox is Claude Code 2.1.331's input box as the box probe meets it on Orca 1.4.284 (checked live, #17042,
// #19340): the grey suggestion shows while nothing is typed and comes back once the box is empty again; a typed key
// goes in at the cursor; a backspace deletes the character before it; ctrl+k deletes the rest of the cursor's row (at
// its end, the line break after it) and ctrl+u the row before the cursor; the read is Orca's, the box's text trimmed in
// the ❯ row, further lines indented under it.
type ClaudeBox struct {
	mu         sync.Mutex
	Suggestion string
	Typed      []rune
	Cursor     int
	Normal     bool // vim mode's NORMAL state: keys that are no vim command do nothing
	OnType     func(s *ClaudeBox, text string)
	ReadErr    error
	TypedKeys  []string
}

func (s *ClaudeBox) shown() string {
	if len(s.Typed) == 0 {
		return s.Suggestion
	}
	return strings.TrimSpace(string(s.Typed))
}

// Read is the plain screen with the box on it.
func (s *ClaudeBox) Read(context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ReadErr != nil {
		return "", s.ReadErr
	}
	lines := strings.Split(s.shown(), "\n")
	box := "❯ " + lines[0]
	for _, l := range lines[1:] {
		box += "\n  " + l
	}
	return "● Hello there, all done.\n" + claudeBoxRule + "\n" + box + "\n" + claudeBoxRule + "\n" + "  ⏸ manual mode on · ? for shortcuts" + "\n", nil
}

// Type is a key, or text, typed into the box.
func (s *ClaudeBox) Type(_ context.Context, text string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.TypedKeys = append(s.TypedKeys, text)
	if s.OnType != nil {
		s.OnType(s, text)
		return nil
	}
	switch {
	case s.Normal:
	case text == "\x7f":
		if s.Cursor > 0 {
			s.Typed = append(s.Typed[:s.Cursor-1:s.Cursor-1], s.Typed[s.Cursor:]...)
			s.Cursor--
		}
	case text == "\x0b": // ctrl+k
		end := s.Cursor
		for end < len(s.Typed) && s.Typed[end] != '\n' {
			end++
		}
		if end == s.Cursor && end < len(s.Typed) {
			end++ // at the row's end: the line break goes
		}
		s.Typed = append(s.Typed[:s.Cursor:s.Cursor], s.Typed[end:]...)
	case text == "\x15": // ctrl+u
		start := s.Cursor
		for start > 0 && s.Typed[start-1] != '\n' {
			start--
		}
		s.Typed = append(s.Typed[:start:start], s.Typed[s.Cursor:]...)
		s.Cursor = start
	default:
		r := []rune(text)
		s.Typed = append(s.Typed[:s.Cursor:s.Cursor], append(r, s.Typed[s.Cursor:]...)...)
		s.Cursor += len(r)
	}
	return nil
}

// NewClaudeBox is a box with typed in it and the cursor at its end.
func NewClaudeBox(suggestion, typed string) *ClaudeBox {
	return &ClaudeBox{Suggestion: suggestion, Typed: []rune(typed), Cursor: len([]rune(typed))}
}
