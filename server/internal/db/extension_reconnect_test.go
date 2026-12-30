package db

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/secretkey"
)

func TestStorageReconnectBuiltinShell(t *testing.T) {
	t.Run("reconnect", func(t *testing.T) { reinstallFromStopShell(t, false, false) })
	t.Run("start empty", func(t *testing.T) { reinstallFromStopShell(t, false, true) })
}

func TestStorageReconnectDormantShell(t *testing.T) {
	reinstallFromStopShell(t, true, false)
}

// The same persisted stop shell is an upgrade target on a build with the
// built-in and a dormant installation on a build without it.
func reinstallFromStopShell(t *testing.T, dormant, empty bool) {
	const id = "review-archive"
	d, ctx, root := open(t), t.Context(), t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	lease, err := d.AcquireManagerWriterLease(ctx, "writer", time.Minute)
	must(err)
	d.SetWriterLease(lease)
	market := newOrphanTestMarket(t, true)
	market.upgrade = id
	var manifest map[string]any
	must(json.Unmarshal(orphanTestManifest(t, id, "1.0.0"), &manifest))
	manifest["permissions"] = map[string]any{"storage": map[string]any{"keys": []string{"review"}}}
	raw, err := json.Marshal(manifest)
	must(err)
	builtin, err := extension.Parse(raw)
	must(err)
	load := func(compiled bool) *extension.Registry {
		t.Helper()
		reg := extension.NewRegistry(root, d, planTestSealer{}, 202611100000, extension.WithStorageReconnect("manager", fixtureInitial(), func(data json.RawMessage) (json.RawMessage, any, bool, error) {
			return data, nil, true, nil
		}))
		if compiled {
			reg.AllowBuiltinHandoff(id)
			must(reg.AddStandardBuiltin(builtin, false, nil))
			reg.Bootstraps = map[string]extension.BuiltinBootstrap{
				id: func(ctx context.Context, _ extension.Store, row extension.Record, compiled bool, _ func() error) (bool, bool, error) {
					return d.BootstrapBuiltin(ctx, row, compiled, "review-bootstrap", func(pgx.Tx) (bool, bool, json.RawMessage, error) {
						return false, false, nil, nil
					}, func(context.Context, pgx.Tx) error { return nil })
				},
			}
		}
		must(reg.Load(ctx))
		return reg
	}
	reg := load(true)
	must(reg.SetEnabled(ctx, id, true, "test"))
	pv, err := market.preview(t, reg, raw)
	must(err)
	_, err = reg.Upgrade(ctx, id, pv.ID, pv.Digest, "test")
	must(err)
	row := reg.Snapshot(id).Record
	scope := extension.StorageScope{Plugin: id, PublicID: id, Granted: row.Granted.Storage, InstalledAt: row.InstalledAt, UpdatedAt: row.UpdatedAt, Run: "old", Start: true}
	_, err = d.ExtensionStorage(ctx, scope, fixtureInitial(), fixtureStorageUpdate("saved"))
	must(err)
	must(reg.Uninstall(ctx, id, true, "test"))

	reg = load(true)
	shell := reg.Snapshot(id).Record
	if shell.Source != extension.SourceBuiltin || shell.Enabled || shell.UpdatedAt.IsZero() {
		t.Fatal("bootstrap did not persist a disabled shell")
	}
	if dormant {
		reg = load(false)
		market.upgrade = ""
		if reg.Orphan(id) == nil {
			t.Fatal("expected a dormant built-in")
		}
	}
	pv, err = market.preview(t, reg, raw)
	must(err)
	offer := pv.ForViewer("", true).Reconnect
	if offer == nil || len(offer.Items) != 1 || offer.EmptyRequestID == "" {
		t.Fatal("missing retained copy on a persisted shell")
	}
	choice := offer.Items[0].RequestID
	if empty {
		choice = offer.EmptyRequestID
	}
	approved := extension.WithInstallConsent(ctx, extension.PreviewRef{PreviewID: pv.ID, Digest: pv.Digest, StorageChoices: map[string]extwire.StorageRequestID{pv.ID: choice}})
	if dormant {
		_, err = reg.Install(approved, pv.ID, pv.Digest, "test")
	} else {
		_, err = reg.Upgrade(approved, id, pv.ID, pv.Digest, "test")
	}
	must(err)
	installed := reg.Snapshot(id).Record
	if !installed.VerifiedBuiltinPredecessor() || installed.Enabled || !installed.InstalledAt.Equal(shell.InstalledAt) {
		t.Fatal("handoff must update the disabled shell in place")
	}
	var retained, attached bool
	must(d.pool.QueryRow(ctx, `SELECT retained, plugin IS NOT DISTINCT FROM $2 FROM extension_storage_spaces
		WHERE id=$1 AND state->>'value'='saved'`, offer.Items[0].Source, id).Scan(&retained, &attached))
	if retained != empty || attached == empty {
		t.Fatalf("owner choice ignored: empty=%v retained=%v attached=%v", empty, retained, attached)
	}
}

