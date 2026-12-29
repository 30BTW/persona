package extension

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
)

// RetiredBackfillFacts are the persisted facts the one-time backfill reads
// before writing the row a removed default-on built-in would have had. They are
// built by the store from one transaction and read only by the pure decision.
type RetiredBackfillFacts struct {
	evidence  bool
	switchOff bool
	moduleOff bool
	occupied  bool
	retained  bool
	stopShell bool
}

// NewRetiredBackfillFacts assembles the six facts the backfill decision needs.
func NewRetiredBackfillFacts(evidence, switchOff, moduleOff, occupied, retained, stopShell bool) RetiredBackfillFacts {
	return RetiredBackfillFacts{
		evidence: evidence, switchOff: switchOff, moduleOff: moduleOff,
		occupied: occupied, retained: retained, stopShell: stopShell,
	}
}

// RetiredBackfillShouldWrite is the single decision for the one-time missing-row
// backfill. It writes only for a server that really ran the default-on built-in
// and where no owner choice, module switch, slot occupant or uninstall trace
// forbids the row. Evidence that cannot be read is an error from the store, not
// a decision here; the next start retries.
func RetiredBackfillShouldWrite(f RetiredBackfillFacts) bool {
	return f.evidence && !f.switchOff && !f.moduleOff && !f.occupied && !f.retained && !f.stopShell
}

// RetiredEvidenceKind is the closed set of durable proofs that a server
// really ran a built-in before its compiled copy retired. Core knows only
// these kinds; the composition root supplies the concrete setting key,
// connector or table reference in the data list. The values are plain strings
// (an untyped const set) rather than a named primitive type, which the
// application-layer ratchet keeps at zero.
const (
	// RetiredEvidenceDefaultOnReceipt is the migrations.default_on_builtin.<id>
	// boolean the old default-on bootstrap claimed when it ran.
	RetiredEvidenceDefaultOnReceipt = "default_on_receipt"
	// RetiredEvidenceSettingKey proves use through a settings row the owner
	// configured (the store checks existence only, never the value).
	RetiredEvidenceSettingKey = "setting_key"
	// RetiredEvidenceConnectorSecret proves a connector login through a row in
	// the connector credential store (existence only; credential columns are
	// never read).
	RetiredEvidenceConnectorSecret = "connector_secret"
	// RetiredEvidenceAccountTable proves use through non-empty account rows.
	RetiredEvidenceAccountTable = "account_table"
)

// RetiredEvidence is one proof. Ref is the composition-root reference the
// store validates against its own fixed allowlist: a setting key for
// RetiredEvidenceSettingKey, a connector id for
// RetiredEvidenceConnectorSecret, or a table name for
// RetiredEvidenceAccountTable. It is empty for
// RetiredEvidenceDefaultOnReceipt, whose key is derived from the id.
type RetiredEvidence struct {
	kind string
	ref  string
}

// NewRetiredEvidence assembles one proof. The store rejects a table ref outside
// its fixed allowlist rather than interpreting arbitrary names.
func NewRetiredEvidence(kind, ref string) RetiredEvidence {
	return RetiredEvidence{kind: kind, ref: ref}
}

// Kind reports the proof kind.
func (e RetiredEvidence) Kind() string { return e.kind }

// Ref reports the setting key, connector id or table name.
func (e RetiredEvidence) Ref() string { return e.ref }

// RetiredBuiltin is one composition-root entry: the frozen last manifest of a
// built-in this build no longer compiles, and the proofs that the old server
// really ran it. Any listed proof is enough; the store evaluates them in the
// backfill transaction.
type RetiredBuiltin struct {
	manifest json.RawMessage
	evidence []RetiredEvidence
}

// NewRetiredBuiltin assembles one data entry.
func NewRetiredBuiltin(manifest json.RawMessage, evidence ...RetiredEvidence) RetiredBuiltin {
	return RetiredBuiltin{manifest: manifest, evidence: evidence}
}

// Manifest returns the frozen last manifest bytes.
func (b RetiredBuiltin) Manifest() json.RawMessage {
	return append(json.RawMessage(nil), b.manifest...)
}

// Evidence returns a copy of the entry's proofs.
func (b RetiredBuiltin) Evidence() []RetiredEvidence {
	return append([]RetiredEvidence(nil), b.evidence...)
}

