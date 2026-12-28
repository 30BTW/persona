// Package acceptancetest puts rounds in an acceptance book as reviews, deploys, time or an older hub leave them there,
// for the tests of what asks and answers through it.
//
//persona:layer testkit
package acceptancetest

import (
	"context"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
)

const (
	// Key is the settings key of the rounds.
	Key = "assistant.acceptance"
	// PostWindow is how long a card that did not go out is tried again.
	PostWindow = 45 * time.Minute
)

// Put makes a task's round, whatever it had.
func Put(b *acceptance.Book, task string, a acceptance.Ask) {
	if old, ok := b.Ask(task); ok {
		b.DropEnded(context.Background(), map[string]time.Time{task: old.AskedAt})
	}
	if !b.Keep(context.Background(), task, a, acceptance.Task{}) {
		panic("task " + task + ": the round was not kept")
	}
}

// PutAll is Put for each of asks.
func PutAll(b *acceptance.Book, asks map[string]*acceptance.Ask) {
	for task, a := range asks {
		Put(b, task, *a)
	}
}

// Edit changes task's round, if it has one.
func Edit(b *acceptance.Book, task string, edit func(*acceptance.Ask)) {
	if a, ok := b.Ask(task); ok {
		edit(&a)
		Put(b, task, a)
	}
}

// Claim is a deploy turn asking task's owner to verify, its words still being written.
func Claim(b *acceptance.Book, task string) {
	if _, ok := b.ClaimVerification(context.Background(), task, acceptance.Task{}, true); !ok {
		panic("task " + task + ": a round stands in the way of the claim")
	}
}

// WaitsForTurn says that a goroutine under caller waits for a task's turn.
func WaitsForTurn(caller string) bool {
	buf := make([]byte, 4<<20)
	for stack := range strings.SplitSeq(string(buf[:runtime.Stack(buf, true)]), "\n\n") {
		if strings.Contains(stack, "acceptance.(*turns).begin(") && strings.Contains(stack, caller+"(") {
			return true
		}
	}
	return false
}

// Dismissal is the owner's Don't handle as the settings store it.
type Dismissal struct {
	projection.DecisionReview
	Undone bool `json:"undone,omitempty"`
}

// StoredDismissal is what st has of task's.
func StoredDismissal(t *testing.T, st interface {
	Setting(context.Context, string, any) (bool, error)
}, task string) Dismissal {
	t.Helper()
	var saved map[string]Dismissal
	if _, err := st.Setting(context.Background(), "assistant.task_review_dismissals", &saved); err != nil {
		t.Fatal(err)
	}
	return saved[task]
}
