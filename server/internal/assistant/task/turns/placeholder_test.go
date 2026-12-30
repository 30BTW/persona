package turns

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// TestPlaceholderStreakMath checks the in-memory streak continuation rules the root lifecycle test drives.
func TestPlaceholderStreakMath(t *testing.T) {
	at := time.Now().UTC()
	row := proto.Session{MachineID: "box", SessionID: "s1"}
	first := nextPlaceholderStreak(nil, TaskTurn{}, row, at)
	if first.Count != 1 || first.Resumes != 0 || !first.Since.Equal(at) {
		t.Fatalf("first = %+v", first)
	}
	first.Resumes = 1
	prev := TaskTurn{Machine: "box", Session: "s1", State: Placeholder, Placeholder: first}
	if next := nextPlaceholderStreak(nil, prev, row, at.Add(time.Minute)); next.Count != 2 || next.Resumes != 1 || !next.Since.Equal(at) {
		t.Fatalf("consecutive = %+v", next)
	}
	done := prev
	done.State = Done
	if next := nextPlaceholderStreak(nil, done, row, at.Add(time.Minute)); next.Count != 1 || next.Resumes != 0 {
		t.Fatalf("a real turn in between kept the streak: %+v", next)
	}
	other := prev
	other.Session = "s2"
	if next := nextPlaceholderStreak(nil, other, row, at.Add(time.Minute)); next.Count != 1 || next.Resumes != 0 {
		t.Fatalf("another session's streak counted: %+v", next)
	}
	reopened := at.Add(30 * time.Second)
	if next := nextPlaceholderStreak(&reopened, prev, row, at.Add(time.Minute)); next.Count != 1 || next.Resumes != 0 {
		t.Fatalf("a reopened task kept the old streak: %+v", next)
	}
}
