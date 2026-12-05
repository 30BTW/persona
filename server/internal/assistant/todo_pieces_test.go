//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/nwverse/persona/server/internal/db"
)

// A request in pieces (todo_pieces.go): part_of and after are written by todo_create, todo_update, task_plan and the
// apps' PATCH, checked by the manager, kept in the store, and a piece the conversation recorded is the one its task_plan
// later runs an Agent on. Ids and titles are placeholders.

func pieceRefused(t *testing.T, s *Service, self, name string, args map[string]any, want string) {
	t.Helper()
	out, err := runJSON(t, s, self, name, args)
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("%s %v: got %q, %v; want an error with %q", name, args, out, err, want)
	}
}

func TestTodoPiecesTools(t *testing.T) {
	todoStores(t, func(t *testing.T, e *todoEnv, _ *db.DB) {
		s := e.s
		pieceTool(t, s, "conv1", "todo_create", map[string]any{"title": "Search page"})
		root := mustTodo(t, s, "Search page")
		if root.PartOf != "" || len(root.After) != 0 || root.Origin != "" {
			t.Fatalf("a plain to-do: %+v", root)
		}

		// A piece the conversation will hand out is its own (task_plan's todo_id can run an Agent on it).
		out := pieceTool(t, s, "conv1", "todo_create", map[string]any{"title": "API fields", "part_of": " " + root.ID + " "})
		api := mustTodo(t, s, "API fields")
		if api.PartOf != root.ID || api.Origin != "conv1" || api.Supervision != nil || len(api.Agents) != 0 {
			t.Fatalf("the piece: %+v", api)
		}
		if !strings.Contains(out, "todo_id "+api.ID) || !strings.Contains(out, "(piece of "+root.ID+")") {
			t.Fatalf("the answer: %s", out)
		}
		if _, err := s.reusableTodo(context.Background(), "conv1", api.ID, false); err != nil {
			t.Fatalf("its own conversation can't run an Agent on it: %v", err)
		}
		out = pieceTool(t, s, "conv1", "todo_create", map[string]any{"title": "Front end", "part_of": root.ID, "after": []string{api.ID, " ", api.ID}})
		front := mustTodo(t, s, "Front end")
		if front.PartOf != root.ID || !slices.Equal(front.After, []string{api.ID}) || !strings.Contains(out, "after "+api.ID+")") {
			t.Fatalf("after, cleaned: %+v %s", front, out)
		}
		pieceTool(t, s, "conv1", "todo_create", map[string]any{"title": "Tests", "part_of": root.ID, "after": []string{front.ID}})
		tests := mustTodo(t, s, "Tests")

		// What the manager refuses.
		pieceRefused(t, s, "conv1", "todo_create", map[string]any{"title": "x", "part_of": "todo_nope"}, `no to-do "todo_nope"`)
		pieceRefused(t, s, "conv1", "todo_create", map[string]any{"title": "x", "part_of": api.ID}, "is itself a piece of")
		pieceRefused(t, s, "conv1", "todo_create", map[string]any{"title": "x", "after": []string{api.ID}}, "give part_of too")
		pieceRefused(t, s, "conv1", "todo_create", map[string]any{"title": "x", "part_of": root.ID, "after": []string{root.ID}}, "not a piece of the same request")
		pieceRefused(t, s, "conv1", "todo_create", map[string]any{"title": "x", "part_of": root.ID, "after": "todo_a"}, "a list of to-do ids")
		pieceRefused(t, s, "conv1", "todo_update", map[string]any{"id": api.ID, "part_of": api.ID}, "the to-do itself")
		pieceRefused(t, s, "conv1", "todo_update", map[string]any{"id": api.ID, "after": []string{api.ID}}, "the to-do itself")
		pieceRefused(t, s, "conv1", "todo_update", map[string]any{"id": api.ID, "after": []string{tests.ID}}, "already waits for this to-do")
		pieceTool(t, s, "conv1", "todo_create", map[string]any{"title": "Another request"})
		other := mustTodo(t, s, "Another request")
		pieceRefused(t, s, "conv1", "todo_update", map[string]any{"id": root.ID, "part_of": other.ID}, "is a request with pieces")

		// Changing the request clears what it waited for; [] and "" clear them.
		pieceTool(t, s, "conv1", "todo_update", map[string]any{"id": tests.ID, "after": []string{front.ID, api.ID}})
		if got := mustTodo(t, s, "Tests"); !slices.Equal(got.After, []string{front.ID, api.ID}) {
			t.Fatalf("after replaced: %+v", got.After)
		}
		pieceTool(t, s, "conv1", "todo_update", map[string]any{"id": tests.ID, "after": []string{}})
		if got := mustTodo(t, s, "Tests"); got.PartOf != root.ID || len(got.After) != 0 {
			t.Fatalf("after cleared: %+v", got)
		}
		pieceTool(t, s, "conv1", "todo_update", map[string]any{"id": front.ID, "part_of": other.ID})
		if got := mustTodo(t, s, "Front end"); got.PartOf != other.ID || len(got.After) != 0 {
			t.Fatalf("moved to another request: %+v", got)
		}
		pieceTool(t, s, "conv1", "todo_update", map[string]any{"id": front.ID, "part_of": ""})
		if got := mustTodo(t, s, "Front end"); got.PartOf != "" || len(got.After) != 0 {
			t.Fatalf("no longer a piece: %+v", got)
		}

		// Read back as the store keeps them (a restart reads them again).
		pieceTool(t, s, "conv1", "todo_update", map[string]any{"id": tests.ID, "after": []string{api.ID}})
		reloadTodos(t, s)
		if got := mustTodo(t, s, "Tests"); got.PartOf != root.ID || !slices.Equal(got.After, []string{api.ID}) {
			t.Fatalf("after a reload: %+v", got)
		}
	})
}

