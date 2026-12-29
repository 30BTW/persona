package livefeaturestest

import (
	"maps"
	"strconv"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/hub/taskcaps"
)

func TestPhoneReadinessEpisodes(t *testing.T) {
	var r taskcaps.PhoneReadiness[int]
	start := time.Date(2026, 1, 1, 12, 0, 0, 123, time.FixedZone("test", 3600))
	at := func(seconds int) time.Time { return start.Add(time.Duration(seconds) * time.Second) }
	events := 0
	id := func(int) string { events++; return strconv.Itoa(events) }
	register := func(socket, seconds int, device, os string, tools ...string) map[string]string {
		names := map[string]bool{}
		for _, tool := range tools {
			names[tool] = true
		}
		return r.Register(socket, device, os, "ios", true, names, at(seconds), id)
	}
	const phone = "dev_phone"
	const tool = "phone_example"
	quiet := func(event map[string]string) {
		t.Helper()
		if event != nil {
			t.Fatalf("unexpected event: %v", event)
		}
	}
	quiet(register(1, 0, phone, "iOS"))
	first := register(1, 1, phone, "iOS", tool)
	if !maps.Equal(first, map[string]string{"device_id": phone, "device_type": "iphone", "ready_at": "2026-01-01T11:00:01.000000123Z", "event_id": "1"}) {
		t.Fatalf("first payload = %v", first)
	}
	quiet(register(1, 2, phone, "iOS", "phone_other"))
	quiet(register(2, 3, phone, "iOS", tool))
	if tablet := register(3, 4, "dev_tablet", "iPadOS", tool); tablet["device_type"] != "ipad" || tablet["event_id"] != "2" {
		t.Fatalf("independent tablet = %v", tablet)
	}
	r.Drop(1, phone, at(5))
	quiet(register(2, 60, phone, "iOS", tool))
	r.Drop(2, phone, at(61))
	quiet(register(4, 64, phone, "iOS", tool))
	quiet(register(4, 84, phone, "iOS", tool))
	quiet(register(4, 85, phone, "iOS"))
	quiet(register(4, 94, phone, "iOS", tool))
	r.Drop(4, phone, at(95))
	r.Drop(4, phone, at(101))
	if next := register(5, 105, phone, "iOS", tool); next["event_id"] != "3" || events != 3 {
		t.Fatalf("fresh episode at grace boundary = %v, events = %d", next, events)
	}
}

func TestPhoneReadinessClassification(t *testing.T) {
	for _, tc := range []struct {
		name, device, os, platform, tool string
		physical                         bool
		want                             string
	}{
		{"phone", "dev_a", "iOS 26", "ios", "phone_example", true, "iphone"},
		{"tablet", "dev_a", " iPadOS 26 ", "ios", "phone_example", true, "ipad"},
		{"unclassified", "dev_a", "", "ios", "phone_example", true, ""},
		{"android", "dev_a", "", "android", "phone_example", true, "android"},
		{"other", "dev_a", "watchOS", "ios", "phone_example", true, ""},
		{"simulator", "dev_a", "iOS", "ios", "phone_example", false, ""},
		{"pair", "pair_a", "iOS", "ios", "phone_example", true, ""},
		{"anonymous", "", "iOS", "ios", "phone_example", true, ""},
		{"blank", "dev_a", "iOS", "ios", " ", true, ""},
		{"incomplete", "dev_a", "iOS", "ios", "phone_", true, ""},
		{"unrelated", "dev_a", "iOS", "ios", "example", true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var r taskcaps.PhoneReadiness[int]
			event := r.Register(1, tc.device, tc.os, tc.platform, tc.physical, map[string]bool{tc.tool: true}, time.Unix(0, 0), func(int) string { return "event" })
			if event["device_type"] != tc.want || (event == nil) != (tc.want == "") {
				t.Fatalf("event = %v", event)
			}
		})
	}
}
