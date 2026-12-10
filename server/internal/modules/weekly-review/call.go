package weeklyreview

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/prompts"
)

// The meeting's call (docs/assistant/weekly-review.md "The call", #19127): at the time the owner booked, Persona calls
// their iPhone and walks them through the review. Five minutes before, a quiet push says the call is coming. At the
// time, the call rings; with notifications only, inside quiet hours, during another call or with no iPhone to ring, a
// push says the time has come instead. A call nobody answered (or the owner declined) is not rung again: one push
// offers Call me now, another time or the document. Once the call ends, the meeting's to-do is done. What the clock did
// is kept for the review and the booked time it acted on, so moving the to-do starts afresh.

const (
	// meetingJob is the meeting's clock: a loop of its own, so a review being prepared never makes a call late.
	meetingJob = "weekly-review-meeting"
	// clockTick is how often the clock looks.
	clockTick = 15 * time.Second
	// remindBefore is when the quiet reminder goes before the booked time.
	remindBefore = 5 * time.Minute
	// ringLate is how late the clock may still ring (the manager was down at the time); later in the meeting's slot a
	// push says the time has come instead, and after the slot nothing is sent.
	ringLate = 10 * time.Minute
	// ringAttemptTimeout gives an admitted call time to open its conversation and receive the Hub's ring receipt.
	ringAttemptTimeout = time.Minute
	// briefMax bounds the review in the call conversation's first message (bytes).
	briefMax = 16000
	// briefItemMax bounds one line of a page in it (runes).
	briefItemMax = 300
)

var (
	errNotBooked     = errors.New("the review has no meeting booked")
	errCallOn        = errors.New("a call about the review rings or is on")
	errCallQuiet     = errors.New("inside the quiet hours")
	errCallNotRinged = errors.New("no iPhone took the call, or another call is on")
)

// meetingRecord is what the clock did about the newest review's booked time (the module's meeting record).
type meetingRecord struct {
	Review assistantwire.WeeklyReviewID `json:"review"`
	// At is the booked time it acted on, as the review shows it (RFC 3339).
	At       string                     `json:"at"`
	Reminded bool                       `json:"reminded,omitempty"`
	Call     assistantwire.UrgentCallID `json:"call,omitempty"`
	// State is what came of the time: "" until it came.
	State assistantwire.WeeklyReviewMeetingCall `json:"state,omitempty"`
}

// on: a call about it rings or is on.
func (rec meetingRecord) on() bool {
	return rec.State == assistantwire.WeeklyReviewMeetingCallRinging || rec.State == assistantwire.WeeklyReviewMeetingCallAnswered
}

func reviewLink(id assistantwire.WeeklyReviewID) string { return "/reviews/" + string(id) }

