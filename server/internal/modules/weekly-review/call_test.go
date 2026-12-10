package weeklyreview

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
)

// bookedWeek is meetingWeek with the meeting booked for Saturday 2026-12-05 10:00 and a clock the test moves.
func bookedWeek(t *testing.T) (*service, *fakePort, func(day, hour, minute int)) {
	t.Helper()
	s, port, loc := meetingWeek(t)
	if _, err := s.pick(context.Background(), "2026-W49", assistantwire.WeeklyReviewMeetingPick{
		Choice: assistantwire.WeeklyReviewMeetingChoiceSlot, At: "2026-12-05T10:00:00+08:00"}); err != nil {
		t.Fatal(err)
	}
	now := s.now()
	s.now = func() time.Time { return now }
	return s, port, func(day, hour, minute int) { now = time.Date(2026, 12, day, hour, minute, 0, 0, loc) }
}

// callOf is the booked meeting's call as a client reads it.
func callOf(t *testing.T, s *service) assistantwire.WeeklyReviewMeetingCall {
	t.Helper()
	m := read(t, s, "2026-W49").Meeting
	if m == nil || m.State != assistantwire.WeeklyReviewMeetingStateBooked {
		t.Fatalf("meeting %+v", m)
	}
	return m.Call
}

type cancelledRingPort struct {
	*fakePort
	cancel context.CancelFunc
}

func (p cancelledRingPort) CallMeeting(ctx context.Context, call modapi.WeeklyReviewCall) (modapi.WeeklyReviewCallResult, error) {
	res, err := p.fakePort.CallMeeting(ctx, call)
	p.cancel()
	if ctx.Err() != nil {
		return modapi.WeeklyReviewCallResult{}, ctx.Err()
	}
	return res, err
}

func (p cancelledRingPort) Save(ctx context.Context, key string, raw json.RawMessage) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return p.fakePort.Save(ctx, key, raw)
}

