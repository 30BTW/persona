//go:build !persona_core_only && !persona_without_personal_todos

package integration_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	_ "github.com/nwverse/persona/server/internal/modules/all"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestPersonalTodoOutcomeFieldsFromLegacyRowsPostgres reads rows the legacy ledger wrote through
// the personal module HTTP interface on a real Postgres database. Cancellation is derived with the
// legacy /todos semantics; the Go SDK and extension mappings are covered by their own packages.
func TestPersonalTodoOutcomeFieldsFromLegacyRowsPostgres(t *testing.T) {
	st := reviewStore(t)

	var personalMod modapi.Module
	for _, m := range kernel.Builtin() {
		if m.Info().ID == modapi.PersonalTodosModule {
			personalMod = m
			break
		}
	}
	if personalMod == nil {
		t.Fatal("personal-todos module was not registered")
	}
	hub := &personalTodoPolicyTestHub{deliveryTestHub: newDeliveryTestHub(
		proto.Session{MachineID: "server", SessionID: "s-owner", Assistant: true, Status: proto.StatusIdle},
	)}
	svc := assistant.New(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return st },
		Devices: mcpTestDevices{machine: "server"},
		Modules: []modapi.Module{personalMod},
		Logf:    safeTestLogf(t),
	})

	at := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	canceledAt, reopenedAt := at.Add(2*time.Hour), at.Add(3*time.Hour)
	for _, row := range []db.TodoRow{
		{ID: "outcome_canceled", ItemType: db.ItemTypePersonal, Project: "weather", DoneAt: &canceledAt, DoneBy: db.DoneByCancelled, DoneReason: "changed plans", CreatedAt: at, UpdatedAt: at},
		{ID: "outcome_done", ItemType: db.ItemTypePersonal, DoneAt: &at, DoneBy: db.DoneByAuto, DoneReason: "review accepted", CreatedAt: at, UpdatedAt: at},
		{ID: "outcome_reopened", ItemType: db.ItemTypePersonal, ReopenedAt: &reopenedAt, CreatedAt: at, UpdatedAt: at},
		{ID: "outcome_project", ItemType: db.ItemTypePersonal, Project: "weather", CreatedAt: at, UpdatedAt: at},
		{ID: "outcome_open", ItemType: db.ItemTypePersonal, CreatedAt: at, UpdatedAt: at},
	} {
		if err := st.CreateTodo(t.Context(), row); err != nil {
			t.Fatal(err)
		}
	}

	get := func(path string) (int, []byte) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		svc.ServeHTTP(rec, req)
		return rec.Code, rec.Body.Bytes()
	}

	code, body := get(modapi.PersonalTodosPath + "/items")
	if code != http.StatusOK {
		t.Fatalf("list status=%d body=%s", code, body)
	}
	var listed struct {
		Items []modapi.PersonalTodo `json:"items"`
	}
	if err := json.Unmarshal(body, &listed); err != nil {
		t.Fatal(err)
	}
	byID := map[string]modapi.PersonalTodo{}
	for _, item := range listed.Items {
		byID[string(item.ID)] = item
	}

	canceled, ok := byID["outcome_canceled"]
	if !ok {
		t.Fatalf("canceled row missing: %s", body)
	}
	if canceled.Project != "weather" || canceled.CancelledAt.IsZero() ||
		!canceled.CancelledAt.Time().Equal(canceledAt) || canceled.CancelledReason != "changed plans" ||
		canceled.DoneBy != db.DoneByReview || canceled.DoneReason != "changed plans" ||
		!canceled.DoneAt.Time().Equal(canceledAt) {
		t.Fatalf("canceled row fields wrong: %+v", canceled)
	}
	done := byID["outcome_done"]
	if done.DoneBy != db.DoneByAuto || done.DoneReason != "review accepted" || !done.CancelledAt.IsZero() {
		t.Fatalf("done row fields wrong: %+v", done)
	}
	reopened := byID["outcome_reopened"]
	if reopened.ReopenedAt.IsZero() || !reopened.ReopenedAt.Time().Equal(reopenedAt) {
		t.Fatalf("reopened row fields wrong: %+v", reopened)
	}
	if open := byID["outcome_project"]; open.Project != "weather" {
		t.Fatalf("open row lost its project: %+v", open)
	}
	plain, ok := byID["outcome_open"]
	if !ok || !plain.DoneAt.IsZero() || !plain.CancelledAt.IsZero() || !plain.ReopenedAt.IsZero() || plain.Project != "" {
		t.Fatalf("listed plain row carries outcome fields: found=%t %+v", ok, plain)
	}

	code, body = get(modapi.PersonalTodosPath + "/items/outcome_canceled")
	if code != http.StatusOK {
		t.Fatalf("detail status=%d body=%s", code, body)
	}
	var detail struct {
		Item modapi.PersonalTodo `json:"item"`
	}
	if err := json.Unmarshal(body, &detail); err != nil {
		t.Fatal(err)
	}
	if detail.Item.Project != "weather" || detail.Item.CancelledReason != "changed plans" || detail.Item.CancelledAt.IsZero() {
		t.Fatalf("detail lost outcome fields: %+v", detail.Item)
	}

	// Absent outcome fields stay off the wire, so older readers see the row they always did.
	code, body = get(modapi.PersonalTodosPath + "/items/outcome_open")
	if code != http.StatusOK {
		t.Fatalf("open detail status=%d body=%s", code, body)
	}
	for _, field := range []string{`"done_at"`, `"cancelled_at"`, `"reopened_at"`, `"project"`} {
		if strings.Contains(string(body), field) {
			t.Fatalf("open row carries %s: %s", field, body)
		}
	}
}
