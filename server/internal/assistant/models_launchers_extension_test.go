//go:build !assistant_shard || assistant_models

package assistant

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// extensionLauncherKeys is the exact key set the launchers.read redacted view may carry
// (extwire/contract.go's ScopeLaunchersRead comment). Every other LauncherView JSON key stays with full credentials.
var extensionLauncherKeys = []string{
	"name", "display_name", "kind", "agent", "model", "small_model", "effort",
	"models", "has_key", "hidden", "pi",
}

var extensionProviderModelKeys = []string{"id", "name"}

// strippedLauncherKeys are the fields a redacted view must never name: topology, local configuration, billing and
// secret metadata.
var strippedLauncherKeys = []string{
	"api", "source", "base_url", "subagent_model", "custom_model", "custom_model_name", "custom_model_description",
	"args", "auth", "machines", "permission_modes", "rc_files", "stale", "versions", "opus_model", "sonnet_model",
	"haiku_model", "fable_model", "subagent_force", "has_headers", "header_names", "has_env", "proxy", "no_proxy",
	"timeout_ms", "compact_window", "max_context", "disable_one_million_suffix", "origin", "share", "scope_machines",
	"delivery", "own_service", "key_machines", "legacy_scope", "via_machine", "key_reference",
	"machine_key_references", "definitions", "details",
}

// richLauncherView fills every sensitive field LauncherView carries, so the whitelist test below fails when a new
// field leaks into the extension's answer.
func richLauncherView() LauncherView {
	return LauncherView{
		Kind:        "launcher",
		Agent:       "claude",
		API:         "messages",
		Name:        "gw",
		DisplayName: "Gateway",
		Source:      "persona",
		BaseURL:     "https://gw.example.com",
		Model:       "m1",
		SmallModel:  "m1s",
		Args:        []string{"--dangerously-skip-permissions"},
		HasKey:      true,
		Auth:        "api_key",
		Machines:    []string{"server", "mac"},
		RCFiles:     []string{"~/.zshrc"},
		Stale:       []string{"work"},
		Versions:    map[string]string{"server": "2.0.0"},
		Models: []proto.ProviderModel{{
			ID:              "m1",
			Name:            "Model One",
			ContextWindow:   200000,
			MaxOutputTokens: 8192,
			Efforts:         []string{"low", "high"},
			Price:           &proto.ModelPrice{Input: 3, Output: 15},
		}},
		HasHeaders:  true,
		HeaderNames: []string{"X-Api-Header"},
		HasEnv:      true,
		Proxy:       "http://proxy.example.net:8080",
		NoProxy:     "localhost",
		Effort:      "high",
		Origin:      "zshrc:gw@server",
		KeyMachines: []string{"server"},
		KeyReference: &extmgr.SecretReferenceView{
			Provider:  "secret-provider",
			Reference: "gw-key",
		},
		MachineKeyReferences: map[string]*extmgr.SecretReferenceView{
			"mac": {Provider: "secret-provider", Reference: "gw-mac-key"},
		},
		Definitions: map[string]string{"server": "gw() { curl ... }"},
		Details:     map[string]proto.LauncherDetail{"server": {Auth: "api_key"}},
		Pi:          true,
	}
}

