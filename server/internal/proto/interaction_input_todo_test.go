package proto

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/wireids"
)

// A card's tool input names a to-do in todo_id, id, ids and todo_ids where the value reads like a to-do's id. Without one the rest of
// the input is as it was, and so is the card's own.
func TestTheTodosACardsInputNames(t *testing.T) {
	for input, want := range map[string]string{
		`{"todo_id":"todo_1","command":"make","at":[{"todo_id":"todo_2"}]}`: "todo_1 todo_2",
		`{"ids":["todo_1","todo_2"],"command":"make"}`:                      "todo_1 todo_2",
		`{"id":"todo_1","todo_ids":["todo_3"],"command":"make"}`:            "todo_1 todo_3",
		`{"todo_id":"","id":"mail_1","command":"make"}`:                     "",
		`{"command":"todo_list","path":"todo_1"}`:                           "",
		`{"todo_id":"12345","command":"make"}`:                              "",
		`{"todo_id":7}`:                                                     "",
		`["todo_id"]`:                                                       "",
		`{"todo_id":`:                                                       "",
		``:                                                                  "",
	} {
		ix := Interaction{ID: "ix", ToolInput: json.RawMessage(input)}
		read := func(ix Interaction) string {
			var ids []string
			for _, id := range ix.InputTodos() {
				ids = append(ids, id.String())
			}
			slices.Sort(ids)
			return strings.Join(ids, " ")
		}
		if got := read(ix); got != want {
			t.Errorf("%s names %q, want %q", input, got, want)
		}
		all, changed := ix.WithInputTodos(func(wireids.TodoID) bool { return true })
		if changed || string(all.ToolInput) != input {
			t.Errorf("%s, all of them named, reads %s", input, all.ToolInput)
		}
		none, changed := ix.WithInputTodos(func(wireids.TodoID) bool { return false })
		if changed != (want != "") || read(none) != "" || strings.Contains(input, "make") && !strings.Contains(string(none.ToolInput), `"command":"make"`) {
			t.Errorf("%s, none of them named, reads %s", input, none.ToolInput)
		}
		if string(ix.ToolInput) != input {
			t.Errorf("%s: the card's own input is now %s", input, ix.ToolInput)
		}
	}
	long := Interaction{ToolInput: json.RawMessage(`{"id":"todo_1","n":12345678901234567890}`)}
	if got, _ := long.WithInputTodos(func(wireids.TodoID) bool { return false }); string(got.ToolInput) != `{"id":"","n":12345678901234567890}` {
		t.Errorf("a number beside it changed: %s", got.ToolInput)
	}
}

// The manager words what it asks about a to-do with the to-do's title. Such a card goes without its words, and without the title it
// gives the to-do, when it goes without the to-do. Any other card's words are its own.
func TestACardWordedWithATodosTitle(t *testing.T) {
	const words, own = "Delete “Plan a gift”", `"title":"Plan a gift"`
	for tool, about := range map[string]bool{"todo_delete": true, "todo_update": true, "task_update": true, "task_links": true, "park_watch": true, "Bash": false, "ask_user": false, "todos": false} {
		ix := Interaction{ToolName: tool, Summary: words, ToolInput: json.RawMessage(`{"id":"todo_1",` + own + `}`)}
		got, _ := ix.WithInputTodos(func(wireids.TodoID) bool { return false })
		if (got.Summary == "") != about || strings.Contains(string(got.ToolInput), own) == about || got.InputTodos() != nil {
			t.Errorf("%s: without the to-do it says %q, with %s", tool, got.Summary, got.ToolInput)
		}
		if got, changed := ix.WithInputTodos(func(wireids.TodoID) bool { return true }); changed || got.Summary != words || string(got.ToolInput) != string(ix.ToolInput) {
			t.Errorf("%s: with the to-do it says %q, with %s", tool, got.Summary, got.ToolInput)
		}
		// A card about no to-do says so, but for a watch: it is about one, which an older card does not name.
		ix.ToolInput = json.RawMessage(`{"command":"make"}`)
		if got, _ := ix.WithInputTodos(func(wireids.TodoID) bool { return true }); (got.Summary == "") != (tool == "park_watch") || string(got.ToolInput) != string(ix.ToolInput) {
			t.Errorf("%s: about no to-do it says %q, with %s", tool, got.Summary, got.ToolInput)
		}
	}
}
