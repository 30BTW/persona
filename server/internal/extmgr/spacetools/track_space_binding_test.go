package spacetools

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/exttools"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
)

func spaceBindingFixture() (extension.Record, exttools.SpaceBinding) {
	installed := time.Date(2026, 12, 23, 1, 2, 3, 0, time.UTC)
	record := extension.Record{
		ID: "samplex", Enabled: true, InstalledAt: installed,
		Granted: extension.Permissions{Hub: []string{extension.ScopeSpaces}},
	}
	binding := exttools.NewSpaceBinding(
		"qa-space", "qaspace", record.ID,
		db.ExtensionInstallationScope(record.StorageKey(), installed),
	)
	return record, binding
}

func spaceOfferFixture(record extension.Record) *extension.Extension {
	manifest := &extension.Manifest{Contributes: map[string]json.RawMessage{
		"track_kinds": json.RawMessage(`[{"id":"qaspace","title":"QA space","config":{"schema":1}}]`),
	}}
	return &extension.Extension{Record: record, Manifest: manifest}
}

func TestSpaceBindingGenerationGrantAndKind(t *testing.T) {
	record, binding := spaceBindingFixture()
	tool := spaceOfferFixture(record)
	gate := Gate{}
	for _, tc := range []struct {
		name, space            string
		known, assistant, want bool
	}{
		{"matching", binding.Space(), true, true, true},
		{"agent", binding.Space(), true, false, false},
		{"main", "", true, true, false},
		{"other", "other-space", true, true, false},
		{"unknown", binding.Space(), false, true, false},
	} {
		ctx := connector.WithSpaceToolCallScope(t.Context(), tc.assistant, tc.space, tc.known, false, "c", binding)
		if _, ok := gate.Dispatch(ctx, FromContext(ctx, tc.assistant), tool, "demo", tc.assistant, "c"); ok != tc.want {
			t.Errorf("%s admitted=%v", tc.name, ok)
		}
	}
	for _, tc := range []struct {
		name   string
		mutate func(*extension.Extension, *exttools.SpaceBinding)
	}{
		{"disabled", func(tool *extension.Extension, _ *exttools.SpaceBinding) { tool.Record.Enabled = false }},
		{"spaces grant revoked", func(tool *extension.Extension, _ *exttools.SpaceBinding) { tool.Record.Granted.Hub = nil }},
		{"reinstalled generation", func(tool *extension.Extension, _ *exttools.SpaceBinding) {
			tool.Record.InstalledAt = tool.Record.InstalledAt.Add(time.Hour)
		}},
		{"same-name squatter", func(tool *extension.Extension, _ *exttools.SpaceBinding) { tool.Record.ID = "samplex-lookalike" }},
		{"kind removed", func(tool *extension.Extension, _ *exttools.SpaceBinding) {
			tool.Manifest.Contributes["track_kinds"] = json.RawMessage(`[]`)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, b := spaceBindingFixture()
			offered := spaceOfferFixture(r)
			tc.mutate(offered, &b)
			if TrackAllows(offered, b) {
				t.Fatal("invalid binding was accepted")
			}
		})
	}
}
