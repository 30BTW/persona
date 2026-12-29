package acceptance

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/larkhost"
)

func TestQuietHoldsAskDirectionalBypass(t *testing.T) {
	verifyAsk := &Ask{Changed: "done"}
	conclusionAsk := &Ask{Conclusion: true, Outcome: OutcomeDone}
	decisionAsk := &Ask{Conclusion: true, Outcome: OutcomeDecide}

	for _, tc := range []struct {
		name   string
		quiet  bool
		origin string
		ask    *Ask
		want   bool
	}{
		{"quiet off allows app verify", false, "", verifyAsk, false},
		{"quiet on holds app verify", true, "", verifyAsk, true},
		{"quiet on holds app conclusion", true, "", conclusionAsk, true},
		{"quiet on allows decision for app", true, "", decisionAsk, false},
		{"quiet on allows feishu verify", true, channel.Feishu, verifyAsk, false},
		{"quiet on allows feishu conclusion", true, channel.Feishu, conclusionAsk, false},
		{"quiet on still holds non-feishu plugin for feishu bot", true, "wechat", conclusionAsk, true},
		{"nil ask", true, "", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := QuietHoldsAsk(tc.quiet, tc.origin, tc.ask); got != tc.want {
				t.Fatalf("QuietHoldsAsk(quiet=%v, origin=%q) = %v, want %v", tc.quiet, tc.origin, got, tc.want)
			}
		})
	}
}

func TestPostCardWithFallback(t *testing.T) {
	card := botcard.NewCard("Title", botcard.Green, "fallback")

	t.Run("threads under replyTo on success", func(t *testing.T) {
		var calls []string
		mid, err := PostCardWithFallback(t.Context(), func(_ context.Context, _ larkhost.Target, replyTo string, _ *botcard.Card, _, key string) (string, error) {
			calls = append(calls, replyTo+"|"+key)
			return "om_sent_1", nil
		}, "om_orig", card, "fb", "k1", nil)
		if err != nil || mid != "om_sent_1" || len(calls) != 1 || calls[0] != "om_orig|k1" {
			t.Fatalf("got mid=%q err=%v calls=%v", mid, err, calls)
		}
	})

	for _, tc := range []struct {
		name string
		err  error
	}{
		{"message withdrawn 230011", &botcard.APIError{Op: "reply", Code: 230011, Msg: "withdrawn"}},
		{"message deleted 230110", &botcard.APIError{Op: "reply", Code: 230110, Msg: "deleted"}},
		{"unresolvable parent chat", errors.New("feishu: could not tell which chat message om_bad is in")},
		{"disallowed parent chat", errors.New("feishu: that message's chat is not one the bot may send into")},
	} {
		t.Run("falls back to direct DM on "+tc.name, func(t *testing.T) {
			var replies []string
			var keys []string
			mid, err := PostCardWithFallback(t.Context(), func(_ context.Context, to larkhost.Target, replyTo string, _ *botcard.Card, _, key string) (string, error) {
				if to.NoDetour || to.ChatID != "" {
					t.Fatalf("unexpected target: %+v", to)
				}
				replies = append(replies, replyTo)
				keys = append(keys, key)
				if replyTo != "" {
					return "", tc.err
				}
				return "om_dm_fallback", nil
			}, "om_gone", card, "fb", "k_same", nil)
			if err != nil || mid != "om_dm_fallback" {
				t.Fatalf("expected fallback success, got mid=%q err=%v", mid, err)
			}
			if len(replies) != 2 || replies[0] != "om_gone" || replies[1] != "" || keys[0] != "k_same" || keys[1] != "k_same" {
				t.Fatalf("unexpected fallback attempts: replies=%v keys=%v", replies, keys)
			}
		})
	}

	t.Run("transient error never double-sends", func(t *testing.T) {
		calls := 0
		_, err := PostCardWithFallback(t.Context(), func(_ context.Context, _ larkhost.Target, _ string, _ *botcard.Card, _, _ string) (string, error) {
			calls++
			return "", errors.New("connection reset by peer")
		}, "om_orig", card, "fb", "k_net", nil)
		if err == nil || calls != 1 {
			t.Fatalf("transient error must fail once without fallback, got calls=%d err=%v", calls, err)
		}
	})
}

