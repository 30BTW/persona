//go:build !windows

package localext_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/repositorywire"
)

func TestRepoAdapterUnconfiguredNodeAdvertisesNothing(t *testing.T) {
	t.Setenv("PERSONA_REPO_ADAPTER_CONFIG", "")
	for name, config := range map[string]string{"no file": "", "empty file": `{"version":1,"adapters":[]}`} {
		t.Run(name, func(t *testing.T) {
			data := privateDir(t)
			if config != "" {
				if err := os.WriteFile(filepath.Join(data, "repo-adapters.json"), []byte(config), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			peer := startNode(t, t.TempDir(), data)
			info, err := call[proto.NodeInfo](t, peer, "node.info", struct{}{})
			if err != nil || slices.Contains(info.Capabilities, nodeproto.RepoAdapters) {
				t.Fatalf("unconfigured node advertised an adapter: %v, %v", info.Capabilities, err)
			}
			inventory, err := call[json.RawMessage](t, peer, "repo.adapter.inventory", nil)
			if err != nil || string(inventory) != `{"adapters":[]}` {
				t.Fatalf("unconfigured inventory = %s, %v", inventory, err)
			}
		})
	}
}

func TestRepoAdapterStartupRegistrationServesInventoryAndCalls(t *testing.T) {
	dir := privateDir(t)
	program, config, started := filepath.Join(dir, "adapter"), filepath.Join(dir, "adapters.json"), filepath.Join(dir, "started")
	script := `#!/bin/sh
: > started
cat > /dev/null
printf '%s' '{"ok":true,"data":{"instance_url":"https://code.example.com","path":"team/app","canonical_url":"https://code.example.com/team/app"}}'
`
	if err := os.WriteFile(program, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	registration, err := json.Marshal(map[string]any{"version": 1, "adapters": []map[string]any{{
		"id": "acme-code", "name": "Acme Code", "hosts": []string{"code.example.com"}, "command": []string{program},
		"capabilities": []string{"pr_status", "pr_read"},
		"link_kinds":   []map[string]string{{"kind": "pull_request", "label": "MR"}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, registration, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PERSONA_REPO_ADAPTER_CONFIG", config)
	peer := startNode(t, t.TempDir(), privateDir(t))
	// The registration is read once, at startup.
	if err := os.Remove(config); err != nil {
		t.Fatal(err)
	}
	info, err := call[proto.NodeInfo](t, peer, "node.info", struct{}{})
	if err != nil || !slices.Contains(info.Capabilities, "repo_adapters_v1") {
		t.Fatalf("node did not advertise the loaded adapter: %v, %v", info.Capabilities, err)
	}
	inventory, err := call[json.RawMessage](t, peer, "repo.adapter.inventory", nil)
	want := `{"adapters":[{"id":"acme-code","name":"Acme Code","hosts":["code.example.com"],"capabilities":["pr_status","pr_read"],"link_kinds":[{"kind":"pull_request","label":"MR"}],"state":"available"}]}`
	if err != nil || string(inventory) != want {
		t.Fatalf("inventory = %s, %v", inventory, err)
	}
	if _, err := os.Stat(started); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("inventory started the adapter: %v", err)
	}
	refused, err := call[repositorywire.AdapterCallResponse](t, peer, "repo.adapter.call", repositorywire.AdapterCallRequest{
		AdapterID: "other", Op: "repo.get", Params: repositorywire.AdapterPayload(`{}`)})
	if err != nil || refused.OK || refused.Error == nil || refused.Error.Code != "not_found" {
		t.Fatalf("unregistered adapter answered %+v, %v", refused, err)
	}
	reply, err := call[repositorywire.AdapterCallResponse](t, peer, "repo.adapter.call", repositorywire.AdapterCallRequest{
		AdapterID: "acme-code", Op: "repo.get", Params: repositorywire.AdapterPayload(`{"url":"https://code.example.com/team/app","check":true}`)})
	if err != nil || !reply.OK || reply.Error != nil {
		t.Fatalf("registered adapter answered %+v, %v", reply, err)
	}
	if _, err := os.Stat(started); err != nil {
		t.Fatalf("the call did not run the registered program: %v", err)
	}
}
