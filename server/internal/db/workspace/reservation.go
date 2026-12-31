// Package workspace fences the manager's durable workspace turn reservations.
//
//persona:layer library
package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

// Policy is the durable evidence for a protected binding. The installation,
// owner, manager and object are already part of the binding key.
type Policy struct {
	UI                  string
	Space               string
	Kind                string
	Version             int
	Settings            int64
	ClaimEpoch          int64
	TrackRevision       int64
	Read, ProposeUpdate bool
}

var Conflict = errors.New("extension conversation binding changed or unavailable")

func Installation(storage string, installed time.Time) string {
	return storage + "@" + strconv.FormatInt(installed.UnixMicro(), 10)
}

func LockInstallation(ctx context.Context, tx pgx.Tx, storage string, updated time.Time, extension, installation string) error {
	var installed time.Time
	err := tx.QueryRow(ctx, `SELECT installed_at FROM plugins WHERE id=$1 AND enabled AND updated_at=$2
 AND COALESCE(NULLIF(public_id,''),id)=$3 FOR SHARE`, storage, updated, extension).Scan(&installed)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && Installation(storage, installed) != installation {
		return Conflict
	}
	return err
}

const InstallationWhere = `owner_scope=$1 AND manager_scope=$2 AND installation_scope=$3 AND extension_id=$4`
const ObjectWhere = InstallationWhere + ` AND scope_kind=$5 AND object_ref=$6`

// LockObject checks replacement consent against the row being replaced.
// Protected archives cannot be replaced even with the current revision.
func LockObject(ctx context.Context, tx pgx.Tx, policy *Policy, replace int64, archive, owner, manager, installation, extension, scope, object string) (bool, error) {
	if policy != nil && policy.TrackRevision > 0 {
		if err := lockTrack(ctx, tx, policy, extension, installation); err != nil {
			return false, err
		}
	}
	var revision int64
	var status string
	var revoked, archived bool
	var prior *Policy
	err := tx.QueryRow(ctx, `SELECT revision,status,installation_revoked,workspace_policy,
 coalesce((SELECT value->logical_conversation_id <> 'null'::jsonb FROM settings WHERE key=$7),false)
 FROM extension_conversation_bindings WHERE `+ObjectWhere+` ORDER BY revision DESC LIMIT 1 FOR UPDATE`,
		owner, manager, installation, extension, scope, object, archive).Scan(&revision, &status, &revoked, &prior, &archived)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, err
	}
	switch {
	case replace != 0 && replace != revision:
		return false, Conflict
	case status == "active" && (prior != nil || policy != nil) && (archived || prior == nil || policy == nil || *prior != *policy):
		return false, Conflict
	case status == "invalidated":
		if replace == 0 && !revoked {
			return false, Conflict
		}
		return false, nil
	}
	return replace != 0, nil
}

// Lock the registered track until the queue reservation commits. A change
// since preflight must not replace an existing conversation.
func lockTrack(ctx context.Context, tx pgx.Tx, p *Policy, extension, installation string) error {
	var current bool
	err := tx.QueryRow(ctx, `SELECT NOT builtin AND archived_at IS NULL AND revision=$1 AND kind=$2
  AND template='space' AND bound_extension=$3 AND bound_installation=$4
  AND NOT EXISTS (SELECT 1 FROM assistant_tracks WHERE bound_extension=$3 AND bound_installation=$4 AND slug<>$5)
  FROM assistant_tracks WHERE slug=$5 FOR SHARE`, p.TrackRevision, p.Kind, extension, installation, p.Space).Scan(&current)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !current {
		return Conflict
	}
	return err
}

func ReserveRoot(ctx context.Context, tx pgx.Tx, machine, session string, mode StartMode) error {
	engine, launcher, state, err := initialSegment(mode)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO logical_conversations(machine_id,session_id,history)
 VALUES ($1,$2,'logical:' || $2)`, machine, session); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO conversation_segments
 (id,logical_machine,logical_session,ordinal,machine_id,session_id,engine,launcher,source_history,seq_offset,state)
 VALUES ($2,$1,$2,1,$1,$2,$3,$4,'',0,$5)`, machine, session, engine, launcher, state)
	return err
}

// Pin binds the queued operation to the revision actually allocated by the
// database. All three writes commit together with the reserved logical root.
func Pin(ctx context.Context, tx pgx.Tx, id, machine, session string, policy *Policy, revision int64, input *json.RawMessage) error {
	if policy != nil {
		if _, err := tx.Exec(ctx, `UPDATE extension_conversation_bindings SET workspace_policy=$1 WHERE revision=$2`, policy, revision); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO assistant_conversation_spaces (machine_id,session_id,space) VALUES ($1,$2,$3)`, machine, session, policy.Space); err != nil {
			return err
		}
	}
	return tx.QueryRow(ctx, `UPDATE assistant_turn_queue SET input=jsonb_set(input,CASE WHEN input ? 'empty_workspace' THEN '{empty_workspace,revision}'::text[] ELSE '{protected_workspace,revision}'::text[] END,to_jsonb($2::bigint))
 WHERE id=$1 AND input ?| array['protected_workspace','empty_workspace'] AND NOT input ?| array['workspace','start','handoff'] RETURNING input`, id, revision).Scan(input)
}

// Include ended bindings: a revoked or superseded root must never look
// like an ordinary conversation. A physical segment inherits its root.
const BySession = `SELECT b.owner_scope,b.manager_scope,b.installation_scope,b.extension_id,b.scope_kind,b.object_ref,
 b.machine_ref,b.logical_conversation_id,b.revision,CASE WHEN pending.id IS NULL THEN b.status ELSE 'preparing' END,b.workspace_policy,
 coalesce(archive.value->b.logical_conversation_id <> 'null'::jsonb,false)
 FROM extension_conversation_bindings b
 LEFT JOIN conversation_segments pending ON pending.logical_machine=b.machine_ref
 AND pending.logical_session=b.logical_conversation_id AND pending.ordinal=1 AND pending.state='prepared'
 LEFT JOIN settings archive ON archive.key=$3
 WHERE (b.workspace_policy IS NOT NULL OR pending.id IS NOT NULL) AND (b.machine_ref,b.logical_conversation_id) IN
 (SELECT $1::text,$2::text UNION SELECT logical_machine,logical_session FROM conversation_segments WHERE machine_id=$1 AND session_id=$2)
 ORDER BY b.revision DESC LIMIT 1`
