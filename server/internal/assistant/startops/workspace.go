package startops

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/workspace"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

var ErrWorkspaceStartUnavailable = errors.New("workspace: stable session identity unavailable")
var ErrWorkspaceOperationReused = errors.New("workspace: operation id reused with different input")

type workspaceStartRefusal struct {
	reason extwire.StartUnavailableReason
}

func (workspaceStartRefusal) Error() string { return ErrWorkspaceStartUnavailable.Error() }
func (workspaceStartRefusal) Unwrap() error { return ErrWorkspaceStartUnavailable }

// WorkspaceStartReason returns the classified reason, if the start check established one.
func WorkspaceStartReason(err error) extwire.StartUnavailableReason {
	if refusal, ok := errors.AsType[workspaceStartRefusal](err); ok {
		return refusal.reason
	}
	return ""
}

type WorkspaceStore interface {
	InteractiveStore
	ProtectedWorkspace(context.Context, string, string) (*db.ExtensionConversationBinding, error)
	EnqueueExtensionTurn(context.Context, db.AssistantTurn, db.ExtensionTurnScope, assistantwire.SessionRef) (*db.AssistantTurn, error)
	ExtensionConversationBinding(context.Context, db.ExtensionConversationKey) (*db.ExtensionConversationBinding, error)
}

type workspaceAuthority interface {
	VerifyWorkspace(context.Context, *db.ExtensionConversationBinding) (connector.SpaceBinding, error)
}

type WorkspaceTurns struct {
	segment   func(context.Context, assistantwire.SessionRef, string, map[string]any) (json.RawMessage, error)
	directory func(context.Context, string, string) (string, error)
	message   func(context.Context, assistantwire.SendParams) (map[string]any, error)
	changed   func()
	authority workspaceAuthority
	track     func(context.Context, string) (connector.SpaceBinding, bool)
	store     WorkspaceStore
	defaults  func(context.Context) (string, string)
	launchers func(context.Context, string) ([]assistantwire.ConfiguredLauncher, error)
	newID     func() string
	wake      chan<- struct{}
}

func NewWorkspaceTurns(store WorkspaceStore, defaults func(context.Context) (string, string), launchers func(context.Context, string) ([]assistantwire.ConfiguredLauncher, error), newID func() string, wake chan<- struct{}) WorkspaceTurns {
	return WorkspaceTurns{store: store, defaults: defaults, launchers: launchers, newID: newID, wake: wake}
}

func (turns WorkspaceTurns) checkStart(ctx context.Context, machine, name string) (workspace.StartMode, error) {
	if machine == "" {
		return "", workspaceStartRefusal{extwire.StartNoDevice}
	}
	launchers, err := turns.launchers(ctx, machine)
	// A list read relayed over the bus can still carry the device's error code.
	remote, _ := errors.AsType[*rpc.Error](err)
	switch {
	case errors.Is(err, assistantwire.ErrNoDevice), remote != nil && remote.Code == devicewire.CodeNoDevice:
		return "", workspaceStartRefusal{extwire.StartNoDevice}
	case errors.Is(err, apierr.ErrReconnecting), remote != nil && remote.Code == devicewire.CodeNodeReconnecting: // ErrReconnecting also matches ErrOffline.
		return "", workspaceStartRefusal{extwire.StartNodeReconnecting}
	case errors.Is(err, apierr.ErrOffline), remote != nil && remote.Code == devicewire.CodeMachineOffline:
		return "", workspaceStartRefusal{extwire.StartMachineOffline}
	case err != nil || name == "":
		return "", workspaceStartRefusal{extwire.StartLauncherUnavailable}
	}
	for _, launcher := range launchers {
		if launcher.Name != name {
			continue
		}
		agent := cmp.Or(launcher.AgentType, launcher.Agent, launcher.Name)
		if name == "agy" && agent == "agy" && turns.supportsEmpty(ctx, machine) {
			return workspace.EmptyPrepare, nil
		}
		if name != "agy" && name != "codex" && !proto.IsExternalLauncher(name) && !launcher.Assistant && agent == "claude" &&
			(launcher.Source == "" || launcher.Source == "zshrc" || launcher.Source == "path" || launcher.Source == "persona") {
			return workspace.StableID, nil
		}
		return "", workspaceStartRefusal{extwire.StartLauncherUnsupported}
	}
	return "", workspaceStartRefusal{extwire.StartLauncherUnavailable}
}

// CheckStart checks whether the current Assistant selection can start a new workspace discussion.
func (turns WorkspaceTurns) CheckStart(ctx context.Context) error {
	if turns.store == nil {
		return ErrWorkspaceStartUnavailable
	}
	machine, launcher := turns.defaults(ctx)
	_, err := turns.checkStart(ctx, machine, launcher)
	return err
}

