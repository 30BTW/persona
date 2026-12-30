package managerweb

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extmgr/storage"
	"github.com/nwverse/persona/server/internal/healthhost"
	"github.com/nwverse/persona/server/internal/testkit/claimtest"
)

// CheckReconnect uses a separate manager database so the completed claim cannot affect another hub test.
func CheckReconnect(t *testing.T, shareOrigin string, start func(extmgr.Options), request func(method, path, body string) (int, map[string]any)) {
	t.Helper()
	ctx := t.Context()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	url, drop, err := dbtest.Own(ctx, os.Getenv(dbtest.Env))
	check(err)
	t.Cleanup(drop)
	d, err := db.Open(ctx, url, db.ManagerSet)
	check(err)
	t.Cleanup(d.Close)
	lease, err := d.TakeoverManagerWriterLease(ctx, "web-reconnect", time.Minute)
	check(err)
	d.SetWriterLease(lease)
	check(d.EnableHealthAuthority(ctx))

	// A signed, cached catalog keeps the test offline even when the installed version is no longer listed.
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	check(err)
	prior := extension.Official
	t.Cleanup(func() { extension.Official = prior })
	extension.Official = extension.OfficialMarket{Spec: "github:example/plugins", SigningKey: "ed25519:" + base64.StdEncoding.EncodeToString(pub)}
	payload := `{"market_version":1,"name":"Fixture","extensions":[]}`
	envelope, _ := json.Marshal(map[string]any{"payload": payload, "signatures": []map[string]string{{"alg": "ed25519", "key_id": extension.KeyID(pub), "sig": base64.StdEncoding.EncodeToString(ed25519.Sign(key, []byte(payload)))}}})
	now := time.Now().UTC().Truncate(time.Microsecond)
	check(d.PutExtensionMarket(ctx, extension.MarketRecord{ID: "official", Spec: extension.Official.Spec, SigningKey: extension.Official.SigningKey, Index: envelope, FetchedAt: &now, AddedAt: now}))

	p := claimtest.Installed(t, "../../../extensions/health/persona-extension.json")
	row := p.Record
	row.ID = p.Full.ID
	row.Manifest, _ = json.Marshal(p.Full)
	row.Origin = extension.MarketOrigin("official", row.ID)
	row.MarketKey = extension.Official.SigningKey
	row.PackageDigest = "sha256:fixture"
	check(d.PutExtension(ctx, row))
	scope := extension.StorageScope{PublicID: row.ID, Plugin: row.ID, InstalledAt: row.InstalledAt, UpdatedAt: row.UpdatedAt, Granted: row.Granted.Storage, Run: "initial", Start: true}
	initial, _ := json.Marshal(storage.NewState())
	_, err = d.ExtensionStorage(ctx, scope, initial, storage.BindRun(scope.Run))
	check(err)
	id, _, err := d.ExtensionStorageSpaceID(ctx, row.ID, row.InstalledAt)
	check(err)
	frozen, err := d.FreezeHealthAuthority(ctx, 1)
	check(err)
	_, err = d.ClaimHealthAuthority(ctx, db.HealthAuthorityClaim{ExpectedEpoch: frozen.Epoch, Target: db.HealthAuthorityTarget{Extension: row.ID, StorageKey: row.ID, SpaceID: id, InstallationGeneration: row.InstalledAt.UnixMicro()}, Evidence: db.HealthAuthorityEvidence{Source: "owner-confirmed-migration", PackageVersion: row.Version, PackageDigest: row.PackageDigest}})
	check(err)
	old := row
	row.InstalledAt, row.UpdatedAt, row.Enabled = now, now, false
	space := claimtest.Space{DB: d, ID: id}
	space.Reinstall(t, old, &row)
	dir := t.TempDir()
	packageDir := filepath.Join(dir, "extensions", "installed", row.ID, row.Version)
	check(os.MkdirAll(packageDir, 0755))
	check(os.WriteFile(extension.ManifestPath(packageDir), row.Manifest, 0644))
	start(extmgr.Options{ManagerID: assistantwire.AssistantID, Dir: dir, Store: d, ClaimedModule: healthhost.ClaimedModule(d)})

	const base = "/api/v1/extensions/health/-/"
	for _, action := range []string{"retained", "restore", "purge"} {
		method := "POST"
		if action == "retained" {
			method = "GET"
		}
		if code, _ := request(method, base+"storage/"+action, ""); code != 403 {
			t.Fatalf("generic %s: HTTP %d", action, code)
		}
	}
	code, view := request("GET", base+"health-claim", "")
	if code != 200 || view["reconnect"] == nil {
		t.Fatalf("web device missing offer: HTTP %d, blocker=%v", code, view["reconnect_blocker"])
	}
	body, _ := json.Marshal(view["reconnect"])
	t.Run("shared space", func(t *testing.T) {
		for _, method := range []string{"GET", "POST"} {
			path := shareOrigin + base + "health-claim"
			if method == "POST" {
				path += "/reconnect"
			}
			if code, _ := request(method, path, string(body)); code != 404 {
				t.Fatalf("shared origin admitted %s: HTTP %d", method, code)
			}
		}
	})
	if code, out := request("POST", base+"health-claim/reconnect", string(body)); code != 200 || out["restored"] != true {
		t.Fatalf("web reconnect: HTTP %d, code=%v", code, out["code"])
	}
	a, err := d.HealthAuthoritySnapshot(ctx)
	check(err)
	if a.Target.SpaceID != id || a.Target.InstallationGeneration != now.UnixMicro() || space.ReconnectAudits(t, row) != 1 {
		t.Fatal("owner operation did not rebind the original space exactly once")
	}
}
