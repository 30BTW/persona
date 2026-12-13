package exttools

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestCatalogDigest(t *testing.T) {
	tools := []proto.Tool{{Name: "direct"}, {Name: "folded", DeferLoading: true}}
	digest := func() string {
		t.Helper()
		d, err := CatalogDigest(tools)
		if err != nil || d == "" {
			t.Fatalf("digest %q: %v", d, err)
		}
		return d
	}
	for i := range tools {
		tools[i].InputSchema = json.RawMessage(`{"type":"integer","minimum":9007199254740992}`)
		before := digest()
		tools[i].InputSchema = json.RawMessage(`{ "minimum":9007199254740992, "type":"integer" }`)
		slices.Reverse(tools)
		if digest() != before {
			t.Fatal("ordering changed the digest")
		}
		slices.Reverse(tools)
		tools[i].InputSchema = json.RawMessage(`{"minimum":9007199254740993,"type":"integer"}`)
		if digest() == before {
			t.Fatalf("schema change missed for %s", tools[i].Name)
		}
	}
}

func TestCatalogDigestIsolatesInvalidSchema(t *testing.T) {
	tools := []proto.Tool{{Name: "ok", InputSchema: json.RawMessage(`{"type":"object"}`)}, {Name: "blank"}, {Name: "invalid", InputSchema: json.RawMessage(`{}trailing`)}}
	digest := func() string {
		d, err := CatalogDigest(tools)
		if err != nil || d == "" {
			t.Fatalf("digest %q: %v", d, err)
		}
		return d
	}
	first := digest()
	tools[1].InputSchema = json.RawMessage(" \t\n")
	if digest() != first {
		t.Fatal("blank differs from absent")
	}
	tools[2].InputSchema = json.RawMessage(`{bad`)
	if digest() == first {
		t.Fatal("malformed bytes were ignored")
	}
	wire := WireTools(tools)
	if _, err := json.Marshal(wire); err != nil || len(wire) != 2 || wire[0].Name != "ok" || wire[1].InputSchema != nil || tools[1].InputSchema == nil {
		t.Fatalf("wire tools: %+v (%v)", wire, err)
	}
}