func (turns WorkspaceTurns) Admit(ctx context.Context, scope db.ExtensionTurnScope, device, id, text string) (*db.AssistantTurn, error) {
	op, ok := NormalizeOpID(id)
	if !ok || strings.TrimSpace(text) == "" {
		return nil, i18n.Err("http-status.bad_request")
	}
	if turns.store == nil {
		return nil, ErrWorkspaceStartUnavailable
	}
	input := db.ExtensionTurnInput{Policy: scope.Policy, Key: scope.Key, ReplaceRevision: scope.ReplaceRevision, Text: text}
	intent, err := json.Marshal(input)
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256(intent)
	turn := db.AssistantTurn{ID: string(op), DeviceID: sanitizeDeviceID(device), Digest: hex.EncodeToString(digest[:])}
	row, err := turns.store.AssistantTurn(ctx, turn.ID)
	if err == nil && row == nil {
		machine, launcher := turns.defaults(ctx)
		mode, startErr := turns.checkStart(ctx, machine, launcher)
		if scope.Policy != nil {
			if _, err := turns.verify(ctx, &db.ExtensionConversationBinding{ExtensionConversationKey: scope.Key, Policy: scope.Policy}); err != nil {
				return nil, err
			}
		}
		if startErr != nil {
			return nil, startErr
		}
		input.Root = assistantwire.SessionRef{MachineID: machine, SessionID: turns.newID()}
		input.Launcher = launcher
		scope.Mode = mode
		if mode == workspace.EmptyPrepare {
			input.Empty = &workspace.Preparation{Mode: mode, Storage: scope.StorageID, Updated: scope.UpdatedAt}
		}
		turn.Input, err = marshalWorkspace(input, i18n.From(ctx))
		if err != nil {
			return nil, err
		}
		row, err = turns.store.EnqueueExtensionTurn(ctx, turn, scope, input.Root)
	}
	if err != nil {
		return nil, err
	}
	if row == nil || row.Digest != turn.Digest {
		return nil, ErrWorkspaceOperationReused
	}
	WakeInteractiveTurns(turns.wake)
	return row, nil
}

func (turns WorkspaceTurns) Prepare(ctx context.Context, input db.ExtensionTurnInput, id string) (assistantwire.StartParams, error) {
	if input.Empty != nil {
		return assistantwire.StartParams{}, db.ErrExtensionBindingConflict
	}
	space, err := turns.authorize(ctx, input)
	if err != nil {
		return assistantwire.StartParams{}, err
	}
	return assistantwire.StartParams{Space: space, Text: input.Text, Launcher: input.Launcher, RequireLauncher: true,
		MachineID: input.Root.MachineID, NewSessionID: input.Root.SessionID, ClientMsgID: id}, nil
}

func (turns WorkspaceTurns) authorize(ctx context.Context, input db.ExtensionTurnInput) (string, error) {
	if turns.store == nil {
		return "", ErrWorkspaceStartUnavailable
	}
	mode, startErr := turns.checkStart(ctx, input.Root.MachineID, input.Launcher)
	if startErr == nil && (mode == workspace.EmptyPrepare) != (input.Empty != nil) {
		return "", workspaceStartRefusal{extwire.StartLauncherUnsupported}
	}
	row, err := turns.store.ExtensionConversationBinding(ctx, input.Key)
	if err != nil {
		return "", err
	}
	if row == nil || row.Status != "active" || row.Archived || row.Conversation != input.Root {
		return "", db.ErrExtensionBindingConflict
	}
	if input.Empty != nil && (turns.authority == nil || row.Revision != input.Revision) {
		return "", db.ErrExtensionBindingConflict
	}
	if row.ExtensionConversationKey != input.Key || (row.Policy == nil) != (input.Policy == nil) ||
		row.Policy != nil && (input.Revision <= 0 || row.Revision != input.Revision || *row.Policy != *input.Policy) {
		return "", db.ErrExtensionBindingConflict
	}
	space, err := turns.verify(ctx, row)
	if err != nil {
		return "", err
	}
	if startErr != nil {
		return "", startErr
	}
	return space, nil
}

// WithAuthority connects the worker to the same live manager and track
// registry used for extension calls. Missing authority denies protected work.
func (turns WorkspaceTurns) WithAuthority(source any, track func(context.Context, string) (connector.SpaceBinding, bool)) WorkspaceTurns {
	turns.authority, _ = source.(workspaceAuthority)
	turns.track = track
	return turns
}

