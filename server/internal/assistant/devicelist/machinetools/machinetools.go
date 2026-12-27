// Package machinetools is the assistant's tools on the user's computers: what each one is and can take now, what an
// Agent can be started with on it, and putting Persona on one again.
//
//persona:layer application
package machinetools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/placement"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Ports are what the tools ask of the inventory, the placement rules and the manager's connections to the computers.
type Ports = ports

type ports struct {
	// Snapshots are the computers with their resources now, whether the list is complete, and how many it leaves out.
	Snapshots func(ctx context.Context) (snaps []placement.ResourceSnapshot, complete bool, excluded int, err error)
	// Recommend ranks them for new work.
	Recommend func(ctx context.Context, snaps []placement.ResourceSnapshot) []assistantwire.MachinePlacementRecommendation
	// LaunchCatalog is what an Agent can be started with on machine, or on every computer ("").
	LaunchCatalog func(ctx context.Context, machine string) []assistantwire.LaunchCatalogMachine
	// Devices is the hub's list of the computers, and whether it is complete.
	Devices func(ctx context.Context) (list []assistantwire.Device, complete bool, err error)
	// Redeployer is the manager's connections when they can redeploy, else nil; Redeployed drops what is remembered of
	// the computers, since a redeploy can change a node's version and capabilities (#22242).
	Redeployer func() Redeployer
	Redeployed func()
}

// Redeployer puts Persona on a computer again.
type Redeployer interface {
	Redeploy(ctx context.Context, id string) error
}

// machineTools are the computers' tools in the order the assistant lists them. A tool's description and schema are in
// internal/prompts; the checks every call passes first are package assistant's.
var machineTools = []struct {
	name   string
	answer func(m module, ctx context.Context, machine string, args json.RawMessage) (string, error)
}{
	{"machines_list", module.list},
	{"machine_redeploy", module.redeploy},
}

// ToolNames are the names of the computers' tools, in the order the assistant lists them.
func ToolNames() []string {
	names := make([]string, 0, len(machineTools))
	for _, t := range machineTools {
		names = append(names, t.name)
	}
	return names
}

type module struct{ ports ports }

// NewModule is the kernel module that answers the computers' tools.
func NewModule(p Ports) seam.Module { return module{ports: p} }

func (module) Name() seam.ModuleName { return seam.NewModuleName("machine-tools") }

func (m module) Register(k seam.Kernel) {
	for _, t := range machineTools {
		k.Tool(seam.NewTool(t.name, func(ctx context.Context, args json.RawMessage) (string, error) {
			machine, _ := platform.ToolCallerFromContext(ctx)
			return t.answer(m, ctx, machine, args)
		}))
	}
}

func (m module) list(ctx context.Context, _ string, args json.RawMessage) (string, error) {
	var in struct {
		Detail    string `json:"detail"`
		MachineID string `json:"machine_id"`
	}
	if len(args) > 0 {
		if err := json.Unmarshal(args, &in); err != nil {
			return "", fmt.Errorf("invalid machines_list arguments: %w", err)
		}
	}
	switch detail := strings.TrimSpace(in.Detail); detail {
	case "":
		return m.resources(ctx)
	case "launch":
		out, err := json.Marshal(struct {
			Detail    string                               `json:"detail"`
			Computers []assistantwire.LaunchCatalogMachine `json:"computers"`
		}{Detail: "launch", Computers: m.ports.LaunchCatalog(ctx, strings.TrimSpace(in.MachineID))})
		return string(out), err
	default:
		return "", fmt.Errorf("unsupported machines_list detail %q (supported: \"launch\")", detail)
	}
}

func (m module) resources(ctx context.Context) (string, error) {
	snaps, complete, excluded, err := m.ports.Snapshots(ctx)
	if err != nil {
		return "", err
	}
	rows := make([]placement.MachineFacts, 0, len(snaps))
	for _, snap := range snaps {
		rows = append(rows, snap.Facts())
	}
	out, err := json.Marshal(struct {
		Complete        bool                                           `json:"complete"`
		ExcludedCount   int                                            `json:"excluded_count"`
		Machines        []placement.MachineFacts                       `json:"machines"`
		Recommendations []assistantwire.MachinePlacementRecommendation `json:"recommendations"`
	}{complete, excluded, rows, m.ports.Recommend(ctx, snaps)})
	return string(out), err
}

func (m module) redeploy(ctx context.Context, current string, args json.RawMessage) (string, error) {
	var in struct {
		Machine string `json:"machine"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return "", err
	}
	selector := strings.TrimSpace(in.Machine)
	if selector == "" {
		return "", errors.New("machine is required")
	}
	list, complete, err := m.ports.Devices(ctx)
	if err != nil {
		return "", fmt.Errorf("machine list unavailable: %w", err)
	}
	target, err := selected(list, complete, selector)
	if err != nil {
		return "", err
	}
	if target.ID == current {
		return "", errors.New("cannot redeploy the machine running this conversation; call this tool from another machine")
	}
	d := m.ports.Redeployer()
	if d == nil {
		return "", errors.New("machine redeployment is unavailable")
	}
	if err := d.Redeploy(ctx, target.ID); err != nil {
		return "", err
	}
	m.ports.Redeployed()
	return fmt.Sprintf("Redeploy of %s (%s) was successful.", target.Name, target.ID), nil
}

// selected is the computer selector names: by its ID, or by its exact name when the list is complete and only one has it.
func selected(list []assistantwire.Device, complete bool, selector string) (assistantwire.Device, error) {
	for _, d := range list {
		if d.ID == selector {
			return d, nil
		}
	}
	if !complete {
		return assistantwire.Device{}, errors.New("machine list is incomplete; use a machine ID")
	}
	var target assistantwire.Device
	found := false
	for _, d := range list {
		if d.Name != selector {
			continue
		}
		if found {
			return assistantwire.Device{}, fmt.Errorf("machine name %q is ambiguous; use its ID", selector)
		}
		target, found = d, true
	}
	if !found {
		return assistantwire.Device{}, fmt.Errorf("no machine %q", selector)
	}
	return target, nil
}
