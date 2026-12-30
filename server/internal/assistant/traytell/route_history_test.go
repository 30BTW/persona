package traytell

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

func routeRow(id, title string, at time.Time) db.TaskPlanRow {
	tasks, _ := json.Marshal([]map[string]string{{"title": title, "todo_id": "item", "prompt": strings.Repeat("x", 32768), "notes": "notes", "evidence": "proof", "worktree": "checkout"}})
	return db.TaskPlanRow{ID: id, State: "started", CreatedAt: at, Tasks: tasks}
}

func TestRouteHistoryRefreshesOnlyChangedIDs(t *testing.T) {
	owner := new(int)
	now := time.Now().UTC()
	rows := []db.TaskPlanRow{routeRow("old", "First", now), routeRow("recent", "Second", now.Add(time.Second))}
	windows, patches := 0, 0
	window := func(context.Context, time.Time, int) ([]db.TaskPlanRow, error) { windows++; return rows, nil }
	byID := func(_ context.Context, ids []string) ([]db.TaskPlanRow, error) {
		patches++
		if !slices.Equal(ids, []string{"old"}) {
			t.Fatalf("unexpected refresh %q", ids)
		}
		return rows[:1], nil
	}
	read := func() []*Route {
		got, err := RouteHistory(t.Context(), owner, now, 5000, window, byID, DecodeRoute)
		if err != nil || len(got) != 2 {
			t.Fatalf("history %v, %v", got, err)
		}
		return got
	}
	first := read()
	if first[0].cost() > 512 || first[0].tasks[0].TodoID != "item" {
		t.Fatal("route retained payload or lost binding")
	}
	rows[0] = routeRow("old", "Updated", now)
	rows[0].UpdatedAt = now.Add(time.Minute)
	InvalidatePlan("old")
	InvalidatePlan("old")
	second := read()
	if second[0] != first[1] || second[1].TaskTitle(0) != "Updated" || read()[1] != second[1] || windows != 1 || patches != 1 {
		t.Fatalf("windows %d patches %d", windows, patches)
	}
}

func TestRouteBudgetAndExactFallback(t *testing.T) {
	if historyBudget != 8<<20 {
		t.Fatal("unexpected route budget")
	}
	at := time.Now().UTC()
	rows := []db.TaskPlanRow{routeRow("old", strings.Repeat("a", 5<<20), at), routeRow("new", strings.Repeat("b", 4<<20), at.Add(time.Second))}
	owner := new(int)
	got, err := RouteHistory(t.Context(), owner, at, 5000, func(context.Context, time.Time, int) ([]db.TaskPlanRow, error) { return rows, nil }, nil, DecodeRoute)
	if err != nil || len(got) != 2 || got[0].id != "new" || !got[1].partial {
		t.Fatalf("expected newest route and partial flag, got %d, %v", len(got), err)
	}
	cache.Lock()
	charge := cache.owners[owner].history.bytes
	cache.Unlock()
	if charge < 4<<20 || charge > 8<<20 {
		t.Fatalf("charged %d bytes", charge)
	}
	ambiguous := errors.New("ambiguous")
	_, _, err = FindAssignment(t.Context(), "item", "", false, nil, nil,
		func(context.Context) ([]*Route, error) { return got, nil }, 5000,
		func(context.Context, string) ([]*Route, error) { return []*Route{DecodeRoute(rows[0]), got[0]}, nil },
		(*Route).Started, (*Route).Each, ambiguous, func(r *Route) *Route { return r })
	if !errors.Is(err, ambiguous) {
		t.Fatalf("eviction hid a second binding: %v", err)
	}
}

func TestRouteWriteFencesInFlightHistory(t *testing.T) {
	owner := new(int)
	at := time.Now()
	started, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	load := func(title string) string {
		got, err := RouteHistory(t.Context(), owner, at, 5000, func(context.Context, time.Time, int) ([]db.TaskPlanRow, error) {
			if title == "Before" {
				close(started)
				<-release
			}
			return []db.TaskPlanRow{routeRow("plan", title, at)}, nil
		}, nil, DecodeRoute)
		if err != nil || len(got) != 1 {
			t.Errorf("read failed %v", err)
			return ""
		}
		return got[0].TaskTitle(0)
	}
	go func() { defer close(done); load("Before") }()
	<-started
	InvalidatePlan("plan")
	fresh := load("After")
	close(release)
	<-done
	if fresh != "After" || load("Unexpected reload") != "After" {
		t.Fatal("late flight overwrote the newer projection")
	}
}

func BenchmarkDecodeRoute(b *testing.B) {
	row := routeRow("plan", "Example", time.Now())
	b.ReportAllocs()
	for b.Loop() {
		DecodeRoute(row)
	}
}
