package update

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/nodeupdate"
	"github.com/nwverse/persona/server/internal/proto"
)

// Host is the connection-scoped node state the update flow reads or writes.
// The root package owns these operations; the update package owns the command
// ordering and its admission/preflight state.
type Host interface {
	MachineUID() string
	VerifySwitchIdle(ctx context.Context) bool
	TriggerBundleUpdate(ctx context.Context, params json.RawMessage) (proto.NodeUpdateTriggerBundleResult, error)
	AnnouncesHotUpdate() bool
	RecordCommit(id, target string) error
	Confirmable(version string) error
	Confirmed(version string)
}

// GraceSetter applies the handoff grace of the resident reload drain.
type GraceSetter interface {
	SetGrace(grace time.Duration)
}

// Service owns the node.update.* command flow for one connection generation.
// The manager is the process-long updater shared by every connection; the
// admission is this connection's own.
type Service struct {
	updater   *nodeupdate.Manager
	admission Admission
	host      Host
	grace     GraceSetter
	logf      func(string, ...any)
}

// NewService binds the connection-scoped host and logger. The update manager
// is injected through SetUpdater when the resident factory builds it (or stays
// nil for a stdio node).
func NewService(host Host, logf func(string, ...any)) Service {
	return Service{host: host, logf: logf}
}

// SetUpdater injects the process-long update manager after construction.
func (s *Service) SetUpdater(updater *nodeupdate.Manager) { s.updater = updater }

// SetGraceSetter binds the resident reload's grace control.
func (s *Service) SetGraceSetter(grace GraceSetter) { s.grace = grace }

// Enter admits a non-read-only RPC against the upgrade seal. The caller runs
// it before the method span and releases it when the call returns.
func (s *Service) Enter() (func(), error) { return s.admission.Enter() }

// Handle answers one node.update.* method in the original order: idle proof,
// bundle trigger, then capability-gated update transactions.
func (s *Service) Handle(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	if method == nodeproto.MethodUpdateCheckIdle {
		return s.admission.Check(ctx, raw, s.host.MachineUID(), s.host.VerifySwitchIdle)
	}
	if method == nodeproto.MethodUpdateTriggerBundle {
		return s.host.TriggerBundleUpdate(ctx, raw)
	}
	if ok, reason := s.updater.Capability(); !ok {
		return nil, fmt.Errorf("node update unavailable: %s", reason)
	}
	switch method {
	case "node.update.begin":
		var p proto.NodeUpdateBeginParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return s.updater.Begin(p)
	case "node.update.pull":
		var p proto.NodeUpdatePullParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return s.updater.Pull(ctx, p)
	case "node.update.chunk":
		// Bound the base64 payload before decoding an untrusted allocation.
		if len(raw) > 2*nodeupdate.MaxChunk+1024 {
			return nil, fmt.Errorf("node chunk exceeds limit")
		}
		var p proto.NodeUpdateChunkParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return s.updater.Chunk(p)
	case "node.update.commit":
		var p proto.NodeUpdateCommitParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if p.HandoffGraceSeconds != nil && (*p.HandoffGraceSeconds < 0 || *p.HandoffGraceSeconds > proto.MaxNodeUpdateHandoffGraceSeconds) {
			return nil, fmt.Errorf("handoff_grace_seconds must be between 0 and %d", proto.MaxNodeUpdateHandoffGraceSeconds)
		}
		// Every session is held by a detached session host and handed over at the exit, so the commit never waits for
		// busy conversations or refuses with node_update_busy. The runner inventory transaction still binds the update
		// to its conversations for node.update.confirm accounting (runnerHandoverConfirmable).
		hot := s.host.AnnouncesHotUpdate()
		result, err := s.updater.Commit(ctx, p.ID, nil)
		if err == nil && hot {
			if err := s.host.RecordCommit(p.ID, s.updater.PendingTarget(p.ID)); err != nil {
				s.logf("node update: runner inventory for %s: %v", p.ID, err)
			}
		}
		if err == nil && p.HandoffGraceSeconds != nil {
			s.grace.SetGrace(time.Duration(*p.HandoffGraceSeconds) * time.Second)
		}
		return result, err
	case "node.update.abort":
		var p proto.NodeUpdateAbortParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, s.updater.Abort(p.ID)
	case "node.update.confirm":
		var p proto.NodeUpdateConfirmParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		// A hot update is confirmed only once every runner it counted is accounted for (runner_handover.go).
		if err := s.host.Confirmable(p.Version); err != nil {
			return nil, err
		}
		if err := s.updater.Confirm(p.Version); err != nil {
			return nil, err
		}
		s.host.Confirmed(p.Version)
		return map[string]bool{"ok": true}, nil
	default:
		return nil, fmt.Errorf("unknown node update method %q", method)
	}
}
