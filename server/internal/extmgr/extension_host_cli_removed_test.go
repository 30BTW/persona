package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A stored manifest that still declares the withdrawn host_integrations key restores; the old extension's cli.call RPC
// is then answered as an unknown method while the other host methods still route.
func TestRestoredHostIntegrationsRecordOnlyCLICallUnknown(t *testing.T) {
	h, store := extensionTestHub(t)
	raw := `{"manifest_version":1,"id":"host-cli-old","name":"Host CLI Old","version":"1.0.0",
"engines":{"extension_protocol":1},"runtime":{"command":"bin/old"},
"host_integrations":[{"id":"lark-cli","version":">=1.0.72 <2.0.0"}]}`
	at := time.Now().UTC().Truncate(time.Microsecond)
	if err := store.PutExtension(context.Background(), extension.Record{
		ID: "host-cli-old", Source: extension.SourceInstalled, Version: "1.0.0",
		Manifest: json.RawMessage(raw), Enabled: true, InstalledAt: at, UpdatedAt: at,
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.extensions.reg.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	p := h.extensions.reg.GetExact("host-cli-old")
	if p == nil {
		t.Fatal("restored record missing from registry")
	}
	spec, err := h.extensions.specOf(context.Background(), p, &hubExtension{id: "host-cli-old"})
	if err != nil {
		t.Fatalf("specOf restored record: %v", err)
	}

	_, err = spec.Handle(context.Background(), "cli.call", json.RawMessage(`{"operation":"auth_status"}`))
	var rpcErr *rpc.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != extension.CodeUnknownMethod {
		t.Fatalf("cli.call = %v, want unknown_method rpc error", err)
	}

	// A handled in-process method must not become unknown merely because the key was dropped.
	if _, err = spec.Handle(context.Background(), "hub.context", json.RawMessage(`{}`)); err != nil {
		if errors.As(err, &rpcErr) && rpcErr.Code == extension.CodeUnknownMethod {
			t.Fatalf("hub.context was routed as unknown after restore: %v", err)
		}
	}
}
