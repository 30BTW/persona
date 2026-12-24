package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// versionReads counts how often a list compares its version with the database: once when the kept one holds, and at the
// start and at the end of building one that can be kept.
type versionReads struct {
	*repositorystore.Store
	n atomic.Int32
}

func (v *versionReads) TodoListSourceVersion(ctx context.Context) (string, error) {
	v.n.Add(1)
	return v.Store.TodoListSourceVersion(ctx)
}

// The reads of the task list there are: the two of a refresh of the page, a phone's, that of the pages without the
// owner-only rows, and one conversation's closed tasks.
const (
	openTasksRead   = "/api/v1/tasks?filter=active&limit=200&include=owner_rows&cards=waiting"
	closedTasksRead = "/api/v1/tasks?filter=closed&limit=20&include=owner_rows"
	phoneTasksRead  = "/api/v1/tasks?limit=200&include=owner_rows"
	plainTasksRead  = "/api/v1/tasks?filter=active&limit=200"
	chatTasksRead   = "/api/v1/tasks?filter=closed&limit=50&include=owner_rows&related_conversation_id="
)

// pushesNode is cardsNode that tells of each push that has the apps read the to-dos again.
type pushesNode struct {
	cardsNode
	sent chan struct{}
}

func (p pushesNode) Broadcast(_ context.Context, push w.Broadcast) {
	if strings.Contains(string(push.Message), `"`+string(w.TodosChanged)+`"`) {
		select {
		case p.sent <- struct{}{}:
		default:
		}
	}
}

type listReader struct {
	do     func(method, target, body, role string) *httptest.ResponseRecorder
	store  *versionReads
	pushed chan struct{}
}

