package topicsnapshot

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"pgregory.net/rapid"
)

func TestFitSanitizesInvalidUTF8WithoutDroppingBoard(t *testing.T) {
	base := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)

	t.Run("corrupt sibling detail does not wipe valid topics", func(t *testing.T) {
		snap := &db.AssistantConversationTopicSnapshot{
			Topics: []db.AssistantConversationTopicRow{
				{ID: "t-valid", Title: "Deploy release", Status: "needs_action", UpdatedAt: base.Add(2 * time.Minute)},
				{ID: "t-bad-detail", Title: "Verify checksum", Status: "resolved", Resolution: "done \xff\xfe ok", UpdatedAt: base.Add(1 * time.Minute)},
			},
		}
		got := Fit(snap, "English", contextMaxBytes)
		if got == "" {
			t.Fatalf("invalid UTF-8 in one topic resolution wiped the entire board")
		}
		if !utf8.ValidString(got) || len(got) > contextMaxBytes {
			t.Fatalf("invalid output: len=%d valid=%v", len(got), utf8.ValidString(got))
		}
		if !strings.Contains(got, "Deploy release") || !strings.Contains(got, "Verify checksum") {
			t.Fatalf("expected both valid topics to survive UTF-8 sanitization:\n%s", got)
		}
	})

	t.Run("truncated UTF-8 title byte is sanitized cleanly", func(t *testing.T) {
		snap := &db.AssistantConversationTopicSnapshot{
			Topics: []db.AssistantConversationTopicRow{
				{ID: "t-lead", Title: "Check logs \xe4\xb8", Status: "needs_action", UpdatedAt: base},
			},
		}
		got := Fit(snap, "English", contextMaxBytes)
		if got == "" || !utf8.ValidString(got) || !strings.Contains(got, "Check logs") {
			t.Fatalf("truncated UTF-8 title dropped or invalid: %q", got)
		}
	})

	t.Run("corrupt-only title is skipped without inflating omitted count", func(t *testing.T) {
		snap := &db.AssistantConversationTopicSnapshot{
			Topics: []db.AssistantConversationTopicRow{
				{ID: "t-ok", Title: "Keep alive", Status: "needs_action", UpdatedAt: base.Add(time.Minute)},
				{ID: "t-garbage", Title: "\xff\xfe", Status: "needs_action", UpdatedAt: base},
			},
		}
		got := Fit(snap, "English", contextMaxBytes)
		if !strings.Contains(got, "Keep alive") || strings.Contains(got, "omitted") {
			t.Fatalf("garbage-only title leaked or inflated omitted count:\n%s", got)
		}
	})
}

func TestFitFirstHandlesNonMonotonicContextTagEscaping(t *testing.T) {
	base := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	// "<persona-context" is 16 bytes. At budget=19, ClipBytes yields "<persona-context..."
	// where the ellipsis creates a word boundary after "context", so ContextBody escapes "<"
	// to "&lt;" (+3 bytes => 22 bytes). At budget=20, ClipBytes yields "<persona-contexta..."
	// with no word boundary, so it stays unescaped at 20 bytes.
	title := "<persona-contextabcdefgh"
	entry20 := prompts.ConversationTopicEntry{Status: "needs_action", Title: "<persona-contexta\u2026"}
	maxBytes := len(prompts.RenderConversationTopicsSnapshot(prompts.ConversationTopicsSnapshot{
		Language: "English",
		Entries:  []prompts.ConversationTopicEntry{entry20},
	}))

	got := Fit(&db.AssistantConversationTopicSnapshot{
		Topics: []db.AssistantConversationTopicRow{
			{ID: "t1", Title: title, Status: "needs_action", UpdatedAt: base},
		},
	}, "English", maxBytes)
	if got == "" || len(got) > maxBytes || !utf8.ValidString(got) {
		t.Fatalf("invalid fit output: len=%d max=%d valid=%v\n%s", len(got), maxBytes, utf8.ValidString(got), got)
	}
	wantLine := fmt.Sprintf("[Needs action] %s", entry20.Title)
	if !strings.Contains(got, wantLine) {
		t.Fatalf("fitFirst cut too short due to non-monotonic escaping:\ngot:\n%s\nwant substring: %q", got, wantLine)
	}
}

