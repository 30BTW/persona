package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func connectorEnvelope(t *testing.T, a *app, method, raw string) (any, error) {
	t.Helper()
	return a.connector(t.Context(), method, json.RawMessage(raw))
}

// Encoding/json matches keys case-insensitively through unicode.SimpleFold;
// an exact schema must reject aliases and duplicates instead of shadowing.
func TestToolArgsRejectCaseFoldedAndDuplicateKeys(t *testing.T) {
	f := newFakeDEV(t)
	a := f.app()

	if _, err := a.callTool(t.Context(), "devto_articles", json.RawMessage(`{"Tag":"go"}`)); err == nil {
		t.Fatal("accepted case-folded key Tag")
	}
	if _, err := a.callTool(t.Context(), "devto_articles", json.RawMessage(`{"page":1,"Page":2}`)); err == nil {
		t.Fatal("accepted two keys folding to the same schema field")
	}
	if _, err := a.callTool(t.Context(), "devto_articles", json.RawMessage(`{"tag":"go","tag":"rust"}`)); err == nil {
		t.Fatal("accepted duplicate tag key")
	}
	if _, err := a.callTool(t.Context(), "devto_read", json.RawMessage(`{"id":101,"ID":101}`)); err == nil {
		t.Fatal("accepted case-folded id key")
	}
}

func TestToolArgsRejectInvalidUTF8(t *testing.T) {
	f := newFakeDEV(t)
	a := f.app()
	raw := json.RawMessage("{\"tag\":\"go\xff\"}")
	if _, err := a.callTool(t.Context(), "devto_articles", raw); err == nil {
		t.Fatal("accepted invalid UTF-8 argument bytes")
	}
}

func TestToolArgsRejectControlAndBiDi(t *testing.T) {
	f := newFakeDEV(t)
	a := f.app()
	for name, raw := range map[string]json.RawMessage{
		"bidi override in query": json.RawMessage(`{"query":"safe\u202ehacked"}`),
		"arabic mark in query":   json.RawMessage(`{"query":"safe\u061chacked"}`),
		"control in query":       json.RawMessage("{\"query\":\"safe\\u0000hacked\"}"),
		"newline in tag":         json.RawMessage("{\"tag\":\"go\\nhack\"}"),
	} {
		if _, err := a.callTool(t.Context(), "devto_articles", raw); err == nil {
			t.Fatalf("%s was accepted", name)
		}
	}

	// Ordinary spaces and CJK text remain allowed.
	if _, err := a.callTool(t.Context(), "devto_articles", json.RawMessage(`{"query":"react hooks"}`)); err != nil {
		t.Fatalf("ordinary spaced query rejected: %v", err)
	}

	// The search action and persisted state enforce the same rule.
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "search", Values: map[string]string{"q": "evil\u202e"},
	}}); err == nil {
		t.Fatal("search action accepted BiDi text")
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{
		State: ext.EncodeState(pageState{Query: "bad\u0000"}),
	}}); err == nil {
		t.Fatal("page state accepted control character in query")
	}
}

func TestConnectorEnvelopeExactKnownKeysAndAdditiveFields(t *testing.T) {
	f := newFakeDEV(t)
	a := f.app()

	// Known keys must keep exact spelling.
	if _, err := connectorEnvelope(t, a, "tools.call", `{"NAME":"devto_articles","args":{}}`); err == nil {
		t.Fatal("connector accepted case-folded known key NAME")
	}
	if _, err := connectorEnvelope(t, a, "tools.call", `{"name":"devto_articles","name":"devto_read","args":{"id":101}}`); err == nil {
		t.Fatal("connector accepted duplicate name key")
	}
	if _, err := connectorEnvelope(t, a, "status", "{\"name\":\"x\xff\"}"); err == nil {
		t.Fatal("connector accepted invalid UTF-8")
	}

	// Additive hub fields are tolerated; empty and null envelopes are fine.
	for _, raw := range []string{
		`{"name":"devto_articles","args":{},"request_id":"req-1"}`,
		``,
		`null`,
	} {
		if _, err := connectorEnvelope(t, a, "status", raw); err != nil {
			t.Fatalf("envelope %q rejected: %v", raw, err)
		}
	}
}

func TestArticleArgumentsDecodeUnderscoreKeysAndFilter(t *testing.T) {
	f := newFakeDEV(t)
	a := f.app()

	// Every documented argument must decode through the exact schema; the
	// underscore key previously failed DisallowUnknownFields without a tag.
	text, err := a.callTool(t.Context(), "devto_articles", json.RawMessage(
		`{"tag":"programming","query":"calmer","min_reactions":10,"page":1,"limit":20}`))
	if err != nil {
		t.Fatalf("full article arguments rejected: %v", err)
	}
	if !strings.Contains(text, "calmer reading") {
		t.Fatalf("expected the matching high-reaction article: %s", text)
	}
	if strings.Contains(text, "Other topic") {
		t.Fatalf("min_reactions=10 did not filter the zero-reaction article: %s", text)
	}

	// The minimum-reactions filter alone is what the caller controls.
	text, err = a.callTool(t.Context(), "devto_articles", json.RawMessage(`{"min_reactions":10}`))
	if err != nil {
		t.Fatalf("min_reactions argument rejected: %v", err)
	}
	if strings.Contains(text, "Other topic") || !strings.Contains(text, "calmer reading") {
		t.Fatalf("min_reactions filter not applied: %s", text)
	}
}

func TestReadArgumentsDecodeID(t *testing.T) {
	f := newFakeDEV(t)
	a := f.app()
	text, err := a.callTool(t.Context(), "devto_read", json.RawMessage(`{"id":101}`))
	if err != nil {
		t.Fatalf("id argument rejected: %v", err)
	}
	if !strings.Contains(text, "Useful context") {
		t.Fatalf("article body missing: %s", text)
	}
}
