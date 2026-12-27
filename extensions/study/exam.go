package main

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

const maxExamTopics = 8

var errExamInput = errors.New("choose an exam 1 to 28 days away and up to eight exact topics from the study map")

// MissedDue, Later and Unseen partition active cards without a single
// projected attempt. DueLeft may also contain covered cards due again.
type examCoverage struct {
	MissedDue int `json:"missed_scheduled_cards"`
	Later     int `json:"first_due_on_or_after_exam"`
	DueLeft   int `json:"scheduled_due_before_exam"`
}

type examTopic struct {
	examCoverage
	Topic     string `json:"topic"`
	Active    int    `json:"active_cards"`
	Suspended int    `json:"suspended"`
	Covered   int    `json:"distinct_cards_practiced"`
	Answers   int    `json:"answers"`
	Unseen    int    `json:"still_new"`
}

type examScenario struct {
	examCoverage
	seen         map[string]bool
	Answers      int         `json:"answers"`
	OtherAnswers int         `json:"other_topic_answers"`
	Covered      int         `json:"distinct_exam_cards_practiced"`
	Unseen       int         `json:"still_new"`
	Topics       []examTopic `json:"topics"`
}

type examSession struct {
	DueTonight    int `json:"queue_due_before_midnight"`
	Started       int `json:"new_started"`
	AnswerSeconds int `json:"answer_seconds"`
	WaitSeconds   int `json:"waiting_seconds"`
	Answers       int `json:"answers"`
	ExamAnswers   int `json:"exam_answers"`
	FirstPractice int `json:"first_practice_in_plan"`
}

type examDay struct {
	Start      string      `json:"session_start,omitempty"`
	End        string      `json:"session_end,omitempty"`
	Adjustment string      `json:"clock_adjustment,omitempty"`
	Budget     int         `json:"budget_seconds"`
	Date       string      `json:"date"`
	DayOff     bool        `json:"day_off"`
	Usual      examSession `json:"usual"`
	Focused    examSession `json:"focused"`
}

type examPlan struct {
	PracticeLimited bool                `json:"practice_limited,omitempty"`
	Questions       []examQuestion      `json:"practice_questions,omitempty"`
	Now             currentQueue        `json:"current_whole_deck"`
	Assumptions     forecastAssumptions `json:"assumptions"`
	ExamDate        string              `json:"exam_date"`
	Active          int                 `json:"exam_cards"`
	Suspended       int                 `json:"exam_cards_suspended"`
	Usual           examScenario        `json:"usual"`
	Focused         examScenario        `json:"focused"`
	Days            []examDay           `json:"days"`
}

type examDeck struct {
	text     map[string]rehearsalText
	deadline time.Time
	forecastSnapshot
	byCard map[string]int
	topics []examTopic
}

func (a *app) examDeck(ctx context.Context, topics []string, withQuestions bool) (examDeck, error) {
	var d examDeck
	index := make(map[string]int, len(topics))
	for i, topic := range topics {
		if _, ok := index[topic]; ok || topic == "" || cleanTopic(topic) != topic {
			return examDeck{}, errExamInput
		}
		index[topic] = i
		d.topics = append(d.topics, examTopic{Topic: topic})
	}
	d.byCard = map[string]int{}
	if withQuestions {
		d.text = map[string]rehearsalText{}
	}
	s, err := a.captureForecast(ctx, func(card *Card) {
		i, ok := index[topicOf(card)]
		if !ok {
			return
		}
		if card.Suspended {
			d.topics[i].Suspended++
			return
		}
		d.byCard[card.ID] = i
		if withQuestions {
			d.text[card.ID] = textOf(card)
		}
		d.topics[i].Active++
	})
	if err != nil {
		return examDeck{}, err
	}
	for _, row := range d.topics {
		if row.Active+row.Suspended == 0 {
			return examDeck{}, errExamInput
		}
	}
	d.forecastSnapshot = s
	return d, nil
}

