package startops

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/workspace"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type segmentStore interface {
	AdvanceExtensionTurn(context.Context, db.AssistantTurn, db.ExtensionTurnInput, string) error
}

func (t WorkspaceTurns) WithSegments(call func(context.Context, assistantwire.SessionRef, string, map[string]any) (json.RawMessage, error), directory func(context.Context, string, string) (string, error), message func(context.Context, assistantwire.SendParams) (map[string]any, error), changed func()) WorkspaceTurns {
	t.segment, t.directory, t.message, t.changed = call, directory, message, changed
	return t
}

func (t WorkspaceTurns) supportsEmpty(ctx context.Context, machine string) bool {
	if t.segment == nil {
		return false
	}
	raw, err := t.segment(ctx, assistantwire.SessionRef{MachineID: machine}, "assistant.segment.check", map[string]any{"launcher": "agy"})
	var check struct {
		Registered, Prepare bool
		Engine              string
		Empty               workspace.StartMode `json:"empty_prepare"`
	}
	return err == nil && json.Unmarshal(raw, &check) == nil && check.Registered && check.Prepare && check.Engine == workspace.AgyEngine && check.Empty == workspace.EmptyPrepare
}

var ErrUnconfirmedSegment = errors.New("workspace: unconfirmed segment operation")

func (t WorkspaceTurns) prepareSegment(ctx context.Context, store segmentStore, row db.AssistantTurn, in db.ExtensionTurnInput, cwd string) (string, error) {
	p := in.Empty
	if p.Physical != "" {
		return p.Physical, nil
	}
	args := map[string]any{"operation_id": "workspace:" + in.Root.SessionID, "launcher": in.Launcher, "empty_prepare": p.Mode}
	if !p.Preparing {
		if err := store.AdvanceExtensionTurn(ctx, row, in, ""); err != nil {
			return "", err
		}
		args["cwd"] = cwd
		raw, err := t.segment(ctx, in.Root, "assistant.segment.prepare", args)
		if id := preparedID(raw); err == nil && id != "" {
			return id, nil
		}
	}
	raw, err := t.segment(ctx, in.Root, "assistant.segment.receipt", args)
	if id := preparedID(raw); err == nil && id != "" {
		return id, nil
	}
	return "", ErrUnconfirmedSegment
}

func preparedID(raw json.RawMessage) string {
	var reply struct {
		Prepared, Unknown bool
		ID                string              `json:"session_id"`
		Empty             workspace.StartMode `json:"empty_prepare"`
	}
	if json.Unmarshal(raw, &reply) != nil || !reply.Prepared || reply.Unknown || reply.Empty != workspace.EmptyPrepare || !workspace.ValidPhysical(reply.ID) {
		return ""
	}
	return reply.ID
}

func accepted(raw json.RawMessage) bool {
	var r struct{ Accepted, Rejected, Unknown bool }
	return json.Unmarshal(raw, &r) == nil && r.Accepted && !r.Rejected && !r.Unknown
}

// RunEmpty never retries an unacknowledged write. Only the scoped operation
// and the exact physical session/client pair can supply missing receipts.
func (t WorkspaceTurns) RunEmpty(ctx context.Context, row db.AssistantTurn, in db.ExtensionTurnInput) (*proto.Session, error) {
	store, ok := t.store.(segmentStore)
	if !ok || in.Empty == nil || t.segment == nil || t.changed == nil || t.message == nil || t.directory == nil {
		return nil, ErrWorkspaceStartUnavailable
	}
	p, root := in.Empty, in.Root
	result := &proto.Session{MachineID: root.MachineID, SessionID: root.SessionID, Assistant: true, Launcher: in.Launcher, Agent: "agy", Status: proto.StatusWorking, State: proto.StateWorking}
	if in.Policy != nil {
		result.Space = in.Policy.Space
	}
	if !p.Sending {
		err := t.startSegment(ctx, store, row, in)
		if err == nil {
			return result, nil
		}
		if !errors.Is(err, ErrUnconfirmedSegment) || !p.Sending {
			return nil, err
		}
	}
	raw, err := t.segment(ctx, root, "assistant.segment.input", map[string]any{"session_id": p.Physical, "client_msg_id": row.ID})
	if err == nil && accepted(raw) {
		return result, nil
	}
	return nil, ErrUnconfirmedSegment
}

func (t WorkspaceTurns) startSegment(ctx context.Context, store segmentStore, row db.AssistantTurn, in db.ExtensionTurnInput) error {
	space, err := t.authorize(ctx, in)
	if err != nil {
		return err
	}
	root, p := in.Root, in.Empty
	cwd, err := t.directory(ctx, root.MachineID, space)
	if err != nil {
		return err
	}
	if cwd == "" {
		return workspace.Conflict
	}
	physical, err := t.prepareSegment(ctx, store, row, in, cwd)
	if err != nil {
		return err
	}
	if p.Physical == "" {
		if err := store.AdvanceExtensionTurn(ctx, row, in, physical); err != nil {
			return err
		}
	}
	t.changed()
	// Use the public root for owner input, including protected-space checks.
	// Only the node call below carries the private physical identity.
	params, err := t.message(ctx, assistantwire.SendParams{MachineID: root.MachineID, SessionID: root.SessionID, OriginDeviceID: wireids.DeviceID(row.DeviceID), Params: map[string]any{"text": in.Text, "client_msg_id": row.ID, "launcher": in.Launcher}})
	if err != nil {
		return err
	}
	if params == nil || params["launcher"] != in.Launcher || params["client_msg_id"] != row.ID {
		return workspace.Conflict
	}
	if _, err := t.authorize(ctx, in); err != nil {
		return err
	}
	if err := store.AdvanceExtensionTurn(ctx, row, in, physical); err != nil {
		return err
	}
	params["session_id"], params["cwd"], params["resume_only"] = physical, cwd, true
	params["operation_id"], params["empty_prepare"] = "workspace:"+root.SessionID, p.Mode
	raw, err := t.segment(ctx, root, "assistant.segment.input", params)
	if err != nil || !accepted(raw) {
		return ErrUnconfirmedSegment
	}
	return nil
}
