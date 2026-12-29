package inboxlink

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
)

// A judgement names the task only while it is a sure one about the newest message.
func TestSubjectNamesOnlyASureJudgement(t *testing.T) {
	for name, tc := range map[string]struct {
		agent record.InboxAgent
		want  string
	}{
		"sure":                {record.InboxAgent{TodoID: "t", TaskMatchOf: "m2", TaskMatchHigh: true}, "t"},
		"not sure":            {record.InboxAgent{TodoID: "t", TaskMatchOf: "m2"}, ""},
		"of an older message": {record.InboxAgent{TodoID: "t", TaskMatchOf: "m1", TaskMatchHigh: true}, ""},
		"of no message named": {record.InboxAgent{TodoID: "t", TaskMatchHigh: true}, ""},
	} {
		if got := SubjectOf(&record.InboxItem{Last: "m2", Agent: &tc.agent}).Judged(); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}

// Where the item went before is told as it was when it was asked about: the subject is a value of its own.
func TestSubjectKeepsWhereTheItemWent(t *testing.T) {
	it := &record.InboxItem{ID: "a", Last: "m1"}
	if _, was := SubjectOf(it).Forwarded(); was {
		t.Fatal("an item that went nowhere was forwarded")
	}
	it.TodoForward = &record.InboxTodoForward{TodoID: "t", Status: "forwarded", Last: "m1"}
	s := linkedOf(it, "t")
	it.TodoForward.TodoID, it.Last = "other", "m2"
	if to, was := s.Forwarded(); !was || to.TodoID != "t" || to.Last != "m1" || s.Last() != "m1" || s.Todo() != "t" {
		t.Fatalf("forwarded %v to %+v, last %q, linked to %q", was, to, s.Last(), s.Todo())
	}
}
