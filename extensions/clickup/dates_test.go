package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// dueAt is late on 10 November in UTC and already 11 November in Shanghai, so a test can tell which zone was used.
var dueAt = time.Date(2026, 11, 10, 16, 30, 0, 0, time.UTC)

func ms(t time.Time) string { return strconv.FormatInt(t.UnixMilli(), 10) }

func TestClickUpTimesAreReadAsMilliseconds(t *testing.T) {
	raw := ms(dueAt)
	local := dueAt.In(time.Local).Format(time.DateOnly) // an empty or unknown zone is this machine's own
	for zone, want := range map[string]string{"": local, "UTC": "2026-11-10", "Asia/Shanghai": "2026-11-11", "No/Such_Zone": local} {
		if got := dayIn(raw, zone); got != want {
			t.Errorf("dayIn(%s, %q) = %q, want %q", raw, zone, got, want)
		}
	}
	if got := stampIn(raw, "Asia/Shanghai"); got != "2026-11-11T00:30:00+08:00" {
		t.Errorf("stampIn = %q", got)
	}
	if got := stampIn(raw, ""); got != dueAt.In(time.Local).Format(time.RFC3339) {
		t.Errorf("stampIn without a zone = %q, want local time", got)
	}
	for _, none := range []string{"", "  ", "0", "-5"} {
		if _, ok := msTime(none); ok {
			t.Errorf("msTime(%q) read a time", none)
		}
	}
	if dayIn("", "UTC") != "" || stampIn("", "UTC") != "none" {
		t.Errorf("a task without a due date reads %q / %q", dayIn("", "UTC"), stampIn("", "UTC"))
	}
	// A form this version does not know is shown as ClickUp sent it instead of being dropped.
	if dayIn("2026-11-10", "UTC") != "2026-11-10" || stampIn("soon", "UTC") != "soon" {
		t.Errorf("an unknown form reads %q / %q", dayIn("2026-11-10", "UTC"), stampIn("soon", "UTC"))
	}
}

// datedClickUp answers in the API's own JSON: due_date and date_updated are millisecond strings, or null.
func datedClickUp(t *testing.T) *app {
	t.Helper()
	dated := fmt.Sprintf(`{"id":"task-due","name":"Send the report","status":{"status":"to do","type":"open"},"due_date":%q,"date_updated":%q,"url":"https://app.clickup.com/t/task-due","list":{"id":"list-1","name":"Reading"}}`,
		ms(dueAt), ms(dueAt.Add(-24*time.Hour)))
	undated := `{"id":"task-free","name":"Tidy the backlog","status":{"status":"in progress","type":"custom"},"due_date":null,"date_updated":null,"list":{"id":"list-1","name":"Reading"}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/user":
			fmt.Fprint(w, `{"user":{"id":42,"username":"reader"}}`)
		case "/team/team-1/task":
			fmt.Fprint(w, `{"tasks":[`+dated+`,`+undated+`]}`)
		case "/task/task-due":
			fmt.Fprint(w, dated)
		case "/task/task-free":
			fmt.Fprint(w, undated)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return &app{client: newClient(srv.URL, testToken), receipts: newWriteStore(""), timezone: "Asia/Shanghai"}
}

func TestTaskRowsShowTheDueDayInTheViewersZone(t *testing.T) {
	a := datedClickUp(t)
	for zone, day := range map[string]string{"Asia/Shanghai": "2026-11-11", "UTC": "2026-11-10"} {
		v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: zone}}, pageState{Mode: "tasks", TeamID: "team-1", TeamName: "Personal"})
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatal(err)
		}
		rows := v.Sections[0].Items
		if len(rows) != 2 {
			t.Fatalf("rows %+v", rows)
		}
		if want := "to do · Reading · " + day; rows[0].Subtitle != want {
			t.Errorf("in %s the dated row reads %q, want %q", zone, rows[0].Subtitle, want)
		}
		if want := "in progress · Reading"; rows[1].Subtitle != want {
			t.Errorf("the undated row reads %q, want %q", rows[1].Subtitle, want)
		}
	}
}

func TestDetailShowsTheDueDayOnlyWhenThereIsOne(t *testing.T) {
	a := datedClickUp(t)
	for locale, label := range map[string]string{"en": "Due: 2026-11-11", "ja": "期限: 2026-11-11", "zh-Hans": "截止: 2026-11-11"} {
		r := &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6, TZ: "Asia/Shanghai"}}
		item, err := a.client.task(t.Context(), "task-due")
		if err != nil {
			t.Fatal(err)
		}
		v := detailView(r, pageState{TaskID: "task-due"}, item)
		if err := wire.CheckView(v); err != nil {
			t.Fatal(err)
		}
		if head := v.Sections[0].Items[0].Text; !strings.HasSuffix(head, " · "+label) {
			t.Errorf("%s detail reads %q, want it to end with %q", locale, head, label)
		}
	}
	item, err := a.client.task(t.Context(), "task-free")
	if err != nil {
		t.Fatal(err)
	}
	v := detailView(&ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{TaskID: "task-free"}, item)
	if head := v.Sections[0].Items[0].Text; strings.Contains(head, "Due") {
		t.Errorf("an undated task's detail reads %q", head)
	}
}

func TestToolsGiveTimesAsRFC3339InTheHubZone(t *testing.T) {
	a := datedClickUp(t)
	list, err := a.callTool(t.Context(), "clickup_tasks", json.RawMessage(`{"team_id":"team-1"}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"due: 2026-11-11T00:30:00+08:00 | updated: 2026-11-10T00:30:00+08:00",
		"due: none | updated: none",
	} {
		if !strings.Contains(list, want) {
			t.Errorf("clickup_tasks is missing %q:\n%s", want, list)
		}
	}
	if strings.Contains(list, ms(dueAt)) {
		t.Errorf("clickup_tasks still prints the millisecond count:\n%s", list)
	}
	one, err := a.callTool(t.Context(), "clickup_task", json.RawMessage(`{"task_id":"task-due"}`))
	if err != nil || !strings.Contains(one, "due: 2026-11-11T00:30:00+08:00") {
		t.Fatalf("%v %s", err, one)
	}
}

// zoneHub is a hub whose time zone setting can change while the extension runs.
type zoneHub struct {
	zone string
	err  error
}

func (h *zoneHub) Invalidate(string) error { return nil }
func (h *zoneHub) RuntimeInfo(context.Context) (wire.HubInfo, error) {
	return wire.HubInfo{Timezone: h.zone}, h.err
}

func TestToolsFollowATimeZoneChangedAfterStart(t *testing.T) {
	a := datedClickUp(t)
	hub := &zoneHub{zone: "UTC"}
	a.hub = hub
	read := func() string {
		t.Helper()
		text, err := a.callTool(t.Context(), "clickup_task", json.RawMessage(`{"task_id":"task-due"}`))
		if err != nil {
			t.Fatal(err)
		}
		return text
	}
	if text := read(); !strings.Contains(text, "due: 2026-11-10T16:30:00Z") {
		t.Errorf("with the hub in UTC:\n%s", text)
	}
	hub.zone = "America/Los_Angeles"
	if text := read(); !strings.Contains(text, "due: 2026-11-10T08:30:00-08:00") {
		t.Errorf("after the hub moved to Los Angeles:\n%s", text)
	}
	hub.err = errors.New("hub is away")
	if text := read(); !strings.Contains(text, "due: 2026-11-11T00:30:00+08:00") {
		t.Errorf("with the hub unreachable the zone given at start is used:\n%s", text)
	}
}
