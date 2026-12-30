package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/health/internal/intake"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type olderEntry struct{ off, path, body string }

// olderEntries are the entries of older clients that do what a contribution does, with the contribution.
func olderEntries() []olderEntry {
	reminder := func(action string) string {
		return `{"reminder":"r-1","action":"` + action + `","amount":"200"}`
	}
	return []olderEntry{
		{"shortcuts/" + quickTell, compatTellPath, `{"client_id":"client-off-1","text":"hello"}`},
		{"shortcuts/" + quickReminderDrink, compatReminderPath, reminder("drink")},
		{"shortcuts/" + quickReminderLog, compatReminderPath, reminder("log")},
		{"shortcuts/" + quickReminderSnooze, compatReminderPath, reminder("snooze")},
		{"ui/" + homeUI, compatUIPath, `{}`},
	}
}

func (entry olderEntry) refused(t *testing.T, env *compatTestEnv) (bool, string) {
	t.Helper()
	answer := compatTestRequest(t, env.svc.compatHTTP(), "POST", entry.path, entry.body, nil)
	return answer.Code == 503 && decodeCompatMap(t, answer)["code"] == "unavailable", answer.Body.String()
}

// What the hub sends with all eight off is not what a hub that does not say sends: that one's program has all on.
func TestEverythingOffIsNotAHubThatDoesNotSay(t *testing.T) {
	for initialize, off := range map[string]bool{`{"protocol":1,"active":{}}`: true, `{"protocol":1}`: false} {
		env := newCompatTestEnv(t)
		env.svc.init = &ext.Init{}
		if err := json.Unmarshal([]byte(initialize), &env.svc.init.InitializeParams); err != nil {
			t.Fatal(err)
		}
		for _, entry := range olderEntries() {
			if refused, answer := entry.refused(t, env); refused != off {
				t.Errorf("%s: POST %s %s = %s", initialize, entry.path, entry.body, answer)
			}
		}
		if answer := compatTestRequest(t, env.svc.compatHTTP(), "GET", compatIntakePath, "", nil); answer.Code != 200 {
			t.Errorf("%s: GET intake = %d %s", initialize, answer.Code, answer.Body)
		}
		var sent ext.NotifyRequest
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
				t.Error(err)
			}
			_, _ = w.Write([]byte(`{"sent":true}`))
		}))
		client, err := ext.NewHubHTTPClient(server.URL, "test-token")
		if err != nil {
			t.Fatal(err)
		}
		notifier := &hubReminderNotifier{client: client, locale: "en", offers: env.svc.offers}
		_, err = notifier.SendWaterReminder(t.Context(), intake.ReminderNotification{OccurrenceID: "water-1", Title: "Time for water"})
		server.Close()
		if err != nil || sent.Title != "Time for water" || (len(sent.Actions) == 0) != off || !off && len(sent.Actions) != 3 {
			t.Errorf("%s: the reminder is %+v, %v", initialize, sent, err)
		}
	}
}

// The hub no longer stops all of Health for one feature that is off, so the older entries refuse exactly theirs.
func TestOlderEntriesRefuseOnlyTheFeatureThatIsOff(t *testing.T) {
	entries := olderEntries()
	for _, off := range append([]string{"shortcuts/" + quickWaterToday}, func() (all []string) {
		for _, entry := range entries {
			all = append(all, entry.off)
		}
		return all
	}()...) {
		env := newCompatTestEnv(t)
		active := map[string][]string{"ui": {homeUI}, "shortcuts": {quickWaterToday, quickWaterDrink, quickWaterAmount,
			quickTell, quickReminderDrink, quickReminderLog, quickReminderSnooze}}
		point, id, _ := strings.Cut(off, "/")
		active[point] = slices.DeleteFunc(active[point], func(on string) bool { return on == id })
		env.svc.init = &ext.Init{InitializeParams: wire.InitializeParams{Active: active}}
		for _, entry := range entries {
			if refused, answer := entry.refused(t, env); refused != (entry.off == off) {
				t.Errorf("%s off: POST %s %s = %s", off, entry.path, entry.body, answer)
			}
		}
		if answer := compatTestRequest(t, env.svc.compatHTTP(), "GET", compatIntakePath, "", nil); answer.Code != 200 {
			t.Errorf("%s off: GET intake = %d %s", off, answer.Code, answer.Body)
		}
	}
}

// Health's page can be off while phones go on reporting; nothing is lost and it comes back as it was.
func TestPageOffKeepsPhoneUploads(t *testing.T) {
	env := newCompatTestEnv(t)
	if _, err := env.archive.CompareAndSetArchiveSettings(t.Context(), 0, true); err != nil {
		t.Fatal(err)
	}
	page := func(on ...string) {
		env.svc.init = &ext.Init{InitializeParams: wire.InitializeParams{Active: map[string][]string{"ui": on, "shortcuts": {quickTell}}}}
	}
	call := func(method, path, body string, want int) string {
		t.Helper()
		answer := compatTestRequest(t, env.svc.compatHTTP(), method, path, body, nil)
		if answer.Code != want {
			t.Fatalf("%s %s = %d %s, want %d", method, path, answer.Code, answer.Body, want)
		}
		return answer.Body.String()
	}
	upload := func(id string) {
		t.Helper()
		raw, err := json.Marshal(compatArchiveBatch(id, 1))
		if err != nil {
			t.Fatal(err)
		}
		call("POST", compatArchivePrefix+"/batches", string(raw), 200)
	}
	page(homeUI)
	upload("batch-page-on")
	before := call("GET", compatArchivePrefix+"/status", "", 200)
	page()
	call("POST", compatUIPath, `{}`, 503)
	if after := call("GET", compatArchivePrefix+"/status", "", 200); after != before {
		t.Fatalf("switching the page off changed the archive: %s, then %s", before, after)
	}
	upload("batch-page-off")
	page(homeUI)
	call("POST", compatUIPath, `{}`, 200)
	for _, id := range []string{"batch-page-on", "batch-page-off"} {
		call("GET", compatArchivePrefix+"/batches/"+id, "", 200)
	}
	call("PUT", compatArchivePrefix+"/settings", `{"enabled":false,"revision":1}`, 200)
}

// A feature that is switched on again answers as before.
func TestOlderTellEntryFollowsItsSwitch(t *testing.T) {
	env := newCompatTestEnv(t)
	for _, step := range []struct {
		on   []string
		want int
	}{{nil, 503}, {[]string{quickTell}, 202}} {
		env.svc.init = &ext.Init{InitializeParams: wire.InitializeParams{Active: map[string][]string{"shortcuts": step.on}}}
		if answer := compatTestRequest(t, env.svc.compatHTTP(), "POST", compatTellPath, `{"client_id":"client-on-again","text":"hello"}`, nil); answer.Code != step.want {
			t.Fatalf("on %v: %d %s, want %d", step.on, answer.Code, answer.Body, step.want)
		}
	}
}
