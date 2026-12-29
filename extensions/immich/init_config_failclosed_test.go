package main

import (
	"context"
	"testing"

	"pgregory.net/rapid"
)

// TestInitConfigErrorsClearOldClientAndIdleConns verifies that re-initializing an
// already-configured Immich app with invalid or malformed configuration JSON fails
// closed by clearing the previous client/token/receipts and closing idle connections.
func TestInitConfigErrorsClearOldClientAndIdleConns(t *testing.T) {
	cases := []struct {
		name string
		cfg  string
	}{
		{name: "malformed_json", cfg: `{"instance_url":`},
		{name: "trailing_object", cfg: `{"instance_url":"https://immich.example.com"}{"extra":1}`},
		{name: "array_instead_of_object", cfg: `["https://immich.example.com"]`},
		{name: "wrong_field_type", cfg: `{"instance_url":12345}`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeImmich(t)
			a := f.app()
			dir := t.TempDir()
			goodCfg := `{"instance_url":` + jsonString(f.srv.URL) + `}`
			if _, err := a.init(t.Context(), initParams(goodCfg, testToken, dir), nil); err != nil {
				t.Fatal(err)
			}
			oldClient, _, oldStore := a.snapshot()
			tracker := &closeTrackingTransport{}
			oldClient.http.Transport = tracker

			_, err := a.init(t.Context(), initParams(tc.cfg, testToken, dir), nil)
			if err == nil {
				t.Fatalf("init accepted invalid config %s", tc.cfg)
			}
			curClient, _, curStore := a.snapshot()
			if curClient == oldClient || curClient.base != "" || curClient.token != "" {
				t.Fatalf("stale client survived failed init (%s): base=%q token=%q", tc.name, curClient.base, curClient.token)
			}
			if curStore == oldStore {
				t.Fatalf("stale writeStore survived failed init (%s)", tc.name)
			}
			if !tracker.closed.Load() {
				t.Fatalf("old client idle connections were not closed on failed init (%s)", tc.name)
			}
		})
	}
}

// TestInitFailClosedRapidProperties verifies that any sequence of valid and invalid
// re-initializations never leaves previous credentials reachable after a failed init.
func TestInitFailClosedRapidProperties(t *testing.T) {
	f := newFakeImmich(t)
	dir := t.TempDir()
	goodCfg := `{"instance_url":` + jsonString(f.srv.URL) + `}`

	rapid.Check(t, func(rt *rapid.T) {
		a := f.app()
		steps := rapid.IntRange(2, 12).Draw(rt, "steps")
		for range steps {
			kind := rapid.IntRange(0, 6).Draw(rt, "initKind")
			prevClient, _, _ := a.snapshot()
			tracker := &closeTrackingTransport{}
			prevClient.http.Transport = tracker

			var cfg, tok string
			switch kind {
			case 0: // valid
				cfg, tok = goodCfg, testToken
			case 1: // empty disable
				cfg, tok = "", ""
			case 2: // malformed JSON
				cfg, tok = `{"instance_url":`, testToken
			case 3: // wrong type for instance_url
				cfg, tok = `{"instance_url":42}`, testToken
			case 4: // trailing JSON
				cfg, tok = goodCfg+`{}`, testToken
			case 5: // invalid URL scheme
				cfg, tok = `{"instance_url":"http://immich.example.com"}`, testToken
			case 6: // invalid token
				cfg, tok = goodCfg, "bad token\nvalue"
			}

			_, err := a.init(context.Background(), initParams(cfg, tok, dir), nil)
			curClient, _, _ := a.snapshot()
			if err != nil {
				if curClient == prevClient || curClient.base != "" || curClient.token != "" {
					rt.Fatalf("failed init kind=%d left stale client reachable: base=%q token=%q", kind, curClient.base, curClient.token)
				}
				if !tracker.closed.Load() {
					rt.Fatalf("failed init kind=%d did not close previous client idle connections", kind)
				}
			} else if kind == 1 {
				if curClient.base != "" || curClient.token != "" {
					rt.Fatalf("empty config left credentials active")
				}
			}
		}
	})
}
