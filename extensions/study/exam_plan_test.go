package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func examLearner(t *testing.T) *app {
	t.Helper()
	a := testApp(t, &fakeHub{}, defaults())
	a.cfg.NewPerDay = 1
	a.cfg.RemindAt = "18:00"
	for i, topic := range []string{"Outside", "Geometry", "Geometry", "Physics", "Geometry"} {
		id := "exam-" + string(rune('a'+i))
		a.st.Cards[id] = &Card{ID: id, Created: t0.Add(time.Duration(i-5) * time.Hour),
			Topic: topic, Front: "Question " + id, Back: "Private answer " + id,
			Source: Source{Ref: "Private material"}, Suspended: i == 4}
	}
	return a
}

func TestExamCountsCoverageSeparatelyFromAttempts(t *testing.T) {
	a := examLearner(t)
	before, _ := json.Marshal(a.st)
	raw := json.RawMessage(`{"exam_date":"2026-11-29","topics":["Geometry","Physics"],"minutes":1,"seconds_per_answer":60,"days_off":["2026-11-27"]}`)
	text, err := a.callTool(t.Context(), "study_exam_plan", raw)
	if err != nil {
		t.Fatal(err)
	}
	var p examPlan
	if err := json.Unmarshal([]byte(text), &p); err != nil {
		t.Fatal(err)
	}
	if len(p.Days) != 3 || !p.Days[1].DayOff || p.Days[2].Date != "2026-11-28" || p.ExamDate != "2026-11-29" {
		t.Fatal(p.Days)
	}
	if p.Active != 3 || p.Suspended != 1 || p.Usual.Answers != 2 || p.Usual.OtherAnswers < 1 || p.Focused.OtherAnswers != 0 ||
		p.Focused.Answers != 2 || p.Focused.Covered < 1 || p.Focused.Covered > 2 || p.Focused.Unseen+p.Focused.Covered != 3 {
		t.Fatal(p)
	}
	if p.Usual.Topics[1].Topic != "Physics" || p.Usual.Topics[1].Covered != 0 {
		t.Fatal(p.Usual.Topics)
	}
	after, _ := json.Marshal(a.st)
	if string(before) != string(after) || strings.Contains(text, "Private") || strings.Contains(text, "exam-") || strings.Contains(text, "Outside") || strings.Contains(text, "Question") {
		t.Fatal("the report changed the deck or exposed card content")
	}
}

func TestExamRejectsAmbiguousOrUnboundedRequests(t *testing.T) {
	a := examLearner(t)
	for _, s := range []string{
		`{}`, `{"exam_date":"2026-11-26","topics":["Geometry"]}`,
		`{"exam_date":"2026-12-25","topics":["Geometry"]}`, `{"exam_date":"2026-11-31","topics":["Geometry"]}`,
		`{"exam_date":"2026-11-27","topics":["Geometry","Geometry"]}`, `{"exam_date":"2026-11-27","topics":["Unknown"]}`,
		`{"exam_date":"2026-11-27","topics":["Geometry"],"days_off":["2026-11-27"]}`,
		`{"exam_date":"2026-11-27","topics":["Geometry"],"minutes":1,"minutes":2}`,
		`{"exam_date":"2026-11-27","topics":["Geometry"],"seconds_per_answer":0}`,
		`{"exam_date":"2026-11-27","topics":["Geometry"],"rating":"sure"}`,
		`{"exam_date":"2026-11-27","topics":["Geometry"],"new_per_day":201}`,
		`{"exam_date":"2026-11-27","topics":["Geometry"],"days":5}`,
		`{"exam_date":"2026-11-27","topics":["Geometry"],"compare_limits":[2]}`,
		`{"exam_date":"2026-11-27","topics":["Geometry"],"session_time":"25:61"}`,
		`{"exam_date":"2026-11-27","topics":["Geometry"],"rehearse":11}`,
		`{"exam_date":"2026-11-27","topics":["Geometry"],"rehearse":null}`,
		`{"exam_date":"2026-11-27","Topics":["Geometry"]}`, `{"exam_date":"2026-11-27","topics":["Physics"]} {}`,
	} {
		if text, err := a.callTool(t.Context(), "study_exam_plan", json.RawMessage(s)); err == nil || text != "" {
			t.Fatalf("accepted %s", s)
		}
	}
}

