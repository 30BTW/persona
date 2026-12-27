package views_test

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/kernel/assembly"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/views"
)

// The drill of adding a tool (#44874): one more line in this package's table lists the tool for the assistant, keeps its
// name from the optional modules and answers its calls with the caller. No file of package assistant is touched.
func TestAToolIsAddedInItsPackageAlone(t *testing.T) {
	central := []string{"skill_import", "conversations_list"}
	before := assembly.ToolNames(central)
	defer views.AddToolForTest("view_drill", func(_ context.Context, machine, self string, args json.RawMessage) (string, error) {
		return machine + " " + self + " " + string(args), nil
	})()
	after := assembly.ToolNames(central)
	if want := slices.Insert(slices.Clone(before), len(before)-1, "view_drill"); !slices.Equal(after, want) {
		t.Fatalf("the assistant lists %v, want %v", after, want)
	}
	call := platformtest.RegisterTools(views.NewToolModule(nil))
	if text, err := call(t.Context(), "m", "s", "view_drill", `{"a":1}`); err != nil || text != `m s {"a":1}` {
		t.Fatalf("%q %v", text, err)
	}
}
