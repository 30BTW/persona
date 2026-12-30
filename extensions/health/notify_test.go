package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/intake"
)

func TestHubReminderNotifierUsesOccurrenceAndThreeQuickActions(t *testing.T) {
	var received ext.NotifyRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/notify" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
			t.Errorf("decode notify request: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"sent":true}`))
	}))
	defer server.Close()

	client, err := ext.NewHubHTTPClient(server.URL, "test-token")
	if err != nil {
		t.Fatal(err)
	}
	notifier := &hubReminderNotifier{client: client, locale: "en", offers: (*ext.Init)(nil).On}
	result, err := notifier.SendWaterReminder(context.Background(), intake.ReminderNotification{
		OccurrenceID: "water-1", OccurrenceRef: "occurrence-ref", Title: "Time for water", Body: "Drink",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Queued || !result.OK || result.Held {
		t.Fatalf("delivery result = %+v", result)
	}
	if received.OccurrenceKey != "health-water-water-1" || received.Title != "Time for water" || received.Body != "Drink" {
		t.Fatalf("unexpected notification identity/content: %+v", received)
	}
	if received.UI != "" || received.State != "" || len(received.Actions) != 3 {
		t.Fatalf("quick-only notification must have no page target and three actions: %+v", received)
	}
	want := map[string]string{
		quickReminderDrink:  quickReminderDrink,
		quickReminderLog:    quickReminderLog,
		quickReminderSnooze: quickReminderSnooze,
	}
	notifier.offers = func(_, id string) bool { return id != quickReminderSnooze }
	all := received.Actions
	received = ext.NotifyRequest{}
	if _, err := notifier.SendWaterReminder(context.Background(), intake.ReminderNotification{OccurrenceID: "water-2"}); err != nil ||
		len(received.Actions) != 2 {
		t.Fatalf("a reminder offers a button that is switched off: %+v, %v", received.Actions, err)
	}
	for _, action := range all {
		if action.Quick == nil || action.Quick.OccurrenceRef != "occurrence-ref" ||
			action.Quick.Shortcut != want[action.Quick.Shortcut] || action.Title == "" {
			t.Fatalf("bad quick action: %+v", action)
		}
		delete(want, action.Quick.Shortcut)
	}
	if len(want) != 0 {
		t.Fatalf("missing actions: %v", want)
	}
}

func TestHealthLocationAcceptsOffsetsAndFailsClosed(t *testing.T) {
	if got := healthLocation("+09:00"); got == nil {
		t.Fatal("nil location")
	} else {
		_, offset := time.Now().In(got).Zone()
		if offset != 9*3600 {
			t.Fatalf("+09:00 offset = %d", offset)
		}
	}
	for _, invalid := range []string{"", "Local", "Not/AZone"} {
		if got := healthLocation(invalid); got != time.UTC {
			t.Fatalf("healthLocation(%q) = %v, want UTC", invalid, got)
		}
	}
	if got := deviceTimezone("+09:00"); got != "+09:00" {
		t.Fatalf("deviceTimezone(+09:00) = %q", got)
	}
	if got := deviceTimezone("Invalid/Zone"); got != "" {
		t.Fatalf("invalid device zone must retain default-UTC provenance, got %q", got)
	}
}

func TestRuntimeEligibilityRequiresRecordsAndOwner(t *testing.T) {
	params := wire.InitializeParams{
		Hub: wire.HubInfo{
			OwnerRef: "owner", InstallationRef: "installation",
			Capabilities: []string{wire.HubCapabilityStorageRecords},
		},
		Granted: wire.Permissions{Storage: &wire.StoragePermission{Records: append([]string(nil), healthRequiredRecords...)}},
	}
	init := &ext.Init{InitializeParams: params}
	hub := &ext.Hub{}
	if !healthRuntimeEligible(init, hub) {
		t.Fatal("complete record inventory should qualify")
	}
	missing := params
	missing.Granted.Storage = &wire.StoragePermission{Records: []string{"entries"}}
	if healthRuntimeEligible(&ext.Init{InitializeParams: missing}, hub) {
		t.Fatal("partial record inventory must not start background work")
	}
	inactiveParams := params
	inactiveParams.Active = map[string][]string{"shortcuts": {quickTell}}
	inactive := &ext.Init{InitializeParams: inactiveParams}
	if !healthRuntimeEligible(inactive, hub) {
		t.Fatal("switching some features off stopped the reminders and the Tell delivery")
	}
	noBinding := params
	noBinding.Hub.OwnerRef = ""
	if healthRuntimeEligible(&ext.Init{InitializeParams: noBinding}, hub) {
		t.Fatal("missing trusted owner binding must not qualify")
	}
}
