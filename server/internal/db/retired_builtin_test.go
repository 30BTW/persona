package db

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/modapi"
)

// retiredProbeManifest is the frozen last manifest a removed default-on
// built-in would have. It grants exactly the scopes the row must carry.
const retiredProbeID = "retired-probe"

func retiredProbeManifest() []byte {
	return retiredManifestFor(retiredProbeID)
}

func retiredManifestFor(id string) []byte {
	return []byte(`{
		"manifest_version": 1,
		"id":"` + id + `",
		"name":"Retired probe",
		"version":"1.4.2",
		"engines":{"extension_protocol":1},
		"runtime":{"command":"` + id + `","rpc":"stdio","http":true},
		"activation_events":["on_startup"],
		"permissions":{"hub":["review.run"]},
		"contributes":{"api":[{"id":"` + id + `","prefix":"` + id + `"}]}
	}`)
}

func retiredBackfillDB(t *testing.T) *DB {
	t.Helper()
	d := open(t)
	ctx := t.Context()
	lease, err := d.AcquireManagerWriterLease(ctx, "retired-backfill-test", 30*time.Second)
	if err != nil || lease == nil {
		t.Fatalf("AcquireManagerWriterLease: %+v err=%v", lease, err)
	}
	d.SetWriterLease(lease)
	t.Cleanup(func() { d.SetWriterLease(nil) })
	return d
}

func setRetiredSetting(t *testing.T, d *DB, key string, value any) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(t.Context(),
		`INSERT INTO settings(key,value) VALUES($1,$2::jsonb)
		 ON CONFLICT(key) DO UPDATE SET value=EXCLUDED.value, updated_at=now()`,
		key, raw); err != nil {
		t.Fatalf("set %s: %v", key, err)
	}
}

func setRetiredModules(t *testing.T, d *DB, disabled ...string) {
	t.Helper()
	setRetiredSetting(t, d, ModulesSettingKey, map[string]any{"disabled": disabled})
}

func retiredMarkerKey(id string) string { return defaultOnMarker + id }