func TestTodoPiecesAPI(t *testing.T) {
	todoStores(t, func(t *testing.T, e *todoEnv, _ *db.DB) {
		send := func(method, path, body string) Todo {
			var res struct{ Todo Todo }
			_ = json.Unmarshal(e.must(method, path, body).Body.Bytes(), &res)
			return res.Todo
		}
		root := send("POST", "/api/v1/todos", `{"title":"Move house"}`)
		a := send("POST", "/api/v1/todos", `{"title":"Book the van"}`)
		b := send("POST", "/api/v1/todos", `{"title":"Pack the kitchen"}`)
		if got := send("PATCH", "/api/v1/todos/"+a.ID, `{"part_of":"`+root.ID+`"}`); got.PartOf != root.ID {
			t.Fatalf("part_of: %+v", got)
		}
		got := send("PATCH", "/api/v1/todos/"+b.ID, `{"part_of":"`+root.ID+`","after":["`+a.ID+`"]}`)
		if got.PartOf != root.ID || !slices.Equal(got.After, []string{a.ID}) {
			t.Fatalf("after: %+v", got)
		}
		// The list carries them; a to-do that is no piece carries neither.
		var list struct{ Todos []map[string]any }
		_ = json.Unmarshal(e.must("GET", "/api/v1/todos", "").Body.Bytes(), &list)
		for _, td := range list.Todos {
			_, hasPart := td["part_of"]
			_, hasAfter := td["after"]
			switch td["id"] {
			case root.ID:
				if hasPart || hasAfter {
					t.Fatalf("the root: %v", td)
				}
			case b.ID:
				if td["part_of"] != root.ID || !hasAfter {
					t.Fatalf("the piece: %v", td)
				}
			}
		}
		for _, body := range []string{`{"part_of":"todo_nope"}`, `{"after":["` + a.ID + `"]}`, `{"part_of":7}`, `{"part_of":"` + b.ID + `"}`} {
			if w := e.do("PATCH", "/api/v1/todos/"+root.ID, body); w.Code != http.StatusBadRequest {
				t.Errorf("%s: %d %s", body, w.Code, w.Body)
			}
		}
		if w := e.do("PATCH", "/api/v1/todos/"+a.ID, `{"after":["`+b.ID+`"]}`); w.Code != http.StatusBadRequest {
			t.Errorf("a cycle: %d %s", w.Code, w.Body)
		}
		if got := send("PATCH", "/api/v1/todos/"+b.ID, `{"part_of":null}`); got.PartOf != "" || len(got.After) != 0 {
			t.Fatalf("cleared: %+v", got)
		}
	})
}