// RetiredBuiltinBackfillStore is the persistence seam the registry uses before
// Load reads its rows. The production implementation is *db.DB; a store that
// does not implement it (an in-memory test registry) simply skips the step.
type RetiredBuiltinBackfillStore interface {
	// BackfillRetiredBuiltin writes the missing built-in row for id in one
	// transaction when one of evidence holds and all guards allow it. moduleOff
	// carries the registry's effective module hold. It returns
	// written=false, nil when no row was due (no evidence or a guard blocked it).
	BackfillRetiredBuiltin(ctx context.Context, id string, manifest json.RawMessage,
		evidence []RetiredEvidence, moduleOff bool) (written bool, err error)
}

var (
	retiredBuiltinsMu sync.RWMutex
	retiredBuiltins   = map[string]RetiredBuiltin{}
)

// SetRetiredBuiltins replaces the composition-provided data list of retired
// built-ins (id -> frozen manifest and prior-use evidence). It is a data seam,
// not a built-in program registration: there is no runner, so it deliberately
// does not use builtinext.RegisterStandard. Composition init calls it once.
func SetRetiredBuiltins(entries map[string]RetiredBuiltin) {
	retiredBuiltinsMu.Lock()
	defer retiredBuiltinsMu.Unlock()
	retiredBuiltins = make(map[string]RetiredBuiltin, len(entries))
	for id, entry := range entries {
		retiredBuiltins[id] = NewRetiredBuiltin(entry.Manifest(), entry.Evidence()...)
	}
}

// RetiredBuiltinIDs returns the registered ids in sorted order.
func RetiredBuiltinIDs() []string {
	retiredBuiltinsMu.RLock()
	defer retiredBuiltinsMu.RUnlock()
	ids := make([]string, 0, len(retiredBuiltins))
	for id := range retiredBuiltins {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// RetiredBuiltinManifest returns the frozen manifest for id and whether one is
// registered.
func RetiredBuiltinManifest(id string) (json.RawMessage, bool) {
	retiredBuiltinsMu.RLock()
	defer retiredBuiltinsMu.RUnlock()
	entry, ok := retiredBuiltins[id]
	if !ok {
		return nil, false
	}
	return entry.Manifest(), true
}

// IsRetiredBuiltin reports whether id is a composition-registered retired
// built-in. The uninstall hook uses the list query rather than naming any id
// in Core: removing a market-only successor of a retired slot writes the same
// stop-shell receipt as removing the built-in itself.
func IsRetiredBuiltin(id string) bool {
	retiredBuiltinsMu.RLock()
	defer retiredBuiltinsMu.RUnlock()
	_, ok := retiredBuiltins[id]
	return ok
}

// RetiredBuiltinEvidence returns the prior-use proofs registered for id.
func RetiredBuiltinEvidence(id string) ([]RetiredEvidence, bool) {
	retiredBuiltinsMu.RLock()
	defer retiredBuiltinsMu.RUnlock()
	entry, ok := retiredBuiltins[id]
	if !ok {
		return nil, false
	}
	return entry.Evidence(), true
}

// retiredPresence is the build/switch state of one retired id at Load time.
type retiredPresence struct {
	compiled  bool // this build still compiles and registers (or held) the built-in
	moduleOff bool // the registry holds the slot off
}

// backfillRetiredBuiltins writes the row a removed default-on built-in would
// have had, before Load reads the plugins table, so the normal dormant/orphan
// path and the official package takeover (#45088) handle it unchanged. A failure
// is logged and retried at the next start; it never fails Load.
func (r *Registry) backfillRetiredBuiltins(ctx context.Context, store RetiredBuiltinBackfillStore) {
	for _, id := range RetiredBuiltinIDs() {
		manifest, ok := RetiredBuiltinManifest(id)
		if !ok {
			continue
		}
		evidence, ok := RetiredBuiltinEvidence(id)
		if !ok {
			continue
		}
		r.mu.Lock()
		hold := r.moduleHolds[id]
		_, registered := r.extensions[id]
		present := retiredPresence{
			compiled:  registered || hold.compiled || hold.builtin != nil,
			moduleOff: hold.off,
		}
		r.mu.Unlock()
		// A built-in still compiled in this build is entirely inert: today's
		// behaviour must not change on a full build.
		if present.compiled {
			continue
		}
		written, err := store.BackfillRetiredBuiltin(ctx, id, manifest, evidence, present.moduleOff)
		if err != nil {
			r.logf("retired built-in %s backfill skipped: %v", id, err)
			continue
		}
		if written {
			r.logf("retired built-in %s: restored the row it would have had for takeover", id)
		}
	}
}
