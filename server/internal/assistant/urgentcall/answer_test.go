package urgentcall

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// An expired ID must not even reach the provider, regardless of what the
// provider would have done with it. The same applies to non-spoken fields.
func TestPGAnswerableCalls(t *testing.T) {
	d := openUrgentPG(t)
	s, _ := bootPGUrgent(t, d, time.UTC)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	read := AnswerableCalls(s, d, func() time.Time { return now }, func(context.Context, string, []string) map[string]bool {
		t.Fatal("a hub credential must not require a grant lookup")
		return nil
	})
	if read(ctx, "direct", true) != "" {
		t.Fatal("empty history emitted a header")
	}
	insert := func(id, state string, age time.Duration) {
		t.Helper()
		row := db.UrgentCall{ID: id, State: state, Conversation: "conversation-" + id, CreatedAt: now.Add(-time.Hour),
			Title: "fallback", RuleText: "private", MachineID: "private", OwnerQuote: "private"}
		if err := d.InsertUrgentCall(ctx, row); err != nil {
			t.Fatal(err)
		}
		if age != 0 {
			at := now.Add(-age)
			row.AnsweredAt = &at
			if ok, err := d.UpdateUrgentCall(ctx, row); err != nil || !ok {
				t.Fatalf("update %q: %v %v", id, ok, err)
			}
		}
	}
	insert("old", CallAnswered, 5*time.Minute+time.Microsecond)
	insert("finished", CallEnded, time.Second)
	if read(ctx, "direct", true) != "" {
		t.Fatal("sent historical calls")
	}
	insert("boundary", CallAnswered, 5*time.Minute)
	text := strings.Repeat("聲🎧<&", 200)
	for i := 0; i < 6; i++ {
		id := fmt.Sprintf("ring-%d", i)
		insert(id, CallRinging, 0)
		s.saveContextPacket(ctx, assistantwire.OutboundCallContextPacket{CallID: assistantwire.UrgentCallID(id),
			Title: text, OpeningLine: text, Body: text, Reason: text, SourceRef: "private", RuleText: "private", MachineID: "private", InteractionID: "private"})
	}
	value := read(ctx, "direct", true)
	if len(value) > 8192 {
		t.Fatalf("oversize header: %d", len(value))
	}
	raw, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "private") || strings.Contains(string(raw), "�") {
		t.Fatal("exposed private fields or split a rune")
	}
	var calls []answerableCall
	if err := json.Unmarshal(raw, &calls); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, c := range calls {
		if seen[c.ID] || c.Conversation != "conversation-"+c.ID {
			t.Fatalf("lost call identity: %s", c.ID)
		}
		seen[c.ID] = true
		if c.ID == "boundary" {
			if c.AnsweredAt == nil || !c.AnsweredAt.Equal(now.Add(-5*time.Minute)) || c.Title != "fallback" {
				t.Fatalf("lost boundary call: %+v", c)
			}
		} else if !strings.HasPrefix(c.ID, "ring-") || c.AnsweredAt != nil || c.OpeningLine == "" || !strings.HasPrefix(text, c.OpeningLine) {
			t.Fatalf("unexpected live context: %+v", c)
		}
	}
	if !seen["boundary"] || len(seen) != 7 {
		t.Fatalf("sent %v", seen)
	}
}
