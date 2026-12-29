package all

import (
	"context"
	"encoding/json"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/extension"
)

// retiredTemplateDB is the migrated template every subtest copies, so the
// table-driven uninstall cases start from an empty database.
var retiredTemplateDB = sync.OnceValues(func() (string, error) {
	ctx := context.Background()
	u, err := dbtest.Template(ctx, os.Getenv(dbtest.Env))
	if err != nil {
		return "", err
	}
	d, err := db.Open(ctx, u, db.ManagerSet)
	if err != nil {
		return "", err
	}
	d.Close()
	return db.DatabaseName(u), nil
})

func retiredUninstallDB(t *testing.T) *db.DB {
	t.Helper()
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " not set")
	}
	template, err := retiredTemplateDB()
	if err != nil {
		t.Fatal(err)
	}
	u, err := dbtest.Copy(t.Context(), base, template)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := dbtest.Return(dbtest.ForTest(context.Background(), t.Name()), base, u); err != nil {
			t.Logf("dbtest: database not reused: %v", err)
		}
	})
	d, err := db.Open(t.Context(), u, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	lease, err := d.AcquireManagerWriterLease(t.Context(), "retired-uninstall-test", 15*time.Minute)
	if err != nil || lease == nil {
		t.Fatalf("AcquireManagerWriterLease: %+v err=%v", lease, err)
	}
	d.SetWriterLease(lease)
	t.Cleanup(func() { d.SetWriterLease(nil) })
	return d
}

func retiredMarketRow(id string, manifest []byte) extension.Record {
	at := time.Now().UTC().Truncate(time.Microsecond)
	return extension.Record{
		ID: id, Source: extension.SourceInstalled, Version: "1.0.0",
		Origin:   "market:example/" + id,
		Manifest: manifest, Enabled: true, Config: json.RawMessage(`{}`),
		InstalledAt: at, UpdatedAt: at, NewInstallation: true,
	}
}

// seedRetiredEvidence writes the same prior-use proof the old server left for
// each entry, so an uninstalled market successor must still be fenced by the
// stop-shell receipt rather than by the absence of evidence.
func seedRetiredEvidence(t *testing.T, d *db.DB, id string, proofs []extension.RetiredEvidence) {
	t.Helper()
	ctx := t.Context()
	for _, proof := range proofs {
		switch proof.Kind() {
		case extension.RetiredEvidencePriorManager:
			mustImport(t, d.PutSetting(ctx, db.BuiltinPriorManagerKey, true))
		case extension.RetiredEvidenceDefaultOnReceipt:
			if err := d.PutSetting(ctx, "migrations.default_on_builtin."+id, true); err != nil {
				t.Fatal(err)
			}
		case extension.RetiredEvidenceSettingKey:
			if err := d.PutSetting(ctx, proof.Ref(), map[string]any{"source": "device"}); err != nil {
				t.Fatal(err)
			}
		case extension.RetiredEvidenceConnectorSecret:
			if err := d.PutConnectorSecret(ctx, proof.Ref(), "synthetic-sealed"); err != nil {
				t.Fatal(err)
			}
		case extension.RetiredEvidenceAccountTable:
			if proof.Ref() != "mail_accounts" {
				t.Fatalf("unexpected account table %q", proof.Ref())
			}
			if err := d.ReplaceMailAccounts(ctx, []db.MailAccountRow{{
				ID: "acc-" + id, Email: "me@example.com",
				Data: []byte(`{"id":"acc-` + id + `"}`), PasswordEnc: "synthetic-sealed",
			}}); err != nil {
				t.Fatal(err)
			}
		default:
			t.Fatalf("unknown evidence kind %q", proof.Kind())
		}
	}
}

func retiredStopShell(t *testing.T, d *db.DB, id string) bool {
	t.Helper()
	var marked bool
	found, err := d.Setting(t.Context(), "migrations.builtin_stop_shell."+id, &marked)
	if err != nil {
		t.Fatal(err)
	}
	return found && marked
}

