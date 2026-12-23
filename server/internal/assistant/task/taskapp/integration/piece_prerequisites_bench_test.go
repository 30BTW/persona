package integration_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/todo/topology"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

// BenchmarkListWithGatedPieces: a list after a change of one task, with 200 tasks of which some are pieces of a request
// that are accepted in turn, each waiting for the one before it. reads-alone is how many of the pieces' prerequisites a
// list read one by one.
func BenchmarkListWithGatedPieces(b *testing.B) {
	for _, target := range []string{"/api/v1/tasks?filter=active&limit=200", "/api/v1/todos"} {
		for _, pieces := range []int{0, 10, 40, 160} {
			b.Run(fmt.Sprintf("%s/pieces=%d", strings.Trim(strings.SplitN(target, "?", 2)[0], "/api/v1"), pieces), func(b *testing.B) {
				do, store := gatedPieces(b, 200, pieces)
				do(http.MethodGet, target, "")
				var alone int32
				b.ReportAllocs()
				b.ResetTimer()
				for i := range b.N {
					b.StopTimer()
					do(http.MethodPatch, "/api/v1/todos/task_000", fmt.Sprintf(`{"title":"Title %d"}`, i))
					store.one.Store(0)
					b.StartTimer()
					do(http.MethodGet, target, "")
					alone = store.one.Load()
				}
				b.ReportMetric(float64(alone), "reads-alone")
			})
		}
	}
}

// gatedPieces is a manager with n tasks, the first one on its own and the last pieces of them pieces of one request.
func gatedPieces(b *testing.B, n, pieces int) (do func(method, target, body string), store *prerequisiteReads) {
	b.Helper()
	ctx := b.Context()
	must := func(err error) {
		b.Helper()
		if err != nil {
			b.Fatal(err)
		}
	}
	dsn := os.Getenv(dbtest.Env)
	if dsn == "" {
		b.Skip(dbtest.Env + " not set")
	}
	database, err := db.Open(ctx, dsn, db.ManagerSet)
	must(err)
	b.Cleanup(database.Close)
	must(database.TruncateForTest(ctx))
	store = &prerequisiteReads{Store: repositorystore.New(database)}
	at := time.Now().UTC().Truncate(time.Microsecond)
	must(database.CreateTodo(ctx, db.TodoRow{ID: "request", Title: "A request", ItemType: db.ItemTypeTask, RequireAcceptedAfter: true, CreatedAt: at, UpdatedAt: at}))
	for i := range n {
		row := db.TodoRow{ID: fmt.Sprintf("task_%03d", i), Title: "Example task", ItemType: db.ItemTypeTask, CreatedAt: at, UpdatedAt: at}
		if i >= n-pieces {
			row.PartOf = "request"
		}
		must(database.CreateTodo(ctx, row))
		if i > n-pieces {
			must(topology.Transact(ctx, store.Store, at, func(write topology.Write) error {
				return topology.SetAfter(ctx, write, row.ID, []string{fmt.Sprintf("task_%03d", i-1)}, func() string { return "blocker_" + row.ID })
			}))
		}
	}
	svc := assistant.New(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store }, Logf: func(string, ...any) {}})
	b.Cleanup(svc.Close)
	return func(method, target, body string) {
		b.Helper()
		req := httptest.NewRequestWithContext(context.WithoutCancel(ctx), method, target, strings.NewReader(body))
		req.Header.Set(w.RoleHeader, "full")
		res := httptest.NewRecorder()
		if svc.ServeHTTP(res, req); res.Code != http.StatusOK {
			b.Fatalf("%s %s: %d %.300s", method, target, res.Code, res.Body)
		}
	}, store
}
