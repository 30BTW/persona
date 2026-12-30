// Package inputbox owns what may be typed over in Claude Code's input box: the text a screen shows in it, the probe that
// tells a typed draft from Claude's own suggestion, the clear of a draft, and which text was found typed. The terminal
// is the caller's (Pinned).
//
//persona:layer application
package inputbox

import (
	"strings"
	"sync"
	"time"
	"unicode"
)

// Added: after is before with key typed in at one place. Orca's draft drops the box's trailing spaces, which come back
// in front of a key typed after them.
func Added(before, after, key string) bool {
	trim := func(s string) string { return strings.TrimRightFunc(s, unicode.IsSpace) }
	for i := 0; i+len(key) <= len(after); i++ {
		if strings.HasPrefix(after[i:], key) && trim(after[:i]+after[i+len(key):]) == trim(before) {
			return true
		}
	}
	return false
}

// OneRow: the box's text fills one row of Claude's box, so ctrl+k ctrl+u empty it whole.
func OneRow(text string) bool { return text != "" && !strings.Contains(text, "\n") }

// DraftMemory remembers, per pane, the last text the probe found typed, so a check of the same box again (a retried
// change, a queued switch waiting on the box) refuses without typing into it once more. It never remembers a
// suggestion: Tab turns the suggestion into typed text that reads the same. The zero DraftMemory remembers nothing.
type DraftMemory struct {
	mu    sync.Mutex
	texts map[string]draftSeen
}

type draftSeen struct {
	text string
	at   time.Time
}

// draftKeep is how long a draft found by the probe is taken as still there when the box shows the same text.
const draftKeep = 10 * time.Minute

// Seen: the probe found text typed in pane's box a short while ago.
func (m *DraftMemory) Seen(pane, text string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.texts[pane]
	return ok && s.text == text && time.Since(s.at) < draftKeep
}

// Note remembers that text was found typed in pane's box.
func (m *DraftMemory) Note(pane, text string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.texts == nil {
		m.texts = map[string]draftSeen{}
	}
	for p, s := range m.texts {
		if time.Since(s.at) >= draftKeep {
			delete(m.texts, p)
		}
	}
	m.texts[pane] = draftSeen{text: text, at: time.Now()}
}

// Forget drops what the memory holds for pane: its draft was cleared.
func (m *DraftMemory) Forget(pane string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.texts, pane)
}

// PromptText is the text of the last ❯ row of a plain screen, with the rows
// under it when a rule closes them, trimmed; ok false when no row starts with ❯.
func PromptText(screenText string) (string, bool) {
	lines := strings.Split(screenText, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		rest, ok := strings.CutPrefix(strings.TrimSpace(lines[i]), "❯")
		if !ok {
			continue
		}
		rows := []string{strings.TrimSpace(rest)}
		for j, l := range lines[i+1:] {
			if strings.HasPrefix(strings.TrimSpace(l), "──") {
				for _, r := range lines[i+1 : i+1+j] {
					rows = append(rows, strings.TrimSpace(r))
				}
				break
			}
		}
		return strings.TrimSpace(strings.Join(rows, "\n")), true
	}
	return "", false
}

// PromptEmpty reports an empty prompt box or the placeholder Try "…" text.
func PromptEmpty(text string) bool {
	return text == "" || strings.HasPrefix(text, `Try "`)
}
