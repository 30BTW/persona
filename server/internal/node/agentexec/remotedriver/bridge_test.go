package remotedriver

import (
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
)

func testBridgeHello(runtime string, caps Capabilities) Hello {
	return NewHello(runtime, runtime, "", runtime, caps, nil)
}

func testKey(runtime string) agentexec.AdapterKey {
	return agentexec.AdapterKey{Family: agentexec.Family(runtime), Protocol: agentexec.ProtocolCLI}
}

func requirePresent[T any](t *testing.T, table *agentexec.Table[T], key agentexec.AdapterKey, what string) T {
	t.Helper()
	v, ok := table.Lookup(key)
	if !ok {
		t.Fatalf("%s missing for %v", what, key)
	}
	return v
}

func requireAbsent[T any](t *testing.T, table *agentexec.Table[T], key agentexec.AdapterKey, what string) {
	t.Helper()
	if _, ok := table.Lookup(key); ok {
		t.Fatalf("%s still present for %v", what, key)
	}
}

// Attach publishes the descriptor and exactly the tables the hello enabled.
func TestBridgeAttachRegistersEnabledTables(t *testing.T) {
	r := &agentexec.Registry{}
	b := NewBridge(r)

	reg, err := b.Attach(newFakeConn(), testBridgeHello("e2e-bridge", Capabilities{}.WithUsage(true).WithSend(true)))
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	defer reg.Detach()
	key := testKey("e2e-bridge")

	if got := r.Descriptors.Keys(); len(got) != 1 || got[0] != key {
		t.Fatalf("descriptor keys = %v, want [%v]", got, key)
	}
	requirePresent(t, &r.Descriptors, key, "descriptor")
	requirePresent(t, &r.UsageReaders, key, "usage reader")
	requireAbsent(t, &r.ModelInvokers, key, "model invoker")
}

// A built-in-owned key is skipped table by table: the builtin stays served and
// the bridge records the skipped table instead of failing the whole hello.
func TestBridgeBuiltinKeyKeepsBuiltin(t *testing.T) {
	r := &agentexec.Registry{}
	key := testKey("claude")
	builtinDesc := agentexec.DriverDescriptor{Identity: agentexec.Identity{Family: agentexec.Family("claude"), Protocol: agentexec.ProtocolCLI}}
	if err := r.Descriptors.Register(key, builtinDesc); err != nil {
		t.Fatal(err)
	}
	if err := r.UsageReaders.Register(key, nil); err != nil { // built-in usage reader slot
		t.Fatal(err)
	}

	b := NewBridge(r)
	reg, err := b.Attach(newFakeConn(), testBridgeHello("claude", Capabilities{}.WithUsage(true).WithSend(true)))
	if err != nil {
		t.Fatalf("Attach must degrade on builtin collision, got %v", err)
	}
	defer reg.Detach()

	got := requirePresent(t, &r.Descriptors, key, "builtin descriptor")
	if got.Identity.Family != agentexec.Family("claude") {
		t.Fatalf("builtin descriptor overwritten: %+v", got.Identity)
	}
	requirePresent(t, &r.UsageReaders, key, "builtin usage reader")
	skipped := reg.SkippedTables()
	if len(skipped) != 2 {
		t.Fatalf("skipped tables = %v, want descriptors and usage_readers", skipped)
	}
	for _, name := range skipped {
		if name != "descriptors" && name != "usage_readers" {
			t.Fatalf("unexpected skipped table %q", name)
		}
	}

	if _, err := r.Descriptors.RegisterDynamic(key, agentexec.DriverDescriptor{}); !errors.Is(err, agentexec.ErrBuiltinKey) {
		t.Fatalf("RegisterDynamic on builtin key err = %v, want ErrBuiltinKey", err)
	}
}

// A reconnect occupies the same key with a newer generation. The old
// registration's late Detach is generation-checked and must not remove the new
// slot; the new Detach is what revokes it.
func TestBridgeReconnectStaleDetachKeepsNew(t *testing.T) {
	r := &agentexec.Registry{}
	b := NewBridge(r)
	key := testKey("reconnect")

	old, err := b.Attach(newFakeConn(), testBridgeHello("reconnect", Capabilities{}.WithUsage(true)))
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := b.Attach(newFakeConn(), testBridgeHello("reconnect", Capabilities{}.WithUsage(true)))
	if err != nil {
		t.Fatal(err)
	}

	old.Detach() // a late leave from the replaced connection
	if got := requirePresent(t, &r.UsageReaders, key, "usage reader after stale detach"); got != agentexec.UsageReader(fresh.Driver()) {
		t.Fatalf("the usage reader is %v, want the newer connection's", got)
	}
	requirePresent(t, &r.Descriptors, key, "descriptor after stale detach")

	fresh.Detach()
	requireAbsent(t, &r.UsageReaders, key, "usage reader after own detach")
	requireAbsent(t, &r.Descriptors, key, "descriptor after own detach")
}

// Detach is idempotent: a second call never panics or double-revokes.
func TestBridgeDetachIdempotent(t *testing.T) {
	r := &agentexec.Registry{}
	b := NewBridge(r)
	reg, err := b.Attach(newFakeConn(), testBridgeHello("idem", Capabilities{}.WithUsage(true)))
	if err != nil {
		t.Fatal(err)
	}
	reg.Detach()
	reg.Detach()
	requireAbsent(t, &r.UsageReaders, testKey("idem"), "usage reader")
}
