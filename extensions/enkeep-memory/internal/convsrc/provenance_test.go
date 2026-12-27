package convsrc

import (
	"context"
	"strings"
	"testing"
	"time"
)

type stubReader struct {
	convs []Conversation
	msgs  map[string][]Turn
}

func (r stubReader) Conversations(_ context.Context, _, _ time.Time) ([]Conversation, error) {
	return r.convs, nil
}

func (r stubReader) Messages(_ context.Context, id string, _, _ time.Time) ([]Turn, error) {
	return r.msgs[id], nil
}

// Required test #2: when platform message-level origin/sender_kind fields are missing,
// main chat (origin=""), regular chat ("user"), channel ("channel"), and extension-opened
// ("extension") conversations still attribute user turns to owner ("我"), while "task" and
// "spawned" fall back to non-owner ("其他会话") until platform fields arrive.
func TestConvsrcMissingPlatformFieldsDirectOwnerPreservation(t *testing.T) {
	at := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	r := stubReader{
		convs: []Conversation{
			{ID: "c-main", Title: "Main chat", Origin: "", Updated: at},
			{ID: "c-user", Title: "Regular chat", Origin: "user", Updated: at},
			{ID: "c-chan", Title: "Channel chat", Origin: "channel", Updated: at},
			{ID: "c-ext", Title: "Extension chat", Origin: "extension", Updated: at},
			{ID: "c-task", Title: "Space task chat", Origin: "task", Updated: at},
			{ID: "c-spawn", Title: "Spawned chat", Origin: "spawned", Updated: at},
		},
		msgs: map[string][]Turn{
			"c-main":  {{At: at, User: true, Text: "Main chat owner note"}},
			"c-user":  {{At: at, User: true, Text: "Regular chat owner note"}},
			"c-chan":  {{At: at, User: true, Text: "Channel owner note"}},
			"c-ext":   {{At: at, User: true, Text: "Extension owner note"}},
			"c-task":  {{At: at, User: true, Text: "Task turn without platform proof"}},
			"c-spawn": {{At: at, User: true, Text: "Spawned turn without platform proof"}},
		},
	}
	src := With(emptySource{}, r, time.UTC)
	ctx := context.Background()
	if _, err := src.Recent(ctx, at.Add(-time.Hour), time.Time{}); err != nil {
		t.Fatalf("Recent: %v", err)
	}

	wantSpeaker := map[string]string{
		"persona-c-main":  "我:",
		"persona-c-user":  "我:",
		"persona-c-chan":  "我:",
		"persona-c-ext":   "我:",
		"persona-c-task":  "其他会话:",
		"persona-c-spawn": "其他会话:",
	}
	for chat, want := range wantSpeaker {
		res, err := src.Day(ctx, chat, "2026-12-20")
		if err != nil {
			t.Fatalf("Day(%s): %v", chat, err)
		}
		if len(res.Messages) != 1 || !strings.Contains(res.Messages[0].Text, want) {
			t.Fatalf("Day(%s) = %+v, want speaker %q", chat, res.Messages, want)
		}
	}

	// Once #43490 platform fields are present, they override conversation-level fallback in both directions.
	r.msgs["c-task"] = []Turn{{At: at, User: true, Text: "Verified human reply", Origin: "human_direct", SenderKind: "human"}}
	r.msgs["c-user"] = []Turn{{At: at, User: true, Text: "Injected alert", Origin: "alert", SenderKind: "system"}}
	resTask, err := src.Day(ctx, "persona-c-task", "2026-12-20")
	if err != nil || !strings.Contains(resTask.Messages[0].Text, "我:") {
		t.Fatalf("verified human_direct in task chat = %+v (err=%v), want owner", resTask, err)
	}
	resAlert, err := src.Day(ctx, "persona-c-user", "2026-12-20")
	if err != nil || !strings.Contains(resAlert.Messages[0].Text, "其他会话:") {
		t.Fatalf("system alert in user chat = %+v (err=%v), want non-owner", resAlert, err)
	}

	// M4.6: missing Origin with explicit SenderKind="human" counts as owner; non-human SenderKind does not.
	r.msgs["c-user"] = []Turn{
		{At: at, User: true, Text: "Human sender without origin", Origin: "", SenderKind: "human"},
		{At: at.Add(time.Minute), User: true, Text: "Bot sender without origin", Origin: "", SenderKind: "bot"},
	}
	resSender, err := src.Day(ctx, "persona-c-user", "2026-12-20")
	if err != nil || len(resSender.Messages) != 2 {
		t.Fatalf("Day(c-user sender_kind) = %+v (err=%v)", resSender, err)
	}
	if !strings.Contains(resSender.Messages[0].Text, "我:") {
		t.Fatalf("M4.6: SenderKind=human with empty Origin misattributed: %+v", resSender.Messages[0])
	}
	if !strings.Contains(resSender.Messages[1].Text, "其他会话:") {
		t.Fatalf("M4.6: SenderKind=bot with empty Origin misattributed: %+v", resSender.Messages[1])
	}

	// R2-N4: Origin="human_direct" with SenderKind="bot" must be rejected (not owner).
	r.msgs["c-user"] = []Turn{{At: at, User: true, Text: "Bot spoofing human_direct", Origin: "human_direct", SenderKind: "bot"}}
	resSpoof, err := src.Day(ctx, "persona-c-user", "2026-12-20")
	if err != nil || len(resSpoof.Messages) != 1 || !strings.Contains(resSpoof.Messages[0].Text, "其他会话:") {
		t.Fatalf("R2-N4: Origin=human_direct + SenderKind=bot misattributed to owner: %+v (err=%v)", resSpoof, err)
	}
}