// A bundle contains two new installations. Failure while reconnecting the
// second must also undo the first, including its retained preferences.
func TestStorageReconnectPlanPostgres(t *testing.T) {
	t.Run("install", func(t *testing.T) { reconnectPack(t, false) })
	t.Run("discard main", func(t *testing.T) { reconnectPack(t, true) })
}

func reconnectPack(t *testing.T, discard bool) {
	d, ctx := open(t), t.Context()
	const a, b = "a-existing", "b-new"
	cleanupStorageFixture(t, d, a, b, "z-pack")
	fail, injected := false, false
	reg := extension.NewRegistry(t.TempDir(), d, planTestSealer{}, 0, extension.WithStorageReconnect("manager", fixtureInitial(), func(raw json.RawMessage) (json.RawMessage, any, bool, error) {
		_, val, _, err := fixtureStorageUpdate("read")(raw, "")
		if err != nil {
			return nil, nil, false, err
		}
		if fail && val == b {
			if discard {
				// Probe from another connection. At member restore the plan
				// must hold the budget but not yet the pack's retained row.
				var available bool
				if err := d.pool.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(1187, 1)
					FROM extension_storage_spaces WHERE retained AND extension_key='z-pack' FOR UPDATE NOWAIT`).Scan(&available); err != nil || available {
					t.Errorf("expected the budget lock before the pack space lock: available=%v err=%v", available, err)
				}
			}
			injected = true
			return nil, nil, false, errors.New("second restore failed")
		}
		return raw, nil, true, nil
	}))
	stage := func(dir string) *extension.Preview {
		t.Helper()
		p, err := reg.Preview(ctx, dir, "")
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	retire := func(id string) string {
		t.Helper()
		dir := planTestPackage(t, id, "2.0.0", false)
		path := filepath.Join(dir, extension.ManifestFile)
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		m["permissions"] = map[string]any{"storage": map[string]any{"keys": []string{"state"}}}
		body, _ := json.Marshal(m)
		if err := os.WriteFile(path, body, 0o644); err != nil {
			t.Fatal(err)
		}
		p := stage(dir)
		x, err := reg.Install(ctx, p.ID, p.Digest, "test")
		if err != nil {
			t.Fatal(err)
		}
		s := extension.StorageScope{Plugin: id, PublicID: id, Granted: x.Record.Granted.Storage, InstalledAt: x.Record.InstalledAt, UpdatedAt: x.Record.UpdatedAt, Run: "old", Start: true}
		if _, err := d.ExtensionStorage(ctx, s, fixtureInitial(), fixtureStorageUpdate(id)); err != nil {
			t.Fatal(err)
		}
		if err := reg.Uninstall(ctx, id, true, "test"); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	dir := retire(a)
	expired := stage(dir)
	expired.ExpiresAt = time.Now().Add(-time.Second)
	if _, err := reg.Install(ctx, expired.ID, expired.Digest, "test"); err == nil {
		t.Fatal("accepted expired preview")
	}
	first, second := stage(dir), stage(retire(b))
	if discard {
		retire("z-pack")
	}
	pack := stage(planTestPackage(t, "z-pack", "1.0.0", true))
	pack.Bundle = []*extension.Preview{first, second}
	refs := []extension.PreviewRef{{PreviewID: first.ID, Digest: first.Digest}, {PreviewID: second.ID, Digest: second.Digest}}
	install := func(choices map[string]extwire.StorageRequestID) error {
		approved := extension.WithInstallConsent(ctx, extension.PreviewRef{PreviewID: pack.ID, Digest: pack.Digest, StorageChoices: choices, DiscardRetained: discard})
		_, err := reg.InstallPlan(approved, pack.ID, pack.Digest, refs, "test")
		return err
	}
	unchanged := func() {
		t.Helper()
		var kept, prefs, active int
		if err := d.pool.QueryRow(ctx, `SELECT
		 (SELECT count(*) FROM extension_storage_spaces WHERE retained AND extension_key IN ($1,$2) AND state->>'value'=extension_key),
		 (SELECT count(*) FROM extension_retained_settings WHERE extension_key IN ($1,$2)),
		 (SELECT count(*) FROM plugins WHERE id IN ($1,$2,'z-pack'))`, a, b).Scan(&kept, &prefs, &active); err != nil || kept != 2 || prefs != 2 || active != 0 || reg.Snapshot(a) != nil {
			t.Fatal("partial install", kept, prefs, active, err)
		}
	}
	if err := install(nil); !errors.Is(err, extension.ErrStorageChoiceRequired) {
		t.Fatal("unattended install", err)
	}
	unchanged()
	view := pack.ForViewer("", true)
	if pack.ForViewer("", false).Bundle[0].Reconnect != nil {
		t.Fatal("member metadata exposed to a device")
	}
	x, y := view.Bundle[0].Reconnect, view.Bundle[1].Reconnect
	choices := map[string]extwire.StorageRequestID{first.ID: x.Items[0].RequestID}
	if err := install(choices); !errors.Is(err, extension.ErrStorageChoiceRequired) {
		t.Fatal("partial choice", err)
	}
	choices[second.ID] = x.Items[0].RequestID
	if err := install(choices); err == nil {
		t.Fatal("accepted another preview's request")
	}
	unchanged()
	choices[second.ID] = y.Items[0].RequestID
	fail = true
	if err := install(choices); err == nil || !injected {
		t.Fatal("failed restore was ignored", err)
	}
	unchanged()
	fail = false
	choices[second.ID] = y.EmptyRequestID
	if err := install(choices); err != nil {
		t.Fatal(err)
	}
	var attached, untouched bool
	if err := d.pool.QueryRow(ctx, `SELECT
		EXISTS(SELECT FROM extension_storage_spaces WHERE id=$1 AND plugin=$2 AND state->>'value'=$2),
		EXISTS(SELECT FROM extension_storage_spaces WHERE id=$3 AND retained AND retained_installed_at=$4 AND state->>'value'=$5)`,
		x.Items[0].Source, a, y.Items[0].Source, y.Items[0].Generation, b).Scan(&attached, &untouched); err != nil || !attached || !untouched {
		t.Fatal(attached, untouched, err)
	}
}

// Exercise the shipped storage grants without needing a running connector,
// a service account, or an application outside the installation transaction.
func TestStorageReconnectShippedPermissions(t *testing.T) {
	d, ctx := open(t), t.Context()
	for _, id := range []string{"podcasts", "domains", "weekly-review", "feishu-bots", "personal-profile"} {
		t.Run(id, func(t *testing.T) {
			cleanupStorageFixture(t, d, id)
			manifest, err := os.ReadFile(filepath.Join("../../../extensions", id, extension.ManifestFile))
			if err != nil {
				t.Fatal(err)
			}
			var spec extension.Manifest
			if err := json.Unmarshal(manifest, &spec); err != nil {
				t.Fatal(err)
			}
			dir := planTestPackage(t, id, spec.Version, false)
			file := filepath.Join(dir, extension.ManifestFile)
			raw, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			var pkg map[string]any
			if err := json.Unmarshal(raw, &pkg); err != nil {
				t.Fatal(err)
			}
			pkg["permissions"] = extension.Permissions{Storage: spec.Permissions.Storage, Secrets: spec.Permissions.Secrets}
			body, _ := json.Marshal(pkg)
			if err := os.WriteFile(file, body, 0o644); err != nil {
				t.Fatal(err)
			}
			reg := extension.NewRegistry(t.TempDir(), d, planTestSealer{}, 0, extension.WithStorageReconnect("manager", fixtureInitial(), func(data json.RawMessage) (json.RawMessage, any, bool, error) {
				return data, nil, true, nil
			}))
			stage := func() *extension.Preview {
				t.Helper()
				p, err := reg.Preview(ctx, dir, "")
				if err != nil {
					t.Fatal(err)
				}
				return p.ForViewer("", true)
			}
			install := func(p *extension.Preview, choice extwire.StorageRequestID) extension.StorageScope {
				t.Helper()
				ref := extension.PreviewRef{PreviewID: p.ID, Digest: p.Digest}
				if choice != "" {
					ref.StorageChoices = map[string]extwire.StorageRequestID{p.ID: choice}
				}
				x, err := reg.Install(extension.WithInstallConsent(ctx, ref), p.ID, p.Digest, "test")
				if err != nil {
					t.Fatal(err)
				}
				row := x.Record
				return extension.StorageScope{Plugin: id, PublicID: id, Granted: row.Granted.Storage, Secrets: row.Granted.Secrets, InstalledAt: row.InstalledAt, UpdatedAt: row.UpdatedAt, Run: "run", Start: true}
			}
			retire := func() {
				t.Helper()
				if err := reg.Uninstall(ctx, id, true, "test"); err != nil {
					t.Fatal(err)
				}
			}
			old := install(stage(), "")
			if _, err := d.ExtensionStorage(ctx, old, fixtureInitial(), fixtureStorageUpdate("read")); err != nil {
				t.Fatal(err)
			}
			retire()
			p := stage()
			if p.Reconnect != nil {
				t.Fatal("empty initial document blocked reinstall")
			}
			old = install(p, "")
			master := mustKey(t)
			value := "saved"
			if old.Secrets != nil {
				value = "read"
			}
			if _, err := d.ExtensionStorage(ctx, old, fixtureInitial(), fixtureStorageUpdate(value)); err != nil {
				t.Fatal(err)
			}
			if old.Secrets != nil {
				old.Start = false
				if _, err := putManagedFixture(ctx, d, old, master, old.Secrets.Keys[0], "saved"); err != nil {
					t.Fatal(err)
				}
			}
			retire()
			p = stage()
			if p.Reconnect == nil || len(p.Reconnect.Items) != 1 {
				t.Fatal("wrong offer count")
			}
			kept := p.Reconnect.Items[0]
			if kept.ManagedKeys != (old.Secrets != nil) {
				t.Fatal("missing key disclosure")
			}
			other := stage()
			stale := extension.WithInstallConsent(ctx, extension.PreviewRef{PreviewID: other.ID, Digest: other.Digest, StorageChoices: map[string]extwire.StorageRequestID{other.ID: kept.RequestID}})
			if _, err := reg.Install(stale, other.ID, other.Digest, "test"); !errors.Is(err, extension.ErrStorageChoiceChanged) {
				t.Fatal("accepted cross-preview decision", err)
			}
			outstanding := stage()
			blank := install(p, p.Reconnect.EmptyRequestID)
			if v, err := d.ExtensionStorage(ctx, blank, fixtureInitial(), fixtureStorageUpdate("read")); err != nil || v != "" {
				t.Fatal("fresh start inherited data", err)
			}
			current := reg.SnapshotExact(id).Record
			check, err := reg.StorageOffer(ctx, current)
			if err != nil || check == nil || check.Occupied || len(check.Items) != 1 || check.Items[0].Source != kept.Source || !check.Items[0].Generation.Equal(kept.Generation) {
				t.Fatal("fresh start lost the retained copy", err)
			}
			wrong := current
			wrong.Version = "99.0.0"
			if view, err := reg.StorageOffer(ctx, wrong); err != nil || view != nil {
				t.Fatal("cross-major source offered", err)
			}
			if old.Secrets != nil {
				blank.Start = false
				if err := withManagedFixture(ctx, d, blank, func(s *ManagedSecrets) error {
					list, err := s.List(ctx)
					if err != nil || len(list.Keys) != 0 {
						return errors.New("fresh start inherited keys")
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			} else {
				if _, err := d.ExtensionStorage(ctx, blank, fixtureInitial(), fixtureStorageUpdate("new")); err != nil {
					t.Fatal(err)
				}
				occupied, err := reg.StorageOffer(ctx, current)
				if err != nil || !occupied.Occupied || occupied.Items[0].RequestID != "" {
					t.Fatal("offered to overwrite live state", err)
				}
				blank.Review, blank.ManagerID, blank.Owner = &current, "manager", true
				if err := d.RestoreExtensionStorage(ctx, blank, kept.Source, string(check.Items[0].RequestID), "request", fixtureInitial(), fixtureStorageUpdate("read")); !errors.Is(err, extension.ErrStorageOccupied) {
					t.Fatal("stale choice could overwrite a new write", err)
				}
			}
			retire()
			stale = extension.WithInstallConsent(ctx, extension.PreviewRef{PreviewID: outstanding.ID, Digest: outstanding.Digest, StorageChoices: map[string]extwire.StorageRequestID{outstanding.ID: outstanding.Reconnect.EmptyRequestID}})
			if _, err := reg.Install(stale, outstanding.ID, outstanding.Digest, "test"); !errors.Is(err, extension.ErrStorageChoiceChanged) {
				t.Fatal("a blank choice survived a concurrent reinstall and second retirement", err)
			}
			p = stage()
			if old.Secrets == nil && len(p.Reconnect.Items) != 2 {
				t.Fatal("missing second copy")
			}
			selected := p.Reconnect.Items[len(p.Reconnect.Items)-1]
			if selected.Source != kept.Source {
				t.Fatal("missing original copy")
			}
			recovered := install(p, selected.RequestID)
			v, err := d.ExtensionStorage(ctx, recovered, fixtureInitial(), fixtureStorageUpdate("read"))
			if err != nil || old.Secrets == nil && v != "saved" {
				t.Fatal("selected state not available at startup", err)
			}
			if old.Secrets != nil {
				recovered.Start = false
				if err := withManagedFixture(ctx, d, recovered, func(s *ManagedSecrets) error {
					name := old.Secrets.Keys[0]
					sealed, _, err := s.Get(ctx, name)
					if err != nil {
						return err
					}
					plain, err := secretkey.OpenWithAAD(master, sealed, s.AAD(name))
					if err != nil || plain != "saved" {
						return errors.New("selected key cannot unlock its data")
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestStorageReconnectRetentionLimit(t *testing.T) {
	d, ctx := open(t), t.Context()
	const id = "kept-limit"
	cleanupStorageFixture(t, d, id)
	for i := 0; i <= 8; i++ {
		row, s := storageFixture(t, d, id)
		if _, err := d.ExtensionStorage(ctx, s, fixtureInitial(), fixtureStorageUpdate("saved")); err != nil {
			t.Fatal(err)
		}
		err := d.DeleteExtensionRecordRetainingData(ctx, row, true)
		if i < 8 {
			if err != nil {
				t.Fatal(err)
			}
			continue
		}
		if !errors.Is(err, extension.ErrStorageQuota) {
			t.Fatal("ninth uninstall", err)
		}
		view, err := d.ExtensionReconnect(ctx, row, fixtureInitial())
		if err != nil || !view.Occupied || len(view.Items) != 8 {
			t.Fatal("retention limit changed an existing copy", err)
		}
	}
}
