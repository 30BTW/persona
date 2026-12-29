//go:build !persona_core_only && persona_without_knowledge_history && persona_without_github && persona_without_mail

package all

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/webpublishadapt/integration"
	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

// Publish offers with the same grants as the enabled predecessors.
func seedRetiredOffers(t *testing.T, d *db.DB, ids []string) {
	t.Helper()
	ctx := t.Context()
	catalog := extension.MarketIndex{MarketVersion: 1, Name: "official"}
	for _, id := range ids {
		raw, _ := extension.RetiredBuiltinManifest(id)
		proofs, _ := extension.RetiredBuiltinEvidence(id)
		seedRetiredEvidence(t, d, id, proofs)
		written, err := d.BackfillRetiredBuiltin(ctx, id, raw, proofs, false)
		mustImport(t, err)
		if !written {
			t.Fatalf("missing predecessor for %s", id)
		}
		manifest, err := extension.PackagedManifest(raw, false)
		mustImport(t, err)
		pkg := extension.MarketPackage{
			Platforms: []string{extension.Platform()}, URL: "https://market.example/" + id + ".zip",
			SHA256: strings.Repeat("1", 64), Size: 1,
		}
		catalog.Extensions = append(catalog.Extensions, extension.MarketEntry{Manifest: manifest, Packages: []extension.MarketPackage{pkg}})
	}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	mustImport(t, err)
	previous := extension.Official
	t.Cleanup(func() { extension.Official = previous })
	extension.Official = extension.OfficialMarket{Spec: "github:example/pages", SigningKey: extension.FormatSigningKey(pub)}
	data, err := json.Marshal(catalog)
	mustImport(t, err)
	index, err := extension.SignCatalog(data, key)
	mustImport(t, err)
	parsed, err := extension.ParseCatalog(index, extension.Official.SigningKey)
	mustImport(t, err)
	if len(parsed.Index.Extensions) != len(ids) {
		t.Fatalf("bad signed catalog: %v", parsed.Warnings)
	}
	now := time.Now()
	mustImport(t, d.PutExtensionMarket(ctx, extension.MarketRecord{
		ID: "official", Spec: extension.Official.Spec + "@official", SigningKey: extension.Official.SigningKey,
		Index: index, FetchedAt: &now, AddedAt: now,
	}))

}

// Ask the running manager which enabled predecessors the next automatic
// upgrade can take over. The catalog is signed locally and never downloaded.
func TestRetiredParentSwitch(t *testing.T) {
	ctx, d, dir := t.Context(), retiredUninstallDB(t), integration.ShortTempDir(t)
	const child = "knowledge-history"
	ids := []string{child, "github", "mail"}
	seedRetiredOffers(t, d, ids)
	for _, tc := range []struct {
		name     string
		disabled []string
		want     []string
	}{
		{"parent off", []string{child, "knowledge-ui", "github"}, []string{"mail"}},
		{"parent on", []string{child, "mail"}, []string{child, "github"}},
		{"alias only", []string{child}, ids},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mustImport(t, d.PutSetting(ctx, db.ModulesSettingKey, db.ModuleSwitch{Disabled: tc.disabled}))
			sw, err := settings.ReadModuleSwitch(ctx, d)
			mustImport(t, err)
			off := sw.Off(nil)
			// Also exercise a manager handed the unfiltered producer marker.
			if tc.name == "alias only" {
				off = tc.disabled
			}
			for _, p := range builtinext.StandardExtensions(moduleswitch.Set{}) {
				off = append(off, p.Module)
			}
			h := extmgr.New(extmgr.Options{
				Dir: dir, Store: d, Config: &extmgr.Config{Listen: ":18660", Token: rand.Text(), PublicURL: "http://hub.example:18660"},
				Logf: integration.Logf(t), Lang: func() i18n.Lang { return i18n.En }, Timezone: time.UTC.String,
				Modules: moduleswitch.Off(off...), BuiltinBootstraps: settings.BuiltinBootstraps(nil), BuiltinModuleAliases: settings.BuiltinModuleAliases(),
			})
			run, cancel := context.WithCancel(ctx)
			done := make(chan error, 1)
			go func() { done <- h.Run(run) }()
			defer func() {
				cancel()
				mustImport(t, <-done)
			}()
			select {
			case <-h.Started():
			case <-time.After(15 * time.Second):
				t.Fatal("manager startup timed out")
			}
			// The scheduler opens the saved market before checking candidates.
			integration.Admin(t, h, "GET", "/api/v1/extensions/-/markets", "", 200)
			var view struct{ Upgrades []extmgr.ExtensionUpgrade }
			raw := integration.Admin(t, h, "GET", "/api/v1/extensions/-/upgrades", "", 200)
			mustImport(t, json.Unmarshal(raw, &view))
			got := map[string]string{}
			for _, up := range view.Upgrades {
				got[up.ID] = up.State
			}
			t.Logf("signed candidates: %v", got)
			for _, id := range ids {
				want := slices.Contains(tc.want, id)
				if want && got[id] != "available" {
					t.Errorf("%s cannot be adopted: %v", id, got)
				}
				if !want && got[id] != "" {
					t.Errorf("%s is held but offered for adoption: %v", id, got)
				}
			}
		})
	}
}