// meetingLoop is the clock's loop (modapi.Host.AddBackgroundJob).
func (s *service) meetingLoop(ctx context.Context) error {
	if s.port == nil {
		return nil
	}
	t := time.NewTicker(clockTick)
	defer t.Stop()
	for ctx.Err() == nil {
		s.meetingClock(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
	return nil
}

// booked is the newest review while its meeting is booked, with the meeting's to-do as it is now (it may be done
// already); false when there is none, or the to-do is gone or no longer timed.
func (s *service) booked(ctx context.Context) (assistantwire.WeeklyReview, modapi.WeeklyReviewTodo, bool, error) {
	var r assistantwire.WeeklyReview
	idx, err := s.records().list(ctx)
	if err != nil || len(idx.Reviews) == 0 {
		return r, modapi.WeeklyReviewTodo{}, false, err
	}
	r, found, err := s.records().review(ctx, idx.Reviews[0].ID)
	if err != nil || !found || r.State != assistantwire.WeeklyReviewStateReady || r.Meeting == nil ||
		r.Meeting.State != assistantwire.WeeklyReviewMeetingStateBooked {
		return r, modapi.WeeklyReviewTodo{}, false, err
	}
	todos, err := s.port.Todos(ctx)
	if err != nil {
		return r, modapi.WeeklyReviewTodo{}, false, err
	}
	t, ok := todoOf(todos, r.Meeting.TodoID)
	if !ok || t.State == modapi.WeeklyReviewTodoCancelled || t.Due.IsZero() {
		return r, t, false, nil
	}
	return r, t, true, nil
}

// recordFor is the meeting record for review r booked at at: the one kept when it is about them, else a new one.
func (s *service) recordFor(ctx context.Context, r assistantwire.WeeklyReview, at string) (meetingRecord, error) {
	rec, err := s.records().meeting(ctx)
	if err != nil {
		return rec, err
	}
	if rec.Review != r.ID || rec.At != at {
		rec = meetingRecord{Review: r.ID, At: at}
	}
	return rec, nil
}

// meetingClock does what is due for the newest review's booked meeting: the reminder, the call (or the push instead),
// and, while a call rings or is on, what came of it.
func (s *service) meetingClock(ctx context.Context) {
	s.callMu.Lock()
	defer s.callMu.Unlock()
	if ctx.Err() != nil {
		return
	}
	r, t, ok, err := s.booked(ctx)
	if err != nil {
		s.logf("meeting: %v", err)
		return
	}
	if !ok {
		return
	}
	loc := s.port.Location(ctx)
	rec, err := s.recordFor(ctx, r, stamp(t.Due, loc))
	if err != nil {
		s.logf("meeting: read its record: %v", err)
		return
	}
	before, now := rec, s.now()
	switch {
	case rec.on():
		s.follow(ctx, r, &rec)
	case rec.State != "": // the time came and went
	case t.State != modapi.WeeklyReviewTodoOpen: // the owner ticked the meeting off before its time
	case !now.Before(t.Due) && now.Before(t.Due.Add(ringLate)):
		s.ringMeeting(ctx, r, &rec)
	case !now.Before(t.Due.Add(ringLate)) && now.Before(t.Due.Add(meetingDuration())):
		s.timeHasCome(ctx, r, &rec, true)
	case !rec.Reminded && !now.Before(t.Due.Add(-remindBefore)) && now.Before(t.Due):
		s.remind(ctx, r, &rec)
	}
	if rec != before {
		// Keep the receipt of an in-flight ring so re-enabling does not ring the same meeting again.
		writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
		defer cancel()
		if err := s.records().putMeeting(writeCtx, rec); err != nil {
			s.logf("meeting: keep its record: %v", err)
		}
	}
}

// weekOf is the review's week number, as its title says it.
func (s *service) weekOf(r assistantwire.WeeklyReview, loc *time.Location) int {
	end, err := time.Parse(time.RFC3339, r.To)
	if err != nil {
		return 0
	}
	_, _, _, week := windowAt(end, loc)
	return week
}

// push sends one push about review r; a failure is logged (the clock does not send it again).
func (s *service) push(ctx context.Context, r assistantwire.WeeklyReview, key, title, body string, alert bool) {
	err := s.port.Push(ctx, modapi.WeeklyReviewPush{Title: title, Body: body, Link: reviewLink(r.ID), Key: key + ":" + string(r.ID), Alert: alert})
	if err != nil {
		s.logf("meeting: push %s for %s: %v", key, r.ID, err)
	}
}

// remind is the quiet push five minutes before the booked time.
func (s *service) remind(ctx context.Context, r assistantwire.WeeklyReview, rec *meetingRecord) {
	l, loc := s.lang(ctx), s.port.Location(ctx)
	key := "weekly-review.remind_title"
	if settingsOf(s.port.Setting(ctx)).Call == assistantwire.WeeklyReviewCallModeRing {
		key = "weekly-review.remind_call_title"
	}
	s.push(ctx, r, "remind:"+rec.At, i18n.T(l, key, i18n.Args{"week": s.weekOf(r, loc)}), i18n.T(l, "weekly-review.remind_push_body"), false)
	rec.Reminded = true
}

// timeHasCome tells the owner the booked time has come when no call rings: with a sound, unless it is inside quiet
// hours.
func (s *service) timeHasCome(ctx context.Context, r assistantwire.WeeklyReview, rec *meetingRecord, alert bool) {
	l, loc := s.lang(ctx), s.port.Location(ctx)
	if alert && s.quietNow(ctx, loc) {
		alert = false
	}
	s.push(ctx, r, "time:"+rec.At, i18n.T(l, "weekly-review.time_push_title", i18n.Args{"week": s.weekOf(r, loc)}),
		i18n.T(l, "weekly-review.time_push_body"), alert)
	rec.State = assistantwire.WeeklyReviewMeetingCallNotified
}

// ringMeeting rings for review r's booked meeting, or tells the owner the time has come when it may not ring: they
// chose notifications only, it is inside the to-dos' or the calls' quiet hours, another call is on, or no iPhone took
// it.
func (s *service) ringMeeting(ctx context.Context, r assistantwire.WeeklyReview, rec *meetingRecord) {
	mode := settingsOf(s.port.Setting(ctx)).Call
	if ctx.Err() != nil {
		return
	}
	if mode != assistantwire.WeeklyReviewCallModeRing {
		s.timeHasCome(ctx, r, rec, true)
		return
	}
	// The Hub can take a ring before replying. Join the admitted call through its receipt on disable.
	ringCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ringAttemptTimeout)
	defer cancel()
	res, err := s.call(ringCtx, r)
	switch {
	case res.ID != "":
		rec.Call, rec.State = res.ID, assistantwire.WeeklyReviewMeetingCallRinging
	case ctx.Err() != nil:
	case err != nil:
		s.logf("meeting: call for %s: %v", r.ID, err)
		s.timeHasCome(ctx, r, rec, true)
	default:
		s.timeHasCome(ctx, r, rec, !res.Quiet)
	}
}

// call has the core ring for review r now, unless it is inside the to-dos' quiet hours (Quiet).
func (s *service) call(ctx context.Context, r assistantwire.WeeklyReview) (modapi.WeeklyReviewCallResult, error) {
	l, loc := s.lang(ctx), s.port.Location(ctx)
	if s.quietNow(ctx, loc) {
		return modapi.WeeklyReviewCallResult{Quiet: true}, nil
	}
	week := s.weekOf(r, loc)
	return s.port.CallMeeting(ctx, modapi.WeeklyReviewCall{Review: r.ID, Title: i18n.T(l, "weekly-review.call_title"),
		Topic: i18n.T(l, "weekly-review.call_topic", i18n.Args{"week": week}), Brief: s.brief(l, s.port.AssistantName(ctx), loc, r)})
}

// quietNow says whether the current time in loc falls inside the owner's configured quiet hours.
func (s *service) quietNow(ctx context.Context, loc *time.Location) bool {
	start, end, ok := s.port.QuietHours(ctx)
	return ok && inQuiet(s.now().In(loc), start, end)
}

// inQuiet says whether at falls in the quiet hours [start, end) (minutes after local midnight; start after end spans
// midnight; equal bounds are no quiet hours, as overlapsQuiet and the hub read them).
func inQuiet(at time.Time, start, end int) bool {
	start, end = ((start%1440)+1440)%1440, ((end%1440)+1440)%1440
	if start == end {
		return false
	}
	m := at.Hour()*60 + at.Minute()
	if start < end {
		return m >= start && m < end
	}
	return m >= start || m < end
}

// follow reads what came of the call that rings or is on: a missed one is pushed once (Call me now, another time or
// the document); an ended one finishes the meeting's to-do.
func (s *service) follow(ctx context.Context, r assistantwire.WeeklyReview, rec *meetingRecord) {
	state, found, err := s.port.MeetingCall(ctx, rec.Call)
	if err != nil {
		s.logf("meeting: read call %s: %v", rec.Call, err)
		return
	}
	if !found {
		state = assistantwire.WeeklyReviewMeetingCallMissed
	}
	if state == rec.State {
		return
	}
	switch state {
	case assistantwire.WeeklyReviewMeetingCallMissed:
		l, loc := s.lang(ctx), s.port.Location(ctx)
		s.push(ctx, r, "missed:"+rec.At, i18n.T(l, "weekly-review.missed_push_title", i18n.Args{"week": s.weekOf(r, loc)}),
			i18n.T(l, "weekly-review.missed_push_body"), true)
	case assistantwire.WeeklyReviewMeetingCallEnded:
		if err := s.port.FinishMeeting(ctx, r.Meeting.TodoID); err != nil {
			s.logf("meeting: finish its to-do: %v", err)
			return // the next tick tries again
		}
	}
	rec.State = state
}

// callNow rings at once for review id's booked meeting (Call me now): after a missed call or a push, or before the
// time. Not while a call about it rings or is on.
func (s *service) callNow(ctx context.Context, id assistantwire.WeeklyReviewID) error {
	s.callMu.Lock()
	defer s.callMu.Unlock()
	r, t, ok, err := s.booked(ctx)
	if err != nil {
		return err
	}
	if !ok || r.ID != id || t.State != modapi.WeeklyReviewTodoOpen {
		return errNotBooked
	}
	rec, err := s.recordFor(ctx, r, stamp(t.Due, s.port.Location(ctx)))
	if err != nil {
		return err
	}
	if rec.on() {
		before := rec
		s.follow(ctx, r, &rec)
		if rec != before {
			if err := s.records().putMeeting(ctx, rec); err != nil {
				return err
			}
		}
		if rec.on() {
			return errCallOn
		}
	}
	if rec.State == assistantwire.WeeklyReviewMeetingCallEnded {
		return errNotBooked
	}
	res, err := s.call(ctx, r)
	switch {
	case err != nil:
		return err
	case res.Quiet:
		return errCallQuiet
	case res.ID == "":
		return errCallNotRinged
	}
	rec.Call, rec.State, rec.Reminded = res.ID, assistantwire.WeeklyReviewMeetingCallRinging, true
	return s.records().putMeeting(ctx, rec)
}

// callState is what came of the booked time's call for review r booked at at, as clients read it ("" before it came).
func (s *service) callState(ctx context.Context, r assistantwire.WeeklyReview, at string) assistantwire.WeeklyReviewMeetingCall {
	rec, err := s.records().meeting(ctx)
	if err != nil || rec.Review != r.ID || rec.At != at {
		return ""
	}
	if rec.on() {
		// The clock looks every few seconds; a client reads the call as it is.
		if state, found, err := s.port.MeetingCall(ctx, rec.Call); err == nil && found {
			return state
		}
	}
	return rec.State
}

// brief is the call conversation's first message: the review as the call walks through it, in the owner's language;
// name is what the owner calls the assistant ("" is Persona).
func (s *service) brief(l i18n.Lang, name string, loc *time.Location, r assistantwire.WeeklyReview) string {
	period := ""
	from, err1 := time.Parse(time.RFC3339, r.From)
	to, err2 := time.Parse(time.RFC3339, r.To)
	if err1 == nil && err2 == nil {
		period = from.In(loc).Format(time.DateOnly) + " – " + to.Add(-time.Nanosecond).In(loc).Format(time.DateOnly)
	}
	in := prompts.WeeklyReviewMeetingBrief{Language: languageName(l), Assistant: name, Title: r.Title, Period: period}
	size := 0
	for _, p := range r.Pages {
		page := prompts.WeeklyReviewMeetingBriefPage{Title: p.Title, Lead: p.Lead, Script: p.Script}
		for _, it := range p.Items {
			line := it.Text
			if it.Detail != "" {
				line += ": " + it.Detail
			}
			page.Items = append(page.Items, clip(strings.Join(strings.Fields(line), " "), briefItemMax))
		}
		n := len(page.Title) + len(page.Lead) + len(page.Script)
		for _, it := range page.Items {
			n += len(it)
		}
		if size+n > briefMax {
			break // the pages that fit: the call walks the rest from the phone's copy
		}
		size += n
		in.Pages = append(in.Pages, page)
	}
	return prompts.RenderWeeklyReviewMeetingBrief(in)
}
