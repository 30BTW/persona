package serve

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/connector"
)

func TestCallFromOmitsInternalCallerRoles(t *testing.T) {
	ctx := connector.WithCallContext(context.Background(), connector.CallContext{
		ConversationID: "lead-1",
		CallerRoles:    []string{"main", "leader", "leader:lead-1"},
	})
	raw, err := json.Marshal(CallFromContext(ctx))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("caller_roles")) || bytes.Contains(raw, []byte("leader:lead-1")) {
		t.Fatalf("extension-facing call context carried internal roles: %s", raw)
	}
	var from CallFrom
	if err := json.Unmarshal(raw, &from); err != nil {
		t.Fatal(err)
	}
	back, ok := connector.CallContextOf(from.context(context.Background()))
	if !ok || back.ConversationID != "lead-1" || len(back.CallerRoles) != 0 {
		t.Fatalf("connector-side context = %+v, ok=%v; roles must stay internal", back, ok)
	}
}