// newListReader is a manager with waiting tasks that wait on the owner and working others, each with a brief, and with a
// concern and a question of the owner's, which only a list with the owner-only rows has.
func newListReader(t testing.TB, waiting, working int) listReader {
	t.Helper()
	r := listReader{pushed: make(chan struct{}, 1)}
	r.do = cardsHubOn(t, waiting, working, pushesNode{sent: r.pushed}, func(store *repositorystore.Store) assistant.Store {
		at := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
		for _, row := range []db.TodoRow{{ID: "todo_concern", Kind: db.KindConcern, Title: "An example concern"}, {ID: "todo_ask_example", Title: "An example question"}} {
			row.CreatedAt, row.UpdatedAt = at, at
			if err := store.CreateTodo(t.Context(), row); err != nil {
				t.Fatal(err)
			}
		}
		for i := range waiting + working {
			id := fmt.Sprintf("todo_%03d", i)
			raw, err := json.Marshal(map[string]any{"id": "brief_" + id, "created_at": at, "started_by": "owner", "goal": "The example works", "done_when": []string{"The example works"}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.CreateTaskBrief(t.Context(), db.TaskBriefRow{ID: "brief_" + id, Brief: raw, CreatedAt: at, UpdatedAt: at}); err != nil {
				t.Fatal(err)
			}
			if _, err := store.LinkTaskBriefTodo(t.Context(), db.TaskBriefTodoRow{TodoID: id, BriefID: "brief_" + id, LinkedAt: at}); err != nil {
				t.Fatal(err)
			}
		}
		r.store = &versionReads{Store: store}
		return r.store
	})
	return r
}

// read answers the bodies of the reads, and how many lists were built for them.
func (r listReader) read(t testing.TB, targets ...string) (bodies []string, built int) {
	t.Helper()
	for _, target := range targets {
		r.store.n.Store(0)
		res := r.do(http.MethodGet, target, "", "full")
		if res.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", target, res.Code, res.Body)
		}
		bodies = append(bodies, res.Body.String())
		if r.store.n.Load() > 1 {
			built++
		}
	}
	return bodies, built
}

// retitle changes a task and waits for the push of it, which ends the kept lists as the write itself does.
func (r listReader) retitle(t testing.TB, title string) {
	t.Helper()
	select {
	case <-r.pushed: // of an earlier write
	default:
	}
	if res := r.do(http.MethodPatch, "/api/v1/tasks/todo_003", fmt.Sprintf(`{"title":%q}`, title), "full"); res.Code != http.StatusOK {
		t.Fatalf("retitle: %d %s", res.Code, res.Body)
	}
	select {
	case <-r.pushed:
	case <-time.After(10 * time.Second):
		t.Fatal("no push came after the write")
	}
}

// A refresh of the page builds the list once at most, and not at all while nothing changed; and the page, a phone, the
// plain list and one conversation's do not make each other's be built again.
func TestReadsInTurnKeepEachOthersLists(t *testing.T) {
	r := newListReader(t, 2, 3)
	touch := func() {
		t.Helper()
		if err := r.store.Transaction(t.Context(), func(tx pgx.Tx) error { // the manager learns of it from the database alone
			_, err := tx.Exec(t.Context(), `UPDATE todos SET title = title WHERE id = 'todo_004'`)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	refresh := []string{openTasksRead, closedTasksRead}
	for _, step := range []struct {
		what   string
		before func()
		reads  []string
		built  int
	}{
		{"the first refresh", nil, refresh, 1},
		{"a refresh without a change", nil, refresh, 0},
		{"a refresh after a change here", func() { r.retitle(t, "Another title") }, refresh, 1},
		{"a refresh after another program's write", touch, refresh, 1},
		{"a phone after the page", nil, []string{phoneTasksRead}, 0},
		{"the plain list", nil, []string{plainTasksRead}, 1},
		{"one conversation's", nil, []string{chatTasksRead + "dir_example"}, 1},
		{"another one's", nil, []string{chatTasksRead + "other"}, 1},
		{"all of them again", nil, []string{openTasksRead, closedTasksRead, phoneTasksRead, plainTasksRead, chatTasksRead + "dir_example", chatTasksRead + "other"}, 0},
		{"a third conversation's, in place of the list unread for longest", nil, []string{chatTasksRead + "third"}, 1},
		{"which are the page's", nil, refresh, 1},
	} {
		if step.before != nil {
			step.before()
		}
		if _, built := r.read(t, step.reads...); built != step.built {
			t.Errorf("%s: %d lists were built, want %d", step.what, built, step.built)
		}
	}
}

// A concern and a question of the owner's are in a list with owner rows only, but the revision counts them in every list:
// so no list moves the revision that another one was built with, nor ends it.
func TestOwnerOnlyRowsKeepOneTaskRevision(t *testing.T) {
	r := newListReader(t, 2, 3)
	revision := func(target string, rows int) string {
		t.Helper()
		res := r.do(http.MethodGet, target, "", "full")
		var list w.TaskList
		if err := json.Unmarshal(res.Body.Bytes(), &list); err != nil || res.Code != http.StatusOK || len(list.Tasks) != rows {
			t.Fatalf("%s: %d with %d tasks, want %d (%v): %s", target, res.Code, len(list.Tasks), rows, err, res.Body)
		}
		return res.Header().Get(w.TaskRevisionHeader)
	}
	first := revision(phoneTasksRead, 7)
	if first == "" {
		t.Fatal("the list has no revision")
	}
	for _, next := range []struct {
		target string
		rows   int
	}{{plainTasksRead, 5}, {phoneTasksRead, 7}} {
		if got := revision(next.target, next.rows); got != first {
			t.Errorf("%s has the revision %q, the list before it %q", next.target, got, first)
		}
	}
	for _, target := range []string{"/api/v1/todos", plainTasksRead} { // whichever list was built last
		r.do(http.MethodGet, target, "", "full")
		if res := r.do(http.MethodGet, "/api/v1/tasks/revision", "", "full"); res.Header().Get(w.TaskRevisionHeader) != first {
			t.Errorf("after %s the revision is %q, want %q", target, res.Header().Get(w.TaskRevisionHeader), first)
		}
	}
}

// A read that does not ask for cards gets none, also from the list kept for the page: the tasks, counts and cursor it
// gets alone.
func TestKeptCardsAreLeftOutForWhoDidNotAsk(t *testing.T) {
	r := newListReader(t, 2, 3)
	for _, target := range []string{phoneTasksRead, closedTasksRead} {
		r.retitle(t, "A list of its own for "+target)
		alone, _ := r.read(t, target)
		r.retitle(t, "Then the page's")
		r.retitle(t, "A list of its own for "+target)
		after, built := r.read(t, openTasksRead, target)
		var page, got map[string]json.RawMessage
		if err := json.Unmarshal([]byte(after[0]), &page); err != nil || len(page["cards"]) == 0 {
			t.Fatalf("the page got no cards: %v %s", err, after[0])
		}
		if err := json.Unmarshal([]byte(after[1]), &got); err != nil || got["cards"] != nil {
			t.Errorf("%s got cards: %v %s", target, err, after[1])
		}
		if built != 1 {
			t.Errorf("%d lists were built, want one for both", built)
		}
		if withoutTimes(t, alone[0]) != withoutTimes(t, after[1]) {
			t.Errorf("%s alone: %s\nafter the page: %s", target, alone[0], after[1])
		}
	}
}

// withoutTimes is a list without what a second write of the same title moves.
func withoutTimes(t *testing.T, body string) string {
	t.Helper()
	var list w.TaskList
	if err := json.Unmarshal([]byte(body), &list); err != nil {
		t.Fatal(err)
	}
	var rows []map[string]any
	raw, _ := json.Marshal(list.Tasks)
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		delete(row, "updated_at")
	}
	raw, _ = json.Marshal([]any{rows, list.Counts, list.NextCursor})
	return string(raw)
}

// BenchmarkTaskListRefresh is a refresh of the page, two reads of the task list, with 1,000 tasks of which 30 wait on the
// owner: when nothing changed, and after a change of one task.
func BenchmarkTaskListRefresh(b *testing.B) {
	r := newListReader(b, 30, 970)
	for _, changed := range []bool{false, true} {
		b.Run(fmt.Sprintf("changed=%v", changed), func(b *testing.B) {
			r.read(b, openTasksRead, closedTasksRead)
			var built int
			b.ReportAllocs()
			b.ResetTimer()
			for i := range b.N {
				if changed {
					b.StopTimer()
					r.retitle(b, fmt.Sprintf("Title %d", i))
					b.StartTimer()
				}
				_, built = r.read(b, openTasksRead, closedTasksRead)
			}
			b.ReportMetric(float64(built), "built")
		})
	}
}

// BenchmarkPhoneTaskList is a phone's read, which asks for no cards, after a change of one task, with 1,000 tasks of
// which some wait on the owner: what building the cards for the lists it is read in turn with costs it.
func BenchmarkPhoneTaskList(b *testing.B) {
	for _, waiting := range []int{1, 10, 30, 60} {
		b.Run(fmt.Sprintf("waiting=%d", waiting), func(b *testing.B) {
			r := newListReader(b, waiting, 1000-waiting)
			r.read(b, phoneTasksRead)
			b.ReportAllocs()
			b.ResetTimer()
			for i := range b.N {
				b.StopTimer()
				r.retitle(b, fmt.Sprintf("Title %d", i))
				b.StartTimer()
				r.read(b, phoneTasksRead)
			}
		})
	}
}

// BenchmarkKeptTaskLists says what the lists the manager keeps weigh: MB-first after one list, and MB-each for each of
// two more that hold every task as well.
func BenchmarkKeptTaskLists(b *testing.B) {
	heap := func() float64 {
		var m runtime.MemStats
		runtime.GC()
		runtime.GC()
		runtime.ReadMemStats(&m)
		return float64(m.HeapAlloc) / (1 << 20)
	}
	for _, tasks := range []int{1000, 3000} {
		b.Run(fmt.Sprintf("tasks=%d", tasks), func(b *testing.B) {
			r := newListReader(b, 30, tasks-30)
			for range b.N {
				r.retitle(b, "Nothing of this is kept")
				r.read(b, chatTasksRead+"nobody") // the first read after a write lets go of the lists before it
				before := heap()
				r.read(b, openTasksRead)
				first := heap()
				r.read(b, plainTasksRead, chatTasksRead+"dir_example") // where every task is from
				all := heap()
				b.ReportMetric(first-before, "MB-first")
				b.ReportMetric((all-first)/2, "MB-each")
				runtime.KeepAlive(r)
			}
		})
	}
}
