package feed

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The words of an event are told to the extensions unless they name a to-do they are not shown.
func TestTextToldNamesNoTodoAnExtensionIsNotShown(t *testing.T) {
	h := &fakeHost{FakeBase: platformtest.NewBase(t), hiddenTodos: map[string]bool{"todo_apart": true, "todo_open": false, "todo_spaced": true},
		titles: map[string]string{"todo_apart": "Plan a gift", "todo_open": "Plan a trip", "todo_untold": "Water the plants", "todo_spaced": "Mend  the\nfence"}}
	card := func(id, tool, summary, input string) proto.Interaction {
		return proto.Interaction{ID: id, Kind: proto.IxPermission, ToolName: tool, Summary: summary, ToolInput: json.RawMessage(input)}
	}
	h.pending = []proto.Interaction{
		card("ix_apart", "todo_delete", "Delete “Plan a gift”", `{"id":"todo_apart"}`),
		card("ix_open", "todo_delete", "Delete “Plan a trip”", `{"id":"todo_open"}`),
		card("ix_untold", "todo_delete", "Delete “Water the plants”", `{"id":"todo_untold"}`),
		card("ix_agent", "Bash", "Write “Plan a gift” down", `{"command":"true"}`),
	}
	s := New(h)
	for _, c := range []struct {
		name, text, card string
		told             bool
	}{
		{"of none", "Fix the build", "", true},
		{"the title of one it is shown", "Plan a trip", "", true},
		{"the title of one it is not", "Plan a gift", "", false},
		{"a sentence with it", "Reminder: Plan a gift", "", false},
		{"its id", "todo_apart is done", "", false},
		{"one that cannot be told yet", "Water the plants", "", false},
		{"what the assistant asks about one it is shown", h.pending[1].Summary, "ix_open", true},
		{"what the assistant asks about one it is not", h.pending[0].Summary, "ix_apart", false},
		{"what the assistant asks about one that cannot be told yet", h.pending[2].Summary, "ix_untold", false},
		{"an Agent's own words, as the pending card has them", h.pending[3].Summary, "ix_agent", true},
		{"of a card that is over, whose to-do nobody knows any more", "Delete “Feed the cat”", "ix_over", false},
		{"a title with its spaces as they were typed", "Mend  the\nfence", "", false},
	} {
		got, err := s.TextTold(h.said)(t.Context(), assistantwire.ExtensionText{Text: c.text, InteractionID: wireids.InteractionID(c.card)})
		if err != nil || got.Told != c.told {
			t.Errorf("%s: told %v (%v), want %v", c.name, got.Told, err, c.told)
		}
	}
	h.todosErr = errors.New("the to-dos cannot be read")
	if got, err := s.TextTold(h.said)(t.Context(), assistantwire.ExtensionText{Text: "Fix the build"}); err == nil || got.Told {
		t.Errorf("while the to-dos cannot be read: told %v (%v)", got.Told, err)
	}
}