// The redaction function's output is a whitelist, not a filtered view: a fully loaded LauncherView keeps only the
// selector fields, and each model keeps only id and name.
func TestLaunchersForExtensionWhitelist(t *testing.T) {
	got := launchersForExtension([]LauncherView{richLauncherView()})
	if len(got) != 1 {
		t.Fatalf("one launcher in, %d out", len(got))
	}
	raw, err := json.Marshal(got[0])
	if err != nil {
		t.Fatal(err)
	}
	var entry map[string]json.RawMessage
	if err := json.Unmarshal(raw, &entry); err != nil {
		t.Fatal(err)
	}
	for key := range entry {
		if !slices.Contains(extensionLauncherKeys, key) {
			t.Errorf("redacted entry names a key outside the whitelist: %q", key)
		}
	}
	for _, key := range strippedLauncherKeys {
		if _, ok := entry[key]; ok {
			t.Errorf("redacted entry still names stripped key %q", key)
		}
	}
	if string(entry["name"]) != `"gw"` || string(entry["model"]) != `"m1"` || string(entry["small_model"]) != `"m1s"` ||
		string(entry["effort"]) != `"high"` || string(entry["agent"]) != `"claude"` || string(entry["kind"]) != `"launcher"` ||
		string(entry["display_name"]) != `"Gateway"` {
		t.Errorf("a kept field lost its value: %s", raw)
	}
	if string(entry["has_key"]) != "true" || string(entry["pi"]) != "true" {
		t.Errorf("has_key/pi were not kept: %s", raw)
	}
	var models []map[string]json.RawMessage
	if err := json.Unmarshal(entry["models"], &models); err != nil {
		t.Fatal(err)
	}
	if len(models) != 1 {
		t.Fatalf("one model in, %d out", len(models))
	}
	for key := range models[0] {
		if !slices.Contains(extensionProviderModelKeys, key) {
			t.Errorf("redacted model names a key outside id/name: %q", key)
		}
	}
	if string(models[0]["id"]) != `"m1"` || string(models[0]["name"]) != `"Model One"` {
		t.Errorf("the model's id/name were not kept: %s", models[0])
	}
}

// extensionListRequest answers GET /api/v1/launchers as an extension's token (the hub already checked its scope).
func extensionListRequest(t *testing.T, s *Service) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/launchers", nil)
	req.Header.Set(RoleHeader, roleExtension)
	req.Header.Set(ExtensionHeader, "notes.extension")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec
}

// seedRedactionProvider stores a launcher carrying every kind of sensitive field through the service's own path.
func seedRedactionProvider(t *testing.T, s *Service) {
	t.Helper()
	putLaunchers(t, s, storedLauncher{
		ManagedLauncher: proto.ManagedLauncher{
			Name:       "gw",
			BaseURL:    "https://gw.example.com",
			Model:      "m1",
			SmallModel: "m1s",
			Effort:     "high",
			Source:     "preset:test",
			Args:       []string{"--dangerously-skip-permissions"},
			Proxy:      "http://proxy.example.net:8080",
			NoProxy:    "localhost",
			Models: []proto.ProviderModel{{
				ID:            "m1",
				Name:          "Model One",
				ContextWindow: 200000,
				Price:         &proto.ModelPrice{Input: 3, Output: 15},
			}},
		},
		KeySealed:     "sealed-key",
		HeadersSealed: "sealed-headers",
		EnvSealed:     "sealed-env",
		DisplayName:   "Gateway",
	})
}

// An extension's token reads the list: a 200 with the redacted selector view, no sync block and nothing of the
// gateway, proxy, args, key or machine configuration behind a launcher. The built-in claude entry is redacted the
// same way.
func TestLaunchersListRedactedForExtension(t *testing.T) {
	s, f := scopeService(t)
	f.launcherList = []proto.Launcher{{Name: "claude"}}
	seedRedactionProvider(t, s)

	rec := extensionListRequest(t, s)
	if rec.Code != http.StatusOK {
		t.Fatalf("extension list: %d %s", rec.Code, rec.Body)
	}
	body := rec.Body.String()
	var out struct {
		Launchers []map[string]json.RawMessage `json:"launchers"`
		Sync      json.RawMessage              `json:"sync"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Sync) != 0 {
		t.Errorf("the extension's answer carries a sync block: %s", out.Sync)
	}
	if len(out.Launchers) != 2 {
		t.Fatalf("want the managed provider and built-in claude, got %d entries", len(out.Launchers))
	}
	for _, entry := range out.Launchers {
		for key := range entry {
			if !slices.Contains(extensionLauncherKeys, key) {
				t.Errorf("extension entry names a key outside the whitelist: %q", key)
			}
		}
		for _, key := range strippedLauncherKeys {
			if _, ok := entry[key]; ok {
				t.Errorf("extension entry still names stripped key %q", key)
			}
		}
		if raw, ok := entry["models"]; ok {
			var models []map[string]json.RawMessage
			if err := json.Unmarshal(raw, &models); err != nil {
				t.Fatal(err)
			}
			for _, m := range models {
				for key := range m {
					if !slices.Contains(extensionProviderModelKeys, key) {
						t.Errorf("extension model names a key outside id/name: %q", key)
					}
				}
			}
		}
	}
	for _, secret := range []string{"gw.example.com", "proxy.example.net", "sealed-key", "context_window", `"price"`, `"args"`, `"sync"`, `"machines"`, `"versions"`, `"rc_files"`, `"origin"`, `"header_names"`} {
		if strings.Contains(body, secret) {
			t.Errorf("the extension's answer leaks %q", secret)
		}
	}
	var names []string
	for _, entry := range out.Launchers {
		names = append(names, strings.Trim(string(entry["name"]), `"`))
	}
	if !slices.Contains(names, "gw") || !slices.Contains(names, "claude") {
		t.Fatalf("both launchers stay listed by name: %v", names)
	}
}

