package healthhost

import (
	"encoding/json"
	"os"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/prompts"
)

// TestDeviceToolNamesMatchOwnerData pins the host-owned tool set between the Go
// offer the assistant wires into extmgr HostTools and the Python hub-tools
// ownership data the extension CI checks against the hub's reserved families.
// Host names must never acquire a second switch. New tools need the
// protected-space manager and cannot shadow any built-in prompt.
func TestDeviceToolNamesMatchOwnerData(t *testing.T) {
	want := slices.Clone(DeviceToolNames())
	slices.Sort(want)

	raw, err := os.ReadFile("../../../extensions/health/persona-extension.json")
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := extension.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if manifest.ID != ProviderID {
		t.Fatalf("unexpected owner %q", manifest.ID)
	}
	// Parse already checks the id-derived prefix, suffix and legacy aliases.
	if tools := manifest.Items("mcp_tools"); len(tools) != 0 {
		if err := extension.CheckProtectedToolEngines(manifest); err != nil {
			t.Fatal(err)
		}
		reserved := slices.Concat(want, prompts.ToolNames())
		for _, name := range tools {
			if slices.Contains(reserved, name) {
				t.Errorf("manifest duplicates host tool %q", name)
			}
		}
	}

	ownerRaw, err := os.ReadFile("../../../scripts/extensions/hub-host-tools.json")
	if err != nil {
		t.Fatal(err)
	}
	var owners struct {
		Owners map[string][]string `json:"owners"`
	}
	if err := json.Unmarshal(ownerRaw, &owners); err != nil {
		t.Fatal(err)
	}
	ownerTools, ok := owners.Owners[ProviderID]
	if !ok {
		t.Fatalf("hub-host-tools.json has no owner for %q", ProviderID)
	}
	slices.Sort(ownerTools)
	if !slices.Equal(ownerTools, want) {
		t.Fatalf("hub-host-tools.json owners[%q] = %v, want the host offer %v", ProviderID, ownerTools, want)
	}
}