func (d examDeck) simulate(ctx context.Context, opt forecastOptions, windows []studyWindow, days []examDay, focused bool) (examScenario, error) {
	input := d.forecastSnapshot
	if focused {
		input.cards = make([]forecastCard, 0, len(d.byCard))
		for _, card := range d.cards {
			if _, ok := d.byCard[card.id]; ok {
				input.cards = append(input.cards, card)
			}
		}
	}
	queue, err := newForecastQueue(ctx, input)
	if err != nil {
		return examScenario{}, err
	}
	out := examScenario{Topics: append([]examTopic(nil), d.topics...)}
	seen := map[string]bool{}
	for i, w := range windows {
		day := &days[i].Usual
		if focused {
			day = &days[i].Focused
		}
		queue.answered = func(id string) {
			topic, inScope := d.byCard[id]
			if !inScope {
				out.OtherAnswers++
				return
			}
			out.Topics[topic].Answers++
			day.ExamAnswers++
			if !seen[id] {
				seen[id] = true
				day.FirstPractice++
				out.Topics[topic].Covered++
				out.Covered++
			}
		}
		allowance := d.configured
		if opt.Limit != nil {
			allowance = *opt.Limit
		}
		if i == 0 {
			allowance = max(0, allowance-d.started)
		}
		row, err := queue.session(ctx, i, w, d.loc, allowance, opt)
		if err != nil {
			return examScenario{}, err
		}
		out.Answers += row.Answers
		day.Answers = row.Answers
		day.DueTonight = row.DueTonight
		day.Started = row.Introduced
		day.AnswerSeconds = row.Active
		day.WaitSeconds = row.Waiting
		if !focused {
			days[i].Start = row.Start
			days[i].End = row.End
			days[i].Adjustment = row.Adjustment
			days[i].Budget = row.Budget
		}
	}
	for _, c := range queue.unseen {
		if i, selected := d.byCard[c.id]; selected {
			out.Unseen++
			out.Topics[i].Unseen++
		}
	}
	for _, c := range queue.scheduled {
		i, selected := d.byCard[c.id]
		if !selected {
			continue
		}
		if c.schedule.Due.Before(d.deadline) {
			out.Topics[i].DueLeft++
			out.DueLeft++
			if !seen[c.id] {
				out.Topics[i].MissedDue++
				out.MissedDue++
			}
		} else if !seen[c.id] {
			out.Topics[i].Later++
			out.Later++
		}
	}
	out.seen = seen
	return out, nil
}

func (a *app) examPlan(ctx context.Context, raw json.RawMessage) (string, error) {
	req, err := parseExam(raw)
	if err != nil {
		return "", err
	}
	d, err := a.examDeck(ctx, req.Topics, req.Rehearse > 0)
	if err != nil {
		return "", err
	}
	day := d.now.In(d.loc)
	first := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, time.UTC)
	exam, err := time.Parse(time.DateOnly, req.ExamDate)
	if err != nil || !exam.After(first) || exam.After(first.AddDate(0, 0, forecastDays)) {
		return "", errExamInput
	}
	spans := spansForDate(exam, d.loc)
	if len(spans) == 0 {
		return "", errExamInput
	}
	d.deadline = spans[0].begin.Add(-spans[0].offset)
	opt := req.forecastOptions
	opt.Days = int(exam.Sub(first) / (24 * time.Hour))
	at := sessionClock(d.forecastSnapshot, opt)
	windows, err := forecastWindows(d.now, d.loc, at, opt)
	if err != nil {
		return "", err
	}
	p := examPlan{ExamDate: req.ExamDate, Active: len(d.byCard)}
	limit := d.configured
	if opt.Limit != nil {
		limit = *opt.Limit
	}
	p.Now = d.current()
	p.Assumptions = forecastAssumptions{AsOf: d.now.In(d.loc).Format(time.RFC3339), Zone: d.loc.String(), Days: opt.Days, At: at,
		Minutes: opt.Minutes, Seconds: opt.Seconds, Rating: ratingKey(opt.Rating), Retention: d.retention, Saved: d.configured, Selected: limit}
	for _, t := range d.topics {
		p.Suspended += t.Suspended
	}
	for _, w := range windows {
		p.Days = append(p.Days, examDay{Date: w.date, DayOff: w.off})
	}
	if p.Usual, err = d.simulate(ctx, opt, windows, p.Days, false); err != nil {
		return "", err
	}
	if p.Focused, err = d.simulate(ctx, opt, windows, p.Days, true); err != nil {
		return "", err
	}
	if req.Rehearse > 0 {
		p.Questions, err = d.rehearse(ctx, p.Usual.seen, req.Rehearse)
		if err != nil {
			return "", err
		}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return p.encode()
}
