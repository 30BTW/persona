package health

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func dashboardSection(t *testing.T, v *wire.View, key string) wire.Section {
	t.Helper()
	if i := slices.IndexFunc(v.Sections, func(s wire.Section) bool { return s.Key == key }); i >= 0 {
		return v.Sections[i]
	}
	t.Fatalf("missing section %q", key)
	return wire.Section{}
}

func TestStrengthDashboardChoosesPlanByLocalDateAndKeepsPendingFirst(t *testing.T) {
	now := time.Date(2026, 12, 12, 2, 0, 0, 0, time.UTC)
	yesterday := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	today, tomorrow := yesterday.AddDate(0, 0, 1), yesterday.AddDate(0, 0, 2)
	older := yesterday.AddDate(0, 0, -1)
	e := assistantwire.StrengthExercise{ID: healthIntakeUUID("plan-exercise"), Name: "Press", WeightRule: "stack"}
	body := json.RawMessage(fmt.Sprintf(`{"sets":[{"exercise":%q,"weight":40,"reps":8},{"exercise":%q,"weight":40,"reps":8}]}`, e.ID, e.ID))
	newDraft := func(name, kind, status string, day *time.Time, age time.Duration) assistantwire.StrengthDraft {
		return assistantwire.StrengthDraft{ID: healthIntakeUUID(name), Kind: kind, Status: status, PlanDay: day, UpdatedAt: now.Add(-age), Body: body}
	}
	invalid := newDraft("invalid", "plan", "open", &today, 0)
	invalid.Body = json.RawMessage(fmt.Sprintf(`{"sets":[{"exercise":%q,"reps":8}]}`, e.ID))
	settled := newDraft("settled", "plan", "saved", &today, 0)
	future := newDraft("future", "plan", "open", &tomorrow, 0)
	expired := newDraft("expired", "plan", "open", &older, 0)
	missingDay := newDraft("missing-day", "plan", "open", nil, 0)
	pending := newDraft("pending", "sets", "open", nil, time.Minute)
	olderPending := newDraft("older-pending", "sets", "open", nil, 2*time.Minute)
	current := newDraft("current", "plan", "open", &today, 2*time.Minute)
	prior := newDraft("prior", "plan", "open", &yesterday, 3*time.Minute)
	superseded := newDraft("superseded", "plan", "open", &today, 4*time.Minute)
	drafts := []assistantwire.StrengthDraft{invalid, settled, future, expired, missingDay, pending, olderPending, current, prior, superseded}
	rows := []assistantwire.StrengthSet{{ID: "logged", ExerciseID: e.ID, At: now, Weight: 35, Reps: 9}}
	p := strengthPageState{Page: "strength.home", HomeLayout: strengthDashboardLayout}
	for _, tc := range []struct{ zone, plan string }{
		{"America/Los_Angeles", prior.ID},
		{"Pacific/Kiritimati", current.ID},
	} {
		t.Run(tc.zone, func(t *testing.T) {
			loc, err := time.LoadLocation(tc.zone)
			if err != nil {
				t.Fatal(err)
			}
			for _, lang := range []i18n.Lang{"en", "zh-Hans", "ja"} {
				view := drawStrengthPage(p, []assistantwire.StrengthExercise{e}, rows, drafts, nil, now, loc, lang, 15, false)
				if err := wire.CheckView(&view); err != nil {
					t.Fatal(err)
				}
				var keys []string
				for _, s := range view.Sections {
					keys = append(keys, s.Key)
				}
				if want := []string{"pending_workouts", "today_plan", "recent_session", "trend", "overview"}; !slices.Equal(keys, want) {
					t.Fatalf("section keys = %v, want %v", keys, want)
				}
				waiting, plan := view.Sections[0], view.Sections[1]
				if len(waiting.Items) != 2 || waiting.Items[0].Action.ID != "draft:"+pending.ID || waiting.Items[1].Action.ID != "draft:"+olderPending.ID {
					t.Fatal("pending workout was lost or mixed with plans", waiting)
				}
				if len(plan.Items) != 2 || plan.Items[0].Action.ID != "exercise:"+e.ID ||
					plan.Items[0].Subtitle != "2 × (40 kg × 8)" || plan.Items[1].Action.ID != "draft:"+tc.plan {
					t.Fatal("wrong plan or structured set targets", plan)
				}
			}
		})
	}
	view := drawStrengthPage(p, []assistantwire.StrengthExercise{e}, rows, drafts[:7], nil, now, time.UTC, i18n.En, 15, false)
	if slices.ContainsFunc(view.Sections, func(s wire.Section) bool { return s.Key == "today_plan" }) {
		t.Fatal("showed a plan without a usable open draft for today")
	}
}

