package visualanswers

import (
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestClassifyViewSensitivityFailClosedAndSources(t *testing.T) {
	// Zero/unclassified context must fail closed to sensitive.
	if got := ClassifyViewSensitivity(ViewSensitivityContext{}); got != wire.ViewSensitivitySensitive {
		t.Fatalf("empty context got %q, want %q", got, wire.ViewSensitivitySensitive)
	}

	// Explicitly classified benign technical context -> non_sensitive.
	benign := ViewSensitivityContext{
		ExplicitlyClassified: true,
		Channel:              "chat",
		Sources:              []string{"public_docs"},
		ToolsUsed:            []string{"view_show"},
		Links:                []string{"https://example.com/roofline"},
	}
	if got := ClassifyViewSensitivity(benign); got != wire.ViewSensitivityNonSensitive {
		t.Fatalf("benign context got %q, want %q", got, wire.ViewSensitivityNonSensitive)
	}

	// Every sensitive category MUST force sensitive.
	sensitiveCases := []struct {
		name string
		ctx  ViewSensitivityContext
	}{
		{"feishu channel", ViewSensitivityContext{ExplicitlyClassified: true, Channel: "feishu"}},
		{"lark channel", ViewSensitivityContext{ExplicitlyClassified: true, Channel: "lark_dm"}},
		{"mail source", ViewSensitivityContext{ExplicitlyClassified: true, Sources: []string{"mail"}}},
		{"local files flag", ViewSensitivityContext{ExplicitlyClassified: true, HasLocalFiles: true}},
		{"private KB flag", ViewSensitivityContext{ExplicitlyClassified: true, HasPrivateKB: true}},
		{"credentials flag", ViewSensitivityContext{ExplicitlyClassified: true, HasCredentials: true}},
		{"personal todos flag", ViewSensitivityContext{ExplicitlyClassified: true, HasPersonalTodos: true}},
		{"lark tool", ViewSensitivityContext{ExplicitlyClassified: true, ToolsUsed: []string{"lark_messages"}}},
		{"mail tool", ViewSensitivityContext{ExplicitlyClassified: true, ToolsUsed: []string{"mail_search"}}},
		{"read_file tool", ViewSensitivityContext{ExplicitlyClassified: true, ToolsUsed: []string{"read_file"}}},
		{"kb tool", ViewSensitivityContext{ExplicitlyClassified: true, ToolsUsed: []string{"kb_get"}}},
		{"todo tool", ViewSensitivityContext{ExplicitlyClassified: true, ToolsUsed: []string{"todo_list"}}},
		{"file link", ViewSensitivityContext{ExplicitlyClassified: true, Links: []string{"persona://file/mac/%2Fetc%2Fhosts"}}},
		{"kb link", ViewSensitivityContext{ExplicitlyClassified: true, Links: []string{"persona://kb/private/notes.md"}}},
		{"task link", ViewSensitivityContext{ExplicitlyClassified: true, Links: []string{"persona://task/todo_1"}}},
	}
	for _, tc := range sensitiveCases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClassifyViewSensitivity(tc.ctx); got != wire.ViewSensitivitySensitive {
				t.Fatalf("%s: got %q, want %q", tc.name, got, wire.ViewSensitivitySensitive)
			}
		})
	}

	// View actions referencing persona://kb/... also downgrade to sensitive even if base context was non_sensitive.
	v := &wire.View{
		Fallback: "Open note",
		Sections: []wire.Section{{
			Items: []wire.Component{{
				Type:   wire.ComponentButton,
				Title:  "Open",
				Action: &wire.Action{ID: "open_note", Open: "persona://kb/private.md"},
			}},
		}},
	}
	if got := ClassifyViewSensitivityForView(v, benign); got != wire.ViewSensitivitySensitive {
		t.Fatalf("view with kb link got %q, want %q", got, wire.ViewSensitivitySensitive)
	}
}