// Verify #44526 probed-cache hit path and unverified fallback path both enforce isDirectOwnerTurn.
func TestConvsrcProbedAndUnverifiedDirectOwnerGuard(t *testing.T) {
	dayStart := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	dayEnd := dayStart.AddDate(0, 0, 1)
	at := dayStart.Add(10 * time.Hour)
	r := stubReader{
		convs: []Conversation{
			{
				ID:          "c-probed-spawn",
				Title:       "Probed spawned chat",
				Origin:      "spawned",
				Updated:     at,
				probedStart: dayStart,
				probedEnd:   dayEnd,
				probed: []Turn{
					{At: at, User: true, Text: "Unverified spawned turn"},
					{At: at.Add(time.Minute), User: true, Text: "Verified human reply", Origin: "human_direct", SenderKind: "human"},
				},
			},
			{
				ID:         "c-unverified-task",
				Title:      "Unverified task chat",
				Origin:     "task",
				Updated:    at,
				unverified: true,
			},
		},
		msgs: map[string][]Turn{
			"c-unverified-task": {
				{At: at, User: true, Text: "Fallback unverified task turn"},
				{At: at.Add(time.Minute), User: true, Text: "Bot spoof turn", Origin: "human_direct", SenderKind: "bot"},
			},
		},
	}
	src := With(emptySource{}, r, time.UTC)
	ctx := context.Background()
	if _, err := src.Recent(ctx, dayStart, dayEnd); err != nil {
		t.Fatalf("Recent: %v", err)
	}

	probedRes, err := src.Day(ctx, "persona-c-probed-spawn", "2026-12-20")
	if err != nil || len(probedRes.Messages) != 2 {
		t.Fatalf("Day(probed) = %+v (err=%v)", probedRes, err)
	}
	if !strings.Contains(probedRes.Messages[0].Text, "其他会话:") {
		t.Fatalf("probed spawned turn without proof misattributed to owner: %+v", probedRes.Messages[0])
	}
	if !strings.Contains(probedRes.Messages[1].Text, "我:") {
		t.Fatalf("probed verified human_direct turn lost owner attribution: %+v", probedRes.Messages[1])
	}

	unverifiedRes, err := src.Day(ctx, "persona-c-unverified-task", "2026-12-20")
	if err != nil || len(unverifiedRes.Messages) != 2 {
		t.Fatalf("Day(unverified) = %+v (err=%v)", unverifiedRes, err)
	}
	for i, msg := range unverifiedRes.Messages {
		if !strings.Contains(msg.Text, "其他会话:") {
			t.Fatalf("unverified fallback turn[%d] misattributed to owner: %+v", i, msg)
		}
	}
}
