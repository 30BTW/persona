// Package workspacetarget resolves workspace intents against the manager's live
// installation and space authorities. No space selector crosses the UI boundary.
//
//persona:layer application
package workspacetarget

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/boundthread"
	"github.com/nwverse/persona/server/internal/assistant/boundthread/boundthreadadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/workspace"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/modapi"
)

var ErrUnavailable = errors.New("workspace: target unavailable")

type authority interface {
	modapi.InstallationProviderSource
	VerifyWorkspaceTrack(context.Context, connector.SpaceBinding) bool
}

type tracks interface {
	Tracks(context.Context) ([]db.Track, error)
}

type claimedSpace interface {
	WorkspaceSpace(modapi.InstallationProviderStatus) (string, bool)
}

type bindingReader interface {
	ExtensionConversationBinding(context.Context, db.ExtensionConversationKey) (*db.ExtensionConversationBinding, error)
}

type Host struct {
	manager   string
	reg       *extension.Registry
	store     any
	authority authority
	claim     modapi.ClaimedModulePolicy
}

func New(manager string, reg *extension.Registry, store any, source authority, claim modapi.ClaimedModulePolicy) Host {
	return Host{cmp.Or(manager, assistantwire.AssistantID), reg, store, source, claim}
}

// VerifiedWorkspaceTarget is a short-lived proof. Its zero value grants nothing.
// Revision zero is a preflight. The reservation assigns the actual revision.
type VerifiedWorkspaceTarget struct {
	key        db.ExtensionConversationKey
	page       wire.WorkspaceUIID
	epoch      uint64
	binding    connector.SpaceBinding
	policy     *workspace.Policy
	revision   int64
	operations []wire.WorkspaceOperation
}

func (t VerifiedWorkspaceTarget) Protected() bool { return t.policy != nil }

// SpaceID is the host-verified Assistant space, if the target is protected.
func (t VerifiedWorkspaceTarget) SpaceID() string {
	if !t.Protected() {
		return ""
	}
	return t.binding.Space()
}

func (h Host) Verify(ctx context.Context, owner string, source *extension.Extension, page wire.WorkspaceUIID, raw json.RawMessage) (VerifiedWorkspaceTarget, error) {
	var empty VerifiedWorkspaceTarget
	if owner == "" || source == nil || source.Record.InstalledAt.IsZero() {
		return empty, ErrUnavailable
	}
	current, epoch := h.reg.SnapshotExactWithSettingsEpoch(source.Record.ID)
	if current == nil || current.Manifest == nil || current.Manifest.ID != current.Record.ID || current.Problem != "" || !current.Record.Enabled || epoch&1 != 0 ||
		current.Record.StorageKey() != source.Record.StorageKey() || !current.Record.InstalledAt.Equal(source.Record.InstalledAt) ||
		!current.Record.UpdatedAt.Equal(source.Record.UpdatedAt) || current.Record.Version != source.Record.Version || current.Manifest != source.Manifest || current.Full != source.Full {
		return empty, ErrUnavailable
	}
	intent, err := current.ParseConversationIntent(page, raw)
	if err != nil {
		return empty, err
	}
	r := current.Record
	key, failure := outcome.Unpack(boundthreadadapt.Target(owner, h.manager, db.ExtensionInstallationScope(r.StorageKey(), r.InstalledAt), r.ID, intent))
	if failure != nil {
		return empty, ErrUnavailable
	}
	v := boundthreadadapt.Lookup(key)
	t := VerifiedWorkspaceTarget{page: page, epoch: epoch, key: db.ExtensionConversationKey{
		ExtensionInstallation: db.ExtensionInstallation{OwnerScope: v.OwnerScope, ManagerScope: v.ManagerScope, InstallationScope: v.InstallationScope, ExtensionID: v.ExtensionID},
		ScopeKind:             v.ScopeKind, ObjectRef: v.ObjectRef}}
	for _, scope := range current.Manifest.ConversationScopes {
		if scope.ID == intent.Scope {
			t.operations = slices.Clone(scope.Operations)
			break
		}
	}
	if err := h.protect(ctx, current, &t); err != nil || h.reg.SettingsMoved(r.ID, epoch) {
		return empty, ErrUnavailable
	}
	return t, nil
}