func TestCancelledMeetingClockKeepsAnAcknowledgedRing(t *testing.T) {
	s, port, at := bookedWeek(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s.port = cancelledRingPort{port, cancel}
	at(5, 10, 0)
	s.meetingClock(ctx)
	if got := callOf(t, s); got != assistantwire.WeeklyReviewMeetingCallRinging {
		t.Fatalf("call receipt after cancellation = %q", got)
	}
	s.meetingClock(t.Context())
	if len(port.callAsks) != 1 {
		t.Fatalf("resuming the clock rang for the same meeting again: %d calls", len(port.callAsks))
	}
}

// TestMeetingCall: five minutes before the booked time a quiet push says Persona will call; at the time the call rings
// once, about the review, with the review as its conversation's first message; a missed call is pushed once and never
// rung again; Call me now rings it, not twice at a time; the call's end finishes the meeting's to-do; and moving the
// to-do starts afresh.
func TestMeetingCall(t *testing.T) {
	ctx := context.Background()
	s, port, at := bookedWeek(t)
	tick := func(day, hour, minute int) {
		at(day, hour, minute)
		s.meetingClock(ctx)
	}

	tick(5, 9, 54)
	if len(port.sent) != 0 || callOf(t, s) != "" {
		t.Fatalf("early: %+v", port.sent)
	}
	tick(5, 9, 55)
	tick(5, 9, 57)
	if len(port.sent) != 1 || port.sent[0].Alert || port.sent[0].Link != "/reviews/2026-W49" ||
		port.sent[0].Title != "Persona calls in 5 minutes: week 49 review" || len(port.callAsks) != 0 {
		t.Fatalf("reminder %+v", port.sent)
	}

	tick(5, 10, 0)
	tick(5, 10, 1)
	if len(port.callAsks) != 1 {
		t.Fatalf("rang %d times", len(port.callAsks))
	}
	ask := port.callAsks[0]
	if ask.Review != "2026-W49" || ask.Title != "Weekly review meeting" || ask.Topic != "Week 49 review meeting" ||
		!strings.Contains(ask.Brief, "Week 49 review") || !strings.Contains(ask.Brief, "weekly review meeting") {
		t.Fatalf("asked %+v", ask)
	}
	if got := callOf(t, s); got != assistantwire.WeeklyReviewMeetingCallRinging {
		t.Fatalf("while it rings: %q", got)
	}

	// Nobody answered: one push with a sound, no second ring.
	port.setCall("call_1", assistantwire.WeeklyReviewMeetingCallMissed)
	tick(5, 10, 2)
	tick(5, 10, 3)
	if len(port.sent) != 2 || !port.sent[1].Alert || port.sent[1].Title != "Missed call: week 49 review meeting" ||
		port.sent[1].Key == port.sent[0].Key || len(port.callAsks) != 1 || callOf(t, s) != assistantwire.WeeklyReviewMeetingCallMissed {
		t.Fatalf("missed: sent %+v, asked %d", port.sent, len(port.callAsks))
	}

	// Call me now: it rings again, once at a time.
	r, err := s.pick(ctx, "2026-W49", assistantwire.WeeklyReviewMeetingPick{Choice: assistantwire.WeeklyReviewMeetingChoiceCall})
	if err != nil || r.Meeting.Call != assistantwire.WeeklyReviewMeetingCallRinging || len(port.callAsks) != 2 {
		t.Fatalf("call now: %+v %v", r.Meeting, err)
	}
	if _, err := s.pick(ctx, "2026-W49", assistantwire.WeeklyReviewMeetingPick{Choice: assistantwire.WeeklyReviewMeetingChoiceCall}); !errors.Is(err, errCallOn) {
		t.Fatalf("call now while it rings: %v", err)
	}

	// Answered, then ended: the meeting's to-do is done, the meeting stays booked at its time.
	port.setCall("call_2", assistantwire.WeeklyReviewMeetingCallAnswered)
	tick(5, 10, 4)
	if callOf(t, s) != assistantwire.WeeklyReviewMeetingCallAnswered || len(port.finished) != 0 {
		t.Fatalf("answered: %q %v", callOf(t, s), port.finished)
	}
	port.setCall("call_2", assistantwire.WeeklyReviewMeetingCallEnded)
	tick(5, 10, 12)
	todo := read(t, s, "2026-W49").Meeting.TodoID
	if done, _ := port.todo(todo); done.State != modapi.WeeklyReviewTodoDone || len(port.finished) != 1 ||
		callOf(t, s) != assistantwire.WeeklyReviewMeetingCallEnded || len(port.sent) != 2 {
		t.Fatalf("ended: %+v %v, sent %+v", done, port.finished, port.sent)
	}
	if _, err := s.pick(ctx, "2026-W49", assistantwire.WeeklyReviewMeetingPick{Choice: assistantwire.WeeklyReviewMeetingChoiceCall}); !errors.Is(err, errNotBooked) {
		t.Fatalf("call now after the meeting was held: %v", err)
	}

	// Booked again (a new to-do, since that one is done): the new time starts afresh and rings at its time.
	if _, err := s.pick(ctx, "2026-W49", assistantwire.WeeklyReviewMeetingPick{Choice: assistantwire.WeeklyReviewMeetingChoiceSlot,
		At: "2026-12-06T10:00:00+08:00"}); err != nil {
		t.Fatal(err)
	}
	if got := callOf(t, s); got != "" {
		t.Fatalf("the new time says %q", got)
	}
	tick(6, 10, 0)
	if len(port.callAsks) != 3 {
		t.Fatalf("the new time rang %d", len(port.callAsks))
	}
}

// TestMeetingCallWithoutRinging: with notifications only, a push with a sound says the time has come; inside quiet
// hours (the to-dos' or the calls') it is quiet; with no iPhone to ring it sounds; a clock that comes late pushes
// instead of ringing and, after the meeting's slot, sends nothing; a meeting ticked off before its time is left alone.
func TestMeetingCallWithoutRinging(t *testing.T) {
	ctx := context.Background()
	notify := `{"enabled":false,"weekday":5,"time":"17:00","call":"notify","sources":{}}`
	for _, c := range []struct {
		name     string
		set      func(*fakePort)
		minute   int
		reminder string
		pushed   string // "" none
		alert    bool
		asked    int
	}{
		{"notifications only", func(p *fakePort) { p.setting = []byte(notify) }, 0,
			"In 5 minutes: week 49 review meeting", "Time for your week 49 review meeting", true, 0},
		{"notifications only inside quiet hours", func(p *fakePort) { p.setting = []byte(notify); p.quiet, p.quietOn = [2]int{9*60 + 58, 11 * 60}, true }, 0,
			"In 5 minutes: week 49 review meeting", "Time for your week 49 review meeting", false, 0},
		{"the to-dos' quiet hours", func(p *fakePort) { p.quiet, p.quietOn = [2]int{9*60 + 58, 11 * 60}, true }, 0,
			"Persona calls in 5 minutes: week 49 review", "Time for your week 49 review meeting", false, 0},
		{"quiet hours with equal bounds are none", func(p *fakePort) { p.quiet, p.quietOn = [2]int{10 * 60, 10 * 60}, true }, 0,
			"Persona calls in 5 minutes: week 49 review", "", false, 1},
		{"the calls' quiet hours", func(p *fakePort) { p.callQuiet = true }, 0,
			"Persona calls in 5 minutes: week 49 review", "Time for your week 49 review meeting", false, 1},
		{"no iPhone took it", func(p *fakePort) { p.callNone = true }, 0,
			"Persona calls in 5 minutes: week 49 review", "Time for your week 49 review meeting", true, 1},
		{"the core failed", func(p *fakePort) { p.callErr = errors.New("store down") }, 0,
			"Persona calls in 5 minutes: week 49 review", "Time for your week 49 review meeting", true, 1},
		{"late", func(*fakePort) {}, 12, "", "Time for your week 49 review meeting", true, 0},
		{"late inside quiet hours", func(p *fakePort) { p.quiet, p.quietOn = [2]int{9*60 + 58, 11 * 60}, true }, 12,
			"", "Time for your week 49 review meeting", false, 0},
		{"after the slot", func(*fakePort) {}, 31, "", "", false, 0},
		{"ticked off", func(p *fakePort) { p.todos[0].State = modapi.WeeklyReviewTodoDone }, 0, "", "", false, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, port, at := bookedWeek(t)
			c.set(port)
			if c.minute == 0 {
				at(5, 9, 56)
				s.meetingClock(ctx)
			}
			at(5, 10, c.minute)
			s.meetingClock(ctx)
			s.meetingClock(ctx)
			var want []string
			if c.reminder != "" {
				want = append(want, c.reminder)
			}
			if c.pushed != "" {
				want = append(want, c.pushed)
			}
			if len(port.sent) != len(want) || len(port.callAsks) != c.asked {
				t.Fatalf("sent %+v, asked %d", port.sent, len(port.callAsks))
			}
			for i, w := range want {
				if port.sent[i].Title != w {
					t.Fatalf("push %d %q, want %q", i, port.sent[i].Title, w)
				}
			}
			if c.pushed != "" {
				last := port.sent[len(port.sent)-1]
				if last.Alert != c.alert || callOf(t, s) != assistantwire.WeeklyReviewMeetingCallNotified {
					t.Fatalf("pushed %+v, call %q", last, callOf(t, s))
				}
			}
		})
	}
}

