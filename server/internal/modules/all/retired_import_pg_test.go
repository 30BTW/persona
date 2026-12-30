package all

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistant/reviews"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/webpublishadapt/integration"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
)

const (
	weeklyClaim  = "migrations.weekly_review.v1"
	weeklyRecord = "weekly_review.review.2026-W53"
	cacheID      = "cache-monitor"
)

func mustImport(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// A registry without registered instances uses the production composition data and
// bootstraps. Just as in the manager, a disabled alias in modules is an old
// producer fence, not a hold on the successor.
func importRegistry(t *testing.T, d *db.DB, dir string) *extension.Registry {
	t.Helper()
	r := extension.NewRegistry(dir, d, nil, 0)
	r.Bootstraps = settings.BuiltinBootstraps(map[string]extension.BuiltinBootstrap{
		reviews.WeeklyID: reviews.WeeklyBootstrap(time.UTC),
	})
	sw, err := settings.ReadModuleSwitch(t.Context(), d)
	mustImport(t, err)
	for _, id := range sw.Off(nil) {
		r.HoldModule(id, true)
	}
	return r
}

func restartImport(t *testing.T, d *db.DB, dir string) *extension.Registry {
	t.Helper()
	r := importRegistry(t, d, dir)
	mustImport(t, r.Load(t.Context()))
	return r
}

func importSQL(t *testing.T, d *db.DB, sql string, args ...any) {
	t.Helper()
	ctx := t.Context()
	mustImport(t, d.Transaction(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, sql, args...)
		return err
	}))
}

// Compare every stored value, including the generation and all random ids,
// when a load must be a no-op.
func importSnapshot(t *testing.T, d *db.DB) string {
	t.Helper()
	var s string
	mustImport(t, d.QueryRow(t.Context(), `SELECT jsonb_build_array(
		(SELECT jsonb_agg(s ORDER BY key) FROM settings s WHERE key<>$1),
		(SELECT jsonb_agg(p ORDER BY id) FROM plugins p),
		(SELECT jsonb_agg(x ORDER BY id) FROM extension_storage_spaces x),
		(SELECT jsonb_agg(i ORDER BY extension_key,setting) FROM extension_import_sources i),
		(SELECT jsonb_agg(a ORDER BY binding) FROM todo_appointments a),
		(SELECT jsonb_agg(r ORDER BY binding,due_at) FROM appointment_call_receipts r),
		(SELECT jsonb_agg(c ORDER BY id) FROM urgent_calls c))::text`, db.ManagerWriterLeaseKey).Scan(&s))
	return s
}

func seedDefaultRelease(t *testing.T, d *db.DB, version string) {
	t.Helper()
	switch version {
	case "v0.10.1", "v0.17.0":
		seedRelease(t, d, version)
	case "v0.28.0":
		raw, err := os.ReadFile("testdata/default-on-v0.28.0.json")
		mustImport(t, err)
		var seed map[string]any
		mustImport(t, json.Unmarshal(raw, &seed))
		mustImport(t, d.PutSettings(t.Context(), seed))
	}
}

// The release manager and weekly module produced these records in disposable
// databases. Keep just the setting subtree and the personal todo columns used
// by the booking. The todo id is replaced in both places.
func seedRelease(t *testing.T, d *db.DB, release string) {
	t.Helper()
	raw, err := os.ReadFile("testdata/weekly-" + release + ".json")
	mustImport(t, err)
	var data struct {
		Settings map[string]any
		Todo     json.RawMessage
	}
	mustImport(t, json.Unmarshal(raw, &data))
	mustImport(t, d.PutSettings(t.Context(), data.Settings))
	importSQL(t, d, `INSERT INTO todos(id,title,due_at,item_type,origin)
		SELECT id,title,due_at,item_type,origin FROM jsonb_populate_record(NULL::todos,$1)`, data.Todo)
}

var retiredDefaults = []string{"briefing", "second-opinion", "web-publishing", "knowledge-history"}

// Isolate import-only assertions from the independent missing-row backfill.
func holdRetiredDefaults(r *extension.Registry) {
	for _, id := range retiredDefaults {
		r.HoldBuiltin(id)
	}
}

