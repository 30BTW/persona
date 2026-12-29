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

	// Roll back a tentative prior-manager snapshot with any skipped insert.
	skip := errors.New("no retired built-in row to write")
	err = d.Transaction(ctx, func(tx pgx.Tx) error {
		if err := d.checkWriterLeaseTx(ctx, tx, lease); err != nil {
			return err
		}

		// Evidence: any of the composition root's closed-set proofs that the
		// old server qualifies for the built-in. A read failure aborts the
		// transaction and is retried at the next start.
		evidenceHeld, receipt, err := retiredEvidenceHeld(ctx, tx, id, evidence)
		if err != nil {
			return err
		}
		if !evidenceHeld {
			return skip
		}

		// Only entries that declare manager history can retire a producer
		// fence. A first install can have a receipt and a false snapshot.
		ignoreOwn := receipt && slices.ContainsFunc(evidence, func(spec extension.RetiredEvidence) bool {
			return spec.Kind() == extension.RetiredEvidencePriorManager
		})
		switchOff, err := retiredSwitchOff(ctx, tx, id, ignoreOwn)
		if err != nil {
			return err
		}
		var stopShell bool
		if err := tx.QueryRow(ctx,
			`SELECT EXISTS(SELECT 1 FROM settings WHERE key=$1)`,
			builtinStopShellPrefix+id).Scan(&stopShell); err != nil {
			return err
		}
		retained, err := retainedSlotExists(ctx, tx, id)
		if err != nil {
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
			return skip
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
		return putExtension(ctx, tx, row)
	})
	if errors.Is(err, skip) {
		return false, nil
	}
	return err == nil, err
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

// Check for a receipt even when another proof already qualified the installation.
func retiredEvidenceHeld(ctx context.Context, tx pgx.Tx, id string,
	specs []extension.RetiredEvidence) (held, receipt bool, err error) {
	for _, spec := range specs {
		if spec.Kind() == extension.RetiredEvidenceDefaultOnReceipt {
			receipt, err = retiredBoolSetting(ctx, tx, defaultOnMarker+id)
		} else if !held {
			held, err = retiredEvidenceOne(ctx, tx, id, spec)
		}
		if err != nil || receipt {
			break
		}
	}
	return held || receipt, receipt, err
}

func retiredBoolSetting(ctx context.Context, tx pgx.Tx, key string) (bool, error) {
	var held bool
	err := tx.QueryRow(ctx, `SELECT value FROM settings WHERE key=$1`, key).Scan(&held)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return held, err
}

func retiredEvidenceOne(ctx context.Context, tx pgx.Tx, id string,
	spec extension.RetiredEvidence) (bool, error) {
	switch spec.Kind() {
	case extension.RetiredEvidencePriorManager:
		if _, err := tx.Exec(ctx, freezeBuiltinPriorManagerSQL, BuiltinPriorManagerKey, defaultOnMarker); err != nil {
			return false, err
		}
		return retiredBoolSetting(ctx, tx, BuiltinPriorManagerKey)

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
func retiredSwitchOff(ctx context.Context, tx pgx.Tx, id string, ignoreOwn bool) (bool, error) {
	var saved ModuleSwitch
	err := tx.QueryRow(ctx, `SELECT value FROM settings WHERE key=$1`, ModulesSettingKey).Scan(&saved)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// The old default-on bootstrap retired its own producer even when
	// the enabled default lived only in memory. Keep parent choices intact.
	if ignoreOwn {
		saved.Disabled = slices.DeleteFunc(saved.Disabled, func(choice string) bool { return choice == id })
	}
	// Apply the same implied-off expansion the manager's effective switch uses
	// (a parent module disabled withholds its child, e.g. knowledge-ui with
	// knowledge-history) even on a build where the removed child is not held.
	effective := modapi.WithImpliedOff(saved.Disabled)
	return slices.Contains(effective, id), nil
}
