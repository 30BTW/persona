package supervisionstore_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	a "github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }

func TestSupervisorMigrationAndAPI(t *testing.T) {
	ctx := context.Background()
	url := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("database fixture unavailable")
	}
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	st, err := db.Open(ctx, url, db.ManagerSet)
	check(err)
	defer st.Close()
	d := a.Open(st, "main-1", "background-1", func(_ context.Context, id string) bool { return id == "guest-1" })
	leaders := []string{"lead-dir-2", "lead-dir-1"}
	check(st.PutSetting(ctx, "assistant", map[string]any{"leaders": leaders}))
	check(st.PutSetting(ctx, "assistant.directions", json.RawMessage(`{"lead-dir-1":{"name":"Alpha","project":"example","notes":"Review"},"past-1":{"ended_at":"2025-01-01T00:00:00Z"}}`)))
	for range 2 {
		check(st.Transaction(ctx, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `SELECT assistant_sync_directions((SELECT value FROM settings WHERE key='assistant'),(SELECT value FROM settings WHERE key='assistant.directions'))`)
			return err
		}))
	}
	check(st.Transaction(ctx, func(tx pgx.Tx) error {
		var ids []string
		var count int
		err := tx.QueryRow(ctx, `SELECT array_agg(conversation_id ORDER BY sort_order) FILTER(WHERE ended_at IS NULL),count(*) FROM assistant_supervisors`).Scan(&ids, &count)
		if count != 3 || !slices.Equal(ids, leaders) {
			t.Fatalf("history %d, leaders %v: %v", count, ids, err)
		}
		return err
	}))
	if v, ok := d.ActiveSupervisor(ctx, "lead-dir-1"); !ok || v.Name != "Alpha" || v.Notes != "Review" {
		t.Fatalf("direction: %+v", v)
	}
	for slug, raw := range map[string]string{"space-alpha": `{"supervisor":"lead-space-1","keep":true}`, "space-beta": `{"supervisor":"lead-dir-1"}`, "space-dirty": `{"supervisor":42}`, "space-missing": `{"supervisor":"missing-1"}`} {
		check(st.InsertTrack(ctx, db.Track{Slug: slug, Kind: "space", Template: "space", ConfigOverride: []byte(raw)}))
	}
	for _, id := range []string{"lead-space-1", "side-1", "main-1", "background-1", "guest-1", "archived-1", "lead-dir-1"} {
		slug := "space-alpha"
		if id == "lead-dir-1" {
			slug = "space-beta"
		}
		check(st.NoteConversationSpaces(ctx, []db.ConversationSpace{{MachineID: "node-a", SessionID: id, Space: slug}}))
	}
	check(st.PutSetting(ctx, "assistant.archived", json.RawMessage(`{"archived-1":{}}`)))
	var warnings []string
	for range 2 {
		d.Migrate(ctx, func(slug string, err error) { t.Log(slug, err); warnings = append(warnings, slug) })
	}
	if len(warnings) != 3 {
		t.Fatalf("warnings: %v", warnings)
	}
	rows, err := st.Tracks(ctx)
	check(err)
	for _, row := range rows {
		if strings.Contains(string(row.ConfigOverride), "supervisor") || row.Slug == "space-alpha" && !strings.Contains(string(row.ConfigOverride), "keep") {
			t.Fatal(row)
		}
	}
	if v, ok := d.SpaceSupervisorOf(ctx, "space-alpha"); !ok || v.ID != "lead-space-1" || v.MachineID != "" || len(v.Outside) > 0 {
		t.Fatalf("space: %+v", v)
	}
	if got := d.SupervisionChainAbove(ctx, "side-1", "space-alpha"); !slices.Equal(got, []string{"side-1", "lead-space-1", "main-1"}) {
		t.Fatal(got)
	}
	for _, id := range []string{"main-1", "background-1", "guest-1", "archived-1", "missing-1", "lead-dir-1"} {
		if !errors.Is(d.SetSpaceSupervisor(ctx, "space-alpha", id, nil), a.ErrAssignment) {
			t.Fatalf("allowed %s", id)
		}
	}
	if d.SetSpaceSupervisor(ctx, "space-beta", "lead-space-1", nil) == nil || d.SetSpaceSupervisor(ctx, "space-beta", "lead-dir-1", nil) == nil {
		t.Fatal("cross-space or dual role")
	}
	if err := st.PutSetting(ctx, "assistant", map[string]any{"leaders": []string{"lead-space-1"}}); err == nil {
		t.Fatal("dual role accepted")
	}
	var profile struct{ Leaders []string }
	_, err = st.Setting(ctx, "assistant", &profile)
	check(err)
	if !slices.Equal(profile.Leaders, leaders) {
		t.Fatal(profile)
	}
	terms, rank, err := d.Directions(ctx, nil)
	check(err)
	if len(terms) != 3 || terms["past-1"].EndedAt == nil || rank["lead-dir-1"] != 1 {
		t.Fatalf("directions: %v %v", terms, rank)
	}
	for scope, want := range map[string]int{"": 1, "direction": 1, "space": 1, "all": 2} {
		w := httptest.NewRecorder()
		a.Leaders(d, w, httptest.NewRequest("GET", "/leaders?scope="+scope, nil), func(context.Context) ([]map[string]string, error) {
			return []map[string]string{{"id": "lead-dir-1"}}, nil
		})
		var body struct{ Leaders []map[string]any }
		check(json.Unmarshal(w.Body.Bytes(), &body))
		if len(body.Leaders) != want || (scope == "" || scope == "direction") && body.Leaders[0]["id"] != "lead-dir-1" {
			t.Fatal(w.Body.String())
		}
	}
	for _, id := range []string{"side-1", "side-1", "", "lead-space-1"} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("PUT", "/", strings.NewReader(`{"conversation_id":"`+id+`"}`))
		r.SetPathValue("slug", "space-alpha")
		d.Put(w, r)
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
		tracks, err := st.Tracks(ctx)
		check(err)
		if tracks[0].Supervisor != id {
			t.Fatal(tracks)
		}
	}

	// Direct writes also drive the rollback profile without leaking space assignments.
	check(st.Transaction(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE assistant_supervisors SET ended_at=now() WHERE conversation_id='lead-dir-2' AND ended_at IS NULL`)
		return err
	}))
	_, err = st.Setting(ctx, "assistant", &profile)
	check(err)
	if !slices.Equal(profile.Leaders, []string{"lead-dir-1"}) {
		t.Fatalf("rollback projection: %+v", profile)
	}
	// A stale edit cannot change authority. Fresh edits preserve unrelated overrides.
	clean, id, err := a.SplitOverride(json.RawMessage(`{"supervisor":"side-1","keep":true}`))
	check(err)
	edit := rows[0]
	edit.ConfigOverride = clean
	edit.Title = "Updated"
	edit.Revision--
	if !errors.Is(d.SetSpaceSupervisor(ctx, edit.Slug, *id, &edit), db.ErrTrackRevision) {
		t.Fatal("stale update accepted")
	}
	if v, _ := d.SpaceSupervisorOf(ctx, edit.Slug); v.ID != "lead-space-1" {
		t.Fatal("stale supervisor")
	}
	edit.Revision++
	check(d.SetSpaceSupervisor(ctx, edit.Slug, *id, &edit))
	rows, err = st.Tracks(ctx)
	check(err)
	if rows[0].Title != "Updated" || strings.Contains(string(rows[0].ConfigOverride), "supervisor") {
		t.Fatal(rows[0])
	}
	if v, _ := d.SpaceSupervisorOf(ctx, edit.Slug); v.ID != "side-1" {
		t.Fatal("legacy edit dropped")
	}
}
