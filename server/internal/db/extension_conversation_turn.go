package db

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db/workspace"
)

type ExtensionTurnScope struct {
	Policy          *workspace.Policy
	Key             ExtensionConversationKey
	StorageID       string
	UpdatedAt       time.Time
	ReplaceRevision int64
}

type ExtensionTurnInput struct {
	Policy          *workspace.Policy        `json:"policy,omitempty"`
	Revision        int64                    `json:"revision,omitempty"`
	Key             ExtensionConversationKey `json:"key"`
	ReplaceRevision int64                    `json:"replace_revision,omitempty"`
	Root            assistantwire.SessionRef `json:"root"`
	Launcher        string                   `json:"launcher"`
	Text            string                   `json:"text"`
}

func ExtensionInstallationScope(storage string, installed time.Time) string {
	return workspace.Installation(storage, installed)
}

func (store *DB) EnqueueExtensionTurn(ctx context.Context, turn AssistantTurn, scope ExtensionTurnScope, root assistantwire.SessionRef) (*AssistantTurn, error) {
	var receipt *AssistantTurn
	err := conversationTransaction(ctx, store, func(ctx context.Context, tx pgx.Tx) error {
		turn.TargetKey = root.MachineID + "/" + root.SessionID
		var err error
		receipt, err = insertAssistantTurn(ctx, tx, turn)
		if err != nil || receipt == nil {
			return err
		}
		key := scope.Key
		if err := workspace.LockInstallation(ctx, tx, scope.StorageID, scope.UpdatedAt, key.ExtensionID, key.InstallationScope); err != nil {
			return err
		}
		replace, err := workspace.LockObject(ctx, tx, scope.Policy, scope.ReplaceRevision, conversationArchivedKey, key.OwnerScope, key.ManagerScope, key.InstallationScope, key.ExtensionID, key.ScopeKind, key.ObjectRef)
		if err != nil {
			return err
		}
		if replace {
			if err := endExtensionBinding(ctx, tx, key, scope.ReplaceRevision, "replaced", root); err != nil {
				return err
			}
		}
		if err := workspace.ReserveRoot(ctx, tx, root.MachineID, root.SessionID); err != nil {
			return err
		}
		revision, err := insertExtensionBinding(ctx, tx, key, root)
		if err != nil || scope.Policy == nil {
			return err
		}
		return workspace.Pin(ctx, tx, turn.ID, root.MachineID, root.SessionID, scope.Policy, revision, &receipt.Input)
	})
	if err != nil {
		return nil, err
	}
	if receipt == nil {
		return store.AssistantTurn(ctx, turn.ID)
	}
	return receipt, nil
}
