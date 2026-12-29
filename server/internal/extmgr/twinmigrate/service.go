// Package twinmigrate owns Inbox AI twin migration snapshots and compare-and-rebind policy. The extmgr root supplies
// the existing locked settings operations as callbacks; this package does not import the root or assistant/migrate.
//
//persona:layer library
package twinmigrate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

const (
	snapshotVersion = 1
	machineKey      = "inbox.agent.machine"
)

// ErrInboxTwinMigrationConflict means the live Inbox twin binding no longer matches the snapshot required for a safe
// migration write. The composition layer can map it without importing assistant/migrate here.
var ErrInboxTwinMigrationConflict = errors.New("inbox twin migration conflict")

// Current is the machine-related part of the effective twin settings. Its fields stay private to keep this migration
// contract behavior-focused; the root adapter constructs it with NewCurrent.
type Current struct {
	machine           string
	configuredMachine string
	overridden        bool
	writable          bool
}

func NewCurrent(machine, configuredMachine string, overridden, writable bool) Current {
	return Current{machine: machine, configuredMachine: configuredMachine, overridden: overridden, writable: writable}
}

// Decision tells the root write adapter whether to skip an idempotent write or clear the machine override while
// restoring configuration provenance.
type Decision struct {
	skip  bool
	clear bool
}

func (d Decision) Skip() bool  { return d.skip }
func (d Decision) Clear() bool { return d.clear }

// Check runs under the root twin lock immediately before its machine write.
type Check func(current Current) (Decision, error)

type ReadFunc func(context.Context) (Current, error)
type WriteMachineFunc func(context.Context, string, Check) (Current, error)

type Service struct {
	read         ReadFunc
	writeMachine WriteMachineFunc
	title        func() string
}

// New connects migration policy to the existing settings decoder and locked setter. writeMachine preserves the root
// setter's validation, error identity, cache invalidation and assistant notification behavior.
func New(read ReadFunc, writeMachine WriteMachineFunc, title func() string) *Service {
	return &Service{read: read, writeMachine: writeMachine, title: title}
}

type snapshot struct {
	Version           int    `json:"version"`
	Machine           string `json:"machine"`
	MachineOverridden *bool  `json:"machine_overridden,omitempty"`
}

func newSnapshot(state Current) snapshot {
	overridden := state.overridden
	return snapshot{Version: snapshotVersion, Machine: state.machine, MachineOverridden: &overridden}
}

func decodeSnapshot(raw json.RawMessage) (snapshot, error) {
	var wire struct {
		Version           int     `json:"version"`
		Machine           *string `json:"machine"`
		MachineOverridden *bool   `json:"machine_overridden"`
	}
	if len(raw) == 0 {
		return snapshot{}, errors.New("empty snapshot")
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		return snapshot{}, err
	}
	if wire.Machine == nil {
		return snapshot{}, errors.New("snapshot machine is missing or null")
	}
	// Version zero accepts a minimal {"machine":"..."} form. Version one additionally compares whether the machine
	// came from a database override rather than the manager configuration.
	if wire.Version != 0 && wire.Version != snapshotVersion {
		return snapshot{}, fmt.Errorf("unsupported snapshot version %d", wire.Version)
	}
	return snapshot{Version: wire.Version, Machine: *wire.Machine, MachineOverridden: wire.MachineOverridden}, nil
}

func (s snapshot) matches(state Current) bool {
	if s.Machine != state.machine {
		return false
	}
	return s.MachineOverridden == nil || *s.MachineOverridden == state.overridden
}

func provenance(overridden bool) string {
	if overridden {
		return "database"
	}
	return "config"
}

func expectedProvenance(overridden *bool) string {
	if overridden == nil {
		return "any"
	}
	return provenance(*overridden)
}

// MigrationInspect reports whether the Inbox twin follows source. An empty explicit machine follows the assistant's
// primary machine, which is source in a migration plan.
func (s *Service) MigrationInspect(ctx context.Context, source string) (assistantwire.AssistantMigrationItem, error) {
	state, err := s.read(ctx)
	if err != nil {
		return assistantwire.AssistantMigrationItem{}, err
	}
	item := assistantwire.AssistantMigrationItem{
		ID:   "inbox_twin",
		Kind: assistantwire.AssistantMigrationInboxTwin,
		Path: machineKey,
	}
	if s.title != nil {
		item.Title = s.title()
	}
	switch {
	case source == "":
		item.Status = assistantwire.AssistantMigrationBlocked
		item.ReasonCode = "source_machine_unknown"
	case state.machine != "" && state.machine != source:
		item.Status = assistantwire.AssistantMigrationSkipped
		item.ReasonCode = "inbox_twin_not_on_source"
	case !state.writable:
		item.Status = assistantwire.AssistantMigrationBlocked
		item.ReasonCode = "inbox_twin_read_only"
	default:
		item.Status = assistantwire.AssistantMigrationReady
		item.Selected = true
	}
	return item, nil
}

