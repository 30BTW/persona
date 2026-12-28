package main

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// An invalid instance URL is refused even when no token is saved yet.
func TestInitRejectsInvalidInstanceURLWithoutToken(t *testing.T) {
	for _, cfg := range []string{
		`{"instance_url":"http://gitlab.example.com"}`,
		`{"instance_url":"https://169.254.169.254"}`,
		`{"instance_url":"not-a-url"}`,
		`{"instance_url":"https://gitlab.example.com/a/../b"}`,
	} {
		for _, secrets := range []map[string]string{nil, {}, {"access_token": "   "}} {
			a := newApp()
			if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
				Config:  json.RawMessage(cfg),
				Secrets: secrets,
			}}, nil); err == nil {
				t.Fatalf("init accepted invalid config %s with secrets %v", cfg, secrets)
			}
		}
	}

	a := newApp()
	if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
		Config: json.RawMessage(`{"instance_url":"https://git.example.test"}`),
	}}, nil); err != nil {
		t.Fatalf("valid config without a token was refused: %v", err)
	}
	if a.status()["state"] != "not_configured" {
		t.Fatalf("status after init without a token = %v", a.status())
	}
}