// A task_plan task names its place in a request; the to-do it starts on carries it, whether new or a piece recorded
// before (todo_id), and the recorded piece keeps its id.
func TestTaskPlanPieces(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _ := readonlyTaskService(t)
		setTodosV2Enabled(t, s, false)
		ctx := context.Background()
		pieceTool(t, s, "conv1", "todo_create", map[string]any{"title": "Search page"})
		root := mustTodo(t, s, "Search page")
		pieceTool(t, s, "conv1", "todo_create", map[string]any{"title": "API fields", "part_of": root.ID})
		api := mustTodo(t, s, "API fields")

		bad := readonlyTestTask("")
		bad.PartOf = api.ID
		if _, err := s.toolTaskPlan(ctx, "conv1", readonlyTaskArgs(t, bad)); err == nil || !strings.Contains(err.Error(), "task 1: part_of") {
			t.Fatalf("a piece of a piece: %v", err)
		}

		task := readonlyTestTask("")
		task.Title, task.PartOf, task.After = "Back end", root.ID, []string{api.ID}
		if _, err := s.toolTaskPlan(ctx, "conv1", readonlyTaskArgs(t, task)); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		back := mustTodo(t, s, "Back end")
		if back.PartOf != root.ID || !slices.Equal(back.After, []string{api.ID}) || len(back.Agents) != 1 {
			t.Fatalf("the new task's to-do: %+v", back)
		}

		// The recorded piece's turn: its task runs on it, keeping its id and its links.
		run := readonlyTestTask("")
		run.Title = "API fields"
		type withTodo struct {
			PlanTask
			TodoID string `json:"todo_id"`
		}
		args, _ := json.Marshal(map[string]any{"tasks": []withTodo{{PlanTask: run, TodoID: api.ID}}})
		if _, err := s.toolTaskPlan(ctx, "conv1", args); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		got, _ := s.todoNow(api.ID)
		if got.PartOf != root.ID || len(got.Agents) != 1 {
			t.Fatalf("the recorded piece: %+v", got)
		}
		s.todos.mu.RLock()
		n := len(s.todos.todos)
		s.todos.mu.RUnlock()
		if n != 3 {
			t.Fatalf("%d to-dos, want the request, the API fields and the back end (no second to-do for the API fields)", n)
		}
	})
}

// A piece that changes its request (todo_update part_of to another request, or "" to clear it) while a sibling's after
// names it is refused, naming the sibling: otherwise the sibling waits for a piece of another request, which after
// never names (docs/assistant/todos.md "Requests in pieces"). Every combination of the piece's place, its own after,
// who waits for it and the edit goes through the real tools (and the apps' PATCH), in memory and in the store, and
// after each one every after still names pieces of its own request. Ids and titles are placeholders.

// afterInOwnRequest fails t when some to-do's after names a to-do that is not a piece of the same request, as memory
// has them and, reloaded, as the store does.
func afterInOwnRequest(t *testing.T, s *Service) {
	t.Helper()
	check := func(where string) {
		t.Helper()
		s.todos.mu.RLock()
		defer s.todos.mu.RUnlock()
		for _, td := range s.todos.todos {
			for _, a := range td.After {
				if other, ok := s.todos.todos[a]; ok && (td.PartOf == "" || other.PartOf != td.PartOf) {
					t.Fatalf("%s: %s (piece of %q) waits for %s (piece of %q)", where, td.ID, td.PartOf, a, other.PartOf)
				}
			}
		}
	}
	check("memory")
	reloadTodos(t, s)
	check("after a reload")
}

