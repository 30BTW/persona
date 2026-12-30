//go:build persona_without_weekly_review || persona_core_only

package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/appointments"
	"github.com/nwverse/persona/server/internal/assistant/reviews"
	"github.com/nwverse/persona/server/internal/assistant/webpublishadapt/integration"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/db"
)

type reviewReminders struct {
	appointments.Host
	store *db.DB
}

func (h reviewReminders) Insert(ctx context.Context, row db.TodoRow) error {
	return h.store.CreateTodo(ctx, row)
}
func (h reviewReminders) Change(ctx context.Context, row db.TodoAppointment, edit *db.TodoEdit) error {
	ctx = db.WithAppointmentGuard(ctx, row)
	if edit == nil {
		return h.store.DeleteTodo(ctx, row.TodoID)
	}
	_, err := h.store.EditTodo(ctx, row.TodoID, *edit, time.Now().UTC())
	return err
}

func TestWeeklyPackageWithoutBuiltin(t *testing.T) {
	const id, list, settings = reviews.WeeklyID, "/api/v1/weekly-reviews", "/api/v1/weekly-review/settings"
	if _, ok := builtinext.LookupProgram(id); ok {
		t.Fatal("unexpected weekly program")
	}
	ctx := t.Context()
	store := moduleSettingsStore(t)
	put := func(key, raw string) { integration.Check(t, store.PutSetting(ctx, key, json.RawMessage(raw))) }
	put("assistant", `{"weekly_review":{"time":"11:12","enabled":true}}`)
	put("weekly_review.index", `{"reviews":[{"id":"2025-W40"}]}`)
	put("weekly_review.review.2025-W40", `{"id":"2025-W40","state":"ready","title":"Previously saved","meeting":{"state":"offered"}}`)
	dir, err := os.MkdirTemp("", "wr-")
	integration.Check(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	ca := integration.SignedMarket(t, store, "../../../..", id)
	request := func(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
		if method == assistantwire.AssistantExtensionReadMethod.Name {
			return json.Marshal(wire.ActivityReadResult{Selector: wire.ActivityReadResultSelector(wire.ActivityReadParamsOwnerActivity), Hours: []wire.ActivityHour{{Date: time.Now().UTC().Format(time.DateOnly), Hour: 12, Count: 1}}})
		}
		value, err := appointments.Request(ctx, method, params, reviewReminders{store: store}, store, "", time.UTC, "en")
		if err != nil {
			return nil, err
		}
		return json.Marshal(value)
	}
	host, stop := integration.StartPackage(t, store, dir, ca, id, request)
	service := newBatchService(t, newBatchTestHub("en", false), store)
	service.SetExtensions(host)
	send := func(method, path, body string, status int) string {
		t.Helper()
		req := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
		req.Header.Set(assistantwire.RoleHeader, "full")
		req.Header.Set(assistantwire.ManagerHeader, assistantwire.AssistantID)
		resp := httptest.NewRecorder()
		service.ServeHTTP(resp, req)
		if resp.Code != status {
			t.Fatalf("%s %s: %d want %d: %.300s", method, path, resp.Code, status, resp.Body)
		}
		return resp.Body.String()
	}
	legacy := func() {
		t.Helper()
		if raw := send("GET", list+"/2025-W40", "", 200); !strings.Contains(raw, "Previously saved") || strings.Contains(raw, "meeting") {
			t.Fatalf("legacy archive: %s", raw)
		}
	}
	legacy()
	integration.Install(t, host, id, "community")
	legacy()
	send("POST", list, "", 405)
	if _, err := host.BuiltinInstallation(ctx, id); err == nil {
		t.Fatal("community package was accepted")
	}
	integration.Admin(t, host, "DELETE", "/api/v1/extensions/"+id+"/-/?keep_data=false", "", 200)
	integration.Install(t, host, id, "official")
	// Purging the first package also reset the sandbox choice for this test executable.
	integration.Admin(t, host, "PUT", "/api/v1/extensions/"+id+"/-/sandbox", `{"enabled":false}`, 200)
	slot, err := host.BuiltinInstallation(ctx, id)
	integration.Check(t, err)
	if !slot.FreshOfficial() || slot.AppointmentRevision(ctx).TrustedBuiltin {
		t.Fatal("fresh package inherited a predecessor")
	}
	if revision := slot.AppointmentRevision(ctx); !revision.ReviewOwner || revision.TrustedBuiltin {
		t.Fatalf("official review package did not receive the review owner proof: %+v", revision)
	}
	integration.Check(t, slot.SetEnabled(ctx, true, "test"))
	slot, err = host.BuiltinInstallation(ctx, id)
	integration.Check(t, err)
	var index assistantwire.WeeklyReviewList
	_, err = slot.CallJSON(ctx, "GET", list, nil, "", &index)
	integration.Check(t, err)
	if len(index.Reviews) != 0 || strings.Contains(send("GET", settings, "", 200), "11:12") {
		t.Fatal("old settings or reviews reached the package")
	}
	legacy()
	send("PUT", settings, `{"enabled":false,"time":"14:30","weekday":2,"sources":{"knowledge":false},"call":"notify"}`, 200)
	var review assistantwire.WeeklyReview
	integration.Check(t, json.Unmarshal([]byte(send("POST", list, "", 202)), &review))
	detail := list + "/" + review.ID.String()
	deadline := time.After(30 * time.Second)
	for review.State == "preparing" {
		select {
		case <-deadline:
			t.Fatal("weekly review did not finish")
		case <-time.After(50 * time.Millisecond):
		}
		integration.Check(t, json.Unmarshal([]byte(send("GET", detail, "", 200)), &review))
	}
	if review.State != "ready" || review.Meeting == nil || len(review.Meeting.Slots) == 0 {
		t.Fatalf("missing review or meeting: %s %s", review.State, review.Problem)
	}
	booked := send("POST", detail+"/meeting", fmt.Sprintf(`{"choice":"slot","at":%q}`, review.Meeting.Slots[0]), 200)
	if !strings.Contains(booked, `"state":"booked"`) || !strings.Contains(booked, `"todo_id"`) {
		t.Fatalf("booking: %.500s", booked)
	}

	// Hiding only the reviews page must not revoke the owner identity. Old
	// clients can still pick a slot, reschedule and request an immediate call.
	integration.Admin(t, host, "PUT", "/api/v1/extensions/"+id+"/-/contributions/ui/reviews",
		`{"enabled":false}`, 200)
	// The running package keeps its pre-toggle revision until restart; the
	// old-client issuance flow restarts the extension, as the review specifies.
	integration.Admin(t, host, "POST", "/api/v1/extensions/"+id+"/-/restart", "", 200)
	hiddenSlot, err := host.BuiltinInstallation(ctx, id)
	integration.Check(t, err)
	if !hiddenSlot.AppointmentRevision(ctx).ReviewOwner {
		t.Fatal("page-only hide revoked the review owner proof")
	}
	// Old-client reschedule over the real meeting endpoint must keep the same
	// to-do and move it to the other offered time.
	rescheduleAt := review.Meeting.Slots[0]
	if len(review.Meeting.Slots) > 1 {
		rescheduleAt = review.Meeting.Slots[1]
	}
	rescheduled := send("POST", detail+"/meeting", fmt.Sprintf(`{"choice":"slot","at":%q}`, rescheduleAt), 200)
	var before, after assistantwire.WeeklyReview
	integration.Check(t, json.Unmarshal([]byte(booked), &before))
	integration.Check(t, json.Unmarshal([]byte(rescheduled), &after))
	if before.Meeting == nil || after.Meeting == nil {
		t.Fatalf("meeting missing before=%v after=%v", before.Meeting, after.Meeting)
	}
	if before.Meeting.TodoID == "" || after.Meeting.TodoID != before.Meeting.TodoID {
		t.Fatalf("reschedule replaced the to-do: before=%q after=%q",
			before.Meeting.TodoID, after.Meeting.TodoID)
	}
	if after.Meeting.At == "" || after.Meeting.At == before.Meeting.At {
		t.Fatalf("reschedule did not move the meeting: %q -> %q (%s)",
			before.Meeting.At, after.Meeting.At, rescheduled)
	}
	if !strings.Contains(rescheduled, rescheduleAt) {
		t.Fatalf("reschedule response did not echo the new time %s: %.300s", rescheduleAt, rescheduled)
	}

	// No phone double runs in this integration test; immediate-call issuance
	// is asserted directly, while redemption is covered by the appointments
	// package's PageHidden restart test.
	owner := hiddenSlot.AppointmentRevision(ctx).Owner
	var ref, binding string
	var due *time.Time
	if err := store.QueryRow(ctx,
		`SELECT external_ref, binding, due_at FROM todo_appointments
		 WHERE installation=$1 AND installed_at=$2 ORDER BY due_at LIMIT 1`,
		owner.Extension, owner.InstalledAt).Scan(&ref, &binding, &due); err != nil {
		t.Fatal(err)
	}
	if due == nil {
		t.Fatal("booked appointment has no due time")
	}
	row := db.TodoAppointment{
		Owner: owner, Ref: wire.AppointmentRef(ref), Binding: wire.AppointmentBinding(binding), DueAt: due,
	}
	ring := &wire.AppointmentRingParams{
		Mode: wire.AppointmentRingModeManual,
		Occurrence: wire.AppointmentOccurrence{
			ExternalRef: row.Ref, Binding: row.Binding, ExpectedDueAt: *due,
		},
	}
	if _, _, err := appointments.AuthorizeOwner(hiddenSlot.AppointmentRevision(ctx), row, nil, ring); err != nil {
		t.Fatalf("immediate call issuance after page hide: %v", err)
	}
	// The contribution toggle and restart moved the settings epoch; reuse the
	// fresh slot for the disable step below.
	slot = hiddenSlot
	archive := func() {
		t.Helper()
		legacy()
		raw := send("GET", list, "", 200)
		if !strings.Contains(raw, review.ID.String()) || !strings.Contains(raw, "2025-W40") {
			t.Fatalf("archive: %s", raw)
		}
		if strings.Contains(send("GET", detail, "", 200), `"meeting"`) {
			t.Fatal("archive offered meeting actions")
		}
		send("POST", list, "", 405)
		send("GET", settings, "", 404)
		send("POST", detail+"/meeting", `{"choice":"skip"}`, 404)
	}
	integration.Check(t, slot.SetEnabled(ctx, false, "test"))
	disabled, err := host.BuiltinInstallation(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if disabled.AppointmentRevision(ctx).ReviewOwner {
		t.Fatal("disabled package kept the review owner proof")
	}
	archive()
	integration.Admin(t, host, "DELETE", "/api/v1/extensions/"+id+"/-/", "", 200)
	if _, err := host.BuiltinInstallation(ctx, id); err == nil {
		t.Fatal("uninstalled package still resolves an installation")
	}
	archive()
	stop()
	host, _ = integration.StartPackage(t, store, dir, ca, id, request)
	service = newBatchService(t, newBatchTestHub("en", false), store)
	service.SetExtensions(host)
	archive()
}
