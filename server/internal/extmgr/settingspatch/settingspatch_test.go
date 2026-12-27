package settingspatch

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
)

func TestIsAssistantEditableObjectListWhitelist(t *testing.T) {
	maxItems := 2
	valid := func() extension.Field {
		return extension.Field{Name: "rows", Type: "array", MaxItems: &maxItems, Items: &extension.Field{Type: "object", Fields: []extension.Field{{Name: "name", Type: "string"}}}}
	}
	for _, name := range []string{"credentials", "webhooks", "api_tokens", "api_key", "token", "cookie", "password", "dsn", "webhook_url", "auth", "_id"} {
		f := valid()
		f.Items.Fields[0].Name = name
		if IsAssistantEditableObjectList(f) {
			t.Fatal(name)
		}
		if name != "_id" {
			f = valid()
			f.Name = name
			if IsAssistantEditableObjectList(f) {
				t.Fatal(name)
			}
		}
	}
	for _, typ := range []string{"object", "array", "unknown", "string", "integer", "number", "boolean"} {
		f := valid()
		f.Items.Fields[0].Type = typ
		if IsAssistantEditableObjectList(f) != (typ != "object" && typ != "array" && typ != "unknown") {
			t.Fatal(typ)
		}
	}
	for i, mutate := range []func(*extension.Field){
		func(f *extension.Field) { f.Items = nil }, func(f *extension.Field) { f.Items.Entry = true }, func(f *extension.Field) { f.Items.Fields = nil },
		func(f *extension.Field) { f.MaxItems = nil }, func(f *extension.Field) { f.MaxItems = new(int) },
		func(f *extension.Field) { f.Secret = &extension.SecretSpec{} }, func(f *extension.Field) { f.ClearsSecret = true },
		func(f *extension.Field) { f.Items.Fields[0].Secret = &extension.SecretSpec{} }, func(f *extension.Field) { f.Items.Fields[0].ClearsSecret = true },
	} {
		f := valid()
		mutate(&f)
		if IsAssistantEditableObjectList(f) {
			t.Fatal(i)
		}
	}
}

func TestNormalizeValueSpelling(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{`{"ratio":0.5}`, `{"ratio":0.5}`},
		{`{"ratio":5e-1}`, `{"ratio":0.5}`},
		{`{"ratio":2.4e4}`, `{"ratio":24000}`},
		{`[{"name":"b","id":"a"}]`, `[{"id":"a","name":"b"}]`},
		{`1e2`, `100`},
	} {
		got := NormalizeValue(json.RawMessage(tc.in))
		if string(got) != tc.want {
			t.Errorf("NormalizeValue(%s) = %s, want %s", tc.in, got, tc.want)
		}
		if again := NormalizeValue(got); string(again) != string(got) {
			t.Errorf("not idempotent: %s -> %s -> %s", tc.in, got, again)
		}
	}
}

func TestParsePatchAndPatchSettings(t *testing.T) {
	fields := []extension.Field{
		{Name: "mode", Type: "string"},
		{Name: "rows", Type: "array", Items: &extension.Field{Type: "object", Fields: []extension.Field{{Name: "id", Type: "string"}}}},
		{Name: "proxy", Type: "object", Fields: []extension.Field{{Name: "host", Type: "string"}}},
	}
	patch, err := ParsePatch(json.RawMessage(`{"mode":"a","proxy":{"host":"h"},"rows":[{"name":"b","id":"a"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	next, err := PatchSettings(fields, map[string]json.RawMessage{}, patch)
	if err != nil {
		t.Fatal(err)
	}
	if string(next["rows"]) != `[{"id":"a","name":"b"}]` {
		t.Fatalf("rows = %s", next["rows"])
	}
	if _, err := PatchSettings(fields, map[string]json.RawMessage{}, map[string]json.RawMessage{"nope": json.RawMessage(`1`)}); err == nil {
		t.Fatal("unknown field accepted")
	}
	if _, err := ParsePatch(json.RawMessage(`[1]`)); err == nil {
		t.Fatal("non-object patch accepted")
	}
}