func TestTodoPiecesMoveWithWaitingSiblings(t *testing.T) {
	const absent = "-" // a field the edit leaves out
	type row struct {
		name string
		// x is where the edited to-do starts: "loose" (no piece), "R" (a piece of R) or "R after W" (a piece of R
		// waiting for its sibling W).
		x string
		// waiters: how many pieces of R wait for x (after [x]); waiterDone closes the first one first.
		waiters    int
		waiterDone bool
		// partOf and after are the edit, by name: "R", "R2", "" or absent; nil after is absent, otherwise names
		// among W (a piece of R) and W2 (a piece of R2).
		partOf string
		after  []string
		patch  bool // through the apps' PATCH instead of todo_update
		// wantErr: a refusal containing it ("waits" for the waiter refusal, which the test spells out); otherwise
		// x afterwards is a piece of wantPartOf waiting for wantAfter.
		wantErr    string
		wantPartOf string
		wantAfter  []string
	}
	rows := []row{
		// Nobody waits for x: every change of request goes through, and after follows the request.
		{name: "after cleared", x: "R after W", partOf: absent, after: []string{}, wantPartOf: "R", wantAfter: nil},
		{name: "after set", x: "R", partOf: absent, after: []string{"W"}, wantPartOf: "R", wantAfter: []string{"W"}},
		{name: "same request keeps after", x: "R after W", partOf: "R", wantPartOf: "R", wantAfter: []string{"W"}},
		{name: "moved empties after", x: "R after W", partOf: "R2", wantPartOf: "R2", wantAfter: nil},
		{name: "moved with after []", x: "R after W", partOf: "R2", after: []string{}, wantPartOf: "R2", wantAfter: nil},
		{name: "moved with after in the new request", x: "R after W", partOf: "R2", after: []string{"W2"}, wantPartOf: "R2", wantAfter: []string{"W2"}},
		{name: "moved with after in the old request", x: "R", partOf: "R2", after: []string{"W"}, wantErr: "not a piece of the same request"},
		{name: "cleared empties after", x: "R after W", partOf: "", wantPartOf: "", wantAfter: nil},
		{name: "cleared with after []", x: "R after W", partOf: "", after: []string{}, wantPartOf: "", wantAfter: nil},
		{name: "cleared with after", x: "R", partOf: "", after: []string{"W"}, wantErr: "give part_of too"},
		{name: "loose made a piece", x: "loose", partOf: "R", wantPartOf: "R", wantAfter: nil},
		{name: "loose made a piece with after", x: "loose", partOf: "R", after: []string{"W"}, wantPartOf: "R", wantAfter: []string{"W"}},
		{name: "loose cleared again", x: "loose", partOf: "", wantPartOf: "", wantAfter: nil},
		{name: "moved by PATCH", x: "R after W", partOf: "R2", patch: true, wantPartOf: "R2", wantAfter: nil},
		{name: "cleared by PATCH", x: "R after W", partOf: "", patch: true, wantPartOf: "", wantAfter: nil},

		// A sibling waits for x: x may change what it waits for and stay in R, but not leave R.
		{name: "waited for: after set", x: "R", waiters: 1, partOf: absent, after: []string{"W"}, wantPartOf: "R", wantAfter: []string{"W"}},
		{name: "waited for: after cleared", x: "R after W", waiters: 1, partOf: absent, after: []string{}, wantPartOf: "R", wantAfter: nil},
		{name: "waited for: same request", x: "R after W", waiters: 1, partOf: "R", wantPartOf: "R", wantAfter: []string{"W"}},
		{name: "waited for: moved", x: "R", waiters: 1, partOf: "R2", wantErr: "waits"},
		{name: "waited for: moved, own after", x: "R after W", waiters: 1, partOf: "R2", wantErr: "waits"},
		{name: "waited for: moved with after []", x: "R after W", waiters: 1, partOf: "R2", after: []string{}, wantErr: "waits"},
		{name: "waited for: moved with after in the new request", x: "R", waiters: 1, partOf: "R2", after: []string{"W2"}, wantErr: "waits"},
		{name: "waited for: cleared", x: "R", waiters: 1, partOf: "", wantErr: "waits"},
		{name: "waited for: cleared, own after", x: "R after W", waiters: 1, partOf: "", wantErr: "waits"},
		{name: "waited for: cleared with after []", x: "R after W", waiters: 1, partOf: "", after: []string{}, wantErr: "waits"},
		{name: "waited for by a done piece: moved", x: "R", waiters: 1, waiterDone: true, partOf: "R2", wantErr: "waits"},
		{name: "waited for by a done piece: cleared", x: "R", waiters: 1, waiterDone: true, partOf: "", wantErr: "waits"},
		{name: "waited for: moved by PATCH", x: "R", waiters: 1, partOf: "R2", patch: true, wantErr: "waits"},
		{name: "waited for: cleared by PATCH", x: "R", waiters: 1, partOf: "", patch: true, wantErr: "waits"},
		{name: "waited for by two: moved", x: "R", waiters: 2, partOf: "R2", wantErr: "waits"},
		{name: "waited for by two: cleared", x: "R after W", waiters: 2, partOf: "", wantErr: "waits"},
		{name: "waited for by two: same request", x: "R", waiters: 2, partOf: "R", after: []string{"W"}, wantPartOf: "R", wantAfter: []string{"W"}},
	}

	todoStores(t, func(t *testing.T, e *todoEnv, _ *db.DB) {
		s := e.s
		for i, c := range rows {
			t.Run(c.name, func(t *testing.T) {
				n := func(name string) string { return fmt.Sprintf("%d %s", i, name) } // titles unique per row
				create := func(name string, args map[string]any) Todo {
					args["title"] = n(name)
					pieceTool(t, s, "conv1", "todo_create", args)
					return mustTodo(t, s, n(name))
				}
				ids := map[string]string{"": ""}
				ids["R"] = create("R", map[string]any{}).ID
				ids["R2"] = create("R2", map[string]any{}).ID
				ids["W"] = create("W", map[string]any{"part_of": ids["R"]}).ID
				ids["W2"] = create("W2", map[string]any{"part_of": ids["R2"]}).ID
				var x Todo
				switch c.x {
				case "loose":
					x = create("X", map[string]any{})
				case "R":
					x = create("X", map[string]any{"part_of": ids["R"]})
				case "R after W":
					x = create("X", map[string]any{"part_of": ids["R"], "after": []string{ids["W"]}})
				default:
					t.Fatalf("x %q", c.x)
				}
				var waiters []string
				for w := range c.waiters {
					waiters = append(waiters, create(fmt.Sprintf("Y%d", w), map[string]any{"part_of": ids["R"], "after": []string{x.ID}}).ID)
				}
				if c.waiterDone {
					e.must("PATCH", "/api/v1/todos/"+waiters[0], `{"done":true}`)
				}
				names := func(syms []string) []string {
					out := make([]string, 0, len(syms))
					for _, sym := range syms {
						out = append(out, ids[sym])
					}
					return out
				}

				args := map[string]any{"id": x.ID}
				if c.partOf != absent {
					args["part_of"] = ids[c.partOf]
				}
				if c.after != nil {
					args["after"] = names(c.after)
				}
				var err error
				if c.patch {
					delete(args, "id")
					body, _ := json.Marshal(args)
					if w := e.do("PATCH", "/api/v1/todos/"+x.ID, string(body)); w.Code != http.StatusOK {
						if w.Code != http.StatusBadRequest {
							t.Fatalf("PATCH %s: %d %s", body, w.Code, w.Body)
						}
						var res struct{ Error string }
						_ = json.Unmarshal(w.Body.Bytes(), &res)
						err = errors.New(res.Error)
					}
				} else {
					_, err = runJSON(t, s, "conv1", "todo_update", args)
				}

				got, _ := s.todoNow(x.ID)
				if c.wantErr != "" {
					want := c.wantErr
					if want == "waits" {
						sorted := slices.Sorted(slices.Values(waiters))
						want = fmt.Sprintf("%q waits for this to-do", sorted[0])
						if len(sorted) == 2 {
							want = fmt.Sprintf("%q, %q wait for this to-do", sorted[0], sorted[1])
						}
					}
					if err == nil || !strings.Contains(err.Error(), want) {
						t.Fatalf("got %v; want a refusal with %q", err, want)
					}
					if got.PartOf != x.PartOf || !slices.Equal(got.After, x.After) {
						t.Fatalf("refused, yet changed: %+v, was part_of %q after %v", got, x.PartOf, x.After)
					}
				} else {
					if err != nil {
						t.Fatal(err)
					}
					if got.PartOf != ids[c.wantPartOf] || !slices.Equal(got.After, names(c.wantAfter)) {
						t.Fatalf("part_of %q after %v; want %q %v", got.PartOf, got.After, ids[c.wantPartOf], names(c.wantAfter))
					}
				}
				for _, y := range waiters {
					if yNow, _ := s.todoNow(y); yNow.PartOf != ids["R"] || !slices.Equal(yNow.After, []string{x.ID}) {
						t.Fatalf("waiter %s changed: %+v", y, yNow)
					}
				}
				afterInOwnRequest(t, s)
			})
		}
	})
}