func TestExamAccountsForWholeDeckStartsAndAdditionalTime(t *testing.T) {
	a := examLearner(t)
	a.st.Reviews = []Review{{Card: "already reviewed", WasNew: true, At: t0.Add(-time.Minute)}}
	call := func(raw string) examPlan {
		t.Helper()
		text, err := a.callTool(t.Context(), "study_exam_plan", json.RawMessage(raw))
		if err != nil {
			t.Fatal(err)
		}
		var plan examPlan
		if err := json.Unmarshal([]byte(text), &plan); err != nil {
			t.Fatal(err)
		}
		return plan
	}
	p := call(`{"exam_date":"2026-11-27","topics":["Geometry"]}`)
	if p.Now.Started != 1 || p.Focused.Covered != 0 || p.Focused.Unseen != 2 || p.Assumptions.Minutes != 20 || p.Assumptions.Seconds != 30 {
		t.Fatal(p)
	}
	more := call(`{"exam_date":"2026-11-27","topics":["Geometry"],"rating":"again","new_per_day":2,"minutes":5,"session_time":"08:00"}`)
	if more.Focused.Covered != 1 || more.Focused.Answers <= 1 || more.Focused.Unseen != 1 || more.Usual.Covered != 0 ||
		more.Assumptions.Selected != 2 || more.Assumptions.Saved != 1 || !strings.Contains(more.Days[0].Start, "17:00:00") {
		t.Fatal(more)
	}
	if a.cfg.NewPerDay != 1 || len(a.st.Reviews) != 1 {
		t.Fatal("rehearsal changed the daily limit or review log")
	}
}

func TestExamSeparatesMissedWorkFromLaterDueCards(t *testing.T) {
	a := examLearner(t)
	a.loc = time.UTC
	a.st.Cards = map[string]*Card{}
	for _, c := range []*Card{
		dueCard("due", t0.Add(-time.Hour)),
		dueCard("later", t0.Add(13*time.Hour)),
		dueCard("exam", time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC)),
		freshCard("new", t0),
	} {
		c.Topic = "Geometry"
		a.st.Cards[c.ID] = c
	}
	text, err := a.callTool(t.Context(), "study_exam_plan", json.RawMessage(`{"topics":["Geometry"],"exam_date":"2026-11-27","minutes":1,"seconds_per_answer":60}`))
	if err != nil {
		t.Fatal(err)
	}
	var p examPlan
	if err := json.Unmarshal([]byte(text), &p); err != nil {
		t.Fatal(err)
	}
	if p.Usual.Covered != 1 || p.Usual.Unseen != 1 || p.Usual.MissedDue != 1 || p.Usual.Later != 1 || p.Usual.DueLeft != 1 ||
		p.Usual.Topics[0].Unseen != 1 || p.Usual.Topics[0].MissedDue != 1 || p.Usual.Topics[0].Later != 1 || p.Usual.Topics[0].DueLeft != 1 {
		t.Fatal(p.Usual)
	}
	if p.Focused.Answers != 1 || p.Focused.Covered != 1 || p.Days[0].Focused.DueTonight != 1 {
		t.Fatal(p)
	}
}

func TestExamSkipsLostCalendarDatesAndHonorsSessionAdjustments(t *testing.T) {
	a := examLearner(t)
	a.loc, _ = time.LoadLocation("America/New_York")
	a.now = func() time.Time { return time.Date(2027, 3, 13, 19, 0, 0, 0, a.loc) }
	raw := json.RawMessage(`{"topics":["Physics"],"exam_date":"2027-03-15","session_time":"02:30","days_off":["2027-03-13"]}`)
	text, err := a.callTool(t.Context(), "study_exam_plan", raw)
	var p examPlan
	if err != nil || json.Unmarshal([]byte(text), &p) != nil || len(p.Days) != 2 || !p.Days[0].DayOff || p.Days[1].Adjustment == "" || !strings.Contains(p.Days[1].Start, "T03:00:00") {
		t.Fatal(err, p.Days)
	}
	a.loc, _ = time.LoadLocation("Pacific/Apia")
	a.now = func() time.Time { return time.Date(2011, 12, 29, 12, 0, 0, 0, a.loc) }
	if _, err := a.callTool(t.Context(), "study_exam_plan", json.RawMessage(`{"topics":["Physics"],"exam_date":"2011-12-30"}`)); err == nil {
		t.Fatal("exam on a nonexistent day")
	}
}

