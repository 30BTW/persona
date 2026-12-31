package tododir

import (
	"testing"
	"time"
)

func TestAttentionListQuery(t *testing.T) {
	for _, raw := range []string{`{}`, `{"depth":"quick"}`, `{"view":"digest","depth":"deep"}`, `{"view":"decisions","limit":1}`} {
		if _, err := ParseListQuery([]byte(raw), "", time.Time{}, time.UTC, nil); err != nil {
			t.Errorf("%s: %v", raw, err)
		}
	}
	for _, raw := range []string{`{"depth":"other"}`, `{"view":"invalid"}`, `{"view":"digest","project":"sample"}`} {
		if _, err := ParseListQuery([]byte(raw), "", time.Time{}, time.UTC, nil); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
}

func TestListQueryFilters(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	parse := func(string, time.Time, *time.Location) (time.Time, bool, error) { return now, true, nil }
	q, err := ParseListQuery([]byte(`{"depth":"deep","status":"OPEN","kind":"todo","with_agents":false,"query":" Report ","conversation_id":"self","due_before":"today","limit":500}`), "session", now, time.UTC, parse)
	if err != nil {
		t.Fatal(err)
	}
	if with, set := q.AgentFilter(); !set || with || q.Limit() != 200 || q.Conversation() != "session" || !q.MatchesText("Weekly", "Report") || q.MatchesText("Other", "") {
		t.Fatal("list filters changed")
	}
	if !q.MatchesRow("deep", "", false, false, false) || !q.MatchesRow("deep", "", true, true, false) || q.MatchesRow("deep", "", true, false, false) || q.MatchesRow("quick", "", false, false, false) || q.MatchesRow("deep", "", false, false, true) {
		t.Fatal("wrong depth, state or kind")
	}
	if !q.MatchesDue(now.Add(24*time.Hour-time.Second), true) || q.MatchesDue(now.Add(24*time.Hour), true) || q.MatchesDue(time.Time{}, false) {
		t.Fatal("wrong day boundary")
	}
}
