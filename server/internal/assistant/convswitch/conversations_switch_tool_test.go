package convswitch

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/prompts"
)

func TestConversationSwitchFreshSegmentToolSchema(t *testing.T) {
	for _, language := range []string{"", "en", "ja"} {
		tool := prompts.Tool("conversations_switch", language)
		var schema struct {
			Properties map[string]json.RawMessage `json:"properties"`
		}
		if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
			t.Fatal(err)
		}
		if _, ok := schema.Properties["fresh_segment"]; !ok {
			t.Errorf("language %q does not expose fresh_segment: %s", language, tool.InputSchema)
		}
	}
}

func TestLogicalSwitchRequestFreshSegmentExecutionResolution(t *testing.T) {
	req := LogicalSwitchRequest{OperationID: "op-1", ExpectedEpoch: 1, FreshSegment: true}
	if !req.NeedsFreshSegmentExecution() {
		t.Fatal("fresh_segment without machine/launcher should require server-first execution resolution")
	}
	cur := models.ConversationExecution{
		Machine: "server", Runtime: "agy", Channel: "agy", Launcher: "gem-agy", Model: "test-model", Effort: "high", PermissionMode: "default",
	}
	req.ApplyFreshSegmentExecution(cur)
	if req.MachineID != "server" || req.Launcher != "gem-agy" || req.Runtime != "agy" || req.Channel != "agy" ||
		req.Model != "test-model" || req.Effort != "high" || req.PermissionMode != "default" {
		t.Fatalf("ApplyFreshSegmentExecution mismatch: %+v", req)
	}
	if req.NeedsFreshSegmentExecution() {
		t.Fatal("resolved fresh_segment request should no longer require resolution")
	}
}
