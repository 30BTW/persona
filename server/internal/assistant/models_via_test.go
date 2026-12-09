//go:build !assistant_shard || assistant_models

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const viaTestKey = "sk-via-test-0123456789"

// An API connection with via_machine sends its streamed request through that computer's node with the key, and reads
// the same answer; without it the manager sends it as before and no node is asked. An offline computer and an old
// node fail with errors that say so, and no error carries the key.
func TestAPIConnectionSendsThroughAComputer(t *testing.T) {
	var direct, viaNodeHits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got, want := r.UserAgent(), modelhttp.UserAgent(); got != want {
			t.Errorf("User-Agent = %q, want %q", got, want)
		}
		if r.Header.Get("X-Sent-By") == "node" {
			viaNodeHits.Add(1)
		} else {
			direct.Add(1)
		}
		if r.Header.Get("x-api-key") != viaTestKey {
			http.Error(w, "no key", 401)
			return
		}
		w.Header().Set("content-type", "text/event-stream")
		for _, ev := range []string{`{"type":"message_start","message":{"model":"m"}}`, `{"type":"content_block_start","content_block":{"type":"text","text":""}}`,
			`{"type":"content_block_delta","delta":{"type":"text_delta","text":"hel"}}`, `{"type":"content_block_delta","delta":{"type":"text_delta","text":"lo"}}`,
			`{"type":"message_delta","delta":{"stop_reason":"end_turn"}}`, `{"type":"message_stop"}`} {
			fmt.Fprintf(w, "data: %s\n\n", ev)
			w.(http.Flusher).Flush()
		}
	}))
	defer upstream.Close()

	s, _, _ := modelService(t)
	devs := &viaDevs{}
	// A launcher list in the background (refreshZshrcLaunchers) reads s.devs on a goroutine of its own: wait for it, under
	// the lock it ends under, before s.devs is changed.
	settle := func() {
		waitFor(t, "the launcher refresh", func() bool {
			s.models().ModelsConfigState().ZshrcMu.Lock()
			defer s.models().ModelsConfigState().ZshrcMu.Unlock()
			return !s.models().ModelsConfigState().ZshrcRefreshing
		})
	}
	save := func(method, path string, body map[string]any) (int, string) {
		raw, _ := json.Marshal(body)
		settle()
		s.devs = devs // only for the call: the rest of the service has no fleet here
		defer func() { settle(); s.devs = nil }()
		return launcherCall(t, s, method, path, string(raw))
	}
	conn := map[string]any{"name": "direct", "kind": "api", "api": "messages", "base_url": upstream.URL, "model": "m", "api_key": viaTestKey, "auth": "api_key"}
	if code, res := save("POST", "/api/v1/launchers", conn); code != 200 {
		t.Fatalf("create: %d %s", code, res)
	}
	ask := func() (string, error) {
		c, err := s.models().ApiConfig(context.Background(), ModelBinding{Provider: "launcher.direct"})
		if err != nil {
			return "", err
		}
		settle()
		s.devs = devs // only for the call: the rest of the service has no fleet here
		defer func() { settle(); s.devs = nil }()
		return s.models().AiClient(c).Complete(context.Background(), "sys", "hi", 64)
	}

	// Unset: the manager sends it itself.
	if text, err := ask(); err != nil || text != "hello" || direct.Load() != 1 || devs.calls.Load() != 0 {
		t.Fatalf("direct: %q %v (direct %d, node calls %d)", text, err, direct.Load(), devs.calls.Load())
	}

	// Set: through the computer's node, streamed answer read the same.
	delete(conn, "api_key")
	conn["via_machine"] = "server"
	if code, res := save("PUT", "/api/v1/launchers/direct", conn); code != 200 {
		t.Fatalf("set via_machine: %d %s", code, res)
	}
	stored := s.models().StoredLaunchers(t.Context())
	if len(stored) != 1 || stored[0].Name != "direct" {
		t.Fatalf("expected one stored provider, got %d", len(stored))
	}
	putLaunchers(t, s, withFreshGatewayCatalog(t, stored[0]))
	if code, res := launcherCall(t, s, "GET", "/api/v1/launchers", ""); code != 200 || !strings.Contains(res, `"via_machine":"server"`) {
		t.Fatalf("list: %d %s", code, res)
	}
	if text, err := ask(); err != nil || text != "hello" || viaNodeHits.Load() != 1 || direct.Load() != 1 || devs.calls.Load() != 1 {
		t.Fatalf("via: %q %v (via node %d, direct %d)", text, err, viaNodeHits.Load(), direct.Load())
	}
	if devs.saw.URL != upstream.URL+"/v1/messages" || !strings.Contains(string(devs.saw.Body), `"stream":true`) || devs.saw.TimeoutMS <= 0 {
		t.Fatalf("model.http params: %+v", devs.saw)
	}
	// Test connection goes the same way; the form's choice overrides the stored one.
	probe := func(in models.ProbeInput) map[string]any {
		settle()
		s.devs = devs
		defer func() { settle(); s.devs = nil }()
		return s.models().ProviderTest(context.Background(), in)
	}
	if out := probe(models.ProbeInput{Name: "direct"}); out["ok"] != true || viaNodeHits.Load() != 2 || direct.Load() != 1 {
		t.Fatalf("test through the computer: %v (via node %d, direct %d)", out, viaNodeHits.Load(), direct.Load())
	}
	here := ""
	if out := probe(models.ProbeInput{Name: "direct", ViaMachine: &here}); out["ok"] != true || viaNodeHits.Load() != 2 || direct.Load() != 2 {
		t.Fatalf("test from the manager: %v (via node %d, direct %d)", out, viaNodeHits.Load(), direct.Load())
	}

	// Offline, unknown and old: errors that say so, never with the key.
	lang := s.lang(context.Background())
	offline := i18n.T(lang, "assistant-models.err_via_offline", i18n.Args{"name": "server"})
	for _, tc := range []struct {
		err  error
		want string
	}{
		{fmt.Errorf("server: %w", apierr.ErrOffline), offline},
		{rpc.ErrClosed, offline},
		{fmt.Errorf("server: %w", devices.ErrNoMachine), i18n.Localize(models.ErrViaMachine("server"), lang)},
		{&rpc.Error{Code: proto.CodeNodeOutdated, Message: "This computer’s node can’t send model requests yet. Update the node"}, "Update the node"},
	} {
		devs.err = tc.err
		_, err := ask()
		if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), viaTestKey) {
			t.Fatalf("%v: got %v, want it to say %q", tc.err, err, tc.want)
		}
	}
	if direct.Load() != 2 {
		t.Fatal("a failed call through the computer went out directly")
	}

	// Cleared: back to the manager.
	devs.err = nil
	conn["via_machine"] = ""
	if code, res := save("PUT", "/api/v1/launchers/direct", conn); code != 200 {
		t.Fatalf("clear via_machine: %d %s", code, res)
	}
	if _, err := ask(); err != nil || direct.Load() != 3 {
		t.Fatalf("cleared: %v (direct %d)", err, direct.Load())
	}

	// Refused: an unknown computer, or a launcher connection.
	if code, _ := save("PUT", "/api/v1/launchers/direct", map[string]any{"name": "direct", "kind": "api", "api": "messages", "base_url": upstream.URL, "model": "m", "via_machine": "nowhere"}); code != 400 {
		t.Fatalf("unknown computer: %d", code)
	}
	if code, _ := save("POST", "/api/v1/launchers", map[string]any{"name": "cli", "base_url": upstream.URL, "model": "m", "api_key": "k", "via_machine": "server"}); code != 400 {
		t.Fatalf("launcher with via_machine: %d", code)
	}
}