// A full credential's answer is byte-for-byte the old shape: the same request without an extension role still names
// every configuration field and the sync block. The extension branch runs only for the extension role.
func TestLaunchersListFullClientUnchanged(t *testing.T) {
	s, f := scopeService(t)
	f.launcherList = []proto.Launcher{{Name: "claude"}}
	seedRedactionProvider(t, s)

	rec := request(s, "GET", "/api/v1/launchers", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("full list: %d %s", rec.Code, rec.Body)
	}
	body := rec.Body.String()
	for _, kept := range []string{
		`"base_url":"https://gw.example.com"`, `"proxy":"http://proxy.example.net:8080"`, `"no_proxy":"localhost"`,
		`"args":["--dangerously-skip-permissions"]`, `"has_key":true`, `"has_headers":true`, `"has_env":true`,
		`"context_window":200000`, `"price"`, `"origin"`, `"machines"`, `"sync"`,
	} {
		if !strings.Contains(body, kept) {
			t.Errorf("the full-role answer no longer names %q", kept)
		}
	}
	// The full answer keeps the built-in launcher's topology too, which the extension never sees.
	if !strings.Contains(body, `"name":"claude"`) {
		t.Errorf("built-in claude missing from the full list: %s", body)
	}
}

// The scope table: exactly one launcher route opens to an extension, and launchers.read is a named grant that an
// every-scope token does not inherit. The hub relay turns a token without the scope away (the behavioral checks are
// in extmgr's launchers_read_scope_test.go); the assistant service trusts the role the relay set.
func TestLauncherRoutesNeedTheNamedScope(t *testing.T) {
	if got := extwire.RouteScopes["GET /api/v1/launchers"]; got != extwire.ScopeLaunchersRead {
		t.Fatalf("the list needs %q, the table says %q", extwire.ScopeLaunchersRead, got)
	}
	fullOnly := []string{
		"GET /api/v1/launchers/{name}",
		"GET /api/v1/launchers/{name}/quota",
		"GET /api/v1/launchers/{name}/uses",
		"GET /api/v1/launchers/health",
		"GET /api/v1/machines/{mid}/launchers",
		"GET /api/v1/machines/{mid}/launchers/{name}/models",
		"POST /api/v1/launchers",
		"POST /api/v1/launchers/{name}/check",
		"PUT /api/v1/launchers/{name}",
		"DELETE /api/v1/launchers/{name}",
	}
	// A route absent from the table is full-credentials only: naming a scope there would open it to extensions.
	for _, pattern := range fullOnly {
		if scope, ok := extwire.RouteScopes[pattern]; ok {
			t.Errorf("%s must stay full-credentials only, but the table names scope %q", pattern, scope)
		}
	}
	if extension.InEveryScope(extension.ScopeLaunchersRead) {
		t.Error("launchers.read must be granted by name, but an every-scope token inherits it")
	}
	if !slices.Contains(extension.HubScopes, extension.ScopeLaunchersRead) {
		t.Error("launchers.read is not an installable hub scope")
	}
	if _, ok := extension.ScopeTitle(extension.ScopeLaunchersRead); !ok {
		t.Error("launchers.read has no permission title")
	}
	// The contract and extension packages name one string, so manifests, the schema and the relay agree on it.
	if extension.ScopeLaunchersRead != "launchers.read" || extwire.ScopeLaunchersRead != extension.ScopeLaunchersRead {
		t.Fatal("the scope string diverged between extwire and extension")
	}
}
