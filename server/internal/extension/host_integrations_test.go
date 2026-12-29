package extension

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const hostIntegrationsManifest = `{"manifest_version":1,"id":"example","name":"Example","version":"1.0.0","engines":{"plugin_protocol":1},"runtime":{"command":"bin/example"},"contributes":{"ui":[{"id":"main","title":"Main","placement":"nav_page"}]},"host_integrations":[{"id":"lark-cli","version":">=1.0.72 <2.0.0"}]}`

// A new manifest still declaring the withdrawn host_integrations key is refused with an error naming the field:
// strict parsing must not silently ignore it.
func TestHostIntegrationsRejected(t *testing.T) {
	_, err := Parse([]byte(hostIntegrationsManifest))
	if err == nil {
		t.Fatal("a new manifest declaring host_integrations must be rejected")
	}
	if !strings.Contains(err.Error(), "host_integrations") {
		t.Fatalf("error must name host_integrations, got %v", err)
	}
}

// A manifest stored by an older release that still carries the key keeps loading through ParseStored and the registry
// restore path: the key is dropped on read and the rest of the package stays intact.
func TestStoredHostIntegrationsRecordRestored(t *testing.T) {
	m, err := ParseStored([]byte(hostIntegrationsManifest))
	if err != nil {
		t.Fatalf("a stored record carrying host_integrations must still read: %v", err)
	}
	if m.ID != "example" || m.Runtime == nil {
		t.Fatalf("the rest of the manifest must survive restore: %+v", m)
	}
	if _, err := Parse([]byte(hostIntegrationsManifest)); err == nil {
		t.Fatal("the same manifest as a new install must still be refused")
	}

	r, store, _ := newTestRegistry(t)
	dir := filepath.Join(r.dir, "installed", "example", "1.0.0")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ManifestFile), []byte(hostIntegrationsManifest), 0o644); err != nil {
		t.Fatal(err)
	}
	store.rows["example"] = Record{
		ID: "example", Source: SourceInstalled, Version: "1.0.0",
		StorageID: "example", Enabled: true, Manifest: json.RawMessage(hostIntegrationsManifest),
	}
	p := r.fromRow(store.rows["example"])
	if p.Problem != "" {
		t.Fatalf("restored record must not be marked unreadable: %s", p.Problem)
	}
	if p.Manifest.Runtime == nil {
		t.Fatal("restored manifest lost its runtime")
	}
}
