package toolscope

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/exttools"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/codemode"
	"github.com/nwverse/persona/server/internal/connector"
)

func TestCodeModeUsesOnlyDelegatedVisibleReads(t *testing.T) {
	ctx := t.Context()
	a, f := setup()
	grant, err := a.Grant(ctx, "node", "main", true, []byte(`{"tools":["docs_find","chat_messages","chat_search"],"chat_scope":{"allowed_chats":["one"]}}`))
	if err != nil {
		t.Fatal(err)
	}
	f.save("worker", "task", "", grant)
	visible := a.Append(ctx, "node", "worker", nil)
	if len(visible) != 3 {
		t.Fatalf("visible reads: %+v", visible)
	}
	project := func(denied []string) bool {
		decision := assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityCheck, Denylist: denied}
		out := map[string]any{}
		tools := decision.Filter(a.Append(ctx, "node", "worker", nil), func(name string) string { return name })
		exttools.DiscoveryToolsWithLevel(out, tools, f, codemode.LevelPrimary, false, false, "", func() bool { return true })
		return out[exttools.CodeModeLevelWireKey] == codemode.LevelRead
	}
	if !project(nil) || project([]string{"docs_find"}) {
		t.Fatal("visibility filtering was not applied to worker admission")
	}
	call, ok := a.ForCall(ctx, "node", "worker", "chat_messages", false)
	if !ok || !connector.VerifyDelegation(call, "node", "worker", "chat_messages") {
		t.Fatal("delegated read was not authorized for the original worker")
	}
	if _, ok := a.ForCall(ctx, "node", "worker", "hidden_read", false); ok {
		t.Fatal("worker acquired a read outside its grant")
	}
	if _, ok := a.ForCall(ctx, "node", "worker", "chat_send", false); ok {
		t.Fatal("worker acquired a write")
	}
	f.closed = true
	if project(nil) || connector.VerifyDelegation(call, "node", "worker", "chat_messages") {
		t.Fatal("revoking custody retained worker execution access")
	}
}
