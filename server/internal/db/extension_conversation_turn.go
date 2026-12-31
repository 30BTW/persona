package db

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db/workspace"
)

type ExtensionTurnScope struct {
	Mode            workspace.StartMode
	Policy          *workspace.Policy
	Key             ExtensionConversationKey
	StorageID       string
	UpdatedAt       time.Time
	ReplaceRevision int64
}

type ExtensionTurnInput struct {
	Empty           *workspace.Preparation   `json:"empty,omitempty"`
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
		if err := workspace.ReserveRoot(ctx, tx, root.MachineID, root.SessionID, scope.Mode); err != nil {
			return err
		}
		revision, err := insertExtensionBinding(ctx, tx, key, root)
		if err != nil || scope.Policy == nil && scope.Mode != workspace.EmptyPrepare {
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

// AdvanceExtensionTurn serializes preparation, activation and dispatch with
// the exact worker claim. A stale worker cannot cross another RPC boundary.
func (store *DB) AdvanceExtensionTurn(ctx context.Context, turn AssistantTurn, input ExtensionTurnInput, physical string) error {
	p := input.Empty
	if p == nil || p.Mode != workspace.EmptyPrepare || input.Launcher != "agy" || input.Revision <= 0 || p.Sending {
		return workspace.Conflict
	}
	before, err := json.Marshal(input)
	if err != nil {
		return err
	}
	root, key := input.Root, input.Key
	next := *p
	err = conversationTransaction(ctx, store, func(ctx context.Context, tx pgx.Tx) error {
		if err := workspace.LockInstallation(ctx, tx, p.Storage, p.Updated, key.ExtensionID, key.InstallationScope); err != nil {
			return err
		}
		if err := workspace.LockBinding(ctx, tx, input.Policy, input.Revision, conversationArchivedKey, key.OwnerScope, key.ManagerScope, key.InstallationScope, key.ExtensionID, key.ScopeKind, key.ObjectRef, root.MachineID, root.SessionID); err != nil {
			return err
		}
		switch {
		case !p.Preparing && physical == "" && p.Physical == "":
			next.Preparing = true
		case p.Preparing && (p.Physical == "" || p.Physical == physical):
			if err := workspace.Bind(ctx, tx, root.MachineID, root.SessionID, physical, p.Physical == ""); err != nil {
				return err
			}
			next.Physical, next.Sending = physical, p.Physical != ""
		default:
			return workspace.Conflict
		}
		tag, err := tx.Exec(ctx, `UPDATE assistant_turn_queue SET input=jsonb_set(input,'{empty_workspace,empty}',$1)
  WHERE id=$2 AND updated_at=$3 AND state='running' AND target_key=$4 AND input->'empty_workspace'=$5::jsonb`,
			next, turn.ID, turn.UpdatedAt, root.MachineID+"/"+root.SessionID, before)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return workspace.Conflict
		}
		return nil
	})
	if err == nil {
		*p = next
	}
	return err
}