// The four default-on entries use only evidence backfill, regardless of
// whether the registry has bootstraps for other slots.
func TestRetiredImportBackfillOnly(t *testing.T) {
	ids := retiredDefaults
	for _, receipt := range []bool{false, true} {
		for _, choice := range []string{"none", "on", "off"} {
			seed := map[string]any{}
			if receipt {
				for _, id := range ids {
					seed["migrations.default_on_builtin."+id] = true
				}
			}
			switch choice {
			case "on":
				seed["modules"] = db.ModuleSwitch{Enabled: ids}
			case "off":
				seed["modules"] = db.ModuleSwitch{Disabled: ids}
			}
			run := func(withBootstraps bool) string {
				d := retiredUninstallDB(t)
				mustImport(t, d.PutSettings(t.Context(), seed))
				r := importRegistry(t, d, t.TempDir())
				r.HoldBuiltin(reviews.WeeklyID)
				r.HoldBuiltin(cacheID)
				if !withBootstraps {
					r.Bootstraps = nil
				}
				mustImport(t, r.Load(t.Context()))
				return importResult(t, d)
			}
			for _, oldData := range []bool{false, true} {
				if oldData {
					seed["assistant"] = json.RawMessage(`{"briefing_waits":{"max_rows":5}}`)
					seed["second_opinion.policy"] = json.RawMessage(`{"daily_limit":5}`)
				}
				if run(false) != run(true) {
					t.Fatalf("backfill changed for receipt=%t choice=%s old data=%t", receipt, choice, oldData)
				}
			}
		}
	}
}

// Normalize generation times, bindings, revisions and receipt ids between
// two independent imports. Compare the clock against its actual call via the
// receipt so a broken reference cannot disappear in the normalization.
func importResult(t *testing.T, d *db.DB) string {
	t.Helper()
	var s string
	mustImport(t, d.QueryRow(t.Context(), `WITH entries AS (
		SELECT plugin, key, convert_from(decode(value->>'data','base64'),'UTF8')::jsonb AS data
		FROM extension_storage_spaces, jsonb_each(state->'entries')
	)
	SELECT jsonb_build_array(
		(SELECT jsonb_object_agg(key,value) FROM settings WHERE key<>$1),
		(SELECT jsonb_agg(to_jsonb(p)-'installed_at'-'updated_at' ORDER BY id) FROM plugins p),
		(SELECT jsonb_agg(jsonb_build_array(s.plugin,s.extension_key,s.installed_at=p.installed_at,s.state-'entries') ORDER BY s.plugin)
			FROM extension_storage_spaces s LEFT JOIN plugins p ON p.id=s.plugin),
		(SELECT jsonb_object_agg(plugin||'/'||key,CASE WHEN key='meeting' AND data ? 'call'
			THEN jsonb_set(data,'{call}',to_jsonb(r.call_id)) ELSE data END)
			FROM entries LEFT JOIN appointment_call_receipts r ON r.receipt=data->>'call'),
		(SELECT jsonb_agg(i ORDER BY extension_key,setting) FROM extension_import_sources i),
		(SELECT jsonb_agg(jsonb_build_array(a.installation,a.installed_at=p.installed_at,a.external_ref,a.todo_id,
			r.due_at,r.outcome,r.call_id,r.approval_id) ORDER BY a.external_ref)
			FROM todo_appointments a LEFT JOIN plugins p ON p.id=a.installation
			LEFT JOIN appointment_call_receipts r USING(binding)))::text`, db.ManagerWriterLeaseKey).Scan(&s))
	return s
}

// Build the standalone program once and reuse the test marketplace's signed
// catalog and HTTPS package. The catalog database is separate from each old DB.
func signedRetiredMarket(t *testing.T, id string) (*extension.Market, extension.MarketRecord, *extension.MarketEntry) {
	t.Helper()
	catalog := retiredUninstallDB(t)
	ca := integration.SignedMarket(t, catalog, "../../..", id)
	pem, err := os.ReadFile(ca)
	mustImport(t, err)
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		t.Fatal("invalid test CA")
	}
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}}}
	t.Cleanup(client.CloseIdleConnections)
	markets, err := catalog.ExtensionMarkets(t.Context())
	mustImport(t, err)
	i := slices.IndexFunc(markets, func(m extension.MarketRecord) bool { return m.ID == "official" })
	if i < 0 {
		t.Fatal("official market missing")
	}
	record := markets[i]
	spec, err := extension.ParseMarket(record.Spec)
	mustImport(t, err)
	index, err := extension.ParseCatalog(record.Index, extension.Official.SigningKey)
	mustImport(t, err)
	market := &extension.Market{Spec: spec, Client: client, TrustedKey: record.SigningKey}
	return market, record, &index.Index.Extensions[0]
}

// v0.17 saved the overview choice on an in-process built-in with no runtime.
func legacyCacheRow() extension.Record {
	row := retiredMarketRow(cacheID, json.RawMessage(`{"id":"cache-monitor","name":"Cache monitor","version":"0.17.0","manifest_version":1,"engines":{"extension_protocol":1},"contributes":{"ui":[{"id":"summary","title":"Usage","placement":"overview_card"}]}}`))
	row.Version, row.Source, row.Origin = "0.17.0", extension.SourceBuiltin, ""
	row.DisabledContributions = []string{"ui/summary"}
	return row
}
