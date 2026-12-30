package main

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestInitializeResponseAddsMemoryEntriesCapability(t *testing.T) {
	p := program(nil)
	output, err := json.Marshal(map[string]any{"result": p.Initialization(wire.InitializeResult{ID: p.ID, Version: p.Version})})
	if err != nil {
		t.Fatal(err)
	}
	var frame struct {
		Result struct {
			HostCapabilities []struct {
				Name    string `json:"name"`
				Methods []struct {
					Contribution      string `json:"contribution"`
					Name              string `json:"name"`
					Version           int    `json:"version"`
					AllSharedProjects bool   `json:"all_shared_projects"`
				} `json:"methods"`
			} `json:"host_capabilities"`
		} `json:"result"`
	}
	if err := json.Unmarshal(output, &frame); err != nil {
		t.Fatal(err)
	}
	if len(frame.Result.HostCapabilities) != 1 || frame.Result.HostCapabilities[0].Name != "memory.entries.contract" {
		t.Fatalf("host capabilities: %+v", frame.Result.HostCapabilities)
	}
	methods := frame.Result.HostCapabilities[0].Methods
	if len(methods) != 1 || methods[0].Contribution != contributionID || methods[0].Name != "memory.entries" || methods[0].Version != 2 || !methods[0].AllSharedProjects {
		t.Fatalf("capability methods: %+v", methods)
	}
}

func TestSharedSearchRequiresMatchingManifestMethod(t *testing.T) {
	for _, raw := range []string{
		`{"contributes":{"memory_sources":[{"id":"hindsight-memory","methods":["retain"]}]}}`,
		`{"contributes":{"memory_sources":[{"id":"other","methods":["all_shared_projects"]}]}}`,
	} {
		p := program(nil)
		p.Manifest = json.RawMessage(raw)
		data, err := json.Marshal(p.Initialization(wire.InitializeResult{}))
		if err != nil {
			t.Fatal(err)
		}
		var result struct {
			Caps []struct {
				Methods []map[string]json.RawMessage `json:"methods"`
			} `json:"host_capabilities"`
		}
		if err := json.Unmarshal(data, &result); err != nil {
			t.Fatal(err)
		}
		if len(result.Caps) != 1 || len(result.Caps[0].Methods) != 1 || result.Caps[0].Methods[0]["all_shared_projects"] != nil {
			t.Fatalf("unexpected capabilities: %s", data)
		}
	}
}