// TestCallNowRefused: Call me now needs a booked, open meeting on the newest review, and says why it could not ring.
func TestCallNowRefused(t *testing.T) {
	ctx := context.Background()
	callNow := func(s *service) error {
		_, err := s.pick(ctx, "2026-W49", assistantwire.WeeklyReviewMeetingPick{Choice: assistantwire.WeeklyReviewMeetingChoiceCall})
		return err
	}
	s, _, _ := meetingWeek(t)
	if err := callNow(s); !errors.Is(err, errNotBooked) {
		t.Fatalf("not booked: %v", err)
	}
	if _, err := s.pick(ctx, "2026-W48", assistantwire.WeeklyReviewMeetingPick{Choice: assistantwire.WeeklyReviewMeetingChoiceCall}); !errors.Is(err, errNotBooked) {
		t.Fatalf("an older review: %v", err)
	}
	if _, err := s.pick(ctx, "2026-W40", assistantwire.WeeklyReviewMeetingPick{Choice: assistantwire.WeeklyReviewMeetingChoiceCall}); !errors.Is(err, errReviewNotFound) {
		t.Fatalf("no such review: %v", err)
	}
	for _, c := range []struct {
		set  func(*fakePort)
		want error
	}{
		{func(p *fakePort) { p.callQuiet = true }, errCallQuiet},
		{func(p *fakePort) { p.quiet, p.quietOn = [2]int{17 * 60, 18 * 60}, true }, errCallQuiet},
		{func(p *fakePort) { p.callNone = true }, errCallNotRinged},
	} {
		s, port, _ := bookedWeek(t)
		c.set(port)
		if err := callNow(s); !errors.Is(err, c.want) {
			t.Fatalf("%v, want %v", err, c.want)
		}
		if got := callOf(t, s); got != "" {
			t.Fatalf("a refused call shows %q", got)
		}
	}

	// The route says so in the owner's words.
	s, port, _ := bookedWeek(t)
	port.callNone = true
	req := httptest.NewRequest(http.MethodPost, "/api/v1/weekly-reviews/2026-W49/meeting", strings.NewReader(`{"choice":"call"}`))
	req.SetPathValue("id", "2026-W49")
	req.Header.Set(assistantwire.RoleHeader, "full")
	rec := httptest.NewRecorder()
	s.meetingRoute(rec, req)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "iPhone") {
		t.Fatalf("route %d %s", rec.Code, rec.Body)
	}
}

