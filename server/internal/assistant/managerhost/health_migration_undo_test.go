package managerhost

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/healthhost"
)

// change saves the installation the way the registry does, which moves its revision each time.
func (f *claimTest) change(edits ...func(*extension.Record)) {
	f.Helper()
	for _, edit := range edits {
		rows, err := f.db.Extensions(f.Context())
		if err != nil {
			f.Fatal(err)
		}
		row := rows[slices.IndexFunc(rows, func(r extension.Record) bool { return r.ID == "health" })]
		edit(&row)
		row.UpdatedAt = time.Now()
		if err := f.db.PutExtension(f.Context(), row); err != nil {
			f.Fatal(err)
		}
		if row.Remote == nil { // an inspection refuses an attached one
			f.reread()
		}
	}
}

// reread is the installation as an inspection finds it now.
func (f *claimTest) reread() {
	f.Helper()
	var err error
	if f.target, err = f.db.ReadMigrationTarget(f.Context(), "health", "health", healthhost.ProviderID, claimTestInstall, f.target.InstalledAt); err != nil {
		f.Fatal(err)
	}
}

func enabled(on bool) func(*extension.Record) { return func(r *extension.Record) { r.Enabled = on } }

func repackaged(r *extension.Record) { r.Version, r.PackageDigest = "0.2.0", "sha256:another" }

// The owner may switch the extension, save its settings or replace it while a takeover is frozen. The import then stops,
// but the undo asks only about the records it deletes, and the check and the claim work again afterwards.
func TestHealthClaimIsUndoneWhateverBecameOfTheInstallation(t *testing.T) {
	remote := func(r *extension.Record) { r.Remote = &extension.Remote{RPCSocket: "/tmp/example.sock", Package: true} }
	local := func(r *extension.Record) { r.Remote = nil }
	for name, edits := range map[string][2][]func(*extension.Record){
		"off and on":     {{enabled(false), enabled(true)}},
		"left off":       {{enabled(false)}},
		"settings saved": {{func(r *extension.Record) { r.Config = json.RawMessage(`{"units":"metric"}`) }}},
		"new package":    {{repackaged}},
		"attached":       {{remote}, {local}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newClaimTest(t)
			f.seed(200, 10, 1)
			id := f.freeze(f.service())
			if err := f.service(healthhost.WithMigrationBatchLimit(2)).Import(t.Context(), id); !errors.Is(err, healthhost.ErrMigrationPaused) {
				t.Fatal(err)
			}
			written := f.count(`SELECT count(*) FROM extension_records`)
			f.change(edits[0]...)
			service := f.service()
			_, err := service.Resume(t.Context(), id)
			if err == nil {
				err = service.Import(t.Context(), id)
			}
			if !errors.Is(err, db.ErrHealthMigrationConflict) || f.count(`SELECT count(*) FROM extension_records`) != written || written == 0 {
				t.Fatalf("the import went on: %v", err)
			}
			if _, err := service.Abort(t.Context(), id); err != nil {
				t.Fatalf("undo: %v", err)
			}
			f.wantAuthority(db.HealthAuthorityLegacy)
			if n := f.count(`SELECT (SELECT count(*) FROM extension_records) + (SELECT count(*) FROM extension_record_heads)`); n != 0 {
				t.Fatalf("the undo left %d rows", n)
			}
			f.change(edits[1]...)
			service = f.service()
			id = f.freeze(service)
			if err := service.Import(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			readback, err := service.Verify(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := service.Claim(t.Context(), id, healthhost.MigrationVerificationDigest(readback)); err != nil {
				t.Fatal(err)
			}
			f.wantAuthority(db.HealthAuthorityClaimed)
		})
	}
}

type swapPoint struct {
	claimTestDrain
	drain func()
	water func()
}

func (s *swapPoint) DrainLegacyHealth(context.Context) error {
	if s.drain != nil {
		s.drain()
	}
	return nil
}

func (s *swapPoint) WaterExtension(context.Context, bool) (*assistantwire.WaterExtension, error) {
	if s.water != nil {
		s.water()
	}
	return nil, nil
}

// No lock keeps a package change away from a freeze. Whenever it commits, the freeze either fails and gives the data
// back, or stays frozen for a package that is gone, which cannot go on and can be undone.
func TestHealthFreezeMeetsAPackageChange(t *testing.T) {
	for name, when := range map[string]func(*swapPoint, func()){
		"before the freeze":                 func(p *swapPoint, swap func()) { p.drain = swap },
		"between the freeze and its record": func(p *swapPoint, swap func()) { p.water = swap },
		"after the record":                  nil,
	} {
		t.Run(name, func(t *testing.T) {
			f := newClaimTest(t)
			f.seed(5, 10, 1)
			point := &swapPoint{}
			service, err := healthhost.NewMigrationService("health-claim-managerhost", f.db, claimTestTarget{f.installation()}, f.converter, point,
				healthhost.WithMigrationTriggerEnabled(), healthhost.WithMigrationWaterInspector(point))
			if err != nil {
				t.Fatal(err)
			}
			report, err := f.preflight(service)
			if err != nil {
				t.Fatal(err)
			}
			swap := func() { f.change(repackaged) }
			if when != nil {
				when(point, swap)
			}
			id, _ := healthhost.NewMigrationID()
			_, err = service.FreezeAndBegin(t.Context(), report, claimTestConfirmation(report), id)
			if when != nil {
				if err == nil {
					t.Fatal("the freeze kept a package that is gone")
				}
				f.wantAuthority(db.HealthAuthorityLegacy)
				f.freeze(f.service())
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			swap()
			if _, err := f.service().Resume(t.Context(), id); !errors.Is(err, db.ErrHealthMigrationConflict) {
				t.Fatalf("resume with another package = %v", err)
			}
			if _, err := f.service().Abort(t.Context(), id); err != nil {
				t.Fatalf("undo: %v", err)
			}
			f.wantAuthority(db.HealthAuthorityLegacy)
		})
	}
}