// A routed API call or probe authenticates as the computer that sends it, not as the provider's global account or
// another computer (#23745). The sentinel values are synthetic and are never included in test output.
func TestViaMachineRoutedMachineKeyAndProbeOverrides(t *testing.T) {
	const (
		globalKey   = "sk-test-via-global-sentinel"
		routedKey   = "sk-test-via-routed-sentinel"
		otherKey    = "sk-test-via-other-sentinel"
		headerName  = "X-Route-Sentinel"
		headerValue = "synthetic-header"
	)
	s, _, _ := modelService(t)
	direct := models.StoredLauncher{
		ManagedLauncher: proto.ManagedLauncher{
			Name: "direct", Kind: "api", API: "messages", BaseURL: "https://gateway.invalid", Model: "m",
		},
		KeySealed:     sealedKey(t, s, globalKey),
		HeadersSealed: sealedKey(t, s, headerName+": "+headerValue),
		ViaMachine:    " server ",
	}
	putLaunchers(t, s, direct)
	putMachineKeys(t, s, models.MachineKey{Launcher: "direct", Machine: "other", KeySealed: sealedKey(t, s, otherKey)},
		models.MachineKey{Launcher: "direct", Machine: "server", KeySealed: sealedKey(t, s, routedKey)})
	check := func(name, gotKey, gotVia, wantKey, wantVia string) {
		t.Helper()
		if gotKey != wantKey {
			t.Fatalf("%s selected the wrong credential source", name)
		}
		if gotVia != wantVia {
			t.Fatalf("%s selected the wrong destination", name)
		}
	}

	cfg, err := s.models().ApiConfig(context.Background(), ModelBinding{Provider: "launcher.direct"})
	if err != nil {
		t.Fatal(err)
	}
	check("API config", cfg.APIKey, cfg.ViaMachine, routedKey, "server")
	if cfg.Headers[headerName] != headerValue {
		t.Fatal("routed API config did not preserve the provider headers")
	}
	target, err := s.models().ProbeTarget(context.Background(), models.ProbeInput{Name: "direct"})
	if err != nil {
		t.Fatal(err)
	}
	check("stored-route probe", target.Key, target.Via, routedKey, "server")
	if target.Headers != headerName+": "+headerValue {
		t.Fatal("stored-route probe did not preserve the provider headers")
	}

	here := ""
	target, err = s.models().ProbeTarget(context.Background(), models.ProbeInput{Name: "direct", ViaMachine: &here})
	if err != nil {
		t.Fatal(err)
	}
	check("explicit-manager probe", target.Key, target.Via, globalKey, "")
	other := " other "
	target, err = s.models().ProbeTarget(context.Background(), models.ProbeInput{Name: "direct", ViaMachine: &other})
	if err != nil {
		t.Fatal(err)
	}
	check("form-override probe", target.Key, target.Via, otherKey, "other")

	// With no override for the routed computer, both paths use the global key rather than another computer's key.
	putMachineKeys(t, s, models.MachineKey{Launcher: "direct", Machine: "other", KeySealed: sealedKey(t, s, otherKey)})
	cfg, err = s.models().ApiConfig(context.Background(), ModelBinding{Provider: "launcher.direct"})
	if err != nil {
		t.Fatal(err)
	}
	check("API config global fallback", cfg.APIKey, cfg.ViaMachine, globalKey, "server")
	target, err = s.models().ProbeTarget(context.Background(), models.ProbeInput{Name: "direct"})
	if err != nil {
		t.Fatal(err)
	}
	check("probe global fallback", target.Key, target.Via, globalKey, "server")

	// Unrouted launchers keep the manager's global-key path even when a per-computer key exists (#23745).
	direct.ViaMachine = ""
	putLaunchers(t, s, direct)
	cfg, err = s.models().ApiConfig(context.Background(), ModelBinding{Provider: "launcher.direct"})
	if err != nil {
		t.Fatal(err)
	}
	check("unrouted API config", cfg.APIKey, cfg.ViaMachine, globalKey, "")
}
