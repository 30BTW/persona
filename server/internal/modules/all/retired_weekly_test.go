//go:build !persona_core_only && persona_without_weekly_review

package all

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/reviews"
	"github.com/nwverse/persona/server/internal/assistant/urgentcall"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/storage"
)

func TestRetiredImportPriorManager(t *testing.T) {
	d, dir := retiredUninstallDB(t), t.TempDir()
	mustImport(t, d.PutSetting(t.Context(), "extension_sandbox", map[string]bool{"seeded": true}))
	r := restartImport(t, d, dir)
	if p := r.Orphan(reviews.WeeklyID); p == nil || !p.Record.Enabled {
		t.Fatal("prior manager without any reviews lost its enabled installation")
	}
	var claimed bool
	found, err := d.Setting(t.Context(), weeklyClaim, &claimed)
	mustImport(t, err)
	if !found || !claimed {
		t.Fatal("missing import receipt")
	}
}

func TestRetiredImportExistingInstallation(t *testing.T) {
	for _, tc := range []string{"migrated", "explicit enable"} {
		t.Run(tc, func(t *testing.T) {
			ctx, d, dir := t.Context(), retiredUninstallDB(t), t.TempDir()
			if tc == "migrated" {
				seedRelease(t, d, "v0.17.0")
			}
			r := importRegistry(t, d, dir)
			addImportBuiltin(t, r, reviews.WeeklyID)
			mustImport(t, r.Load(ctx))
			if tc == "explicit enable" {
				mustImport(t, r.SetBuiltinEnabled(ctx, r.SnapshotExact(reviews.WeeklyID).Record, true, "owner"))
			}
			before := importSnapshot(t, d)
			p := restartImport(t, d, dir).Orphan(reviews.WeeklyID)
			if p == nil || !p.Record.Enabled || importSnapshot(t, d) != before {
				t.Fatal("removal changed the existing installation")
			}
		})
	}
}

func TestRetiredImportNoWrites(t *testing.T) {
	for _, tc := range []string{"fresh", "claimed", "uninstalled", "occupied", "held", "withdrawn"} {
		t.Run(tc, func(t *testing.T) {
			ctx, d, dir := t.Context(), retiredUninstallDB(t), t.TempDir()
			if tc != "fresh" {
				seedRelease(t, d, "v0.17.0")
			}
			switch tc {
			case "claimed":
				mustImport(t, d.PutSetting(ctx, weeklyClaim, true))
			case "uninstalled":
				mustImport(t, d.PutSetting(ctx, "migrations.builtin_stop_shell."+reviews.WeeklyID, true))
			case "occupied":
				row := retiredMarketRow(reviews.WeeklyID, retiredWeeklyReviewManifest)
				row.Config = json.RawMessage(`{"owner":"installed"}`)
				mustImport(t, d.PutExtension(ctx, row))
				m, err := extension.Parse(row.Manifest)
				mustImport(t, err)
				seed := storage.NewSeed(m.Permissions.Storage)
				mustImport(t, seed.Put("settings", []byte(`{"time":"09:00"}`)))
				data, err := seed.Encode()
				mustImport(t, err)
				importSQL(t, d, `INSERT INTO extension_storage_spaces(id,plugin,extension_key,installed_at,state)
				VALUES('independent-market-data',$1,$1,$2,$3)`, row.ID, row.InstalledAt, data)
			}
			before := importSnapshot(t, d)
			for range 2 {
				r := importRegistry(t, d, dir)
				if tc != "fresh" {
					holdRetiredDefaults(r)
				}
				switch tc {
				case "held":
					r.HoldBuiltin(reviews.WeeklyID)
				case "withdrawn":
					addImportBuiltin(t, r, reviews.WeeklyID)
					r.HoldModule(reviews.WeeklyID, true)
				}
				mustImport(t, r.Load(ctx))
				if got := importSnapshot(t, d); got != before {
					t.Fatal("startup wrote to an untouched slot or its settings")
				}
			}
		})
	}
}