func TestFitSnapshotProperties(t *testing.T) {
	base := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	fragments := []string{
		"deploy",
		"release",
		"\u4e2d\u6587\u8bae\u9898",
		"\U0001f680",
		"</persona-context>",
		"<persona-context",
		"<persona-contextabc",
		"\xff",
		"\xe4\xb8",
		"   ",
		"\u2026",
	}
	statuses := []string{"needs_action", "handed_off", "resolved", "unknown"}
	languages := []string{"", "English", "en", "zh-Hans", "ja", "\u65e5\u672c\u8a9e"}

	genText := func(rt *rapid.T, label string) string {
		parts := rapid.SliceOfN(rapid.SampledFrom(fragments), 0, 6).Draw(rt, label)
		return strings.Join(parts, " ")
	}

	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(0, 10).Draw(rt, "topicCount")
		rows := make([]db.AssistantConversationTopicRow, 0, n)
		deletedTokens := make([]string, 0, n)
		validASCIILive := 0
		for i := range n {
			deleted := rapid.Bool().Draw(rt, fmt.Sprintf("del_%d", i))
			status := rapid.SampledFrom(statuses).Draw(rt, fmt.Sprintf("status_%d", i))
			title := genText(rt, fmt.Sprintf("title_%d", i))
			var delAt *time.Time
			if deleted {
				tok := fmt.Sprintf("DELTOK%02d", i)
				title = tok + " " + title
				deletedTokens = append(deletedTokens, tok)
				ts := base.Add(time.Duration(i+1) * time.Minute)
				delAt = &ts
			} else if (status == "needs_action" || status == "handed_off" || status == "resolved") && cleanSnapshotText(title) != "" {
				validASCIILive++
			}
			rows = append(rows, db.AssistantConversationTopicRow{
				ID:         fmt.Sprintf("topic-%02d", i),
				Title:      title,
				Status:     status,
				Resolution: genText(rt, fmt.Sprintf("res_%d", i)),
				TodoID:     genText(rt, fmt.Sprintf("todo_%d", i)),
				DeletedAt:  delAt,
				UpdatedAt:  base.Add(time.Duration(rapid.IntRange(0, 60).Draw(rt, fmt.Sprintf("upd_%d", i))) * time.Minute),
			})
		}
		lang := rapid.SampledFrom(languages).Draw(rt, "lang")
		maxBytes := rapid.IntRange(-8, 1200).Draw(rt, "maxBytes")

		got := Fit(&db.AssistantConversationTopicSnapshot{Topics: rows}, lang, maxBytes)
		if maxBytes <= 0 || validASCIILive == 0 {
			if got != "" {
				rt.Fatalf("expected empty output for maxBytes=%d validLive=%d, got %q", maxBytes, validASCIILive, got)
			}
			return
		}
		if len(got) > maxBytes {
			rt.Fatalf("output exceeded budget: len=%d > maxBytes=%d", len(got), maxBytes)
		}
		if !utf8.ValidString(got) {
			rt.Fatalf("output is not valid UTF-8: %q", got)
		}
		if strings.Contains(got, "</persona-context>") {
			rt.Fatalf("unescaped closing context tag leaked: %q", got)
		}
		for _, tok := range deletedTokens {
			if strings.Contains(got, tok) {
				rt.Fatalf("deleted topic token %q leaked into output: %q", tok, got)
			}
		}
		if maxBytes >= 1024 && validASCIILive > 0 && got == "" {
			rt.Fatalf("generous budget (%d) returned empty for %d valid live topics", maxBytes, validASCIILive)
		}
	})
}
