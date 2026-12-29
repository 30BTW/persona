package db

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/extension"
)

// Reopen an isolated manager database with only this migration pending. Install the
// actual signed packages first so the registry can upgrade and roll them back.
func TestExtensionBuiltinDefaults(t *testing.T) {
	for _, tc := range []struct {
		name                         string
		official, predecessor, owner bool
	}{
		{"early", true, true, false},
		{"community", false, true, false},
		{"standalone", true, false, false},
		{"proved", true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			url, ctx, dir := migratedDatabase(t, ManagerSet), t.Context(), t.TempDir()
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			openManager := func() *DB {
				d, err := Open(ctx, url, ManagerSet)
				must(err)
				t.Cleanup(d.Close)
				return d
			}
			d := openManager()
			load := func(withBuiltin bool) *extension.Registry {
				reg := extension.NewRegistry(dir, d, planTestSealer{}, 202611100000)
				if withBuiltin {
					m, err := extension.Parse(voiceOrphanManifest(t, "voice", "9.0.0", false))
					must(err)
					reg.AllowBuiltinHandoff(m.ID)
					must(reg.AddBuiltin(m, t.TempDir(), false))
				}
				must(reg.Load(ctx))
				return reg
			}
			mk := newOrphanTestMarket(t, tc.official)
			reg := load(false)
			install := func() {
				t.Helper()
				pv, err := mk.preview(t, reg, voiceOrphanManifest(t, "voice", "1.0.0", true), "bin/voice")
				must(err)
				_, err = reg.Install(ctx, pv.ID, pv.Digest, "test")
				must(err)
			}
			install()
			_, err := d.pool.Exec(ctx, `ALTER TABLE plugins DROP COLUMN predates_owner_proof;
				DELETE FROM schema_migrations WHERE name = '20261229102750_extension_builtin_defaults.sql'`)
			must(err)
			_, err = d.pool.Exec(ctx, `UPDATE plugins SET builtin_predecessor=$1, legacy_data_owner=$2 WHERE id='voice'`, tc.predecessor, tc.owner)
			must(err)
			d.Close()
			d = openManager()
			reg = load(false)

			check := func(id string, predates, defaults, owner bool) error {
				p := reg.SnapshotExact(id)
				rows, err := d.Extensions(ctx)
				if err != nil {
					return err
				}
				if p == nil || len(rows) != 1 || rows[0].ID != id || p.Record.Version != rows[0].Version || p.Record.StorageKey() != rows[0].StorageKey() {
					return fmt.Errorf("expected one installation of %s", id)
				}
				for _, r := range []extension.Record{p.Record, rows[0]} {
					if r.PredatesOwnerProof != predates || r.KeepsBuiltinDefaults() != defaults || r.LegacyDataOwner != owner {
						return fmt.Errorf("%s: predates=%t defaults=%t owner=%t", id, r.PredatesOwnerProof, r.KeepsBuiltinDefaults(), r.LegacyDataOwner)
					}
				}
				return nil
			}
			old := tc.predecessor && !tc.owner
			keep := tc.official && tc.predecessor
			must(check("voice", old, keep, tc.owner))
			if !tc.official || tc.owner {
				return
			}

			// Only independent installations can be renamed. The registry must
			// retain both kinds of installation across each upgrade and rollback.
			mk.upgrade = "voice"
			if old {
				mk.replaces = "voice"
				_, err := mk.preview(t, reg, voiceOrphanManifest(t, "renamed", "2.0.0", true), "bin/voice")
				if !errors.Is(err, extension.ErrIdentity) {
					t.Fatalf("renamed a built-in successor: %v", err)
				}
			}
			rapid.Check(t, func(rt *rapid.T) {
				id := "voice"
				mk.replaces = ""
				if !old && rapid.Bool().Draw(rt, "rename") {
					id, mk.replaces = "renamed", "voice"
				}
				version := fmt.Sprintf("2.%d.0", rapid.IntRange(0, 100).Draw(rt, "version"))
				pv, err := mk.preview(t, reg, voiceOrphanManifest(t, id, version, true), "bin/voice")
				if err != nil {
					rt.Fatal(err)
				}
				if _, err := reg.Upgrade(ctx, "voice", pv.ID, pv.Digest, "test"); err != nil {
					rt.Fatal(err)
				}
				restart := func(id string) {
					for pass := range 2 {
						if pass == 1 {
							reg = load(false)
						}
						if err := check(id, old, keep, tc.owner); err != nil {
							rt.Fatal(err)
						}
					}
				}
				restart(id)
				if _, err := reg.Rollback(ctx, id, "test"); err != nil {
					rt.Fatal(err)
				}
				restart("voice")
			})
			if old {
				// Returning to the compiled program retains the row. Its next
				// handoff must establish actual ownership by the existing guard.
				reg = load(true)
				_, err := reg.Rollback(ctx, "voice", "test")
				must(err)
				must(check("voice", true, false, false))
				reg = load(true)
				must(check("voice", true, false, false))
				pv, err := mk.preview(t, reg, voiceOrphanManifest(t, "voice", "3.0.0", true), "bin/voice")
				must(err)
				_, err = reg.Upgrade(ctx, "voice", pv.ID, pv.Digest, "test")
				must(err)
				must(check("voice", true, true, true))

				// Keep the registered built-in in place. Reinstall over its
				// stopped shell before a restart can hide a stale default.
				rapid.Check(t, func(rt *rapid.T) {
					must(reg.Uninstall(ctx, "voice", rapid.Bool().Draw(rt, "keep data"), "test"))
					pv, err := mk.preview(t, reg, voiceOrphanManifest(t, "voice", "3.0.0", true), "bin/voice")
					must(err)
					_, err = reg.Upgrade(ctx, "voice", pv.ID, pv.Digest, "test")
					must(err)
					must(reg.SetSecret(ctx, "voice", "key", "synthetic-value", "test"))
					must(reg.SetEnabled(ctx, "voice", true, "test"))
					if err := check("voice", false, false, false); err != nil {
						rt.Fatal(err)
					}
					reg = load(true)
					if err := check("voice", false, false, false); err != nil {
						rt.Fatal(err)
					}
				})
				return
			}
			mk.upgrade, mk.replaces = "", ""
			for range 2 {
				must(reg.Uninstall(ctx, "voice", false, "test"))
				install()
				must(check("voice", false, false, false))
			}
		})
	}
}

func TestBuiltinDefaultIsNotDataOwnership(t *testing.T) {
	market := newOrphanTestMarket(t, true)
	rapid.Check(t, func(rt *rapid.T) {
		row := extension.Record{
			ID: "mail", Source: extension.SourceInstalled, Origin: extension.MarketOrigin("official", "mail"),
			MarketKey: market.key, InstalledAt: time.Unix(1, 0), BuiltinPredecessor: rapid.Bool().Draw(rt, "predecessor"),
			PredatesOwnerProof: rapid.Bool().Draw(rt, "old"),
		}
		if rapid.Bool().Draw(rt, "community") {
			row.MarketKey = "community"
		}
		raw, err := json.Marshal(row)
		var public extension.Record
		if err != nil || json.Unmarshal(raw, &public) != nil || public.PredatesOwnerProof || row.VerifiedLegacyDataOwner() ||
			row.KeepsBuiltinDefaults() != (row.PredatesOwnerProof && row.VerifiedBuiltinPredecessor()) {
			rt.Fatal("the migration marker escaped the default-use decision")
		}
	})
}