func TestStrengthDashboardUsesLatestWorkoutAndKeepsFullMuscleMapInOverview(t *testing.T) {
	now := time.Date(2026, 12, 12, 20, 0, 0, 0, time.UTC)
	workout, other := "latest", "other"
	press := assistantwire.StrengthExercise{ID: healthIntakeUUID("dashboard-press"), Name: "Press", Primary: []string{"chest"}, Secondary: []string{"triceps"}}
	pull := assistantwire.StrengthExercise{ID: healthIntakeUUID("dashboard-pull"), Name: "Pull"}
	rows := []assistantwire.StrengthSet{
		{ID: "future", ExerciseID: press.ID, Weight: 100, Reps: 8, At: now.Add(time.Minute)},
		{ID: "undone", ExerciseID: press.ID, Weight: 90, Reps: 8, At: now, DeletedAt: &now},
		{ID: "warmup", ExerciseID: pull.ID, Weight: 20, Reps: 8, At: now.Add(-time.Minute), WorkoutID: &workout, Warmup: true},
		{ID: "new-record", ExerciseID: press.ID, Weight: 50, Reps: 8, At: now.Add(-2 * time.Minute), WorkoutID: &workout},
		{ID: "other-session", ExerciseID: press.ID, Weight: 45, Reps: 8, At: now.Add(-3 * time.Minute), WorkoutID: &other},
		{ID: "baseline", ExerciseID: press.ID, Weight: 40, Reps: 8, At: now.AddDate(0, 0, -1), WorkoutID: &other},
	}
	es := []assistantwire.StrengthExercise{press, pull}
	p := strengthPageState{Page: "strength.home", HomeLayout: strengthDashboardLayout}
	view := drawStrengthPage(p, es, rows, nil, nil, now, time.UTC, i18n.En, 15, true)
	if err := wire.CheckView(&view); err != nil {
		t.Fatal(err)
	}
	recent := dashboardSection(t, &view, "recent_session").Items
	if len(recent) != 4 || recent[1].Type != wire.ComponentStatGrid || !reflect.DeepEqual(recent[1].Stats, []wire.Stat{
		{Label: "Exercises", Value: "2"}, {Label: "All sets", Value: "2"}, {Label: "Working sets", Value: "1"}, {Label: "Warm-up sets", Value: "1"},
	}) {
		t.Fatal("wrong latest session counts", recent)
	}
	if pressRow, pullRow := recent[2], recent[3]; pressRow.Action.Push == nil || pressRow.Action.ID != "exercise:"+press.ID ||
		pressRow.Subtitle != "Best working set · 50 kg × 8" || pressRow.Badge == nil || pullRow.Subtitle != "Warm-up sets only" || pullRow.Badge != nil {
		t.Fatal("wrong recent action row or record badge", recent[2:])
	}
	muscles := dashboardSection(t, &view, "muscle_summary").Items
	if len(muscles) != 2 || muscles[0].Type != wire.ComponentText || muscles[1].Type != wire.ComponentText {
		t.Fatal("dashboard should summarize muscle groups without rendering the full figure", muscles)
	}
	overview, ok := readStrengthPage(dashboardSection(t, &view, "overview").Items[0].Action.Push.State)
	if !ok || overview.Page != "strength.overview" || overview.HomeLayout != strengthDashboardLayout {
		t.Fatal("invalid dashboard overview target", overview)
	}
	view = drawStrengthPage(overview, es, rows[2:], nil, nil, now, time.UTC, i18n.En, 15, true)
	diagram := dashboardSection(t, &view, "recent_session").Items[1]
	if diagram.Type != wire.ComponentDiagram || diagram.Alt == "" || !slices.Equal(diagram.ViewBox, []float64{0, 0, 458, 428}) {
		t.Fatal("full muscle map is missing accessible text or keeps padded dimensions")
	}
}

