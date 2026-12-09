package assistant

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/urgentcall"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

var reviewCall = modapi.WeeklyReviewCall{Review: "2026-W49", Title: "Weekly review meeting", Topic: "Week 49 review meeting",
	Brief: "This conversation is the owner's weekly review meeting: Week 49 review."}

// TestReviewMeetingCall (#19127): the review meeting rings with urgent calls off (booking the time was the owner's
// consent), as a review call the phone can tell apart, talking in a conversation of its own that starts with the review
// (not the owner's words) and is used again for the same review. It is not an urgent matter: it is not counted toward
// the day's limit and does not keep an urgent call ten minutes away. Missed or declined, it is never rung again and
// nothing is pushed (the module does that); ended, the port says so.
func TestReviewMeetingCall(t *testing.T) {
	ctx := context.Background()
	ct := newCallTest(t, false, nil)
	ct.f.withMachine()
	port := weeklyReviewPort{s: ct.s}

	res, err := port.CallMeeting(ctx, reviewCall)
	if err != nil || res.ID == "" || res.Quiet || ct.hub.ringCount() != 1 {
		t.Fatalf("call %+v %v, rings %d", res, err, ct.hub.ringCount())
	}
	c := ct.st.only(t)
	ring := ct.hub.rings[0]
	if ring.Kind != assistantwire.UrgentCallKindReview || ring.Title != "Weekly review meeting" || ring.ID != res.ID ||
		c.Why != urgentcall.WhyReview || c.Conversation == "" || string(ring.ConversationID) != c.Conversation || c.MachineID != "server" {
		t.Fatalf("ring %+v, call %+v", ring, c)
	}
	ct.f.mu.Lock()
	sends := len(ct.f.sends)
	first := ct.f.sends[0]
	ct.f.mu.Unlock()
	source, _ := first["message_source"].(map[string]any)
	if text, _ := first["text"].(string); sends != 1 || !strings.Contains(text, "Week 49 review") || source["kind"] != proto.SourceWeeklyReview {
		t.Fatalf("conversation start %d %+v", sends, first)
	}
	if o := ct.s.originsOf(ctx, OriginWeeklyReview); len(o) != 1 || o[0].session != c.Conversation || o[0].ref != "2026-W49" {
		t.Fatalf("origins %+v", o)
	}

	// What the phone reads about it: the review it walks, and for how long.
	w := serve(ct.s, "GET", "/api/v1/assistant/calls/"+c.ID, "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"kind":"review"`) || !strings.Contains(w.Body.String(), `"review":"2026-W49"`) ||
		!strings.Contains(w.Body.String(), `"max_seconds":600`) {
		t.Fatalf("view %d %s", w.Code, w.Body)
	}

	// Not an urgent matter: urgent calls on, one rings at once beside it, and today's count leaves it out.
	if err := ct.st.PutSetting(ctx, urgentcall.SettingsKey, urgentcall.CallSettings{Enabled: true, Rules: urgentcall.DefaultCallSettings().Rules,
		DailyCap: 1, RetryMinutes: urgentcall.RetryDefault}); err != nil {
		t.Fatal(err)
	}
	calls, _ := ct.st.UrgentCallsSince(ctx, time.Now().Add(-time.Hour))
	if urgentcall.CountedMatters(calls) != 0 {
		t.Fatalf("counted %d", urgentcall.CountedMatters(calls))
	}
	ct.report(c.ID, `{"state":"declined"}`)
	if out := ct.call(moneyLoss); !strings.Contains(out, "Ringing") {
		t.Fatalf("an urgent call after the review's: %q", out)
	}

	// Declined: no push, no retry; the port says missed.
	if len(ct.pushTitles()) != 0 {
		t.Fatalf("pushed %v", ct.pushTitles())
	}
	if state, found, err := port.MeetingCall(ctx, res.ID); err != nil || !found || state != assistantwire.WeeklyReviewMeetingCallMissed {
		t.Fatalf("declined reads %q %v %v", state, found, err)
	}
	ct.s.urgentcall().RunDueSteps(ctx, time.Now().Add(time.Hour))
	if ct.hub.ringCount() != 2 { // the review's and the urgent matter's
		t.Fatalf("rang again: %d", ct.hub.ringCount())
	}
}

// TestReviewMeetingCallAgain: Call me now after a missed call talks in the same conversation; a call nobody reported on
// is counted missed by the clock and not rung again or pushed; while a call rings, another does not.
func TestReviewMeetingCallAgain(t *testing.T) {
	ctx := context.Background()
	ct := newCallTest(t, false, nil)
	ct.f.withMachine()
	port := weeklyReviewPort{s: ct.s}
	first, err := port.CallMeeting(ctx, reviewCall)
	if err != nil || first.ID == "" {
		t.Fatal(first, err)
	}
	// While it rings, nothing else does.
	if busy, err := port.CallMeeting(ctx, reviewCall); err != nil || busy.ID != "" || busy.Quiet {
		t.Fatalf("while ringing: %+v %v", busy, err)
	}
	c, _, _ := ct.st.UrgentCall(ctx, first.ID.String())
	ct.s.urgentcall().RunDueSteps(ctx, c.NextAt.Add(time.Second)) // nobody answered and no phone said so
	if state, _, _ := port.MeetingCall(ctx, first.ID); state != assistantwire.WeeklyReviewMeetingCallMissed || len(ct.pushTitles()) != 0 {
		t.Fatalf("unanswered %q, pushes %v", state, ct.pushTitles())
	}
	c, _, _ = ct.st.UrgentCall(ctx, first.ID.String())
	if c.NextAt != nil || c.Step != "" {
		t.Fatalf("a retry is due: %+v", c)
	}

	again, err := port.CallMeeting(ctx, reviewCall)
	if err != nil || again.ID == "" || again.ID == first.ID {
		t.Fatalf("again %+v %v", again, err)
	}
	c2, _, _ := ct.st.UrgentCall(ctx, again.ID.String())
	ct.f.mu.Lock()
	sends := len(ct.f.sends)
	ct.f.mu.Unlock()
	if c2.Conversation != c.Conversation || sends != 1 {
		t.Fatalf("a second conversation: %q vs %q, %d starts", c2.Conversation, c.Conversation, sends)
	}

	ct.report(again.ID.String(), `{"state":"answered"}`)
	if state, _, _ := port.MeetingCall(ctx, again.ID); state != assistantwire.WeeklyReviewMeetingCallAnswered {
		t.Fatalf("answered reads %q", state)
	}
	ct.report(again.ID.String(), `{"state":"ended","seconds":420,"transcript":"Persona: This week…"}`)
	if state, _, _ := port.MeetingCall(ctx, again.ID); state != assistantwire.WeeklyReviewMeetingCallEnded {
		t.Fatalf("ended reads %q", state)
	}
	// An urgent call is no review meeting's.
	if _, found, _ := port.MeetingCall(ctx, "call_nope"); found {
		t.Fatal("found a call that is not there")
	}
}

// TestReviewMeetingCallNotRung: the calls' quiet hours keep it from ringing (Quiet), and so does no phone; neither
// pushes anything, and a ring no phone took is not the next call's conversation's end.
func TestReviewMeetingCallNotRung(t *testing.T) {
	ctx := context.Background()
	ct := newCallTest(t, false, func(s *urgentcall.CallSettings) { s.Quiet = &urgentcall.Quiet{Start: "00:00", End: "23:59"} })
	ct.f.withMachine()
	port := weeklyReviewPort{s: ct.s}
	if (&urgentcall.Quiet{Start: "00:00", End: "23:59"}).InQuiet(time.Now().In(ct.s.location(ctx))) {
		if res, err := port.CallMeeting(ctx, reviewCall); err != nil || !res.Quiet || res.ID != "" || ct.hub.ringCount() != 0 {
			t.Fatalf("quiet: %+v %v", res, err)
		}
	}

	ct2 := newCallTest(t, false, nil)
	ct2.f.withMachine()
	ct2.hub.phones = 0
	port2 := weeklyReviewPort{s: ct2.s}
	if res, err := port2.CallMeeting(ctx, reviewCall); err != nil || res.Quiet || res.ID != "" {
		t.Fatalf("no phone: %+v %v", res, err)
	}
	if c := ct2.st.only(t); c.State != urgentcall.CallFailed || len(ct2.pushTitles()) != 0 {
		t.Fatalf("no phone: %+v, pushes %v", c, ct2.pushTitles())
	}
}

// TestReviewMeetingFinish: the meeting's to-do is done once the call ended; one done or gone already is no error.
func TestReviewMeetingFinish(t *testing.T) {
	ctx := context.Background()
	f := newFakeHub().withMachine()
	port := weeklyReviewPort{s: newTestService(t, f)}
	id, err := port.BookMeeting(ctx, "", "Weekly review meeting · week 49", "", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := port.FinishMeeting(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	todos, err := port.Todos(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if i := indexOfWeeklyReviewTodo(todos, id); i < 0 || todos[i].State != modapi.WeeklyReviewTodoDone {
		t.Fatalf("to-do %+v", todos)
	}
	if err := port.FinishMeeting(ctx, "todo_gone"); err != nil {
		t.Fatal(err)
	}
}
