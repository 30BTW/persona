package mcp

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/household/internal/imports"
	"github.com/nwverse/persona-extensions/extensions/household/internal/model"
	"github.com/nwverse/persona-extensions/extensions/household/internal/ops"
	"github.com/nwverse/persona-extensions/extensions/household/internal/rules"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

func prepareChores(t *testing.T, h *ExtHandler, title string) string {
	t.Helper()
	var id string
	err := h.st.Update(func(b *kernel.Base, now time.Time) error {
		c, err := ops.Save(b, kernel.EntityInput{Type: model.TChore, Title: &title, Values: map[string]any{
			"minutes": 25, "every": 2, "next": string(model.DayOf(now, h.loc)), "note": "private note",
		}}, now, h.loc)
		if err == nil {
			id = c.ID
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

const rosterRead = `{"days":4,"people":[{"name":"Alex","daily_minutes":30},{"name":"Sam","daily_minutes":15}]}`

func wrapRoster(raw string) string { return "{\"roster\":" + raw + "}" }

func rosterPreview(t *testing.T, h *ExtHandler) rules.Roster {
	t.Helper()
	out, err := callExt(t, h, "call", wire.MCPToolCallParams{Contribution: "household_status", Args: wire.MCPToolArguments(wrapRoster(rosterRead))})
	if err != nil {
		t.Fatal(err)
	}
	var r rules.Roster
	text := out.(wire.MCPToolCallResult).Text
	if json.Unmarshal([]byte(text), &r) != nil || strings.Contains(text, "private note") {
		t.Fatal(text)
	}
	return r
}

func rosterWrite(p rules.Roster, id string) wire.MCPToolArguments {
	return wire.MCPToolArguments(wrapRoster(strings.TrimSuffix(rosterRead, "}") + fmt.Sprintf(`,"revision":%q,"assignments":[{"chore_id":%q,"person":"Alex"}]}`, p.Revision, id)))
}

func TestRosterApprovalAndReplayNeverCompleteOrRescheduleChores(t *testing.T) {
	h, dir, notifications := newTestHandler(t, false)
	id := prepareChores(t, h, "Vacuum {count}")
	plan := rosterPreview(t, h)
	if !plan.CanAssign || plan.Proposed != 1 || plan.Occurrences != 2 {
		t.Fatal(plan)
	}
	args := rosterWrite(plan, id)
	req := wire.MCPToolCallParams{Contribution: "household_save", Args: args}
	if _, err := callExt(t, h, "call", req); err == nil {
		t.Fatal("assignment on a read")
	}
	for _, tc := range []struct{ locale, word string }{{"en", "Assign"}, {"zh-Hans", "分配"}, {"ja", "担当"}} {
		h.WithLocale(tc.locale)
		got, err := callExt(t, h, "describe", req)
		if err != nil {
			t.Fatal(err)
		}
		text := got.(wire.MCPToolDescribeResult).Summary
		for _, want := range []string{tc.word, "Alex", "Vacuum {count}", "50", string(plan.Through)} {
			if !strings.Contains(text, want) {
				t.Fatalf("missing %s in %s", want, text)
			}
		}
		if strings.Contains(text, "private note") || strings.Contains(text, "Sam") {
			t.Fatal("irrelevant detail in approval")
		}
	}
	if notifications.Load() != 0 || rosterPreview(t, h).Revision != plan.Revision {
		t.Fatal("approval changed roster")
	}
	write := wire.MCPToolDoParams{Contribution: "household_save", Args: args, RequestID: "chores-1"}
	first, err := callExt(t, h, "do", write)
	if err != nil || notifications.Load() != 1 {
		t.Fatal(first, err)
	}
	reopened := NewExtHandler(dir, store.Open(dir), imports.Open(dir), shanghai, func() { notifications.Add(1) })
	again, err := callExt(t, reopened, "do", write)
	if err != nil || first.(wire.MCPToolCallResult).Text != again.(wire.MCPToolCallResult).Text || notifications.Load() != 1 {
		t.Fatal(again, err)
	}
	write.Args = wire.MCPToolArguments(strings.Replace(string(args), `"person":"Alex"`, `"person":"Sam","person":"Alex"`, 1))
	if _, err := callExt(t, reopened, "do", write); err == nil {
		t.Fatal("duplicate field bypassed stored receipt")
	}
	write.Args = args
	write.RequestID = "chores-2"
	if _, err := callExt(t, reopened, "do", write); extCode(err) != "conflict" {
		t.Fatal("stale approval", err)
	}
	if err := reopened.st.View(func(b *kernel.Base) error {
		c := model.Load(space(b), shanghai).Chores[0]
		if c.Who != "Alex" || c.Last != "" || c.Next != plan.Today || c.Every != 2 || c.Minutes != 25 || c.Note != "private note" {
			t.Fatal(c)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRosterRefusesAmbiguousInputsAndMismatchedSelections(t *testing.T) {
	s := start(t, store.Open(t.TempDir()))
	defer s.finish()
	for _, bad := range []string{
		`{}`, `{"days":1,"people":[]}`, `{"days":2,"people":[null]}`, `{"days":1,"people":[{}]}`,
		`{"days":1,"people":[{"Name":"A","daily_minutes":20}]}`,
		`{"days":1,"people":[{"name":"A","daily_minutes":20,"daily_minutes":25}]}`,
		`{"days":1,"people":[{"name":"A","daily_minutes":20,"days_off":[null]}]}`,
		`{"days":1,"people":[{"name":"A","daily_minutes":20,"days_off":null}]}`,
		`{"days":1,"people":[{"name":"A","daily_minutes":20}],"assignments":[]}`,
		`{"days":1,"people":[{"name":"A","daily_minutes":20}],"revision":"other"}`,
		`{"days":1,"days":2,"people":[{"name":"A","daily_minutes":20}]}`,
	} {
		s.failed("household_status", wrapRoster(bad))
	}
	empty := s.done("household_status", wrapRoster(rosterRead))
	if get(t, empty, "scheduled_chores") != 0.0 || get(t, empty, "can_assign") != false {
		t.Fatal(empty)
	}
	s.failed("household_save", wrapRoster(rosterRead))
	altered := strings.TrimSuffix(rosterRead, "}") + fmt.Sprintf(`,"revision":%q,"assignments":[{"chore_id":"other","person":"Alex"}]}`, get(t, empty, "revision"))
	s.failed("household_save", wrapRoster(altered))
}

func TestRosterPathsRejectMixedStatusAndSaveFields(t *testing.T) {
	h, _, changes := newTestHandler(t, false)
	id := prepareChores(t, h, "Kitchen")
	plan := rosterPreview(t, h)
	write := string(rosterWrite(plan, id))
	for _, bad := range []string{
		strings.Replace(write, `"roster"`, `"Roster"`, 1),
		strings.Replace(write, `"roster"`, `"roster":{},"roster"`, 1),
		strings.Replace(write, `"roster"`, `"type":"item","roster"`, 1),
		strings.Replace(write, `"roster"`, `"title":"Other","roster"`, 1),
		strings.Replace(write, `"assignments"`, `"command":"other","assignments"`, 1),
		strings.Replace(write, `"chore_id"`, `"id"`, 1),
	} {
		req := wire.MCPToolCallParams{Contribution: "household_save", Args: wire.MCPToolArguments(bad)}
		if _, err := callExt(t, h, "describe", req); err == nil {
			t.Fatal("described a mixed operation")
		}
		if _, err := callExt(t, h, "do", wire.MCPToolDoParams{Contribution: "household_save", Args: req.Args, RequestID: "roster-invalid"}); err == nil {
			t.Fatal("stored a mixed operation")
		}
	}
	if changes.Load() != 0 || rosterPreview(t, h).Revision != plan.Revision {
		t.Fatal("roster changed after rejection")
	}
}

func TestRosterKeepsLegacyEntryPointsAndRefusesPartialApproval(t *testing.T) {
	s := start(t, store.Open(t.TempDir()))
	defer s.finish()
	saved := s.done("household_save", fmt.Sprintf(`{"type":"chore","title":"Vacuum","values":{"next":%q,"minutes":15}}`, today()))
	id := get(t, saved, "record", "id").(string)
	before := s.done("household_status", `{}`)
	if get(t, before, "summary", "chores_due") != 1.0 {
		t.Fatal(before)
	}
	s.failed("household_status", `{"type":"item","roster":`+rosterRead+`}`)
	r := s.done("household_status", wrapRoster(rosterRead))
	choice := fmt.Sprintf(`{"chore_id":%q,"person":%q}`, id, get(t, r, "chores", 0, "suggested_owner"))
	req := strings.TrimSuffix(rosterRead, "}") + fmt.Sprintf(`,"revision":%q,"assignments":[%s]}`, get(t, r, "revision"), choice)
	out := s.done("household_save", wrapRoster(req))
	if get(t, out, "updated", 0, "chore_id") != id {
		t.Fatal(out)
	}
	s.failed("household_save", wrapRoster(req))
	if n := get(t, s.done("household_status", `{}`), "summary", "chores_due"); n != 1.0 {
		t.Fatal("assigning marked work done", n)
	}
	tooLong := ops.AssignedRoster{}
	for i := range rules.MaxAssignments {
		tooLong.Updated = append(tooLong.Updated, ops.AssignedChore{
			Assignment: ops.Assignment{ChoreID: fmt.Sprint(i), Person: "A"}, Chore: strings.Repeat("X", 200), Occurrences: 1, Minutes: 5,
		})
	}
	if text, err := rosterSummary("en", tooLong); err == nil || text != "" {
		t.Fatal("approval truncated assignments")
	}
}