func (h Host) protect(ctx context.Context, current *extension.Extension, t *VerifiedWorkspaceTarget) error {
	k := t.key
	p := &workspace.Policy{UI: t.page.String(), Version: 1, Settings: current.Record.UpdatedAt.UnixMicro(),
		Read: slices.Contains(t.operations, wire.WorkspaceOperationRead), ProposeUpdate: slices.Contains(t.operations, wire.WorkspaceOperationProposeUpdate)}
	switch {
	case h.claim != nil && string(h.claim.Contract().ID) == k.ExtensionID:
		policy, ok := h.claim.(claimedSpace)
		if !ok {
			return ErrUnavailable
		}
		status, err := h.authority.ModuleProviderStatus(ctx)
		if err != nil || !status.Writes() || status.Provider == nil || status.Provider.Extension != k.ExtensionID ||
			status.Provider.StorageKey != current.Record.StorageKey() || status.Provider.InstallationGeneration != current.Record.InstalledAt.UnixMicro() {
			return ErrUnavailable
		}
		space, ok := policy.WorkspaceSpace(status)
		if !ok || space == "" {
			return ErrUnavailable
		}
		p.Space, p.Kind, p.ClaimEpoch = space, space, status.Epoch
		t.binding = connector.NewSpaceBinding(space, space, k.ExtensionID, k.InstallationScope)
	case len(current.Manifest.TrackKinds()) > 0 || current.Full != nil && len(current.Full.TrackKinds()) > 0:
		store, ok := h.store.(tracks)
		if !ok {
			return ErrUnavailable
		}
		rows, err := store.Tracks(ctx)
		if err != nil {
			return err
		}
		// An opaque object reference is never a slug. Without a registered
		// object-to-track mapping only a single pinned track is unambiguous.
		for _, row := range rows {
			if row.BoundExtension != k.ExtensionID || row.BoundInstallation != k.InstallationScope {
				continue
			}
			if p.Space != "" || row.Builtin || row.ArchivedAt != nil || row.Template != "space" || row.Slug == "" || row.Revision <= 0 {
				return ErrUnavailable
			}
			p.Space, p.Kind, p.TrackRevision = row.Slug, row.Kind, row.Revision
		}
		t.binding = connector.NewSpaceBinding(p.Space, p.Kind, k.ExtensionID, k.InstallationScope)
		if p.Space == "" || !h.authority.VerifyWorkspaceTrack(ctx, t.binding) {
			return ErrUnavailable
		}
	default:
		return nil
	}
	t.policy = p
	return nil
}

func (h Host) recheck(ctx context.Context, key db.ExtensionConversationKey, policy *workspace.Policy, revision int64) (VerifiedWorkspaceTarget, error) {
	var empty VerifiedWorkspaceTarget
	if policy == nil || key.ManagerScope != h.manager || revision < 0 {
		return empty, ErrUnavailable
	}
	raw, err := json.Marshal(wire.ConversationIntent{Scope: wire.ConversationScopeID(key.ScopeKind), ObjectRef: wire.WorkspaceObjectRef(key.ObjectRef)})
	if err != nil {
		return empty, err
	}
	installed := h.reg.SnapshotExact(key.ExtensionID)
	t, err := h.Verify(ctx, key.OwnerScope, installed, wire.WorkspaceUIID(policy.UI), raw)
	if err != nil || t.key != key || t.policy == nil || *t.policy != *policy {
		return empty, ErrUnavailable
	}
	t.revision = revision
	return t, nil
}

func (h Host) Scope(ctx context.Context, owner string, installed *extension.Extension, t VerifiedWorkspaceTarget, replace int64) (db.ExtensionTurnScope, error) {
	var empty db.ExtensionTurnScope
	if owner == "" || owner != t.key.OwnerScope || t.key.ManagerScope != h.manager || installed == nil || h.reg.SettingsMoved(t.key.ExtensionID, t.epoch) {
		return empty, ErrUnavailable
	}
	r := installed.Record
	current := h.reg.SnapshotExact(t.key.ExtensionID)
	if current == nil || !current.Record.Enabled || current.Problem != "" || current.Manifest != installed.Manifest || current.Full != installed.Full ||
		current.Record.Version != r.Version || !current.Record.UpdatedAt.Equal(r.UpdatedAt) || db.ExtensionInstallationScope(current.Record.StorageKey(), current.Record.InstalledAt) != t.key.InstallationScope {
		return empty, ErrUnavailable
	}
	if t.policy != nil {
		if _, err := h.recheck(ctx, t.key, t.policy, replace); err != nil {
			return empty, err
		}
	}
	return db.ExtensionTurnScope{Key: t.key, StorageID: r.StorageKey(), UpdatedAt: r.UpdatedAt, Policy: t.policy, ReplaceRevision: replace}, nil
}