func TestRedactedOriginCardOmitsSensitiveText(t *testing.T) {
	card, fallback := RedactedOriginCard(i18n.En, "Private update", "Open Persona to view.", "https://hub.example.com/todos/todo_1")
	js := card.JSON()
	if !strings.Contains(js, "Private update") || !strings.Contains(js, "https://hub.example.com/todos/todo_1") {
		t.Fatalf("redacted card missing expected notice or link: %s", js)
	}
	if !strings.Contains(fallback, "Private update") {
		t.Fatalf("redacted fallback unexpected: %q", fallback)
	}
}

func TestDeliverOriginResultIdempotencyAndGates(t *testing.T) {
	now := time.Date(2026, 12, 29, 8, 0, 0, 0, time.UTC)
	book := NewBook(nil, nil, nil)
	ready := func(reports bool) func(context.Context) (assistantwire.FeishuStatus, error) {
		return func(context.Context) (assistantwire.FeishuStatus, error) {
			return assistantwire.FeishuStatus{Ready: true, Features: assistantwire.FeishuFeatures{Reports: reports}}, nil
		}
	}
	cardFn := func() (*botcard.Card, string) {
		return botcard.NewCard("Conclusion", botcard.Green, "Done"), "Done"
	}

	// Non-Feishu origin sends nothing.
	posts := 0
	post := func(_ context.Context, _ larkhost.Target, replyTo string, _ *botcard.Card, _, key string) (string, error) {
		posts++
		if replyTo != "om_src" || !strings.HasPrefix(key, "or:") || len(key) > 50 {
			t.Fatalf("unexpected post args: replyTo=%q key=%q", replyTo, key)
		}
		return "om_posted", nil
	}
	if DeliverOriginResult(t.Context(), book, "todo_1", now, "", "om_src", Task{}, ready(true), post, cardFn, nil) {
		t.Fatal("non-feishu origin should not deliver")
	}
	if posts != 0 {
		t.Fatalf("posts = %d, want 0", posts)
	}

	// Reports switch off sends nothing.
	if DeliverOriginResult(t.Context(), book, "todo_1", now, channel.Feishu, "om_src", Task{}, ready(false), post, cardFn, nil) {
		t.Fatal("reports=false should not deliver")
	}
	if posts != 0 {
		t.Fatalf("posts = %d, want 0", posts)
	}

	// First delivery succeeds; duplicate call with the same (todoID, reviewedAt) is suppressed.
	if !DeliverOriginResult(t.Context(), book, "todo_1", now, channel.Feishu, "om_src", Task{}, ready(true), post, cardFn, nil) {
		t.Fatal("first delivery should succeed")
	}
	if DeliverOriginResult(t.Context(), book, "todo_1", now, channel.Feishu, "om_src", Task{}, ready(true), post, cardFn, nil) {
		t.Fatal("duplicate delivery with same idempotency key must be skipped")
	}
	if posts != 1 {
		t.Fatalf("posts = %d, want 1", posts)
	}

	// Transient error releases claim so a later retry with the same key can succeed once.
	failOnce := true
	retryPosts := 0
	flakyPost := func(_ context.Context, _ larkhost.Target, _ string, _ *botcard.Card, _, _ string) (string, error) {
		retryPosts++
		if failOnce {
			failOnce = false
			return "", errors.New("temporary timeout")
		}
		return "om_retry_ok", nil
	}
	if DeliverOriginResult(t.Context(), book, "todo_2", now, channel.Feishu, "om_src", Task{}, ready(true), flakyPost, cardFn, nil) {
		t.Fatal("failed post should report false")
	}
	if !DeliverOriginResult(t.Context(), book, "todo_2", now, channel.Feishu, "om_src", Task{}, ready(true), flakyPost, cardFn, nil) {
		t.Fatal("retry after failure should succeed")
	}
	if DeliverOriginResult(t.Context(), book, "todo_2", now, channel.Feishu, "om_src", Task{}, ready(true), flakyPost, cardFn, nil) {
		t.Fatal("third call after retry success must be deduplicated")
	}
	if retryPosts != 2 {
		t.Fatalf("retryPosts = %d, want 2", retryPosts)
	}
}