// MigrationCapture returns an opaque compare-and-restore snapshot of the machine binding. Other twin settings are not
// part of the snapshot because migration changes only the machine and must not revert concurrent edits to them.
func (s *Service) MigrationCapture(ctx context.Context) (json.RawMessage, error) {
	state, err := s.read(ctx)
	if err != nil {
		return nil, err
	}
	return json.Marshal(newSnapshot(state))
}

// MigrationRebind moves only the Inbox twin machine. A retry already at target succeeds even though current no longer
// matches before. Any other concurrent machine change returns ErrInboxTwinMigrationConflict before a write.
func (s *Service) MigrationRebind(ctx context.Context, target string, before json.RawMessage) (json.RawMessage, error) {
	expected, err := decodeSnapshot(before)
	if err != nil {
		return nil, fmt.Errorf("decode before snapshot: %w", err)
	}
	check := func(current Current) (Decision, error) {
		if current.machine == target {
			return Decision{skip: true}, nil
		}
		if !expected.matches(current) {
			return Decision{}, fmt.Errorf("%w: expected machine %q (%s), found machine %q (%s)",
				ErrInboxTwinMigrationConflict, expected.Machine, expectedProvenance(expected.MachineOverridden),
				current.machine, provenance(current.overridden))
		}
		return Decision{}, nil
	}
	state, err := s.writeMachine(ctx, target, check)
	if err != nil {
		// Do not replace a storage error with a conflict: a failure after the commit is uncertain and the caller must be
		// able to retry it.
		return nil, err
	}
	return json.Marshal(newSnapshot(state))
}

// MigrationRestore returns the twin to before.Machine. It accepts either the after-binding or an already-restored
// machine, so an undo retry is idempotent. A different live binding is a conflict and is never overwritten.
func (s *Service) MigrationRestore(ctx context.Context, before, after json.RawMessage) error {
	previous, err := decodeSnapshot(before)
	if err != nil {
		return fmt.Errorf("decode before snapshot: %w", err)
	}
	var expectedAfter *snapshot
	if len(after) != 0 {
		decoded, decodeErr := decodeSnapshot(after)
		if decodeErr != nil {
			return fmt.Errorf("decode after snapshot: %w", decodeErr)
		}
		expectedAfter = &decoded
	}
	check := func(current Current) (Decision, error) {
		configRestore := previous.MachineOverridden != nil && !*previous.MachineOverridden &&
			current.configuredMachine == previous.Machine
		if current.machine == previous.Machine {
			switch {
			case previous.MachineOverridden == nil:
				return Decision{skip: true}, nil
			case *previous.MachineOverridden == current.overridden:
				return Decision{skip: true}, nil
			case configRestore:
				// Remove the undo's temporary database override so later manager-config changes keep applying. If the
				// configured machine changed, the explicit previous value remains in place instead.
				return Decision{clear: true}, nil
			case *previous.MachineOverridden:
				return Decision{}, nil
			default:
				// Clearing would expose a different configured machine; the effective machine is already restored.
				return Decision{skip: true}, nil
			}
		}
		if expectedAfter == nil {
			return Decision{}, fmt.Errorf("%w: after snapshot is unavailable and current machine %q is not before machine %q",
				ErrInboxTwinMigrationConflict, current.machine, previous.Machine)
		}
		if !expectedAfter.matches(current) {
			return Decision{}, fmt.Errorf("%w: expected after machine %q (%s), found machine %q (%s)",
				ErrInboxTwinMigrationConflict, expectedAfter.Machine, expectedProvenance(expectedAfter.MachineOverridden),
				current.machine, provenance(current.overridden))
		}
		if configRestore {
			return Decision{clear: true}, nil
		}
		return Decision{}, nil
	}
	_, err = s.writeMachine(ctx, previous.Machine, check)
	return err
}