func TestRetiredImportRetry(t *testing.T) {
	ctx, d, dir := t.Context(), retiredUninstallDB(t), t.TempDir()
	seedRelease(t, d, "v0.17.0")
	before := importSnapshot(t, d)
	r := importRegistry(t, d, dir)
	holdRetiredDefaults(r)
	// Admission follows the original importer's booking writes in the same transaction.
	refused := false
	r.CanEnable = func(_ context.Context, row extension.Record, _ *extension.Manifest) error {
		if row.ID == reviews.WeeklyID {
			refused = true
			return errors.New("test admission failed")
		}
		return nil
	}
	mustImport(t, r.Load(ctx))
	if !refused || importSnapshot(t, d) != before {
		t.Fatal("failed import did not roll back atomically")
	}
	r = restartImport(t, d, dir)
	if r.Orphan(reviews.WeeklyID) == nil {
		t.Fatal("failed import did not retry")
	}
	var n int
	mustImport(t, d.QueryRow(ctx, `SELECT count(*) FROM todo_appointments WHERE todo_id='example-booking'`).Scan(&n))
	if n != 1 {
		t.Fatalf("bookings after retry: %d", n)
	}
}

func TestRetiredImportDisabledArchive(t *testing.T) {
	d := retiredUninstallDB(t)
	seedRelease(t, d, "v0.10.1")
	mustImport(t, d.PutSetting(t.Context(), db.ModulesSettingKey, db.ModuleSwitch{Disabled: []string{reviews.WeeklyID}}))
	r := restartImport(t, d, t.TempDir())
	if p := r.Orphan(reviews.WeeklyID); p == nil || p.Record.Enabled {
		t.Fatal("lost owner disable")
	}
	mux := http.NewServeMux()
	reviews.BindWeekly(func() reviews.WeeklyCompat { return reviews.WeeklyCompat{} }, func(pattern string, h http.HandlerFunc) { mux.HandleFunc(pattern, h) }, func() platform.Store { return d })
	req := httptest.NewRequest("GET", "/api/v1/weekly-reviews/2026-W53", nil)
	req.Header.Set(assistantwire.RoleHeader, "answer")
	resp := httptest.NewRecorder()
	mux.ServeHTTP(resp, req)
	var got assistantwire.WeeklyReview
	mustImport(t, json.Unmarshal(resp.Body.Bytes(), &got))
	if resp.Code != 200 || len(got.Pages) != 6 || got.Meeting != nil {
		t.Fatal("read-only history missing or meeting still interactive")
	}
	resp = httptest.NewRecorder()
	mux.ServeHTTP(resp, httptest.NewRequest("POST", "/api/v1/weekly-reviews", nil))
	if resp.Code != 405 {
		t.Fatalf("write status %d", resp.Code)
	}
}

func seedLegacyCall(t *testing.T, d *db.DB, at time.Time) {
	call := urgentcall.NewReviewCall("2026-W53", "Weekly meeting", "Review", at)
	call.ID, call.State, call.Conversation = "example-call", urgentcall.CallAnswered, "example-conversation"
	mustImport(t, d.InsertUrgentCall(t.Context(), call))
	mustImport(t, d.PutSetting(t.Context(), "weekly_review.meeting", map[string]any{
		"review": "2026-W53", "call": call.ID, "state": "answered", "at": at.UTC().Format(time.RFC3339),
	}))
}

func addLongReview(t *testing.T, d *db.DB) string {
	lead := strings.Repeat("Long review. ", storage.ValueMost/10)
	mustImport(t, d.PutSetting(t.Context(), "weekly_review.review.2026-W52", map[string]any{
		"id": "2026-W52", "state": "ready", "pages": []map[string]string{{"kind": "summary", "lead": lead}},
	}))
	return lead
}

func TestRetiredCompiledFailureVisibleToLogger(t *testing.T) {
	r := extension.NewRegistry(t.TempDir(), nil, nil, 0)
	addImportBuiltin(t, r, reviews.WeeklyID)
	failure := errors.New("test bootstrap failed")
	r.Bootstraps = map[string]extension.BuiltinBootstrap{
		reviews.WeeklyID: func(context.Context, extension.Store, extension.Record, bool, func() error) (bool, bool, error) {
			return false, false, failure
		},
	}
	reported := false
	r.Logf = func(_ string, _ ...any) {
		reported = true
		if p := r.SnapshotExact(reviews.WeeklyID); p.Problem != failure.Error() || p.Record.Enabled {
			t.Error("logged before publishing the bootstrap failure")
		}
	}
	mustImport(t, r.Load(t.Context()))
	if !reported {
		t.Fatal("missing bootstrap failure log")
	}
}