func countPlugins(t *testing.T, d *db.DB, id string) int {
	t.Helper()
	var n int
	if err := d.QueryRow(t.Context(), `SELECT count(*) FROM plugins WHERE id=$1`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestRetiredBuiltinMarketUninstallBlocksRestart covers every composition-list
// id: a market-only installation (no built-in row and no verified predecessor)
// that is uninstalled with data discarded must write the stop-shell receipt in
// the same transaction, and the restart backfill must not restore it even when
// the prior-use evidence still exists. Reinstalling the package stays usable
// and a second restart does not touch it.
func TestRetiredBuiltinMarketUninstallBlocksRestart(t *testing.T) {
	ids := extension.RetiredBuiltinIDs()
	if len(ids) == 0 {
		t.Fatal("composition root registered no retired built-ins")
	}
	for _, id := range ids {
		t.Run(id, func(t *testing.T) {
			ctx := t.Context()
			d := retiredUninstallDB(t)
			manifest, ok := extension.RetiredBuiltinManifest(id)
			if !ok {
				t.Fatalf("missing frozen manifest for %s", id)
			}
			proofs, ok := extension.RetiredBuiltinEvidence(id)
			if !ok {
				t.Fatalf("missing evidence for %s", id)
			}
			if len(proofs) == 0 {
				mustImport(t, d.PutSetting(ctx, db.ModulesSettingKey, db.ModuleSwitch{Enabled: []string{id}}))
			} else {
				seedRetiredEvidence(t, d, id, proofs)
			}

			row := retiredMarketRow(id, manifest)
			if err := d.PutExtension(ctx, row); err != nil {
				t.Fatalf("install market row: %v", err)
			}

			// Discard-data uninstall: forgetConnector removes the credential
			// row, but the owner's github_auth setting is deliberately kept.
			if err := d.DeleteExtensionRecordRetainingData(ctx, row, false); err != nil {
				t.Fatalf("uninstall: %v", err)
			}
			if _, compiled := builtinext.LookupProgram(id); compiled && len(proofs) == 0 {
				if retiredStopShell(t, d, id) {
					t.Fatal("new import entry changed a compiled slot's market-only uninstall")
				}
				return
			}
			if !retiredStopShell(t, d, id) {
				t.Fatal("market-only uninstall did not write the stop-shell receipt")
			}
			if countPlugins(t, d, id) != 0 {
				t.Fatal("uninstall left a plugins row")
			}

			// The extmgr removal pass (forgetConnector) then deletes the
			// connector credential and preferences, but the owner's separate
			// github_auth choice survives; the stop-shell receipt is what then
			// fences the restart backfill.
			if id == "github" {
				if err := d.DeleteConnectorSecret(ctx, "github"); err != nil {
					t.Fatal(err)
				}
				if _, ok, err := d.ConnectorSecret(ctx, "github"); err != nil {
					t.Fatal(err)
				} else if ok {
					t.Fatal("forgetConnector-equivalent deletion left the github credential")
				}
				var auth map[string]any
				found, err := d.Setting(ctx, "github_auth", &auth)
				if err != nil {
					t.Fatal(err)
				}
				if !found {
					t.Fatal("github_auth must survive uninstall; the stop-shell receipt is what fences backfill")
				}
			}
			// Mail's legacy global account table is outside the scoped storage
			// deletion, so its evidence also survives a discard-data uninstall.
			if id == "mail" {
				accounts, err := d.MailAccounts(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if len(accounts) != 1 || accounts[0].ID != "acc-mail" {
					t.Fatalf("legacy mail_accounts evidence must survive uninstall: %+v", accounts)
				}
			}

			if len(proofs) == 0 {
				restartImport(t, d, t.TempDir())
			}
			written, err := d.BackfillRetiredBuiltin(ctx, id, manifest, proofs, false)
			if err != nil {
				t.Fatalf("restart backfill: %v", err)
			}
			if written {
				t.Fatal("backfill restored an uninstalled market slot")
			}
			if countPlugins(t, d, id) != 0 {
				t.Fatal("backfill wrote a row after uninstall")
			}

			// Reinstall must not be blocked by the receipt, and the next load
			// (the restart path) keeps the installed row enabled.
			reinstalled := retiredMarketRow(id, manifest)
			if err := d.PutExtension(ctx, reinstalled); err != nil {
				t.Fatalf("reinstall: %v", err)
			}
			written, err = d.BackfillRetiredBuiltin(ctx, id, manifest, proofs, false)
			if err != nil || written {
				t.Fatalf("backfill after reinstall written=%v err=%v", written, err)
			}
			reg := restartImport(t, d, t.TempDir())
			p := reg.SnapshotExact(id)
			if p == nil || !p.Record.Enabled || p.Record.Source != extension.SourceInstalled {
				t.Fatalf("reinstalled package not active after restart: %+v", p)
			}
		})
	}
}

// TestRetiredBuiltinRetainDataUninstallWritesStopShell covers the keep-data
// branch: the same receipt block runs after retained settings are stored, so a
// retained-data uninstall also prevents the restart backfill.
func TestRetiredBuiltinRetainDataUninstallWritesStopShell(t *testing.T) {
	id := "github"
	ctx := t.Context()
	d := retiredUninstallDB(t)
	manifest, ok := extension.RetiredBuiltinManifest(id)
	if !ok {
		t.Fatal("missing github manifest")
	}
	proofs, _ := extension.RetiredBuiltinEvidence(id)
	seedRetiredEvidence(t, d, id, proofs)
	row := retiredMarketRow(id, manifest)
	if err := d.PutExtension(ctx, row); err != nil {
		t.Fatal(err)
	}
	if err := d.DeleteExtensionRecordRetainingData(ctx, row, true); err != nil {
		t.Fatalf("retain-data uninstall: %v", err)
	}
	if !retiredStopShell(t, d, id) {
		t.Fatal("retain-data uninstall did not write the stop-shell receipt")
	}
	if exists, err := d.RetainedSlotExists(ctx, id); err != nil || !exists {
		t.Fatalf("retained settings missing exists=%v err=%v", exists, err)
	}
	written, err := d.BackfillRetiredBuiltin(ctx, id, manifest, proofs, false)
	if err != nil || written {
		t.Fatalf("backfill after retain uninstall written=%v err=%v", written, err)
	}
}
