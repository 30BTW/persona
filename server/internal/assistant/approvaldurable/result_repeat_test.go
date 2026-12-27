package approvaldurable

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"pgregory.net/rapid"
)

func TestSentTwice(t *testing.T) {
	at := time.Date(2026, 12, 27, 1, 2, 3, 0, time.UTC)
	for _, tc := range []struct {
		name           string
		tried, doubted time.Time
		want           bool
	}{
		{"never sent", time.Time{}, time.Time{}, false},
		{"sent once", at, time.Time{}, false},
		{"sent once, both marks from that send", at, at, false},
		{"sent again", at.Add(time.Minute), at, true},
	} {
		if got := SentTwice(tc.tried, tc.doubted); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

// Whatever the first copy said, the second never tells the receiver to retry a call, says that it may be a second
// copy, and keeps its words when it has to be worded again.
func TestRepeatedResultText(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		id := rapid.StringMatching(`ix_[a-z0-9]{1,12}`).Draw(t, "id")
		text := "Approval " + id + " is approved and is no longer pending. " + rapid.String().Draw(t, "text")
		continuation := rapid.Bool().Draw(t, "continuation")
		if continuation {
			text += " Retry the same tool now with exactly this input: {}."
		}
		got := RepeatedResultText(id, text, continuation)
		if again := RepeatedResultText(id, got, continuation); again != got {
			t.Fatalf("worded again: %q, then %q", got, again)
		}
		if !strings.Contains(got, "could not be confirmed") {
			t.Fatalf("does not say that it may be a second copy: %q", got)
		}
		if continuation == strings.HasPrefix(got, text) || continuation && strings.Contains(got, "Retry the same tool") {
			t.Fatalf("continuation %v: %q", continuation, got)
		}
		if gotID, state := prompts.ApprovalResultIdentity(got); gotID != id || state != "approval_approved" {
			t.Fatalf("reads as %q, %q: %q", gotID, state, got)
		}
	})
}

func TestUnconfirmedNotice(t *testing.T) {
	seen := map[string]bool{}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		n := UnconfirmedNotice(lang, "mac", "c1", "Release notes", "ix_1")
		if strings.HasPrefix(n.Title, "assistant-conversations.") || !strings.Contains(n.Body, "Release notes") || n.DeviceID != "mac" || n.SessionID != "c1" {
			t.Fatalf("%s: %+v", lang, n)
		}
		seen[n.Title] = true
	}
	if len(seen) != 3 {
		t.Fatalf("titles are not translated: %v", seen)
	}
	if a, b := UnconfirmedNotice(i18n.En, "mac", "c1", "n", "ix_1").ID, UnconfirmedNotice(i18n.En, "mac", "c1", "n", "ix_2").ID; a == b {
		t.Fatal("two approvals of one conversation share a notice")
	}
}
