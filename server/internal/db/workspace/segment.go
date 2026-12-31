package workspace

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/proto"
)

type StartMode = proto.WorkspaceStartMode

const (
	StableID     StartMode = "stable_id"
	EmptyPrepare StartMode = proto.WorkspaceEmptyPrepare
	AgyEngine              = "agy|runtime:agy"
)

func initialSegment(mode StartMode) (engine, launcher, state string, err error) {
	switch mode {
	case "", StableID:
		return "claude", "", "active", nil
	case EmptyPrepare:
		return AgyEngine, "agy", "prepared", nil
	default:
		return "", "", "", Conflict
	}
}

// Preparation is present only in the versioned queue envelope. Each side effect
// is claimed before the RPC. A new worker can only read a claimed RPC's receipt.
type Preparation struct {
	Mode      StartMode `json:"mode"`
	Storage   string    `json:"storage"`
	Updated   time.Time `json:"updated"`
	Preparing bool      `json:"preparing,omitempty"`
	Physical  string    `json:"physical,omitempty"`
	Sending   bool      `json:"sending,omitempty"`
}

func ValidPhysical(id string) bool {
	raw, ok := strings.CutPrefix(id, "agy-")
	parsed, err := uuid.Parse(raw)
	return ok && err == nil && parsed != uuid.Nil && parsed.String() == raw
}

// Check the live object under the same locks as reservation, including an
// installation's settings generation and the registered track, if any.
func LockBinding(ctx context.Context, tx pgx.Tx, p *Policy, revision int64, archive, owner, manager, installation, extension, scope, object, machine, root string) error {
	if p != nil && p.TrackRevision > 0 {
		if err := lockTrack(ctx, tx, p, extension, installation); err != nil {
			return err
		}
	}
	var live bool
	err := tx.QueryRow(ctx, `SELECT b.status='active' AND NOT b.installation_revoked
 AND b.workspace_policy IS NOT DISTINCT FROM $10::jsonb
 AND NOT coalesce((SELECT value->$8::text <> 'null'::jsonb FROM settings WHERE key=$11),false)
 AND (b.workspace_policy IS NULL OR EXISTS (SELECT 1 FROM assistant_conversation_spaces
 WHERE machine_id=$7 AND session_id=$8 AND space=b.workspace_policy->>'Space'))
 FROM extension_conversation_bindings b WHERE `+ObjectWhere+`
 AND machine_ref=$7 AND logical_conversation_id=$8 AND revision=$9 FOR UPDATE`,
		owner, manager, installation, extension, scope, object, machine, root, revision, p, archive).Scan(&live)
	if err == pgx.ErrNoRows || err == nil && !live {
		return Conflict
	}
	return err
}

// Bind changes only the reserved first segment. The unique physical index
// arbitrates concurrent allocations, even when the two roots differ.
func Bind(ctx context.Context, tx pgx.Tx, machine, root, physical string, activate bool) error {
	if !ValidPhysical(physical) {
		return Conflict
	}
	var id string
	err := tx.QueryRow(ctx, `SELECT s.id FROM logical_conversations c JOIN conversation_segments s
 ON (s.logical_machine,s.logical_session)=(c.machine_id,c.session_id)
 WHERE c.machine_id=$1 AND c.session_id=$2 AND c.epoch=1 AND c.deleted_at IS NULL
 AND s.ordinal=1 AND s.id=$2 AND s.machine_id=$1 AND s.engine=$4 AND s.launcher='agy'
 AND ((s.state='prepared' AND s.session_id=$2 AND $5) OR
      (s.state='active' AND s.session_id=$3 AND NOT $5))
 AND NOT EXISTS (SELECT 1 FROM logical_conversations WHERE machine_id=$1 AND session_id=$3)
 AND NOT EXISTS (SELECT 1 FROM conversation_switches WHERE logical_machine=$1 AND logical_session=$2)
 FOR UPDATE OF c,s`, machine, root, physical, AgyEngine, activate).Scan(&id)
	if err == pgx.ErrNoRows {
		return Conflict
	}
	if err != nil || !activate {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE conversation_segments SET session_id=$2,state='active' WHERE id=$1`, id, physical); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE logical_conversations SET revision=revision+1 WHERE machine_id=$1 AND session_id=$2`, machine, root)
	return err
}
