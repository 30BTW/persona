package assistant

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// Quiet relays folded into one event list every relay, not a cut of the first one, and the folded block stays within
// the FYI budget while expand_event still has every relay in full (#34743).
func TestQuietRelayFoldListsEveryRelay(t *testing.T) {
	ctx := t.Context()
	d, err := db.Open(ctx, newMigratedDatabase(t, db.ManagerSet), db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	s, _ := newQuietServiceOn(t, d)
	const machine, session = "server", "conv1"
	at := time.Now().Add(-time.Hour)
	titles := []string{"Release lead", "Infra duty", "Test line", "Legacy cleanup", "Search ranking"}
	var queued []relayMsg
	for i, title := range titles {
		queued = append(queued, relayMsg{From: fmt.Sprintf("conv-%d", i), FromTitle: title, Tool: "conversation_send",
			Text: fmt.Sprintf("Ask %d: update the goal page.\n", i) + strings.Repeat("背景细节。", 60) + fmt.Sprintf("\nEnd of relay %d", i),
			At:   at.Add(time.Duration(i) * time.Minute)})
	}
	carry := buildRelayLaterSend(queued, s.location(ctx), answerLanguage(s.hello(ctx).Locale))
	if len(carry.Text) <= eventFYIBytes {
		t.Fatalf("fixture is %d bytes, not over the FYI budget", len(carry.Text))
	}
	folded, err := s.budgetQuietRelays(ctx, machine, session, "once-1", carry)
	if err != nil {
		t.Fatal(err)
	}
	if len(folded) > eventFYIBytes {
		t.Fatalf("folded block is %d bytes, over the %d-byte budget:\n%s", len(folded), eventFYIBytes, folded)
	}
	lines := strings.SplitN(folded, "\n", 3)
	body, ok := strings.CutSuffix(lines[2], "\n</persona-context>")
	if !ok || !strings.HasPrefix(lines[0], "<persona-context ") {
		t.Fatalf("folded block lost its context frame:\n%s", folded)
	}
	var summary struct {
		Excerpt string `json:"excerpt"`
		EventID string `json:"event_id"`
	}
	if err := json.Unmarshal([]byte(body), &summary); err != nil {
		t.Fatalf("folded body is not the event summary: %v\n%s", err, body)
	}
	for i, title := range titles {
		if !strings.Contains(summary.Excerpt, title) || !strings.Contains(summary.Excerpt, fmt.Sprintf("Ask %d:", i)) {
			t.Errorf("excerpt does not show relay %d (%s) and the start of its text:\n%s", i, title, summary.Excerpt)
		}
	}
	if strings.Contains(folded, "End of relay") {
		t.Error("a relay's full text went inline instead of into the event")
	}
	stored, err := d.SystemEventPayloadPage(ctx, machine, session, summary.EventID, 0, len(carry.Text)+1)
	if err != nil || string(stored) != carry.Text {
		t.Fatalf("expand_event would not return every relay in full: %v", err)
	}

	small := buildRelayLaterSend(queued[:1], s.location(ctx), answerLanguage(s.hello(ctx).Locale))
	small.Text = strings.Replace(small.Text, strings.Repeat("背景细节。", 60), "short", 1)
	if inline, err := s.budgetQuietRelays(ctx, machine, session, "once-2", small); err != nil || inline != small.Text {
		t.Fatalf("relays within the budget changed: %v\n%s", err, inline)
	}
}

// When even the shortest starts do not fit, the index lists the relays that do and counts the rest.
func TestQuietRelayIndexCountsRelaysThatDoNotFit(t *testing.T) {
	var queued []relayMsg
	for i := range 40 {
		queued = append(queued, relayMsg{From: fmt.Sprintf("conv-%02d", i), FromTitle: fmt.Sprintf("Sender %02d", i),
			Text: strings.Repeat("detail ", 80), At: time.Date(2026, 12, 17, 9, i, 0, 0, time.UTC)})
	}
	const limit = 900
	index := quietRelayIndex(relayLaterItems(queued, time.UTC), "English", limit)
	if encoded, _ := json.Marshal(index); len(encoded)-2 > limit {
		t.Fatalf("index is %d bytes encoded, over %d:\n%s", len(encoded)-2, limit, index)
	}
	shown := strings.Count(index, `From the conversation "Sender `)
	m := regexp.MustCompile(`\+(\d+) more quiet messages are in this event`).FindStringSubmatch(index)
	if shown == 0 || m == nil {
		t.Fatalf("index should list some relays and count the rest:\n%s", index)
	}
	if more, _ := strconv.Atoi(m[1]); shown+more != len(queued) {
		t.Fatalf("index lists %d and counts %d more, want %d in all:\n%s", shown, more, len(queued), index)
	}
	if quietRelayIndex(nil, "English", limit) != "" {
		t.Fatal("no relays should give no index")
	}
}
