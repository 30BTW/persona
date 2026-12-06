package models

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestLauncherProviderFieldsAreChecked(t *testing.T) {
	ok := LauncherInput{Name: "gw", BaseURL: "https://gw.example.com", Model: "m"}
	if err := ok.Check(); err != nil {
		t.Fatal(err)
	}
	neg, bad, empty := -1, "huge", ""
	header := "no colon here"
	modelList := func(m ...proto.ProviderModel) *[]proto.ProviderModel { return &m }
	for name, in := range map[string]LauncherInput{
		"effort":         {Effort: &bad},
		"model effort":   {Models: modelList(proto.ProviderModel{ID: "a", Efforts: []string{"low", "turbo"}})},
		"default effort": {Models: modelList(proto.ProviderModel{ID: "a", Efforts: []string{"low"}, DefaultEffort: "max"})},
		"no id":          {Models: modelList(proto.ProviderModel{ID: " "})},
		"duplicate":      {Models: modelList(proto.ProviderModel{ID: "a"}, proto.ProviderModel{ID: "a"})},
		"window":         {Models: modelList(proto.ProviderModel{ID: "a", ContextWindow: -5})},
		"timeout":        {TimeoutMS: &neg},
		"compact":        {CompactWindow: &neg},
		"max context":    {MaxContext: &neg},
		"proxy":          {Proxy: &bad},
		"proxy password": {Proxy: ptr("http://user:pw-secret@127.0.0.1:7890")},
		"headers":        {Headers: &header},
		"env name":       {Env: ptr("1ST=x")},
		"env line":       {Env: ptr("FOO=1\njust words")},
		"env export":     {Env: ptr("export =1")},
		"reserved name":  {Name: "discover"},
		"url":            {BaseURL: "gw.example.com"},
	} {
		in.Name, in.BaseURL, in.Model = orStr(in.Name, ok.Name), orStr(in.BaseURL, ok.BaseURL), ok.Model
		if in.Check() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := (LauncherInput{Name: "gw", BaseURL: ok.BaseURL, Model: "m", Effort: &empty, Headers: &empty, Env: &empty}).Check(); err != nil {
		t.Fatal("empty effort / headers / env rejected:", err)
	}
	if err := (LauncherInput{Name: "gw", BaseURL: ok.BaseURL, Model: "m", Env: ptr("# a note\n\nexport HTTP_PROXY=\nno_proxy=*.example.com\nA_1='x y'\nexport\tB=1\n\uFEFFC=2 # c")}).Check(); err != nil {
		t.Fatal("a good environment rejected:", err)
	}
}

func TestCatalogLookup(t *testing.T) {
	for _, id := range []string{"claude-opus-4-8", "anthropic/claude-opus-4-8", "Claude-Opus-4-8[1m]", "claude-opus-4-8-20260101"} {
		if m, ok := CatalogModel(id); !ok || m.ContextWindow != 1000000 {
			t.Errorf("%s: %+v %v", id, m, ok)
		}
	}
	if _, ok := CatalogModel("nobody-knows"); ok {
		t.Fatal("unknown model found")
	}
	// What the gateway said wins; a [1m] id unknown to the catalog is 1M.
	if m := EnrichModel(proto.ProviderModel{ID: "glm-5.3", ContextWindow: 128000}); m.ContextWindow != 128000 || m.DefaultEffort != "high" {
		t.Fatalf("enrich: %+v", m)
	}
	if m := EnrichModel(proto.ProviderModel{ID: "own[1m]"}); m.ContextWindow != 1000000 {
		t.Fatalf("1m: %+v", m)
	}
	for id, m := range modelCatalog().ByID {
		if m.ID == "" || m.Name == "" || m.ContextWindow < 0 {
			t.Errorf("catalog %s: %+v", id, m)
		}
		for _, e := range append(append([]string{}, m.Efforts...), m.DefaultEffort) {
			if err := checkEffort("model", id, e); err != nil {
				t.Error(err)
			}
		}
	}
}

func TestRegionBlockedBodies(t *testing.T) {
	untyped := `{"error":{"message":"Request not allowed."}}`
	for _, c := range []struct {
		body      string
		anthropic bool
		want      bool
	}{
		{anthropicRegionBlocked, true, true},
		{anthropicRegionBlocked, false, true}, // a relay passing Anthropic's block through
		{untyped, true, true},
		{untyped, false, false}, // a generic phrase from some other gateway
		{anthropicPermission, true, false},
		{openAIStyleForbidden, false, false},
		{plainForbidden, true, false},
		{`{"error":{"type":"permission_error","message":"Request not allowed"}}`, true, false},
	} {
		if got := regionBlocked([]byte(c.body), c.anthropic); got != c.want {
			t.Errorf("regionBlocked(%s, %v) = %v", c.body, c.anthropic, got)
		}
	}
}
