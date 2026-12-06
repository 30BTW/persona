package assistant

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistant/filetransfer"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

// file_transfer (#14683, docs/protocol/file-transfer.md "Agents and the assistant"): an Agent or an assistant
// conversation copies a file or a folder between its own computer and another of the user's, in one call.
// One end is always the caller's physical computer; core validation and formatting live in assistant/filetransfer.

const fileTransferTool = "file_transfer"

func (s *Service) fileTransferTools(ctx context.Context) []proto.Tool {
	if s.physicalDevices() == nil || !s.hello(ctx).Agents.FileTransfer.On() {
		return nil
	}
	return toolsNamed([]string{fileTransferTool})
}

func isWindowsAbs(p string) bool { return filetransfer.IsWindowsAbs(p) }

func (s *Service) fileTransferToolCall(ctx context.Context, machine, session string, args json.RawMessage, assistant bool) proto.ToolResult {
	text, err := s.fileTransfer(ctx, machine, session, args, assistant)
	if err != nil {
		return proto.TextResult(err.Error(), true)
	}
	return proto.TextResult(text, false)
}

// fileTransferCallerMachine returns the physical computer running this turn so logical conversations whose
// public root moved or was removed still transfer from/to their active physical host.
func (s *Service) fileTransferCallerMachine(ctx context.Context, machine, session string, assistant bool) string {
	if caller, ok := ctx.Value(logicalAuthenticatedKey{}).(logicalAuthenticated); ok &&
		caller.Machine == machine && caller.Session == session && caller.current() && caller.PhysicalMachine != "" {
		return caller.PhysicalMachine
	}
	if assistant && machine != "" && session != "" {
		if exec := s.logicalExecutionMachine(ctx, machine, session); exec != "" {
			return exec
		}
	}
	return machine
}

type fileTransferPhysical struct{ d Devices }

func (p fileTransferPhysical) Has(id string) bool         { return p.d.Has(id) }
func (p fileTransferPhysical) Canonical(id string) string { return p.d.Canonical(id) }
func (p fileTransferPhysical) Summary(id string) (filetransfer.Machine, bool) {
	m, ok := p.d.Summary(id)
	return filetransfer.Machine{ID: m.ID, Name: m.Name, Home: m.Home, Online: m.Online}, ok
}
func (p fileTransferPhysical) List() []filetransfer.Machine {
	raw := p.d.List()
	out := make([]filetransfer.Machine, len(raw))
	for i, m := range raw {
		out[i] = filetransfer.Machine{ID: m.ID, Name: m.Name, Home: m.Home, Online: m.Online}
	}
	return out
}
func (p fileTransferPhysical) AgentTransfer(ctx context.Context, t devices.AgentTransfer) (devices.AgentTransferResult, error) {
	return p.d.AgentTransfer(ctx, t)
}

func (s *Service) fileTransfer(ctx context.Context, machine, session string, args json.RawMessage, assistant bool) (string, error) {
	var phys filetransfer.Physical
	if d := s.physicalDevices(); d != nil {
		phys = fileTransferPhysical{d: d}
	}
	raw := s.devices(ctx)
	catalog := make([]filetransfer.Machine, len(raw))
	for i, m := range raw {
		catalog[i] = filetransfer.Machine{ID: m.ID, Name: m.Name, SSHHost: m.SSHHost, Home: m.Home, Online: m.Online}
	}
	return filetransfer.Execute(ctx, filetransfer.Call{
		Enabled:     s.hello(ctx).Agents.FileTransfer.On(),
		Physical:    phys,
		Catalog:     catalog,
		Here:        s.fileTransferCallerMachine(ctx, machine, session, assistant),
		Session:     session,
		Assistant:   assistant,
		Args:        args,
		SameMachine: s.sameMachine,
		TrustErr:    s.machineTrust,
	})
}
