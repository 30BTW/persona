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
					Contribution string `json:"contribution"`
					Name         string `json:"name"`
					Version      int    `json:"version"`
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
	if len(methods) != 1 || methods[0].Contribution != contributionID || methods[0].Name != "memory.entries" || methods[0].Version != 2 {
		t.Fatalf("capability methods: %+v", methods)
	}
}