func TestExamWholeDeckMatchesDailyForecastAndPartitionsEveryTopic(t *testing.T) {
	for _, rating := range []string{"again", "hard", "good", "easy"} {
		t.Run(rating, func(t *testing.T) {
			a := examLearner(t)
			for i, topic := range []string{"Outside", "Physics", "Geometry", "Physics", "Geometry", "Other"} {
				card := dueCard(string(rune('k'+i)), t0.Add(time.Duration(i-2)*24*time.Hour))
				card.Topic = topic
				a.st.Cards[card.ID] = card
			}
			opts := `"rating":"` + rating + `","minutes":7,"seconds_per_answer":45,"days_off":["2026-11-28"],"new_per_day":2`
			plan := readExam(t, a, `{"topics":["Geometry","Physics"],"exam_date":"2026-12-01",`+opts+`}`)
			raw, err := a.callTool(t.Context(), "study_forecast", json.RawMessage(`{"days":5,`+opts+`}`))
			if err != nil {
				t.Fatal(err)
			}
			var ref forecastReport
			if err := json.Unmarshal([]byte(raw), &ref); err != nil {
				t.Fatal(err)
			}
			if plan.Assumptions != ref.Assumptions || plan.Now != ref.Now || len(plan.Days) != len(ref.Days) {
				t.Fatal("queue or time basis differs")
			}
			for i, day := range plan.Days {
				expected := ref.Days[i]
				if day.Date != expected.Date || day.Start != expected.Start || day.Usual.Answers != expected.Answers ||
					day.Usual.DueTonight != expected.DueTonight || day.Usual.Started != expected.Introduced ||
					day.Usual.AnswerSeconds != expected.Active || day.Usual.WaitSeconds != expected.Waiting {
					t.Fatal(day, expected)
				}
			}
			for _, scenario := range []examScenario{plan.Usual, plan.Focused} {
				var attempts, covered, active, suspended, newCards, missed, later, due int
				for _, topic := range scenario.Topics {
					if topic.Active != topic.Covered+topic.Unseen+topic.Later+topic.MissedDue || topic.Answers < topic.Covered {
						t.Fatal(topic)
					}
					attempts += topic.Answers
					covered += topic.Covered
					active += topic.Active
					suspended += topic.Suspended
					newCards += topic.Unseen
					missed += topic.MissedDue
					later += topic.Later
					due += topic.DueLeft
				}
				if attempts+scenario.OtherAnswers != scenario.Answers || covered != scenario.Covered || active != plan.Active || suspended != plan.Suspended ||
					newCards != scenario.Unseen || missed != scenario.MissedDue || later != scenario.Later || due != scenario.DueLeft {
					t.Fatal(scenario)
				}
			}
		})
	}
}

func TestExamZeroAvailableTimeMakesNoPracticeClaim(t *testing.T) {
	a := examLearner(t)
	a.loc = time.UTC
	a.now = func() time.Time { return time.Date(2026, 11, 26, 23, 59, 30, 0, time.UTC) }
	for _, raw := range []string{
		`{"topics":["Geometry"],"exam_date":"2026-11-27","seconds_per_answer":30}`,
		`{"topics":["Geometry"],"exam_date":"2026-11-27","days_off":["2026-11-26"]}`,
	} {
		p := readExam(t, a, raw)
		if p.Usual.Answers != 0 || p.Focused.Covered != 0 || p.Focused.Unseen != 2 || p.Suspended != 1 || p.Days[0].Focused.Started != 0 {
			t.Fatal(p)
		}
	}
	for _, card := range a.st.Cards {
		card.Suspended = true
	}
	p := readExam(t, a, `{"topics":["Geometry"],"exam_date":"2026-11-27","rehearse":4}`)
	if p.Suspended != 3 || p.Active != 0 || len(p.Questions) != 0 {
		t.Fatal(p)
	}
}
