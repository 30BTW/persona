// Package briefstest sets up task briefs for tests through the brief book's own operations.
//
//persona:layer testkit
package briefstest

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
)

// ReplaceRecord gives todoID a new brief whose record is the old one changed by mutate: production never rewrites a
// record, so the brief's id changes. Every to-do on the old brief moves along, in the same order.
func ReplaceRecord(t testing.TB, b *briefs.Book, h briefs.Host, todoID string, mutate func(*briefs.BriefRecord)) briefs.TaskBrief {
	t.Helper()
	old, ok := b.OfTodo(h, todoID)
	if !ok {
		t.Fatalf("task %s has no brief", todoID)
	}
	rec := old.BriefRecord
	rec.ID = ""
	mutate(&rec)
	links := b.MembersOfTodo(todoID)
	members := slices.Collect(maps.Keys(links))
	briefs.SortTodos(members, links)
	created, err := b.Create(t.Context(), h, rec, "")
	if err != nil {
		t.Fatalf("recreate brief for %s: %v", todoID, err)
	}
	for _, id := range members {
		Unlink(t, b, h, id)
		if err := b.Link(t.Context(), h, created.ID, id, links[id].Continues, links[id].Reason); err != nil {
			t.Fatalf("relink %s: %v", id, err)
		}
	}
	return created
}

// SetContinues makes todoID's link say it carries on parent. A link is written once, so it is removed first.
func SetContinues(t testing.TB, b *briefs.Book, h briefs.Host, todoID, parent string) {
	t.Helper()
	l := b.MembersOfTodo(todoID)[todoID]
	if l.Brief == "" {
		t.Fatalf("task %s has no brief link", todoID)
	}
	Unlink(t, b, h, todoID)
	if err := b.Link(t.Context(), h, l.Brief, todoID, parent, l.Reason); err != nil {
		t.Fatalf("relink %s: %v", todoID, err)
	}
}

// Unlink takes todoID off its brief.
func Unlink(t testing.TB, b *briefs.Book, h briefs.Host, todoID string) {
	t.Helper()
	if err := b.Unlink(t.Context(), h, todoID, ""); err != nil {
		t.Fatalf("unlink %s: %v", todoID, err)
	}
}

// SeedLink links todoID to brief briefID, made if there is none, as carrying on continues.
func SeedLink(t testing.TB, b *briefs.Book, h briefs.Host, todoID, briefID, continues string) {
	t.Helper()
	if _, _, ok := b.Snapshot(h, briefID); !ok {
		if _, err := b.Create(t.Context(), h, briefs.BriefRecord{ID: briefID}, ""); err != nil {
			t.Fatalf("seed brief %s: %v", briefID, err)
		}
	}
	if b.IsLinked(todoID) {
		Unlink(t, b, h, todoID)
	}
	if err := b.Link(t.Context(), h, briefID, todoID, continues, ""); err != nil {
		t.Fatalf("link %s to %s: %v", todoID, briefID, err)
	}
}

// AppendEvent adds ev to the brief's log.
func AppendEvent(t testing.TB, b *briefs.Book, h briefs.Host, briefID string, ev briefs.BriefEvent) {
	t.Helper()
	_, changed, err := b.RunScope(t.Context(), h,
		func() (briefs.TaskBrief, error) { v, _, _ := b.Snapshot(h, briefID); return v, nil },
		func(briefs.TaskBrief) (briefs.BriefEvent, bool, error) { return ev, true, nil },
		func(briefs.TaskBrief, []string) briefs.ScopeStepResult { return briefs.ScopeStepResult{} })
	if err != nil || !changed {
		t.Fatalf("append brief event: changed %v, %v", changed, err)
	}
}

// SetResult saves the brief's result.
func SetResult(t testing.TB, b *briefs.Book, h briefs.Host, briefID string, r briefs.BriefResult) {
	t.Helper()
	if _, _, err := b.SetResult(t.Context(), h, briefID, r); err != nil {
		t.Fatalf("set brief result: %v", err)
	}
}

// IDOf is the id of todoID's brief, or "".
func IDOf(b *briefs.Book, h briefs.Host, todoID string) string {
	found, _ := b.OfTodo(h, todoID)
	return found.ID
}

// SeedMany links n to-dos to briefs; every fourth one carries on the to-do before it.
func SeedMany(b *briefs.Book, h briefs.Host, n int, base time.Time) {
	ctx := context.Background()
	brief := ""
	for i := range n {
		id := fmt.Sprintf("todo_bench%06d", i)
		at := base.Add(time.Duration(i) * time.Minute)
		if i%4 == 3 {
			if err := b.Link(ctx, h, brief, id, fmt.Sprintf("todo_bench%06d", i-1), "the first agent stopped"); err != nil {
				panic(err)
			}
			continue
		}
		brief = fmt.Sprintf("brief_bench%06d", i)
		req := &briefs.BriefRequest{Text: "the login page crashes in landscape on the iPad, please fix it and add a test", At: at}
		rec := briefs.BriefRecord{ID: brief, CreatedAt: at, StartedBy: briefs.ByOwner, Conversation: "conv1", Request: req,
			Goal:     "the login page no longer crashes in landscape",
			DoneWhen: []string{"PR merged to main", "a test covers landscape"}, ExpectMinutes: 30}
		if _, err := b.Create(ctx, h, rec, id); err != nil {
			panic(err)
		}
	}
}
