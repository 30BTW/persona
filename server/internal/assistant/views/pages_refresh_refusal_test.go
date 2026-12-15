package views

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/i18n"
)

// A page drawn only with charts, tables and markdown: nothing a routine may update.
const sectionsOnlyView = `{"fallback":"Spending","sections":[{"items":[
	{"type":"stat_grid","stats":[{"label":"This month","value":"120"}]},
	{"type":"markdown","text":"Mostly shopping"},
	{"type":"chart","kind":"bar","series":[{"name":"Spent","points":[{"label":"Nov","value":1317}]}]}]}]}`

// keptRoutinePage is a page drafted with view and watch, bound to routine "routine" while a draft and kept as the
// assistant's Keep does: the routine is granted the page's declared slots.
func keptRoutinePage(t *testing.T, database *db.DB, view, watch string) *db.AssistantPageRow {
	t.Helper()
	ctx := context.Background()
	id := db.NewAssistantPageID()
	page := db.NewAssistantPage{ID: id, Title: "Spending " + id, Icon: "heart", OwnerKind: db.AssistantPageOwnerMain,
		CreatedMachine: "server", CreatedSession: "main-1", OfferView: "view-" + id, View: json.RawMessage(view), At: time.Now()}
	if watch != "" {
		page.Watch = json.RawMessage(watch)
	}
	if _, err := database.CreateAssistantPage(ctx, page); err != nil {
		t.Fatal(err)
	}
	if _, _, err := database.BindAssistantPageRoutine(ctx, id, "routine", time.Now()); err != nil {
		t.Fatal(err)
	}
	row, _, err := database.KeepAssistantPage(ctx, db.AssistantPageKeep{OfferView: "view-" + id, Device: "phone", At: time.Now(),
		RoutineSlots: func(p *db.AssistantPageRow) json.RawMessage { return PageJSON(declaredPageSlots(p)) }})
	if err != nil {
		t.Fatal(err)
	}
	return row
}

// refusalKey is the catalog key of the reason a refused refresh gives the apps, "" when err is not a pages refusal.
func refusalKey(t *testing.T, err error) string {
	t.Helper()
	var pe *extmgr.PagesError
	if !errors.As(err, &pe) || pe.Status != http.StatusForbidden || pe.Code != "no_grant" || !errors.Is(err, db.ErrPageSlotDenied) {
		t.Fatalf("not a no_grant refusal: %v", err)
	}
	var msg *i18n.Message
	if !errors.As(pe.Err, &msg) || msg.Error() != pe.Err.Error() {
		t.Fatalf("the refusal's text is no catalog message, so the apps show a generic failure: %v", pe.Err)
	}
	return msg.Key
}

// A page whose routine has nothing it may update offers no Refresh now, says why, and keeps its other buttons; an old
// app's tap is refused with that reason, not an unexplained failure.
func TestPageRefreshNothingToUpdate(t *testing.T) {
	_, host, database := pagesTestService(t)
	page := keptRoutinePage(t, database, sectionsOnlyView, "")
	service := New(slotHost{host, page.ID})
	defer service.cancelPageRefresh(page.ID)

	v := mustPage(t, service, page.ID, wire.UIRequest{}).View
	if b := pageItem(v, "persona.refresh"); b.Type != "" {
		t.Fatalf("Refresh now is offered on a page it can never refresh: %+v", b)
	}
	if note := pageItem(v, "persona.refresh_note"); note.Type != wire.ComponentText || note.Text != i18n.T(i18n.En, "assistant-page-watch.refresh_nothing") {
		t.Fatalf("the footer does not say why: %+v", note)
	}
	for _, key := range []string{"persona.pin", "persona.rename", "persona.remove", "persona.pause"} {
		if pageItem(v, key).Type == "" {
			t.Fatalf("%s is missing from the footer", key)
		}
	}

	_, err := pagesUI(t, service, page.ID, wire.UIRequest{Action: "persona.refresh"})
	if key := refusalKey(t, err); key != "assistant-page-watch.refresh_nothing" {
		t.Fatalf("refused with %s", key)
	}
	if _, _, _, ok := service.PageRefreshOf(page.ID); ok {
		t.Fatal("a refused refresh stays active")
	}
}

// A page with a watch whose routine the owner has not let update it keeps Refresh now; a refused tap says the owner
// has to choose what it may refresh.
func TestPageRefreshNotAllowed(t *testing.T) {
	_, host, database := pagesTestService(t)
	page := keptRoutinePage(t, database, "", `{"display":"number","question":"Count"}`)
	if _, err := database.RevokeAssistantPageData(context.Background(), page.ID, db.AssistantPageGrantRoutine, "routine"); err != nil {
		t.Fatal(err)
	}
	service := New(slotHost{host, page.ID})
	defer service.cancelPageRefresh(page.ID)

	v := mustPage(t, service, page.ID, wire.UIRequest{}).View
	if b := pageItem(v, "persona.refresh"); b.Type != wire.ComponentButton || pageItem(v, "persona.refresh_note").Type != "" {
		t.Fatalf("a page with a watch keeps Refresh now: %+v", b)
	}
	_, err := pagesUI(t, service, page.ID, wire.UIRequest{Action: "persona.refresh"})
	if key := refusalKey(t, err); key != "assistant-page-watch.refresh_not_allowed" {
		t.Fatalf("refused with %s", key)
	}
}

func TestPageHasRoutineData(t *testing.T) {
	for _, c := range []struct {
		name, view, watch string
		want              bool
	}{
		{"sections only", sectionsOnlyView, "", false},
		{"unkeyed metric", `{"sections":[{"items":[{"type":"metric","label":"N","value":"1"}]}]}`, "", false},
		{"keyed metric", `{"sections":[{"items":[{"type":"metric","key":"n","label":"N","value":"1"}]}]}`, "", true},
		{"watch", "", `{"display":"number","question":"Count"}`, true},
	} {
		p := &db.AssistantPageRow{View: json.RawMessage(c.view)}
		if c.watch != "" {
			p.Watch = json.RawMessage(c.watch)
		}
		if got := pageHasRoutineData(p); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}