func (turns WorkspaceTurns) verify(ctx context.Context, row *db.ExtensionConversationBinding) (string, error) {
	if turns.authority == nil {
		if row.Policy == nil {
			return "", nil
		}
		return "", db.ErrExtensionBindingConflict
	}
	b, err := turns.authority.VerifyWorkspace(ctx, row)
	if err != nil {
		return "", db.ErrExtensionBindingConflict
	}
	if row.Policy == nil {
		return "", nil
	}
	if !b.Valid() || b.Space() == "" || b.Space() != row.Policy.Space || b.Kind() != row.Policy.Kind || b.Extension() != row.ExtensionID || b.Installation() != row.InstallationScope {
		return "", db.ErrExtensionBindingConflict
	}
	return b.Space(), nil
}

func (turns WorkspaceTurns) RegisteredTrack(ctx context.Context, b connector.SpaceBinding) bool {
	if turns.track == nil {
		return false
	}
	live, ok := turns.track(ctx, b.Space())
	return ok && live == b
}

func (turns WorkspaceTurns) CheckFollowup(ctx context.Context, machine, session string, knownSpace func(context.Context, string, string, bool) (string, bool)) error {
	if turns.store == nil || session == "" {
		return nil
	}
	row, err := turns.store.ProtectedWorkspace(ctx, machine, session)
	if err != nil || row == nil {
		return err
	}
	if row.Policy == nil || row.Status != "active" || row.Archived {
		return db.ErrExtensionBindingConflict
	}
	space, err := turns.verify(ctx, row)
	if err != nil {
		return err
	}
	if live, ok := knownSpace(ctx, machine, session, true); !ok || live != space {
		return db.ErrExtensionBindingConflict
	}
	return nil
}

// A rollback runner recognizes only workspace, start and handoff. It must
// see none of those fields for protected work, even before the first claim.
func marshalWorkspace(input db.ExtensionTurnInput, lang i18n.Lang) (json.RawMessage, error) {
	if input.Empty != nil {
		return json.Marshal(struct {
			Empty db.ExtensionTurnInput `json:"empty_workspace"`
			Lang  i18n.Lang             `json:"lang,omitempty"`
		}{input, lang})
	}
	if input.Policy != nil {
		return json.Marshal(struct {
			Protected db.ExtensionTurnInput `json:"protected_workspace"`
			Lang      i18n.Lang             `json:"lang,omitempty"`
		}{input, lang})
	}
	return json.Marshal(struct {
		Workspace db.ExtensionTurnInput `json:"workspace"`
		Lang      i18n.Lang             `json:"lang,omitempty"`
	}{input, lang})
}

func DecodeWorkspace(ordinary, protected *db.ExtensionTurnInput, other bool) (*db.ExtensionTurnInput, error) {
	if ordinary != nil && ordinary.Empty != nil || protected != nil && protected.Empty != nil {
		return nil, db.ErrExtensionBindingConflict
	}
	if protected == nil {
		if ordinary != nil && (ordinary.Policy != nil || ordinary.Revision != 0 || other) {
			return nil, db.ErrExtensionBindingConflict
		}
		return ordinary, nil
	}
	if ordinary != nil || other || protected.Policy == nil || protected.Revision <= 0 {
		return nil, db.ErrExtensionBindingConflict
	}
	return protected, nil
}

func DecodeTurn(ordinary, protected, empty *db.ExtensionTurnInput, other bool) (*db.ExtensionTurnInput, error) {
	if empty == nil {
		return DecodeWorkspace(ordinary, protected, other)
	}
	p := empty.Empty
	if other || ordinary != nil || protected != nil || empty.Revision <= 0 || empty.Launcher != "agy" || p == nil || p.Mode != workspace.EmptyPrepare || p.Sending && p.Physical == "" || p.Physical != "" && (!p.Preparing || !workspace.ValidPhysical(p.Physical)) {
		return nil, db.ErrExtensionBindingConflict
	}
	return empty, nil
}

func WorkspaceErrorMachine(handoff *assistantwire.QueuedHandoff, workspace *db.ExtensionTurnInput, startMain bool, startMachine, mainMachine, defaultMachine string) string {
	var handoffMachine, workspaceMachine string
	if handoff != nil && handoff.Session != nil {
		handoffMachine = handoff.Session.MachineID
	}
	if workspace != nil {
		workspaceMachine = workspace.Root.MachineID
	}
	return TurnTargetMachine(handoff != nil && handoff.Main, startMain, handoffMachine, workspaceMachine, startMachine, mainMachine, defaultMachine)
}