func countRetiredRows(t *testing.T, d *DB, id string) int {
	t.Helper()
	var n int
	if err := d.pool.QueryRow(t.Context(),
		`SELECT count(*) FROM plugins WHERE id=$1 OR COALESCE(NULLIF(public_id,''),id)=$1`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestBackfillRetiredBuiltinWritesOldServerRow is the positive acceptance case:
// an older server that bootstrapped the built-in (default-on marker) but has no
// row gets the on row with the last manifest's exact permissions.
func TestBackfillRetiredBuiltinWritesOldServerRow(t *testing.T) {
	d := retiredBackfillDB(t)
	ctx := t.Context()
	setRetiredSetting(t, d, retiredMarkerKey(retiredProbeID), true)

	written, err := d.BackfillRetiredBuiltin(ctx, retiredProbeID, retiredProbeManifest(), retiredReceiptEvidence(), false)
	if err != nil {
		t.Fatalf("backfill: %v", err)
	}
	if !written {
		t.Fatal("written = false, want true")
	}
	if n := countRetiredRows(t, d, retiredProbeID); n != 1 {
		t.Fatalf("plugin rows = %d, want 1", n)
	}

	var source, version string
	var enabled bool
	var manifest, granted, digest []byte
	var installedAt time.Time
	err = d.pool.QueryRow(ctx, `SELECT source, version, enabled, manifest, granted, granted_digest, installed_at
		FROM plugins WHERE id=$1`, retiredProbeID).
		Scan(&source, &version, &enabled, &manifest, &granted, &digest, &installedAt)
	if err != nil {
		t.Fatal(err)
	}
	if source != extension.SourceBuiltin {
		t.Fatalf("source = %q, want %q", source, extension.SourceBuiltin)
	}
	if !enabled {
		t.Fatal("row must be on")
	}
	if version != "1.4.2" {
		t.Fatalf("version = %q, want 1.4.2", version)
	}
	var storedManifest, frozenManifest any
	if err := json.Unmarshal(manifest, &storedManifest); err != nil {
		t.Fatalf("stored manifest: %v", err)
	}
	if err := json.Unmarshal(retiredProbeManifest(), &frozenManifest); err != nil {
		t.Fatalf("frozen manifest: %v", err)
	}
	if !reflect.DeepEqual(storedManifest, frozenManifest) {
		t.Fatalf("manifest differs semantically: %s", manifest)
	}
	var grantedPerms extension.Permissions
	if err := json.Unmarshal(granted, &grantedPerms); err != nil {
		t.Fatal(err)
	}
	if len(grantedPerms.Hub) == 0 || !contains(grantedPerms.Hub, "review.run") {
		t.Fatalf("granted = %s, want exactly the manifest hub scope", granted)
	}
	m, err := extension.Parse(retiredProbeManifest())
	if err != nil {
		t.Fatal(err)
	}
	if string(digest) != extension.Digest(m) {
		t.Fatalf("granted_digest = %s, want %s", digest, extension.Digest(m))
	}
	// The slot identity is reserved so an alias cannot take the name later.
	var identity string
	if err := d.pool.QueryRow(ctx,
		`SELECT plugin FROM plugin_identities WHERE name=$1`, retiredProbeID).Scan(&identity); err != nil {
		t.Fatalf("identity: %v", err)
	}
	if identity != retiredProbeID {
		t.Fatalf("identity plugin = %q, want %q", identity, retiredProbeID)
	}
}

// TestBackfillRetiredBuiltinNewServerWritesNothing covers a brand-new server
// with no marker on its first and second start.
func TestBackfillRetiredBuiltinNewServerWritesNothing(t *testing.T) {
	d := retiredBackfillDB(t)
	ctx := t.Context()
	id, manifest := retiredProbeID, retiredProbeManifest()

	for start := 1; start <= 2; start++ {
		written, err := d.BackfillRetiredBuiltin(ctx, id, manifest, retiredReceiptEvidence(), false)
		if err != nil {
			t.Fatalf("start %d: %v", start, err)
		}
		if written {
			t.Fatalf("start %d: new server wrote a row without evidence", start)
		}
		if n := countRetiredRows(t, d, retiredProbeID); n != 0 {
			t.Fatalf("start %d: rows = %d, want 0", start, n)
		}
	}
}

// Without a default-on receipt the saved disable is the owner's choice.
func TestBackfillRetiredBuiltinSkipsSwitchOff(t *testing.T) {
	d := retiredBackfillDB(t)
	ctx := t.Context()
	setRetiredSetting(t, d, "configured", true)
	setRetiredModules(t, d, retiredProbeID)
	proof := []extension.RetiredEvidence{extension.NewRetiredEvidence(extension.RetiredEvidenceSettingKey, "configured")}

	written, err := d.BackfillRetiredBuiltin(ctx, retiredProbeID, retiredProbeManifest(), proof, false)
	if err != nil {
		t.Fatalf("backfill: %v", err)
	}
	if written {
		t.Fatal("wrote a row while the switch is off")
	}
	if n := countRetiredRows(t, d, retiredProbeID); n != 0 {
		t.Fatalf("rows = %d, want 0", n)
	}
}

// A memory-only default still retires its old producer by disabling the alias.
func TestBackfillRetiredBuiltinIgnoresProducerFence(t *testing.T) {
	d := retiredBackfillDB(t)
	setRetiredSetting(t, d, retiredMarkerKey(retiredProbeID), true)
	setRetiredModules(t, d, retiredProbeID)
	written, err := d.BackfillRetiredBuiltin(t.Context(), retiredProbeID, retiredProbeManifest(), retiredReceiptEvidence(), false)
	if err != nil || written {
		t.Fatalf("receipt alone bypassed the disable: written=%t err=%v", written, err)
	}
	proofs := append(retiredReceiptEvidence(), extension.NewRetiredEvidence(extension.RetiredEvidencePriorManager, ""))
	written, err = d.BackfillRetiredBuiltin(t.Context(), retiredProbeID, retiredProbeManifest(), proofs, false)
	if err != nil || !written {
		t.Fatalf("default-on row blocked by its own fence: written=%t err=%v", written, err)
	}
}

// TestBackfillRetiredBuiltinSkipsImpliedParentModuleOff covers the switch
// expansion the manager applies too: disabling a parent module with an implied
// child (knowledge-ui with knowledge-history, #16266) must withhold the child
// with or without the child's own producer fence.
func TestBackfillRetiredBuiltinSkipsImpliedParentModuleOff(t *testing.T) {
	for parent, children := range modapi.ImpliedOff() {
		for _, child := range children {
			t.Run(parent+"-"+child, func(t *testing.T) {
				d := retiredBackfillDB(t)
				ctx := t.Context()
				setRetiredSetting(t, d, retiredMarkerKey(child), true)
				proofs := append(retiredReceiptEvidence(), extension.NewRetiredEvidence(extension.RetiredEvidencePriorManager, ""))
				for _, disabled := range [][]string{{parent}, {parent, child}} {
					setRetiredModules(t, d, disabled...)
					written, err := d.BackfillRetiredBuiltin(ctx, child, retiredManifestFor(child), proofs, false)
					if err != nil {
						t.Fatal(err)
					}
					if written || countRetiredRows(t, d, child) != 0 {
						t.Fatalf("wrote the child with disabled=%v", disabled)
					}
				}
			})
		}
	}
}

// TestBackfillRetiredBuiltinSkipsModuleOff: the registry hold says the module
// that provides the slot is off (a parent/implied module the modules row does
// not name directly).
func TestBackfillRetiredBuiltinSkipsModuleOff(t *testing.T) {
	d := retiredBackfillDB(t)
	ctx := t.Context()
	setRetiredSetting(t, d, retiredMarkerKey(retiredProbeID), true)

	written, err := d.BackfillRetiredBuiltin(ctx, retiredProbeID, retiredProbeManifest(), retiredReceiptEvidence(), true)
	if err != nil {
		t.Fatalf("backfill: %v", err)
	}
	if written {
		t.Fatal("wrote a row while the module is off")
	}
	if n := countRetiredRows(t, d, retiredProbeID); n != 0 {
		t.Fatalf("rows = %d, want 0", n)
	}
}

// TestBackfillRetiredBuiltinSkipsUninstalled: the explicit stop-shell marker.
func TestBackfillRetiredBuiltinSkipsUninstalled(t *testing.T) {
	d := retiredBackfillDB(t)
	ctx := t.Context()
	setRetiredSetting(t, d, retiredMarkerKey(retiredProbeID), true)
	setRetiredSetting(t, d, builtinStopShellPrefix+retiredProbeID, true)

	written, err := d.BackfillRetiredBuiltin(ctx, retiredProbeID, retiredProbeManifest(), retiredReceiptEvidence(), false)
	if err != nil {
		t.Fatalf("backfill: %v", err)
	}
	if written {
		t.Fatal("resurrected an uninstalled built-in")
	}
	if n := countRetiredRows(t, d, retiredProbeID); n != 0 {
		t.Fatalf("rows = %d, want 0", n)
	}
}

// TestBackfillRetiredBuiltinSkipsExistingRow: a row already occupies the slot,
// including a disabled one the old server wrote.
func TestBackfillRetiredBuiltinSkipsExistingRow(t *testing.T) {
	d := retiredBackfillDB(t)
	ctx := t.Context()
	setRetiredSetting(t, d, retiredMarkerKey(retiredProbeID), true)
	at := time.Now().UTC().Truncate(time.Microsecond)
	rec := extension.Record{
		ID: retiredProbeID, Source: extension.SourceBuiltin, Version: "0.9.0",
		Manifest: retiredProbeManifest(), Enabled: false,
		Config: json.RawMessage(`{}`), InstalledAt: at, UpdatedAt: at, NewInstallation: true,
	}
	if err := d.PutExtension(ctx, rec); err != nil {
		t.Fatalf("seed row: %v", err)
	}

	written, err := d.BackfillRetiredBuiltin(ctx, retiredProbeID, retiredProbeManifest(), retiredReceiptEvidence(), false)
	if err != nil {
		t.Fatalf("backfill: %v", err)
	}
	if written {
		t.Fatal("wrote over an existing row")
	}
	var enabled bool
	if err := d.pool.QueryRow(ctx, `SELECT enabled FROM plugins WHERE id=$1`, retiredProbeID).Scan(&enabled); err != nil {
		t.Fatal(err)
	}
	if enabled {
		t.Fatal("existing disabled row was switched on")
	}
}

// TestBackfillRetiredBuiltinSkipsAlias: the id is an identity alias of another
// installation, so the slot is occupied even without a row under the id.
func TestBackfillRetiredBuiltinSkipsAlias(t *testing.T) {
	d := retiredBackfillDB(t)
	ctx := t.Context()
	setRetiredSetting(t, d, retiredMarkerKey(retiredProbeID), true)
	const otherID = "other-extension"
	at := time.Now().UTC().Truncate(time.Microsecond)
	rec := extension.Record{
		ID: otherID, Source: extension.SourceInstalled, Version: "1.0.0",
		Manifest: json.RawMessage(`{"id":"` + otherID + `"}`), Enabled: true,
		Config: json.RawMessage(`{}`), InstalledAt: at, UpdatedAt: at, NewInstallation: true,
	}
	if err := d.PutExtension(ctx, rec); err != nil {
		t.Fatalf("seed other row: %v", err)
	}
	if _, err := d.pool.Exec(ctx,
		`INSERT INTO plugin_identities(name, plugin) VALUES($1,$2)
		 ON CONFLICT (name) DO NOTHING`, retiredProbeID, otherID); err != nil {
		t.Fatalf("seed alias: %v", err)
	}

	written, err := d.BackfillRetiredBuiltin(ctx, retiredProbeID, retiredProbeManifest(), retiredReceiptEvidence(), false)
	if err != nil {
		t.Fatalf("backfill: %v", err)
	}
	if written {
		t.Fatal("wrote despite an alias holding the slot")
	}
	if n := countRetiredRows(t, d, retiredProbeID); n != 0 {
		t.Fatalf("rows under the alias id = %d, want 0", n)
	}
}

// TestBackfillRetiredBuiltinSkipsRetainedSettings: an uninstalled generation's
// retained settings block the automatic path.
func TestBackfillRetiredBuiltinSkipsRetainedSettings(t *testing.T) {
	d := retiredBackfillDB(t)
	ctx := t.Context()
	setRetiredSetting(t, d, retiredMarkerKey(retiredProbeID), true)
	if _, err := d.pool.Exec(ctx, `INSERT INTO extension_retained_settings
		(storage_id, extension_key, installed_at, provider, version, config)
		VALUES ($1,$2,now(),'fixture-provider','1.0.0','{}'::jsonb)`,
		retiredProbeID, retiredProbeID); err != nil {
		t.Fatalf("seed retained: %v", err)
	}

	written, err := d.BackfillRetiredBuiltin(ctx, retiredProbeID, retiredProbeManifest(), retiredReceiptEvidence(), false)
	if err != nil {
		t.Fatalf("backfill: %v", err)
	}
	if written {
		t.Fatal("wrote despite retained settings")
	}
	if n := countRetiredRows(t, d, retiredProbeID); n != 0 {
		t.Fatalf("rows = %d, want 0", n)
	}
}

// TestBackfillRetiredBuiltinUnreadableEvidenceWritesNothing: a marker whose
// value cannot be read as the boolean receipt returns an error and writes no
// row; the next start retries.
func TestBackfillRetiredBuiltinUnreadableEvidenceWritesNothing(t *testing.T) {
	d := retiredBackfillDB(t)
	ctx := t.Context()
	// A JSON string where the receipt is always a JSON boolean.
	if _, err := d.pool.Exec(ctx,
		`INSERT INTO settings(key,value) VALUES($1, '"not-a-bool"'::jsonb)`,
		retiredMarkerKey(retiredProbeID)); err != nil {
		t.Fatal(err)
	}

	written, err := d.BackfillRetiredBuiltin(ctx, retiredProbeID, retiredProbeManifest(), retiredReceiptEvidence(), false)
	if err == nil {
		t.Fatal("unreadable evidence must return an error so startup retries")
	}
	if written {
		t.Fatal("wrote despite unreadable evidence")
	}
	if n := countRetiredRows(t, d, retiredProbeID); n != 0 {
		t.Fatalf("rows = %d, want 0", n)
	}
}

// TestBackfillRetiredBuiltinSecondStartDoesNotDuplicate: after a successful
// write the next start finds the row (occupied) and inserts nothing.
func TestBackfillRetiredBuiltinSecondStartDoesNotDuplicate(t *testing.T) {
	d := retiredBackfillDB(t)
	ctx := t.Context()
	setRetiredSetting(t, d, retiredMarkerKey(retiredProbeID), true)
	id, manifest := retiredProbeID, retiredProbeManifest()

	if written, err := d.BackfillRetiredBuiltin(ctx, id, manifest, retiredReceiptEvidence(), false); err != nil || !written {
		t.Fatalf("first start: written=%v err=%v", written, err)
	}
	if written, err := d.BackfillRetiredBuiltin(ctx, id, manifest, retiredReceiptEvidence(), false); err != nil || written {
		t.Fatalf("second start: written=%v err=%v, want false, nil", written, err)
	}
	var n int
	if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM plugins WHERE id=$1`, retiredProbeID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("rows = %d, want exactly 1", n)
	}
}

// TestBackfillRetiredBuiltinEvidenceFalseSkips: a present but false receipt is
// not evidence of use.
func TestBackfillRetiredBuiltinEvidenceFalseSkips(t *testing.T) {
	d := retiredBackfillDB(t)
	ctx := t.Context()
	setRetiredSetting(t, d, retiredMarkerKey(retiredProbeID), false)

	written, err := d.BackfillRetiredBuiltin(ctx, retiredProbeID, retiredProbeManifest(), retiredReceiptEvidence(), false)
	if err != nil {
		t.Fatalf("backfill: %v", err)
	}
	if written {
		t.Fatal("wrote for a false receipt")
	}
}

func contains(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

// TestBackfillRowReachesExistingTakeover is the hand-off acceptance: after the
// row is written and the registry loads it, the dormant orphan path the
// #45088 takeover uses sees it, and the same permission gate the automatic
// adoption applies says continue for a package asking nothing more and pause
// for one asking for an extra scope.
func TestBackfillRowReachesExistingTakeover(t *testing.T) {
	d := retiredBackfillDB(t)
	ctx := t.Context()
	setRetiredSetting(t, d, retiredMarkerKey(retiredProbeID), true)
	if written, err := d.BackfillRetiredBuiltin(ctx, retiredProbeID, retiredProbeManifest(), retiredReceiptEvidence(), false); err != nil || !written {
		t.Fatalf("backfill written=%v err=%v", written, err)
	}

	reg := extension.NewRegistry(t.TempDir(), d, nil, 20261228000000)
	if err := reg.Load(ctx); err != nil {
		t.Fatalf("Load: %v", err)
	}
	orphan := reg.Orphan(retiredProbeID)
	if orphan == nil {
		t.Fatal("backfilled row is not an orphan the takeover lists")
	}
	if !orphan.Record.Enabled || orphan.Record.Source != extension.SourceBuiltin {
		t.Fatalf("orphan row shape wrong: %+v", orphan.Record)
	}

	// Same capabilities: the official successor asks nothing more and covers
	// every contribution, so the existing automatic adoption gate continues it.
	equal, err := extension.Parse(retiredProbeManifest())
	if err != nil {
		t.Fatal(err)
	}
	if !extension.OffersEvery(orphan.Full.Contributions(), equal) {
		t.Fatal("equal successor does not cover the built-in contributions")
	}
	if extension.AutoUpgradeNeedsConsent(orphan, equal) {
		t.Fatal("a successor asking nothing more must be auto-adoptable")
	}

	// One extra hub scope: the row stays paused and the owner confirms.
	moreManifest := strings.Replace(string(retiredProbeManifest()),
		`"review.run"`, `"review.run","models.catalog.read"`, 1)
	more, err := extension.Parse([]byte(moreManifest))
	if err != nil {
		t.Fatal(err)
	}
	if !extension.OffersEvery(orphan.Full.Contributions(), more) {
		t.Fatal("more-permission successor should still cover contributions")
	}
	if !extension.AutoUpgradeNeedsConsent(orphan, more) {
		t.Fatal("a successor asking for more must require confirmation (pause + one notice)")
	}
}

// retiredReceiptEvidence is the default-on bootstrap receipt proof.
func retiredReceiptEvidence() []extension.RetiredEvidence {
	return []extension.RetiredEvidence{
		extension.NewRetiredEvidence(extension.RetiredEvidenceDefaultOnReceipt, ""),
	}
}

// retiredFrozenManifest reads the composition root's frozen last manifest for
// id; the list is the same data the registry receives at startup.
func retiredFrozenManifest(t *testing.T, id string) []byte {
	t.Helper()
	raw, err := os.ReadFile("../modules/all/retired_manifests/" + id + ".json")
	if err != nil {
		t.Fatalf("read frozen %s manifest: %v", id, err)
	}
	return raw
}

// TestBackfillRetiredBuiltinAccountTableEvidence covers Mail: a server with
// mail accounts but no plugins row is proven by the non-empty account table.
// Only synthetic rows are used; the password column is a fake sealed value.
func TestBackfillRetiredBuiltinAccountTableEvidence(t *testing.T) {
	d := retiredBackfillDB(t)
	ctx := t.Context()
	mailManifest := retiredFrozenManifest(t, "mail")
	accounts := []MailAccountRow{{
		ID: "acc-synthetic", Email: "me@example.com",
		Data: []byte(`{"id":"acc-synthetic"}`), PasswordEnc: "synthetic-sealed",
	}}
	if err := d.ReplaceMailAccounts(ctx, accounts); err != nil {
		t.Fatalf("seed mail accounts: %v", err)
	}

	evidence := []extension.RetiredEvidence{
		extension.NewRetiredEvidence(extension.RetiredEvidenceAccountTable, "mail_accounts"),
	}
	written, err := d.BackfillRetiredBuiltin(ctx, "mail", mailManifest, evidence, false)
	if err != nil {
		t.Fatalf("backfill: %v", err)
	}
	if !written {
		t.Fatal("non-empty mail_accounts must prove prior use")
	}
	if n := countRetiredRows(t, d, "mail"); n != 1 {
		t.Fatalf("plugin rows = %d, want 1", n)
	}

	// An empty table proves nothing on a fresh server.
	empty := retiredBackfillDB(t)
	written, err = empty.BackfillRetiredBuiltin(ctx, "mail", mailManifest, evidence, false)
	if err != nil {
		t.Fatalf("empty table backfill: %v", err)
	}
	if written {
		t.Fatal("empty mail_accounts must not prove prior use")
	}
}

// TestBackfillRetiredBuiltinSettingKeyEvidence covers GitHub's github_auth
// settings row; only existence is checked, the value is never read.
func TestBackfillRetiredBuiltinSettingKeyEvidence(t *testing.T) {
	d := retiredBackfillDB(t)
	ctx := t.Context()
	setRetiredSetting(t, d, "github_auth", map[string]any{"source": "device"})
	evidence := []extension.RetiredEvidence{
		extension.NewRetiredEvidence(extension.RetiredEvidenceSettingKey, "github_auth"),
	}
	written, err := d.BackfillRetiredBuiltin(ctx, "github", retiredFrozenManifest(t, "github"), evidence, false)
	if err != nil {
		t.Fatalf("backfill: %v", err)
	}
	if !written {
		t.Fatal("github_auth setting must prove prior use")
	}
	if n := countRetiredRows(t, d, "github"); n != 1 {
		t.Fatalf("plugin rows = %d, want 1", n)
	}
}

// TestBackfillRetiredBuiltinConnectorEvidence covers GitHub's connector
// credential row and proves another connector's row does not count. The
// sealed credential column is only inserted, never selected.
func TestBackfillRetiredBuiltinConnectorEvidence(t *testing.T) {
	d := retiredBackfillDB(t)
	ctx := t.Context()
	if _, err := d.pool.Exec(ctx,
		`INSERT INTO connector_secrets (connector, sealed) VALUES ('github', 'synthetic-sealed')`); err != nil {
		t.Fatalf("seed connector secret: %v", err)
	}
	evidence := []extension.RetiredEvidence{
		extension.NewRetiredEvidence(extension.RetiredEvidenceConnectorSecret, "github"),
	}
	written, err := d.BackfillRetiredBuiltin(ctx, "github", retiredFrozenManifest(t, "github"), evidence, false)
	if err != nil {
		t.Fatalf("backfill: %v", err)
	}
	if !written {
		t.Fatal("a github connector credential row must prove prior use")
	}

	other := retiredBackfillDB(t)
	if _, err := other.pool.Exec(ctx,
		`INSERT INTO connector_secrets (connector, sealed) VALUES ('other-connector', 'synthetic-sealed')`); err != nil {
		t.Fatalf("seed other connector: %v", err)
	}
	written, err = other.BackfillRetiredBuiltin(ctx, "github", retiredFrozenManifest(t, "github"), evidence, false)
	if err != nil {
		t.Fatalf("other connector backfill: %v", err)
	}
	if written {
		t.Fatal("another connector's credential row must not prove github use")
	}
}

// TestBackfillRetiredBuiltinEvidenceAlternatives pins the GitHub "setting or
// credential" any-of semantics and the unreadable/unknown-reference failure.
func TestBackfillRetiredBuiltinEvidenceAlternatives(t *testing.T) {
	d := retiredBackfillDB(t)
	ctx := t.Context()
	evidence := []extension.RetiredEvidence{
		extension.NewRetiredEvidence(extension.RetiredEvidenceSettingKey, "github_auth"),
		extension.NewRetiredEvidence(extension.RetiredEvidenceConnectorSecret, "github"),
	}
	// Neither proof exists yet: no write.
	if written, err := d.BackfillRetiredBuiltin(ctx, "github", retiredFrozenManifest(t, "github"), evidence, false); err != nil || written {
		t.Fatalf("without evidence written=%v err=%v, want false, nil", written, err)
	}
	// The second proof alone is enough.
	if _, err := d.pool.Exec(ctx,
		`INSERT INTO connector_secrets (connector, sealed) VALUES ('github', 'synthetic-sealed')`); err != nil {
		t.Fatal(err)
	}
	if written, err := d.BackfillRetiredBuiltin(ctx, "github", retiredFrozenManifest(t, "github"), evidence, false); err != nil || !written {
		t.Fatalf("connector-only evidence written=%v err=%v, want true", written, err)
	}

	// A reference outside the fixed allowlist is a programming error that
	// aborts rather than querying arbitrary names.
	bad := retiredBackfillDB(t)
	_, err := bad.BackfillRetiredBuiltin(ctx, "github", retiredFrozenManifest(t, "github"),
		[]extension.RetiredEvidence{extension.NewRetiredEvidence(
			extension.RetiredEvidenceAccountTable, "plugins")}, false)
	if err == nil {
		t.Fatal("allowlist rejection must return an error")
	}
}

// TestBackfillGitHubRowKeepsOldGrantsAndPausesForMore is the GitHub hand-off
// acceptance: the restored row carries exactly the frozen old permissions,
// and a successor asking for one more permission stays paused until the owner
// confirms through the existing consent gate.
func TestBackfillGitHubRowKeepsOldGrantsAndPausesForMore(t *testing.T) {
	d := retiredBackfillDB(t)
	ctx := t.Context()
	setRetiredSetting(t, d, "github_auth", map[string]any{"source": "device"})
	frozen := retiredFrozenManifest(t, "github")
	evidence := []extension.RetiredEvidence{
		extension.NewRetiredEvidence(extension.RetiredEvidenceSettingKey, "github_auth"),
	}
	if written, err := d.BackfillRetiredBuiltin(ctx, "github", frozen, evidence, false); err != nil || !written {
		t.Fatalf("backfill written=%v err=%v", written, err)
	}

	reg := extension.NewRegistry(t.TempDir(), d, nil, 20261228000000)
	if err := reg.Load(ctx); err != nil {
		t.Fatalf("Load: %v", err)
	}
	orphan := reg.Orphan("github")
	if orphan == nil {
		t.Fatal("backfilled github row is not an orphan")
	}
	if orphan.Record.Granted.HubAPI {
		t.Fatal("the restored row must carry only the frozen manifest grants")
	}
	frozenManifest, err := extension.Parse(frozen)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(orphan.Record.Granted, frozenManifest.Permissions) {
		t.Fatalf("granted = %+v, want frozen permissions %+v", orphan.Record.Granted, frozenManifest.Permissions)
	}

	// The marketplace successor asks for the hub API the old copy did not.
	next, err := extension.Parse(frozen)
	if err != nil {
		t.Fatal(err)
	}
	next.Permissions.HubAPI = true
	moreBytes, err := json.Marshal(next)
	if err != nil {
		t.Fatal(err)
	}
	more, err := extension.Parse(moreBytes)
	if err != nil {
		t.Fatal(err)
	}
	if !extension.AutoUpgradeNeedsConsent(orphan, more) {
		t.Fatal("a successor asking for an extra permission must stay paused pending confirmation")
	}
}
