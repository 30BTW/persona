package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/modapi"
)

// BackfillRetiredBuiltin writes the row a default-on built-in this build no
// longer compiles would have had, once per server and built-in. It evaluates
// the composition-provided evidence and all guards plus the insert in one
// transaction, so a restart cannot write a second row. The row is on and
// carries exactly the permissions of the frozen last manifest; the existing
// dormant/orphan takeover owns the rest afterwards (#45504).
func (d *DB) BackfillRetiredBuiltin(ctx context.Context, id string, manifestBytes json.RawMessage,
	evidence []extension.RetiredEvidence, moduleOff bool) (bool, error) {
	lease := d.WriterLease()
	if lease == nil || d.sets == HubSet {
		return false, ErrWriterLeaseLost
	}
	manifest, err := extension.Parse(manifestBytes)
	if err != nil {
		return false, err
	}
	if manifest.ID != id {
		return false, extension.ErrIdentity
	}

	written := false
	err = d.Transaction(ctx, func(tx pgx.Tx) error {
		if err := d.checkWriterLeaseTx(ctx, tx, lease); err != nil {
			return err
		}

		// Evidence: any of the composition root's closed-set proofs that the
		// old server really ran the built-in. A read failure aborts the
		// transaction and is retried at the next start.
		evidenceHeld, err := retiredEvidenceHeld(ctx, tx, id, evidence)
		if err != nil {
			return err
		}
		if !evidenceHeld {
			// No proof: a new server, or one from before the evidence existed.
			// Leave the slot empty.
			return nil
		}

		switchOff, err := retiredSwitchOff(ctx, tx, id)
		if err != nil {
			return err
		}
		var stopShell bool
		if err := tx.QueryRow(ctx,
			`SELECT EXISTS(SELECT 1 FROM settings WHERE key=$1)`,
			builtinStopShellPrefix+id).Scan(&stopShell); err != nil {
			return err
		}
		var retained bool
		if err := tx.QueryRow(ctx,
			`SELECT EXISTS(SELECT 1 FROM extension_retained_settings WHERE storage_id=$1 OR extension_key=$1)`,
			id).Scan(&retained); err != nil {
			return err
		}
		var occupied bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(
			SELECT 1 FROM plugins
			WHERE id=$1 OR public_id=$1
			   OR id=(SELECT plugin FROM plugin_identities WHERE name=$1))`,
			id).Scan(&occupied); err != nil {
			return err
		}

		facts := extension.NewRetiredBackfillFacts(
			evidenceHeld, switchOff, moduleOff, occupied, retained, stopShell)
		if !extension.RetiredBackfillShouldWrite(facts) {
			return nil
		}

		at := time.Now().UTC().Truncate(time.Microsecond)
		row := extension.Record{
			ID:              id,
			Source:          extension.SourceBuiltin,
			Version:         manifest.Version,
			Manifest:        manifestBytes,
			Granted:         manifest.Permissions,
			GrantedDigest:   extension.Digest(manifest),
			Enabled:         true,
			Config:          json.RawMessage(`{}`),
			InstalledAt:     at,
			UpdatedAt:       at,
			NewInstallation: true,
		}
		if err := putExtension(ctx, tx, row); err != nil {
			return err
		}
		written = true
		return nil
	})
	if err != nil {
		return false, err
	}
	return written, nil
}

// retiredAccountEvidenceTables is the fixed allowlist of account tables whose
// non-empty rows prove the retired built-in held accounts. Table names cannot
// be bound as query parameters, so each is a static SQL literal below; no
// identifier is concatenated from data. The composition root names the table.
func retiredAccountEvidenceTable(table string) (string, bool) {
	switch table {
	case "mail_accounts":
		return `SELECT EXISTS(SELECT 1 FROM mail_accounts)`, true
	default:
		return "", false
	}
}

// retiredEvidenceHeld reports whether any listed proof holds. The composition
// root supplies kinds and refs; the store validates every ref against a fixed
// allowlist and never builds SQL from plugin ids or free-form names.
func retiredEvidenceHeld(ctx context.Context, tx pgx.Tx, id string,
	specs []extension.RetiredEvidence) (bool, error) {
	for _, spec := range specs {
		held, err := retiredEvidenceOne(ctx, tx, id, spec)
		if err != nil {
			return false, err
		}
		if held {
			return true, nil
		}
	}
	return false, nil
}

func retiredEvidenceOne(ctx context.Context, tx pgx.Tx, id string,
	spec extension.RetiredEvidence) (bool, error) {
	switch spec.Kind() {
	case extension.RetiredEvidenceDefaultOnReceipt:
		// The receipt the old build's default-on bootstrap claimed.
		var raw []byte
		err := tx.QueryRow(ctx, `SELECT value FROM settings WHERE key=$1`, defaultOnMarker+id).Scan(&raw)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		var held bool
		if err := json.Unmarshal(raw, &held); err != nil {
			// The receipt is unreadable; abort the transaction and retry.
			return false, err
		}
		return held, nil

	case extension.RetiredEvidenceSettingKey:
		// The key is composition data and is bound as a parameter; the store
		// reads existence only, never the value.
		key := spec.Ref()
		if key == "" {
			return false, errors.New("retired built-in: empty setting-key evidence reference")
		}
		var held bool
		err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM settings WHERE key=$1)`, key).Scan(&held)
		return held, err

	case extension.RetiredEvidenceConnectorSecret:
		// The connector is composition data and is bound as a parameter; only
		// the connector column is queried, never the sealed credential column.
		connector := spec.Ref()
		if connector == "" {
			return false, errors.New("retired built-in: empty connector evidence reference")
		}
		var held bool
		err := tx.QueryRow(ctx,
			`SELECT EXISTS(SELECT 1 FROM connector_secrets WHERE connector=$1)`, connector).Scan(&held)
		return held, err

	case extension.RetiredEvidenceAccountTable:
		query, ok := retiredAccountEvidenceTable(spec.Ref())
		if !ok {
			return false, fmt.Errorf("retired built-in %s: account table evidence %q is not allowlisted", id, spec.Ref())
		}
		var held bool
		err := tx.QueryRow(ctx, query).Scan(&held)
		return held, err

	default:
		return false, fmt.Errorf("retired built-in %s: unsupported evidence kind %q", id, spec.Kind())
	}
}

// retiredSwitchOff reports whether the modules setting disables the id for a
// default-on built-in, matching the bootstrap choice predicate. A missing row
// means the default (on).
func retiredSwitchOff(ctx context.Context, tx pgx.Tx, id string) (bool, error) {
	var raw []byte
	err := tx.QueryRow(ctx, `SELECT value FROM settings WHERE key=$1`, ModulesSettingKey).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var saved ModuleSwitch
	if err := json.Unmarshal(raw, &saved); err != nil {
		return false, err
	}
	// Apply the same implied-off expansion the manager's effective switch uses
	// (a parent module disabled withholds its child, e.g. knowledge-ui with
	// knowledge-history) even on a build where the removed child is not held.
	effective := modapi.WithImpliedOff(saved.Disabled)
	return slices.Contains(effective, id), nil
}
