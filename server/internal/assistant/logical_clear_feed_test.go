//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestDirectionClearFeedViewBoundary(t *testing.T) {
	ctx := t.Context()
	s, d, _ := clearTestFixture(t, proto.StatusIdle, true)
	put := func(id string) string {
		t.Helper()
		at := time.Now().UTC()
		data, err := json.Marshal(map[string]any{"fallback": id, "sections": []any{}})
		if err != nil {
			t.Fatal(err)
		}
		if err := d.CreateAssistantView(ctx, db.AssistantViewRow{ID: id, Conversation: "lead-chat", MachineID: "server", View: data, Version: 1, CreatedAt: at, UpdatedAt: at},
			db.FeedRow{ID: id + "-feed", Conversation: "lead-chat", Kind: "view", Ref: id, At: at}); err != nil {
			t.Fatal(err)
		}
		key := wire.AssistantBlockKey(id+"-item", 0)
		if _, err := d.RegisterAssistantViewBlock(ctx, db.AssistantViewBlockRow{Conversation: "lead-chat", Key: key, MachineID: "server", ItemID: id + "-item", View: data, CreatedAt: at}); err != nil {
			t.Fatal(err)
		}
		for _, target := range []string{id, key} {
			_, created, err := d.BeginAssistantViewAction(ctx, db.AssistantViewActionRow{Conversation: "lead-chat", Key: target, Action: "confirm", ClientMsgID: target + "-input", MessageID: target + "-reply", MachineID: "server", Text: "Confirm", At: at}, 1)
			if err != nil || !created {
				t.Fatalf("seed view action %s: %v (%v)", target, created, err)
			}
		}
		return key
	}
	before := put("view-before-clear")
	if status, out := clearTestPost(t, s, "lead-chat", ""); status != http.StatusOK {
		t.Fatalf("clear HTTP %d: %v", status, out)
	}
	after := put("view-after-clear")
	for _, c := range []struct{ path, want, absent, block, otherBlock string }{
		{"", "view-after-clear", "view-before-clear", after, before},
		{"?paginate=1&before_clear=1", "view-before-clear", "view-after-clear", before, after},
	} {
		status, body := conversationSwitchTestCall(t, s, http.MethodGet, "/api/v1/assistant/conversations/lead-chat/feed"+c.path, "", "")
		var snapshot struct {
			Views   map[string]json.RawMessage `json:"views"`
			Actions map[string]json.RawMessage `json:"view_actions"`
			Blocks  []string                   `json:"view_blocks"`
		}
		if err := json.Unmarshal(body, &snapshot); err != nil || status != http.StatusOK {
			t.Fatalf("feed HTTP %d: %s (%v)", status, body, err)
		}
		if len(snapshot.Actions) != 2 || snapshot.Actions[c.want] == nil || snapshot.Actions[c.block] == nil {
			t.Errorf("feed %q exposed actions from the wrong side of the boundary: %s", c.path, body)
		}
		if !strings.Contains(string(snapshot.Views[c.want]), c.want) || snapshot.Views[c.absent] != nil || len(snapshot.Blocks) != 1 || snapshot.Blocks[0] != c.block {
			t.Errorf("feed %q did not honor the clear boundary: %s (unexpected block %s)", c.path, body, c.otherBlock)
		}
	}
}