func (h Host) Resolve(ctx context.Context, owner string, installed *extension.Extension, t VerifiedWorkspaceTarget) (boundthread.Status, *assistantwire.SessionRef, int64, error) {
	var absent boundthread.Status
	scope, err := h.Scope(ctx, owner, installed, t, 0)
	reader, ok := h.store.(bindingReader)
	if err != nil || !ok {
		return absent, nil, 0, ErrUnavailable
	}
	row, err := reader.ExtensionConversationBinding(ctx, scope.Key)
	if err != nil {
		return absent, nil, 0, err
	}
	if h.reg.SettingsMoved(t.key.ExtensionID, t.epoch) {
		return absent, nil, 0, ErrUnavailable
	}
	if row == nil {
		return boundthread.StatusUnbound(), nil, 0, nil
	}
	if row.ExtensionConversationKey != scope.Key {
		return absent, nil, 0, ErrUnavailable
	}
	status, failure := outcome.Unpack(boundthreadadapt.Resolve(row.Status, row.Conversation, row.Archived))
	if failure != nil {
		return absent, nil, 0, ErrUnavailable
	}
	if !status.HasConversation() {
		return status, nil, row.Revision, nil
	}
	if row.Policy != nil || t.policy != nil {
		if row.Policy == nil || t.policy == nil || *row.Policy != *t.policy || row.Revision <= 0 {
			return absent, nil, 0, ErrUnavailable
		}
		if row.Archived {
			if _, err := h.recheck(ctx, scope.Key, row.Policy, row.Revision); err != nil {
				return absent, nil, 0, err
			}
		} else if _, err := h.Check(ctx, row); err != nil {
			return absent, nil, 0, err
		}
	}
	return status, &row.Conversation, row.Revision, nil
}

type activeReader interface {
	ActiveExtensionBinding(context.Context, assistantwire.SessionRef, string, extension.Record) (*db.ExtensionConversationBinding, error)
}

// Check uses both the current registry and durable installation, including
// the case where a settings change has committed but has not been published.
func (h Host) Check(ctx context.Context, row *db.ExtensionConversationBinding) (connector.SpaceBinding, error) {
	var empty connector.SpaceBinding
	if row == nil {
		return empty, ErrUnavailable
	}
	if row.Policy != nil && row.Revision == 0 && row.Conversation == (assistantwire.SessionRef{}) {
		t, err := h.recheck(ctx, row.ExtensionConversationKey, row.Policy, 0)
		return t.binding, err
	}
	if row.Status != "active" || row.Archived || row.Revision <= 0 {
		return empty, ErrUnavailable
	}
	if row.Policy == nil {
		// An older unscoped job must never be upgraded to a protected target.
		installed, epoch := h.reg.SnapshotExactWithSettingsEpoch(row.ExtensionID)
		if installed == nil || !installed.Record.Enabled || installed.Problem != "" || installed.Manifest == nil || len(installed.Manifest.TrackKinds()) != 0 || installed.Full != nil && len(installed.Full.TrackKinds()) != 0 ||
			h.claim != nil && string(h.claim.Contract().ID) == row.ExtensionID {
			return empty, ErrUnavailable
		}
		store, ok := h.store.(activeReader)
		if !ok || row.ManagerScope != h.manager {
			return empty, ErrUnavailable
		}
		active, err := store.ActiveExtensionBinding(ctx, row.Conversation, h.manager, installed.Record)
		if err != nil || active == nil || active.Policy != nil || active.ExtensionConversationKey != row.ExtensionConversationKey || active.Revision != row.Revision || h.reg.SettingsMoved(row.ExtensionID, epoch) {
			return empty, ErrUnavailable
		}
		return empty, nil
	}
	t, err := h.recheck(ctx, row.ExtensionConversationKey, row.Policy, row.Revision)
	if err != nil {
		return empty, err
	}
	store, ok := h.store.(activeReader)
	installed := h.reg.SnapshotExact(row.ExtensionID)
	if !ok || installed == nil || installed.Record.UpdatedAt.UnixMicro() != t.policy.Settings {
		return empty, ErrUnavailable
	}
	active, err := store.ActiveExtensionBinding(ctx, row.Conversation, h.manager, installed.Record)
	if err != nil || active == nil || active.ExtensionConversationKey != t.key || active.Revision != t.revision ||
		active.Policy == nil || *active.Policy != *t.policy || h.reg.SettingsMoved(row.ExtensionID, t.epoch) {
		return empty, ErrUnavailable
	}
	return t.binding, nil
}
