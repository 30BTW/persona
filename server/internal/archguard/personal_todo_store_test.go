package archguard

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// personalTodoCallers are the places that know the to-do they hold is personal: whole files, or the named functions of
// a file that does other work too.
var personalTodoCallers = map[string][]string{
	"internal/assistant/modules_personal_todos.go":            nil,
	"internal/assistant/modules_personal_todo_handoff.go":     nil,
	"internal/assistant/modules_personal_todo_delegate.go":    nil,
	"internal/assistant/todo_imports.go":                      nil,
	"internal/assistant/inbox_todo.go":                        {"createTodoForInbox", "rollbackTodos"},
	"internal/assistant/task/taskapp/personal_todo_source.go": nil,
}

// sharedTodoAllowed are the shared writes these callers do make, with the reason the to-do there may be a task.
var sharedTodoAllowed = map[string]string{
	"internal/assistant/todo_imports.go: importReminders uses editTodo":                                          "an imported to-do can have become a task since",
	"internal/assistant/task/taskapp/personal_todo_source.go: readPersonalTodoSnapshot uses LockTodoMaterialsTx": "a task the personal page can schedule is handed over as itself",
}

// sharedTodoWrites are the writes and locks of a to-do that may be a task: db's own, and the manager's functions over
// them. A personal caller has a method of db.PersonalTodoStore, or the manager's function that takes one, for each.
var sharedTodoWrites = strings.Fields(`CreateTodo CreateTodoTx EditTodo EditTodoTx UpdateTodo DeleteTodo RestoreTodo
	SetTodoSomeday LockTodoTx LockTodoMaterialsTx LockTodoDueTx createPlainTodo createTodoFrom insertTodo editTodo editTodoChecked editTodoWithBlockers
	deleteTodo removeTodo restoreTodo setTodoSomeday`)

// sharedTodoCalls are the calls of sharedTodoWrites in f, within the named functions or anywhere when none are named,
// and the named functions f lacks.
func sharedTodoCalls(f *ast.File, functions []string) (calls, missing []string) {
	missing = slices.Clone(functions)
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || functions != nil && !slices.Contains(functions, fn.Name.Name) {
			continue
		}
		missing = slices.DeleteFunc(missing, func(name string) bool { return name == fn.Name.Name })
		ast.Inspect(fn, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok && slices.Contains(sharedTodoWrites, sel.Sel.Name) {
				calls = append(calls, fn.Name.Name+" uses "+sel.Sel.Name)
			}
			return true
		})
	}
	return calls, missing
}

// TestPersonalTodosUseTheirStore keeps the callers that hold a personal to-do on db.PersonalTodoStore, the one place
// the storage split (#34278) moves them from.
func TestPersonalTodosUseTheirStore(t *testing.T) {
	used := map[string]bool{}
	for file, functions := range personalTodoCallers {
		f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(serverDir, file), nil, parser.SkipObjectResolution)
		if err != nil {
			t.Error(err)
			continue
		}
		calls, missing := sharedTodoCalls(f, functions)
		for _, call := range calls {
			if key := file + ": " + call; sharedTodoAllowed[key] != "" {
				used[key] = true
				continue
			}
			t.Error(guardDiagnostic(t.Name(), file+": "+call+", which writes any to-do",
				"Call db.PersonalTodoStore, or the ...In function that takes it"))
		}
		for _, name := range missing {
			t.Error(guardDiagnostic(t.Name(), file+" has no function "+name, "Update personalTodoCallers"))
		}
	}
	for key := range sharedTodoAllowed {
		if !used[key] {
			t.Error(guardDiagnostic(t.Name(), key+" is allowed and does not happen", "Remove it from sharedTodoAllowed"))
		}
	}
}

func TestPersonalTodoStoreGuardCatchesPlantedCalls(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "planted.go", `package assistant
func (s *Service) mine() { s.editTodo(1); write := st.DeleteTodo; db.LockTodoTx(tx); s.editTodoIn(p); p.EditPersonalTodo(1) }
func (s *Service) shared() { s.removeTodo(1) }
`, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	calls, missing := sharedTodoCalls(f, []string{"mine", "gone"})
	if want := []string{"mine uses editTodo", "mine uses DeleteTodo", "mine uses LockTodoTx"}; !slices.Equal(calls, want) || !slices.Equal(missing, []string{"gone"}) {
		t.Errorf("named functions: calls %v, missing %v", calls, missing)
	}
	if calls, _ := sharedTodoCalls(f, nil); len(calls) != 4 {
		t.Errorf("whole file: calls %v", calls)
	}
}
