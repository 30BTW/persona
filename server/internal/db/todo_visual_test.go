package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestTodoVisualPersistenceDoesNotReviseTodo(t *testing.T) {
	d, ctx := open(t), context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := d.CreateTodo(ctx, TodoRow{ID: "visual-db", Title: "Visual", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if _, found, err := d.GetTodoVisual(ctx, "visual-db"); err != nil || found {
		t.Fatalf("empty visual = found %v, %v", found, err)
	}
	conversation := "conversation-visual"
	row := TodoVisualRow{TodoID: "visual-db", View: json.RawMessage(`{"sections":[{"items":[{"type":"markdown","text":"verified"}]}]}`),
		Summary: "Verified the result", SourceRev: now, SourceConversationID: &conversation, GeneratedBy: "agent-test", UpdatedAt: now.Add(time.Minute)}
	if err := d.UpsertTodoVisual(ctx, row); err != nil {
		t.Fatal(err)
	}
	got, found, err := d.GetTodoVisual(ctx, "visual-db")
	if err != nil || !found || got.Summary != row.Summary || got.SourceConversationID == nil || *got.SourceConversationID != conversation || got.GeneratedBy != "agent-test" {
		t.Fatalf("saved visual = %+v, %v, %v", got, found, err)
	}
	todo, err := d.GetTodo(ctx, "visual-db")
	if err != nil || !todo.UpdatedAt.Equal(now) {
		t.Fatalf("visual sidecar revised todo: %+v, %v", todo, err)
	}
	row.Summary, row.GeneratedBy, row.UpdatedAt = "Replacement", "agent-next", now.Add(2*time.Minute)
	if err := d.UpsertTodoVisual(ctx, row); err != nil {
		t.Fatal(err)
	}
	got, _, _ = d.GetTodoVisual(ctx, "visual-db")
	if got.Summary != "Replacement" || got.GeneratedBy != "agent-next" {
		t.Fatalf("upsert = %+v", got)
	}
	if err := d.UpsertTodoVisual(ctx, TodoVisualRow{TodoID: "missing-visual", View: json.RawMessage(`{"sections":[]}`), Summary: "x", SourceRev: now, GeneratedBy: "agent", UpdatedAt: now}); !errors.Is(err, ErrTodoNotFound) {
		t.Fatalf("missing todo = %v", err)
	}
}

func TestTodoVisualSourceRevisionIsMonotonicUnderConcurrency(t *testing.T) {
	d, ctx := open(t), context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := d.CreateTodo(ctx, TodoRow{ID: "visual-race", Title: "Visual", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	const writes = 16
	start := make(chan struct{})
	unexpected := make(chan error, writes)
	var wg sync.WaitGroup
	for i := 0; i < writes; i++ {
		row := TodoVisualRow{TodoID: "visual-race", View: json.RawMessage(`{"sections":[]}`), Summary: fmt.Sprintf("revision-%02d", i),
			SourceRev: now.Add(time.Duration(i) * time.Second), GeneratedBy: "agent-race", UpdatedAt: now.Add(time.Hour)}
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if err := d.UpsertTodoVisual(ctx, row); err != nil && !errors.Is(err, ErrTodoVisualSourceRevStale) {
				unexpected <- err
			}
		}()
	}
	close(start)
	wg.Wait()
	close(unexpected)
	for err := range unexpected {
		t.Errorf("concurrent visual write: %v", err)
	}
	latestRev := now.Add((writes - 1) * time.Second)
	got, found, err := d.GetTodoVisual(ctx, "visual-race")
	if err != nil || !found || !got.SourceRev.Equal(latestRev) || got.Summary != "revision-15" {
		t.Fatalf("newest revision did not win: %+v, %v, %v", got, found, err)
	}
	late := got
	late.SourceRev, late.Summary = now.Add(3*time.Second), "late stale completion"
	if err := d.UpsertTodoVisual(ctx, late); !errors.Is(err, ErrTodoVisualSourceRevStale) {
		t.Fatalf("late stale write = %v", err)
	}
	after, _, _ := d.GetTodoVisual(ctx, "visual-race")
	if !after.SourceRev.Equal(latestRev) || after.Summary != "revision-15" {
		t.Fatalf("late stale write replaced current visual: %+v", after)
	}
	refresh := after
	refresh.Summary, refresh.GeneratedBy, refresh.UpdatedAt = "same revision refresh", "agent-refresh", now.Add(2*time.Hour)
	if err := d.UpsertTodoVisual(ctx, refresh); err != nil {
		t.Fatalf("same-revision refresh: %v", err)
	}
	got, _, _ = d.GetTodoVisual(ctx, "visual-race")
	if got.Summary != "same revision refresh" || got.GeneratedBy != "agent-refresh" || !got.SourceRev.Equal(latestRev) {
		t.Fatalf("same-revision refresh = %+v", got)
	}
	todo, err := d.GetTodo(ctx, "visual-race")
	if err != nil || !todo.UpdatedAt.Equal(now) {
		t.Fatalf("visual race revised todo: %+v, %v", todo, err)
	}
}

func TestTodoVisualMigrationConstraints(t *testing.T) {
	d, ctx := open(t), context.Background()
	now := time.Now().UTC()
	if err := d.CreateTodo(ctx, TodoRow{ID: "visual-check", Title: "Visual", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct{ view, summary string }{
		"array":         {`[]`, "summary"},
		"blank summary": {`{"sections":[]}`, "  "},
		"oversize":      {`{"sections":[],"padding":"` + strings.Repeat("x", 33000) + `"}`, "summary"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := d.pool.Exec(ctx, `INSERT INTO todo_visuals(todo_id,view,summary,source_rev,generated_by,updated_at) VALUES($1,$2,$3,$4,$5,$6)`,
				"visual-check", tc.view, tc.summary, now, "agent", now)
			if err == nil {
				t.Fatal("invalid row was accepted")
			}
		})
	}
	prefix, suffix := `{"sections":[],"padding":"`, `"}`
	compact := prefix + strings.Repeat("x", 32767-len(prefix)-len(suffix)) + suffix
	if len(compact) != 32767 {
		t.Fatalf("compact fixture length = %d", len(compact))
	}
	if err := d.UpsertTodoVisual(ctx, TodoVisualRow{TodoID: "visual-check", View: json.RawMessage(compact), Summary: "summary",
		SourceRev: now, GeneratedBy: "agent", UpdatedAt: now}); !errors.Is(err, ErrInvalidTodoVisual) {
		t.Fatalf("jsonb text expansion check violation = %v", err)
	}
}