// TestCallNowAfterEndedBeforeClockTick: when an active meeting call has ended before meetingClock ticks,
// Call me now reconciles the ended call, finishes the meeting's to-do, and refuses with errNotBooked
// instead of placing a second call for the completed meeting.
func TestCallNowAfterEndedBeforeClockTick(t *testing.T) {
	ctx := context.Background()
	s, port, at := bookedWeek(t)

	at(5, 10, 0)
	s.meetingClock(ctx)
	if len(port.callAsks) != 1 {
		t.Fatalf("initial ring: asked %d", len(port.callAsks))
	}
	port.setCall("call_1", assistantwire.WeeklyReviewMeetingCallAnswered)
	at(5, 10, 1)
	s.meetingClock(ctx)

	// The call ends, and Call me now arrives before the next meetingClock tick.
	port.setCall("call_1", assistantwire.WeeklyReviewMeetingCallEnded)
	_, err := s.pick(ctx, "2026-W49", assistantwire.WeeklyReviewMeetingPick{Choice: assistantwire.WeeklyReviewMeetingChoiceCall})
	if !errors.Is(err, errNotBooked) {
		t.Fatalf("callNow after ended call: got %v, want %v", err, errNotBooked)
	}
	if len(port.callAsks) != 1 {
		t.Fatalf("expected no second call after ended meeting, got %d calls", len(port.callAsks))
	}
	todo := read(t, s, "2026-W49").Meeting.TodoID
	if done, _ := port.todo(todo); done.State != modapi.WeeklyReviewTodoDone || len(port.finished) != 1 {
		t.Fatalf("expected meeting to-do finished once: todo=%+v finished=%v", done, port.finished)
	}
	if got := callOf(t, s); got != assistantwire.WeeklyReviewMeetingCallEnded {
		t.Fatalf("expected stored call state ended, got %q", got)
	}
}

// TestMeetingBrief keeps the call conversation's first message, in each language (UPDATE_GOLDEN=1 writes them): the
// review's pages, their scripts and lines, as the call walks them.
func TestMeetingBrief(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	r := assistantwire.WeeklyReview{ID: "2026-W49", Title: "Week 49 review", From: "2026-11-28T00:00:00+08:00", To: "2026-12-04T17:00:00+08:00",
		Pages: []assistantwire.WeeklyReviewPage{
			{Kind: assistantwire.WeeklyReviewPageKindSummary, Title: "The week in numbers", Lead: "12 done, 8 new.",
				Script: "You finished twelve to-dos this week and added eight."},
			{Kind: assistantwire.WeeklyReviewPageKindStuck, Title: "Stuck", Script: "One thing has not moved.",
				Items: []assistantwire.WeeklyReviewItem{{Text: "Review the billing proposal", Detail: "Unchanged for 6 days"}}},
		}}
	s, _ := serviceAt(t, time.Date(2026, 12, 5, 10, 0, 0, 0, loc))
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		got := s.brief(i18n.Resolve(lang), "", loc, r)
		file := filepath.Join("testdata", "brief."+lang+".golden")
		if os.Getenv("UPDATE_GOLDEN") != "" {
			if err := os.WriteFile(file, []byte(got), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		want, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if got != string(want) {
			t.Fatalf("%s changed (UPDATE_GOLDEN=1 writes it)", file)
		}
	}
	// A review too long for one message keeps the pages that fit.
	long := r
	long.Pages = nil
	for range 40 {
		long.Pages = append(long.Pages, assistantwire.WeeklyReviewPage{Title: "Page", Script: strings.Repeat("x", 1000)})
	}
	if got := s.brief(i18n.Resolve("en"), "", loc, long); len(got) > briefMax+2000 || !strings.Contains(got, "## Page") {
		t.Fatalf("long brief: %d bytes", len(got))
	}
	// The assistant's name, when the owner gave it one, is who walks through the review and who narrates it.
	if got := s.brief(i18n.Resolve("en"), "Nova", loc, r); !strings.Contains(got, "Nova is on a phone call") || strings.Contains(got, "Persona is") {
		t.Fatalf("named brief:\n%s", got)
	}
	named, port := serviceAt(t, time.Date(2026, 12, 5, 10, 0, 0, 0, loc))
	port.name = "Nova"
	named.narrate(context.Background(), i18n.Resolve("en"), r.Pages, nil)
	if len(port.summarized) != 1 || !strings.Contains(port.summarized[0].system, "You write what Nova says") {
		t.Fatalf("the narrative's system prompt does not name the assistant: %+v", port.summarized)
	}
}
