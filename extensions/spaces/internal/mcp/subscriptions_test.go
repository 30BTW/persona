package mcp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/store"
)

func TestSubscriptionPlanAcrossSessions(t *testing.T) {
	dir := t.TempDir()
	s := start(t, store.Open(dir))
	defer s.finish()
	space := s.done("space_write", `{"template":"subscription","name":"Bills"}`)
	id := asStr(t, get(t, space, "id"))
	last := ""
	for i := 0; i < 15; i++ {
		out := s.done("entity_write", fmt.Sprintf(`{"type":"sub","title":"Service %02d","status":"使用中","values":{"price":2.75,"cycle":"月付","renew":"2026-11-%02d","note":"private bill note","url":"https://example.com/private"}}`, i, 25-i))
		last = asStr(t, get(t, out, "id"))
	}
	s.done("entity_write", fmt.Sprintf(`{"type":"payment","title":"private payment title","values":{"amount":2.5,"date":"2026-11-09","sub":%q,"note":"private receipt"}}`, last))
	disk := func() []byte {
		data, err := os.ReadFile(filepath.Join(dir, "spaces.json"))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	before := disk()
	args := map[string]any{"space": id, "months": 2, "exclude": []string{last}}
	first := s.done("subscription_plan", rawArgs(t, args))
	if get(t, first, "matches") != 15.0 || get(t, first, "subscriptions", 0, "id") != last ||
		get(t, first, "subscriptions", 0, "recorded", "net") != "2.5" ||
		get(t, first, "total", "if_all_renew") != "82.5" || get(t, first, "total", "if_others_renew") != "77" {
		t.Fatal(first)
	}
	off := get(t, first, "next_offset")
	args["offset"] = off
	second := start(t, store.Open(dir))
	defer second.finish()
	second.failed("subscription_plan", rawArgs(t, args))
	args["revision"] = get(t, first, "revision")
	rest := second.done("subscription_plan", rawArgs(t, args))
	if len(asList(t, get(t, rest, "subscriptions")))+int(off.(float64)) != 15 || asMap(t, rest)["next_offset"] != nil {
		t.Fatal(rest)
	}
	for key, other := range map[string]any{"months": 3, "section": "payments", "exclude": []string{}, "history_months": 8} {
		orig, found := args[key]
		args[key] = other
		second.failed("subscription_plan", rawArgs(t, args))
		if found {
			args[key] = orig
		} else {
			delete(args, key)
		}
	}
	paid := s.done("subscription_plan", `{"section":"payments"}`)
	if get(t, paid, "payments", 0, "charge_differs_from_current_price") != true {
		t.Fatal(paid)
	}
	for _, result := range []any{first, rest, paid} {
		wire, err := json.Marshal(result)
		if err != nil || strings.Contains(string(wire), "private") || strings.Contains(string(wire), "example.com") {
			t.Fatalf("private field in result: %v", err)
		}
	}
	if !bytes.Equal(before, disk()) {
		t.Fatal("report changed the board")
	}
	s.done("entity_write", fmt.Sprintf(`{"id":%q,"values":{"price":12}}`, last))
	second.failed("subscription_plan", rawArgs(t, args))
	if get(t, second.done("subscription_plan", `{"months":2}`), "total", "active") != "101" {
		t.Fatal("missing update")
	}
}

func TestSubscriptionCalendarNarrowsToOneMonth(t *testing.T) {
	s := start(t, store.Open(t.TempDir()))
	defer s.finish()
	s.done("space_write", `{"template":"subscription","name":"Household"}`)
	create := func(name, cycle, day string, price int) string {
		t.Helper()
		row := s.done("entity_write", fmt.Sprintf(`{"type":"sub","title":%q,"status":"使用中","values":{"cycle":%q,"renew":%q,"price":%d}}`, name, cycle, day, price))
		return asStr(t, get(t, row, "id"))
	}
	late := create("Books", "月付", "2026-12-31", 8)
	early := create("Storage", "年付", "2027-02-04", 100)
	create("Films", "月付", "2027-01-29", 9)
	create("News", "年付", "2026-11-11", 50)
	out := s.done("subscription_plan", fmt.Sprintf(`{"section":"calendar","month":"2027-02","exclude":[%q]}`, late))
	if get(t, out, "matches") != 3.0 || get(t, out, "calendar", 0, "id") != early ||
		get(t, out, "calendar", 1, "date") != "2027-02-28" || get(t, out, "calendar", 2, "date") != "2027-02-28" ||
		get(t, out, "calendar", 1, "excluded") != true || get(t, out, "calendar", 1, "id") != late ||
		get(t, out, "months", 3, "if_others_renew") != "109" || get(t, out, "months", 3, "if_all_renew") != "117" {
		t.Fatal(out)
	}
	for _, bad := range []string{
		`{"month":"2027-02"}`, `{"section":"calendar","month":"2027-2"}`,
		`{"section":"calendar","month":"2026-10"}`, `{"section":"calendar","month":"2027-05"}`,
		`{"months":0}`, `{"months":25}`, `{"history_months":13}`, `{"months":1.5}`, `{"months":null}`,
		`{"section":"trials"}`, `{"Months":2}`, `{"exclude":["bad"]}`, `{"offset":-1}`,
		`{"months":1,"months":3}`, `{"section":"review","other":1}`, `{"offset":1}`, `{"exclude":[]}`,
	} {
		s.failed("subscription_plan", bad)
	}
	current := s.done("subscription_plan", `{"section":"calendar"}`)
	if get(t, current, "month") != "2026-11" || get(t, current, "matches") != 1.0 {
		t.Fatal(current)
	}
}
