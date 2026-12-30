package formats

import (
	"regexp"
	"strings"
	"time"
)

const (
	// CurrentMessagesMark separates the newest activity block from older context in a Lark thread context.
	CurrentMessagesMark = "\n\nCurrent messages (new activity):\n"
	// BackgroundHistoryMark separates the context-only history block from the current activity.
	BackgroundHistoryMark = "\n\nBackground history (context only, not new requests):\n"
)

// InboxContext is an item's messages as text: the ones that make it new, then what came before, "" for nothing.
func InboxContext(current, history string) string {
	text := "Only the current messages are new activity to triage or answer. Use background history only to understand them; do not treat an older request as newly received or reopen it merely because it appears in history." + CurrentMessagesMark + current
	if history != "" {
		text += BackgroundHistoryMark + history
	}
	return text
}

var contextMessageLine = regexp.MustCompile(`(?m)^\[\d{4}-\d\d-\d\dT[^\]\n]+\] `)

// CurrentMessages returns the timestamped lines from the current-messages block whose timestamp matches at. The
// connector's context rendering is source-owned; the hub only matches the item's own move time.
func CurrentMessages(context string, at time.Time) []string {
	current, ok := currentPart(context)
	if !ok {
		return nil
	}
	positions := contextMessageLine.FindAllStringIndex(current, -1)
	var messages []string
	prefix := "[" + at.UTC().Format(time.RFC3339) + "] "
	for i, pos := range positions {
		end := len(current)
		if i+1 < len(positions) {
			end = positions[i+1][0]
		}
		message := current[pos[0]:end]
		if strings.HasPrefix(message, prefix) {
			messages = append(messages, message)
		}
	}
	return messages
}

// CurrentContext returns the current-messages block, or the whole context when it has none.
func CurrentContext(context string) string {
	if current, ok := currentPart(context); ok {
		return current
	}
	return context
}

func currentPart(context string) (string, bool) {
	_, current, ok := strings.Cut(context, CurrentMessagesMark)
	current, _, _ = strings.Cut(current, BackgroundHistoryMark)
	return current, ok
}
