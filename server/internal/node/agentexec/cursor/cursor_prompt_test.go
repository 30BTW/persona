package cursor

import (
	"testing"
	"time"
)

func TestCursorPrompt(t *testing.T) {
	for _, c := range []struct {
		in, text string
		ts       time.Time
	}{
		{"plain", "plain", time.Time{}},
		{"<user_query>\nhello\n</user_query>", "hello", time.Time{}},
		{"<timestamp>Monday, Dec 7, 2026, 6:37 AM (UTC-5)</timestamp>\n<user_query>\nhi\nthere\n</user_query>", "hi\nthere",
			time.Date(2026, 12, 7, 11, 37, 0, 0, time.UTC)},
		{"<timestamp>Monday, Dec 7, 2026, 6:37 AM (UTC+5:30)</timestamp>\n<user_query>x</user_query>", "x",
			time.Date(2026, 12, 7, 1, 7, 0, 0, time.UTC)},
		{"<timestamp>Monday, Dec 7, 2026, 6:37 AM (UTC)</timestamp><user_query>x</user_query>", "x",
			time.Date(2026, 12, 7, 6, 37, 0, 0, time.UTC)},
	} {
		text, ts := ECursorPrompt(c.in)
		if text != c.text || !ts.Equal(c.ts) {
			t.Errorf("cursorPrompt(%q) = %q, %v; want %q, %v", c.in, text, ts, c.text, c.ts)
		}
	}
}
