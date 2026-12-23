package permconfirm_test

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

type rowsVersion struct{ version string }

func (v *rowsVersion) TodoListSourceVersion(context.Context) (string, error) { return v.version, nil }

// A list that is checked and then built anew asks for a decision's offer once, but again when the first answer may be a
// failure: no offer, or a launch that could not be checked.
func TestOfferOfAListIsAskedForOnceUnlessItFailed(t *testing.T) {
	options := []assistantwire.TodoDecisionOption{{Label: "Repair", ExecutionPermission: &assistantwire.TodoExecutionPermission{Workspace: "/code/app"}}}
	for _, tc := range []struct {
		name  string
		offer *assistantwire.TodoExecutionPermission
		asked int
	}{
		{"an offer", &assistantwire.TodoExecutionPermission{Source: "role", Workspace: "/code/app"}, 1},
		{"a launch without an explicit mode", &assistantwire.TodoExecutionPermission{Source: "native", Reason: "unverified", Workspace: "/code/app"}, 1},
		{"no offer", nil, 2},
		{"a launch that could not be checked", &assistantwire.TodoExecutionPermission{Source: "device", Reason: "unverified", Workspace: "/code/app"}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows, asked := &rowsVersion{"1"}, 0
			source := todolist.NewSource(rows, false, time.Now, func() todolist.Version { return todolist.NewVersion(1, 1, 1, "") })
			word := func(ctx context.Context) []assistantwire.TodoDecisionOption {
				return permconfirm.RefreshAskOptionOffers(ctx, "todo_1", options, func() *assistantwire.TodoExecutionPermission { asked++; return tc.offer })
			}
			var list todolist.Projection[string]
			read := func() {
				t.Helper()
				if _, err := list.Read(t.Context(), source, "", func(ctx context.Context) (string, error) {
					worded := word(ctx)
					todolist.ObserveInput(ctx, worded, word)
					return worded[0].ExecutionPermission.Source, nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			read()
			rows.version, asked = "2", 0 // a row changed: the list is checked, then built anew
			if read(); asked != tc.asked {
				t.Errorf("asked for the offer %d times, want %d", asked, tc.asked)
			}
		})
	}
}