func TestStrengthDashboardHTTPNavigationAndSettlement(t *testing.T) {
	s, d, ctx := strengthHarness(t)
	e := createStrengthExercise(t, s, ctx, "stack")
	args := fmt.Sprintf(`"sets":[{"exercise":%q,"weight":40,"reps":10}]`, e.ID)
	create := func(plan bool) (ids struct{ Draft, Card string }) {
		t.Helper()
		out, err := strengthCall(s, ctx, fmt.Sprintf(`{"action":"draft","plan":%t,%s}`, plan, args))
		if err != nil || json.Unmarshal([]byte(out), &ids) != nil || ids.Draft == "" {
			t.Fatal("could not create draft", out, err)
		}
		return ids
	}
	plan, pending := create(true), create(false)
	state := `{"page":"strength.home","home_layout":"dashboard"}`
	request := func(raw, action string, values map[string]string, version int) wire.ActionResult {
		t.Helper()
		return intakePageResult(t, intakePageHTTP(s, "", action, values, raw, version, "full"))
	}
	legacy := request(`{"page":"strength.home"}`, "", nil, 11)
	for _, fallback := range []wire.ActionResult{
		request(state, "", nil, 5),
		request(state, "", nil, 6),
		request(state, "", nil, 0),
		request(`{"page":"strength.home","home_layout":"unknown"}`, "", nil, 11),
	} {
		if !reflect.DeepEqual(legacy.View, fallback.View) {
			t.Fatal("a client without the opt-in or section keys received a different home")
		}
	}
	home := request(state, "", nil, 11)
	planRows := dashboardSection(t, home.View, "today_plan").Items
	pendingRows := dashboardSection(t, home.View, "pending_workouts").Items
	if planRows[1].Action.ID != "draft:"+plan.Draft || pendingRows[0].Action.ID != "draft:"+pending.Draft {
		t.Fatal("HTTP selected a different draft")
	}
	for _, item := range []wire.Component{planRows[0], planRows[1], pendingRows[0]} {
		if item.Action == nil || item.Action.Push == nil {
			t.Fatal("missing navigation target", item)
		}
		local := request(item.Action.Push.State, "", nil, 11)
		remote := request(home.View.State, item.Action.ID, nil, 11)
		if !reflect.DeepEqual(local.View, remote.View) {
			t.Fatal("push and server action disagree", item.Action)
		}
	}
	overview := request(home.View.State, "overview", nil, 11)
	if strengthState(t, overview).HomeLayout != strengthDashboardLayout {
		t.Fatal("server overview action lost the opt-in")
	}
	exercises := dashboardSection(t, overview.View, "exercises").Items
	if len(exercises) != 1 || exercises[0].Action == nil || exercises[0].Action.Push == nil {
		t.Fatal("exercise library shortcut lost its exercise link", exercises)
	}
	legacyOverview := request(`{"page":"strength.overview"}`, "", nil, 11)
	if slices.ContainsFunc(legacyOverview.View.Sections, func(sec wire.Section) bool { return sec.Key == "exercises" }) {
		t.Fatal("the original overview gained a dashboard-only section key")
	}
	for _, v := range []int{1, 5} {
		res := request(home.View.State, "draft:"+plan.Draft, nil, v)
		for _, sec := range res.View.Sections {
			for _, item := range sec.Items {
				if item.Control != nil || item.Type == wire.ComponentField || item.Action != nil && item.Action.ID != "cancel" {
					t.Fatal("older client received a draft write control", item)
				}
			}
		}
		cancel := request(res.View.State, "cancel", nil, v)
		if !cancel.Pop {
			t.Fatal("older client could not leave the draft")
		}
	}
	for _, action := range []string{"exercise:" + healthIntakeUUID("unknown"), "draft:" + healthIntakeUUID("unknown"), "save", "undo:any", "manage"} {
		if w := intakePageHTTP(s, "", action, nil, state, 11, "full"); w.Code != http.StatusBadRequest {
			t.Fatal("invalid source or target was accepted", action, w.Code)
		}
	}
	edit := request(planRows[1].Action.Push.State, "", nil, 11)
	work := request(edit.View.State, "set:0", map[string]string{"weight_0": "45"}, 11)
	if !request(work.View.State, "cancel", nil, 11).Pop {
		t.Fatal("cancel did not leave the edit page")
	}
	original, err := d.HealthStrengthDraft(ctx, plan.Draft)
	if err != nil || original.Status != "open" || original.Revision != 1 || strings.Contains(string(original.Body), `"weight":45`) {
		t.Fatal("cancel changed the open plan", original, err)
	}
	if !request(work.View.State, "save", nil, 11).Pop {
		t.Fatal("saving draft changes should return to the previous page")
	}
	stale := request(edit.View.State, "save", map[string]string{"weight_0": "30"}, 11)
	if stale.Pop || stale.Toast == "" || strengthState(t, stale).Rev != 2 {
		t.Fatal("a concurrent editor overwrote the saved draft")
	}
	before, err := d.HealthStrengthSets(ctx, assistantwire.StrengthSetFilter{})
	if err != nil || len(before) != 0 {
		t.Fatal("adjusting the plan recorded sets", before, err)
	}
	action := assistantwire.HealthCardAction{Conversation: "training", Key: plan.Card, Version: 2, Action: "save", ClientMsgID: "confirm-plan", Declared: true}
	for range 2 {
		res, err := s.CardAction(ctx, action)
		if err != nil || res.Outcome != "done" {
			t.Fatal("existing confirmation or its retry failed", res, err)
		}
	}
	after := request(state, "", nil, 11)
	if slices.ContainsFunc(after.View.Sections, func(sec wire.Section) bool { return sec.Key == "today_plan" }) {
		t.Fatal("confirmed plan remained on the dashboard")
	}
	recent := dashboardSection(t, after.View, "recent_session").Items
	if len(recent) != 3 || recent[2].Subtitle != "Best working set · 45 kg × 10" || recent[2].Action.Push == nil {
		t.Fatal("confirmed set missing or recorded twice", recent)
	}
	if w := intakePageHTTP(s, "", "draft:"+plan.Draft, nil, state, 11, "full"); w.Code != http.StatusBadRequest {
		t.Fatal("home action reopened a settled draft", w.Code)
	}
	confirmed := request(planRows[1].Action.Push.State, "", nil, 11)
	if len(confirmed.View.Sections) != 1 || confirmed.View.Sections[0].Items[0].Type != wire.ComponentText {
		t.Fatal("a stale push no longer shows the draft's settled status")
	}
	sets, err := d.HealthStrengthSets(ctx, assistantwire.StrengthSetFilter{})
	if err != nil || len(sets) != 1 {
		t.Fatal("confirmation recorded the wrong number of sets", sets, err)
	}
	detail := request(recent[2].Action.Push.State, "", nil, 11)
	request(detail.View.State, "undo:"+sets[0].ID, nil, 11)
	undone := request(state, "", nil, 11)
	if items := dashboardSection(t, undone.View, "recent_session").Items; len(items) != 1 || items[0].Type != wire.ComponentText {
		t.Fatal("undone set remained in the latest session", items)
	}
	discard := assistantwire.HealthCardAction{Conversation: "training", Key: pending.Card, Version: 1, Action: "discard", ClientMsgID: "discard-draft", Declared: true}
	if res, err := s.CardAction(ctx, discard); err != nil || res.Outcome != "done" {
		t.Fatal("existing discard failed", res, err)
	}
	if slices.ContainsFunc(request(state, "", nil, 11).View.Sections, func(sec wire.Section) bool { return sec.Key == "pending_workouts" }) {
		t.Fatal("discarded draft remained pending")
	}
}