// The way out the refusal names: take the to-do out of the waiting sibling's after, then move it (or clear it). The
// sibling can then send its own after back, and a task_plan start that would move it is left out while it is waited
// for.
func TestTodoPiecesMoveAfterTheWaitIsTaken(t *testing.T) {
	todoStores(t, func(t *testing.T, e *todoEnv, _ *db.DB) {
		s := e.s
		for _, title := range []string{"Move house", "Sell the car", "Book the van", "Pack the kitchen", "Clean the flat"} {
			pieceTool(t, s, "conv1", "todo_create", map[string]any{"title": title})
		}
		r, r2 := mustTodo(t, s, "Move house"), mustTodo(t, s, "Sell the car")
		pieceTool(t, s, "conv1", "todo_update", map[string]any{"id": mustTodo(t, s, "Book the van").ID, "part_of": r.ID})
		x := mustTodo(t, s, "Book the van")
		pieceTool(t, s, "conv1", "todo_update", map[string]any{"id": mustTodo(t, s, "Pack the kitchen").ID, "part_of": r.ID, "after": []string{x.ID}})
		y := mustTodo(t, s, "Pack the kitchen")
		pieceTool(t, s, "conv1", "todo_update", map[string]any{"id": mustTodo(t, s, "Clean the flat").ID, "part_of": r.ID})
		z := mustTodo(t, s, "Clean the flat")

		// A task started on x that would move it: the link is left out, as for any link that no longer holds.
		if out, err := s.startPieces(context.Background(), PlanTask{PartOf: r2.ID}, x); err != nil || out.PartOf != r.ID {
			t.Fatalf("a start moved a piece that is waited for: %+v", out)
		}
		pieceRefused(t, s, "conv1", "todo_update", map[string]any{"id": x.ID, "part_of": r2.ID}, fmt.Sprintf("%q waits for this to-do", y.ID))

		// Y sends its own after back with one more prerequisite: accepted, x is still its sibling.
		pieceTool(t, s, "conv1", "todo_update", map[string]any{"id": y.ID, "after": []string{x.ID, z.ID}})
		// Taken out of Y's after, x moves; Y keeps the rest.
		pieceTool(t, s, "conv1", "todo_update", map[string]any{"id": y.ID, "after": []string{z.ID}})
		pieceTool(t, s, "conv1", "todo_update", map[string]any{"id": x.ID, "part_of": r2.ID})
		if got, _ := s.todoNow(x.ID); got.PartOf != r2.ID {
			t.Fatalf("moved: %+v", got)
		}
		if got, _ := s.todoNow(y.ID); !slices.Equal(got.After, []string{z.ID}) {
			t.Fatalf("Y: %+v", got)
		}
		pieceTool(t, s, "conv1", "todo_update", map[string]any{"id": y.ID, "after": []string{z.ID}}) // its after sent back

		// The same for clearing: Z waited for by Y, refused until Y lets go.
		pieceRefused(t, s, "conv1", "todo_update", map[string]any{"id": z.ID, "part_of": ""}, fmt.Sprintf("%q waits for this to-do", y.ID))
		pieceTool(t, s, "conv1", "todo_update", map[string]any{"id": y.ID, "after": []string{}})
		pieceTool(t, s, "conv1", "todo_update", map[string]any{"id": z.ID, "part_of": ""})
		if got, _ := s.todoNow(z.ID); got.PartOf != "" || len(got.After) != 0 {
			t.Fatalf("cleared: %+v", got)
		}
		afterInOwnRequest(t, s)
	})
}

// waitingFor counts only the to-dos that would stop being siblings: one already in the request the to-do moves to (a
// link an older hub could leave) is no reason to refuse, and moving there mends it.
func TestWaitingFor(t *testing.T) {
	book := map[string]*Todo{
		"x":  {ID: "x", PartOf: "r", After: []string{"x"}},
		"y1": {ID: "y1", PartOf: "r", After: []string{"x"}},
		"y2": {ID: "y2", PartOf: "r2", After: []string{"w", "x"}},
		"w":  {ID: "w", PartOf: "r2"},
		"z":  {ID: "z", PartOf: "r"},
	}
	for _, c := range []struct {
		partOf string
		want   []string
	}{{"r2", []string{"y1"}}, {"r", []string{"y2"}}, {"", []string{"y1", "y2"}}, {"r3", []string{"y1", "y2"}}} {
		if got := waitingFor(book, "x", c.partOf); !slices.Equal(got, c.want) {
			t.Errorf("part_of %q: %v, want %v", c.partOf, got, c.want)
		}
	}
}
