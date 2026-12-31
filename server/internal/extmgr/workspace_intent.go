package extmgr

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/boundthread"
	"github.com/nwverse/persona/server/internal/assistant/startops"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/workspacetarget"
)

var errWorkspaceUnavailable = workspacetarget.ErrUnavailable

type WorkspaceTurns interface {
	CheckStart(context.Context) error
	RegisteredTrack(context.Context, connector.SpaceBinding) bool
	Admit(context.Context, db.ExtensionTurnScope, string, string, string) (*db.AssistantTurn, error)
}

// WorkspaceIntent is host-owned. Neither the installation nor the owner can be supplied by the intent JSON.
type WorkspaceIntent struct {
	verified  workspacetarget.VerifiedWorkspaceTarget
	installed *extension.Extension
}

// The hub owns the personal workspace. The principal ID names a device, not a separate owner.
func workspaceOwner(ctx context.Context) string {
	caller := principalOf(ctx)
	if caller.Extension != "" || caller.Role != roleFull || caller.Paired || !(caller.Owner || byOwnDevice(ctx)) {
		return ""
	}
	return caller.Hub
}

func (manager *Manager) workspaceHost() workspacetarget.Host {
	return workspacetarget.New(manager.opts.ManagerID, manager.extensions.reg, manager.store, manager, manager.opts.ClaimedModule)
}

func (manager *Manager) ValidateWorkspaceIntent(ctx context.Context, source *extension.Extension, page wire.WorkspaceUIID, raw json.RawMessage) (WorkspaceIntent, error) {
	t, err := manager.workspaceHost().Verify(ctx, workspaceOwner(ctx), source, page, raw)
	if err != nil {
		return WorkspaceIntent{}, err
	}
	return WorkspaceIntent{verified: t, installed: source}, nil
}

func (manager *Manager) workspaceKey(ctx context.Context, target WorkspaceIntent) (db.ExtensionConversationKey, error) {
	scope, err := manager.workspaceHost().Scope(ctx, workspaceOwner(ctx), target.installed, target.verified, 0)
	return scope.Key, err
}

// VerifyWorkspaceTrack requires both the effective manifest grant and
// the assistant's current registered owner for this exact space.
func (manager *Manager) VerifyWorkspaceTrack(ctx context.Context, b connector.SpaceBinding) bool {
	if manager.opts.WorkspaceTurns == nil || !manager.VerifySpaceExtension(ctx, b) {
		return false
	}
	return manager.opts.WorkspaceTurns().RegisteredTrack(ctx, b)
}

// VerifyWorkspace checks the live registry again for dispatch and native follow-ups.
func (manager *Manager) VerifyWorkspace(ctx context.Context, row *db.ExtensionConversationBinding) (connector.SpaceBinding, error) {
	if manager.extensions == nil || manager.extensions.reg == nil {
		return connector.SpaceBinding{}, errWorkspaceUnavailable
	}
	return manager.workspaceHost().Check(ctx, row)
}

func (manager *Manager) checkWorkspaceStart(ctx context.Context, target WorkspaceIntent) error {
	if _, err := manager.workspaceKey(ctx, target); err != nil || manager.opts.WorkspaceTurns == nil {
		return errWorkspaceUnavailable
	}
	startErr := manager.opts.WorkspaceTurns().CheckStart(ctx)
	if startErr != nil {
		// The launcher list can take long enough for the workspace grant to change.
		if _, err := manager.workspaceKey(ctx, target); err != nil {
			return err
		}
	}
	return startErr
}

type workspaceBinding struct {
	status       boundthread.Status
	conversation *assistantwire.SessionRef
	revision     int64
}

func (manager *Manager) SendWorkspaceFirstTurn(ctx context.Context, target WorkspaceIntent, operationID, text string) (*db.AssistantTurn, workspaceBinding, error) {
	return manager.admitWorkspaceTurn(ctx, target, 0, operationID, text)
}

func (manager *Manager) ReplaceWorkspaceConversation(ctx context.Context, target WorkspaceIntent, revision int64, operationID, text string) (*db.AssistantTurn, workspaceBinding, error) {
	if revision <= 0 {
		return nil, workspaceBinding{}, db.ErrExtensionBindingConflict
	}
	return manager.admitWorkspaceTurn(ctx, target, revision, operationID, text)
}

func (manager *Manager) admitWorkspaceTurn(ctx context.Context, target WorkspaceIntent, revision int64, operationID, text string) (*db.AssistantTurn, workspaceBinding, error) {
	scope, err := manager.workspaceHost().Scope(ctx, workspaceOwner(ctx), target.installed, target.verified, revision)
	if err != nil || manager.opts.WorkspaceTurns == nil {
		return nil, workspaceBinding{}, errWorkspaceUnavailable
	}
	row, err := manager.opts.WorkspaceTurns().Admit(ctx, scope, principalOf(ctx).ID, operationID, text)
	if errors.Is(err, startops.ErrWorkspaceStartUnavailable) {
		if _, accessErr := manager.workspaceKey(ctx, target); accessErr != nil {
			return nil, workspaceBinding{}, accessErr
		}
	}
	if err != nil && !errors.Is(err, db.ErrExtensionBindingConflict) {
		return nil, workspaceBinding{}, err
	}
	status, root, currentRevision, resolveErr := manager.ResolveWorkspaceConversation(ctx, target)
	if resolveErr != nil {
		return nil, workspaceBinding{}, resolveErr
	}
	current := workspaceBinding{status: status, conversation: root, revision: currentRevision}
	if err != nil || status != boundthread.StatusActive() || row.TargetKey != root.MachineID+"/"+root.SessionID {
		return nil, current, db.ErrExtensionBindingConflict
	}
	return row, current, nil
}

func (manager *Manager) CheckWorkspaceBinding(ctx context.Context, target WorkspaceIntent, root assistantwire.SessionRef, revision int64) error {
	status, bound, current, err := manager.ResolveWorkspaceConversation(ctx, target)
	if err != nil {
		return err
	}
	if status != boundthread.StatusActive() || bound == nil || *bound != root || current != revision {
		return errWorkspaceUnavailable
	}
	return nil
}

type workspaceBindingWriter interface {
	UnbindExtensionConversation(context.Context, db.ExtensionConversationKey, int64) error
	InvalidateExtensionConversation(context.Context, db.ExtensionConversationKey, int64) error
}

func (manager *Manager) UnbindWorkspaceConversation(ctx context.Context, target WorkspaceIntent, revision int64) error {
	key, err := manager.workspaceKey(ctx, target)
	writer, ok := manager.store.(workspaceBindingWriter)
	if err != nil || !ok {
		return errWorkspaceUnavailable
	}
	return writer.UnbindExtensionConversation(ctx, key, revision)
}

func (manager *Manager) WorkspaceObjectDeleted(ctx context.Context, target WorkspaceIntent, revision int64) error {
	key, err := manager.workspaceKey(ctx, target)
	writer, ok := manager.store.(workspaceBindingWriter)
	if err != nil || !ok {
		return errWorkspaceUnavailable
	}
	return writer.InvalidateExtensionConversation(ctx, key, revision)
}

// ResolveWorkspaceConversation returns the state, optional logical root and revision for a host-side preflight.
// It never lists conversations or returns a target to the extension.
func (manager *Manager) ResolveWorkspaceConversation(ctx context.Context, target WorkspaceIntent) (boundthread.Status, *assistantwire.SessionRef, int64, error) {
	return manager.workspaceHost().Resolve(ctx, workspaceOwner(ctx), target.installed, target.verified)
}
