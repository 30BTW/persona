package meeting

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
)

// outage restarts while the bot cannot be resumed, so recovery closes its row.
func (p *probe) outage(disabled bool) {
	p.t.Helper()
	p.boot()
	b := p.bot
	b.Enabled = !disabled
	p.check(p.m.RecoverActiveMeetings(p.m.currentShutdownContext(), []store.BotConfig{b},
		func(store.BotConfig) *feishu.Client { return nil }), 0)
	if disabled {
		p.reason("recover_stale:bot_unavailable")
	} else {
		p.reason("recover_stale:credentials_unavailable")
	}
}

// breakState makes every state write fail until the returned func runs.
func (p *probe) breakState() (restore func()) {
	p.t.Helper()
	state := filepath.Join(p.dir, "state.json")
	saved := state + ".saved"
	if err := os.Rename(state, saved); err != nil {
		p.t.Fatal(err)
	}
	if err := os.Mkdir(state, 0700); err != nil {
		p.t.Fatal(err)
	}
	return func() {
		p.t.Helper()
		if err := os.Remove(state); err != nil {
			p.t.Fatal(err)
		}
		if err := os.Rename(saved, state); err != nil {
			p.t.Fatal(err)
		}
	}
}

// answerJoins replaces the first n join responses without reaching the server.
func (p *probe) answerJoins(n int32, status int, body string) {
	var calls atomic.Int32
	p.c.WithHTTP(&http.Client{Transport: joinTransport(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/join") && calls.Add(1) <= n {
			return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
		}
		return http.DefaultTransport.RoundTrip(r)
	})})
}

// Every restart during an outage used to strand a live meeting: history was
// closed, but the ledger still said active. Repeated outages must all recover.
func TestCalendarOutageRestartRejoins(t *testing.T) {
	for _, disabled := range []bool{false, true} {
		t.Run(fmt.Sprintf("disabled=%v", disabled), func(t *testing.T) {
			p := setupProbe(t)
			p.check(p.scan(), 1)
			for i := 2; i <= 4; i++ {
				p.outage(disabled)
				p.boot()
				p.check(p.recover(), 0)
				p.check(p.scan(), 1)
				p.check(p.scan(), 0)
				p.check(int(p.count.Load()), i)
			}
			// The rejoined session resumes normally and a leave still sticks.
			p.boot()
			p.check(p.recover(), 1)
			p.check(p.scan(), 0)
			if err := p.m.Leave(context.Background(), p.bot.ID, no); err != nil {
				t.Fatal(err)
			}
			p.idle()
			p.boot()
			p.check(p.recover(), 0)
			p.check(p.scan(), 0)
			p.check(int(p.count.Load()), 4)
		})
	}
}

// The saved row proves the join succeeded even if the process died before the
// ledger outcome was written.
func TestCalendarOutageAfterUnrecordedJoinRejoins(t *testing.T) {
	p := setupProbe(t)
	p.check(p.scan(), 1)
	rec, ok := p.m.store.GetAutoJoinRecord(autoJoinKey("a", p.event, no, p.at))
	if !ok {
		t.Fatal("ledger entry missing")
	}
	rec.LastStatus, rec.Attempts = "pending", 2
	if err := p.m.store.UpsertAutoJoinRecord(rec); err != nil {
		t.Fatal(err)
	}
	p.outage(false)
	p.boot()
	p.check(p.scan(), 1)
}

// Rejoining after an outage gets the normal budget for unknown outcomes, and
// the old closed row must not keep renewing it.
func TestCalendarOutageRejoinStaysBounded(t *testing.T) {
	p := setupProbe(t)
	p.check(p.scan(), 1)
	p.outage(false)
	p.unknown.Store(true)
	for range 5 {
		p.boot()
		p.check(p.recover(), 0)
		p.check(p.scan(), 0)
	}
	p.check(int(p.count.Load()), 3)
}

func TestCalendarOutageParallelScansJoinOnce(t *testing.T) {
	p := setupProbe(t)
	p.check(p.scan(), 1)
	p.outage(false)
	p.boot()
	entered, release := make(chan struct{}, 8), make(chan struct{})
	p.c.WithHTTP(&http.Client{Transport: joinTransport(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/join") {
			entered <- struct{}{}
			<-release
		}
		return http.DefaultTransport.RoundTrip(r)
	})})
	done := make(chan int, 1)
	go func() { done <- p.scan() }()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("join not reached")
	}
	p.check(p.scan(), 0)
	close(release)
	p.check(<-done, 1)
	p.check(p.scan(), 0)
	p.check(int(p.count.Load()), 2)
	p.check(len(p.m.ActiveMeetings("a")), 1)
}

// Before end confirmation existed, one push closed the row on its own.
func TestCalendarLegacyPushEndAllowsOneRejoin(t *testing.T) {
	for _, why := range []string{"event:vc.bot.meeting_ended_v1", "event:vc.bot.meeting_activity_v1:ended"} {
		t.Run(why, func(t *testing.T) {
			p := setupProbe(t)
			p.old("old", "", why)
			p.boot()
			p.check(p.recover(), 0)
			p.check(p.scan(), 1)
			// Once polling confirms the end, it is final.
			p.push()
			p.boot()
			p.check(p.recover(), 0)
			p.check(p.scan(), 0)
			p.check(int(p.count.Load()), 1)
		})
		t.Run(why+"/unknown", func(t *testing.T) {
			p := setupProbe(t)
			p.old("old", "", why)
			p.unknown.Store(true)
			for range 4 {
				p.boot()
				p.check(p.scan(), 0)
			}
			p.check(int(p.count.Load()), 1)
		})
	}
}

// Feishu refused the join but the refund could not be saved. On disk this looks
// like a crash mid-request, so it gets the same single retry.
func TestCalendarRefundWriteFailureStillRetries(t *testing.T) {
	for _, restart := range []bool{true, false} {
		t.Run(fmt.Sprintf("restart=%v", restart), func(t *testing.T) {
			p := setupProbe(t)
			p.gate, p.resume = make(chan struct{}), make(chan struct{})
			p.refuse.Store(true)
			done := make(chan int, 1)
			go func() { done <- p.scan() }()
			select {
			case <-p.gate:
			case <-time.After(3 * time.Second):
				close(p.resume)
				t.Fatal("join not reached")
			}
			restore := p.breakState()
			close(p.resume)
			p.check(<-done, 0)
			restore()
			p.refuse.Store(false)
			if restart {
				p.boot()
				p.check(p.recover(), 0)
			}
			p.check(p.scan(), 1)
			p.check(p.scan(), 0)
			p.check(int(p.count.Load()), 2)
		})
	}
}

func TestCalendarPlainRefusalKeepsBudget(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
	}{{429, "Too Many Requests"}, {429, `{"message":"slow down"}`}, {429, ""}, {403, "<html>denied</html>"}} {
		t.Run(fmt.Sprintf("%d %s", tc.status, tc.body), func(t *testing.T) {
			p := setupProbe(t)
			p.answerJoins(5, tc.status, tc.body)
			for range 5 {
				p.check(p.scan(), 0)
			}
			p.boot()
			p.check(p.recover(), 0)
			p.check(p.scan(), 1)
			p.check(int(p.count.Load()), 1)
		})
	}
}

// Legacy rows have no calendar ID. A row that closed before this occurrence
// began belongs to the previous one, except when it joined in the lead time.
func TestCalendarLegacyRowOnlyBlocksItsOwnOccurrence(t *testing.T) {
	for _, tc := range []struct {
		name          string
		joined, ended time.Duration
		want          int
	}{
		{"previous", -20 * time.Minute, -19 * time.Minute, 1},
		{"previous_ends_at_handover", -29 * time.Minute, -time.Second, 1},
		{"previous_ends_exactly_at_start", -20 * time.Minute, 0, 1},
		{"joined_early_left_during", -10 * time.Minute, time.Minute, 0},
		{"lead_time", -2 * time.Minute, -time.Minute, 0},
		{"same", time.Minute, 2 * time.Minute, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := setupProbe(t)
			p.save(store.MeetingRecord{ID: "old", BotID: "a", MeetingID: "9876543210", MeetingNo: no,
				JoinedAt: p.at.Add(tc.joined), EndedAt: p.at.Add(tc.ended), Status: "ended", EndReason: "manual_leave"})
			p.boot()
			p.m.now = func() time.Time { return p.at.Add(3 * time.Minute) }
			p.check(p.scan(), tc.want)
		})
	}
}

// Between the join response and the ledger write no session or reservation may
// exist yet. A concurrent scan must not mistake that for a crashed request.
func TestCalendarUnrecordedOutcomeBlocksConcurrentReserve(t *testing.T) {
	p := setupProbe(t)
	occ := calendarOccurrence{botID: "a", eventID: p.event, meetingNo: no, startAt: p.at}
	reserve := func(want string) {
		t.Helper()
		if why, err := p.m.reserveAutoJoin(occ); err != nil || why != want {
			t.Fatalf("why=%q want=%q err=%v", why, want, err)
		}
	}
	reserve("")
	reserve("in_meeting")
	if err := p.m.rollbackJoinAttempt(occ); err != nil {
		t.Fatal(err)
	}
	p.m.releaseAutoJoin(occ)
	reserve("")
}

// A manual session has no ledger entry, so its history row must show that
// polling confirmed an end first announced by a push.
func TestCalendarManualJoinConfirmedPushEndStaysEnded(t *testing.T) {
	for _, tc := range []struct {
		name    string
		recover bool
		end     func(*probe)
		reason  string
	}{
		{"meeting_ended", false, func(p *probe) { p.m.OnMeetingEnded("9876543210") }, "event:vc.bot.meeting_ended_v1"},
		{"meeting_ended_after_recovery", true, func(p *probe) { p.m.OnMeetingEnded("9876543210") }, "event:vc.bot.meeting_ended_v1"},
		{"activity_ended", false, func(p *probe) {
			p.m.OnMeetingActivity("a", "", "", feishu.MeetingActivityEvent{MeetingID: "9876543210", IsEnded: true})
		}, "event:vc.bot.meeting_activity_v1:ended"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := setupProbe(t)
			if _, err := p.m.JoinByNumber(context.Background(), p.bot, p.c, no, "", "manual"); err != nil {
				t.Fatal(err)
			}
			if tc.recover {
				p.boot()
				p.check(p.recover(), 1)
			}
			p.ended.Store(true)
			tc.end(p)
			p.idle()
			p.reason(tc.reason)
			if p.polls.Load() < 2 {
				t.Fatalf("end was not confirmed by polling: polls=%d", p.polls.Load())
			}
			p.ended.Store(false)
			for range 3 {
				p.boot()
				p.check(p.recover(), 0)
				p.check(p.scan(), 0)
			}
			p.check(int(p.count.Load()), 1)
			// The next occurrence with the same number is still joined.
			p.at = p.at.Add(7 * 24 * time.Hour)
			p.check(p.scan(), 1)
		})
	}
}

type brokenBody struct{ io.Reader }

func (brokenBody) Close() error { return nil }

// The refusal is known from the status line even if the body never completes.
// Without a refusing status, a broken body still leaves the outcome unknown.
func TestCalendarRefusalWithBrokenBody(t *testing.T) {
	for _, tc := range []struct {
		status  int
		partial string
		refused bool
	}{{429, "", true}, {429, `{"code":`, true}, {403, "<html>", true}, {200, `{"code":`, false}, {503, "", false}} {
		t.Run(fmt.Sprintf("%d %s", tc.status, tc.partial), func(t *testing.T) {
			p := setupProbe(t)
			var calls atomic.Int32
			p.c.WithHTTP(&http.Client{Transport: joinTransport(func(r *http.Request) (*http.Response, error) {
				if !strings.HasSuffix(r.URL.Path, "/join") || calls.Add(1) > 4 {
					return http.DefaultTransport.RoundTrip(r)
				}
				body := io.MultiReader(strings.NewReader(tc.partial), iotest.ErrReader(io.ErrUnexpectedEOF))
				return &http.Response{StatusCode: tc.status, Body: brokenBody{body}}, nil
			})})
			for range 4 {
				p.check(p.scan(), 0)
			}
			p.boot()
			if tc.refused {
				p.check(int(calls.Load()), 4)
				p.check(p.scan(), 1)
			} else {
				p.check(int(calls.Load()), 2)
				p.check(p.scan(), 0)
			}
		})
	}
}

// emptyRoom makes the roster bot-only until humans is set, with a short grace.
func (p *probe) emptyRoom(humans *atomic.Bool) {
	p.fastRoom()
	p.c.WithHTTP(&http.Client{Transport: joinTransport(func(r *http.Request) (*http.Response, error) {
		if strings.HasPrefix(r.URL.Path, "/open-apis/vc/v1/meetings/") && !humans.Load() {
			body := `{"code":0,"data":{"participants":[{"is_bot":true}]}}`
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
		}
		return http.DefaultTransport.RoundTrip(r)
	})})
}

func (p *probe) fastRoom() {
	p.m.pollInterval = 10 * time.Millisecond
	p.m.emptyRoomProbeEvery = 5 * time.Millisecond
	p.m.emptyRoomGrace = 40 * time.Millisecond
}

// Leaving an empty room says nothing about the meeting. A manual session may be
// followed by one automatic join, and a second empty room closes the occurrence.
func TestCalendarManualEmptyRoomRejoinsOnce(t *testing.T) {
	for _, peopleReturn := range []bool{true, false} {
		t.Run(fmt.Sprintf("return=%v", peopleReturn), func(t *testing.T) {
			p := setupProbe(t)
			var humans atomic.Bool
			p.emptyRoom(&humans)
			if _, err := p.m.JoinByNumber(context.Background(), p.bot, p.c, no, "", "manual"); err != nil {
				t.Fatal(err)
			}
			p.idle()
			p.reason("empty_room_grace")
			humans.Store(peopleReturn)
			p.boot()
			p.fastRoom()
			p.check(p.recover(), 0)
			p.check(p.scan(), 1)
			if !peopleReturn {
				p.idle()
				p.reason("empty_room_grace")
			}
			for range 3 {
				p.boot()
				if peopleReturn {
					p.check(p.recover(), 1)
				} else {
					p.check(p.recover(), 0)
				}
				p.check(p.scan(), 0)
			}
			p.check(int(p.count.Load()), 2)
		})
	}
}

// An auto-joined occurrence stays closed after an empty room, as before.
func TestCalendarAutoEmptyRoomStaysClosed(t *testing.T) {
	p := setupProbe(t)
	var humans atomic.Bool
	p.emptyRoom(&humans)
	p.check(p.scan(), 1)
	p.idle()
	p.reason("empty_room_grace")
	humans.Store(true)
	for range 3 {
		p.boot()
		p.check(p.recover(), 0)
		p.check(p.scan(), 0)
	}
	p.check(int(p.count.Load()), 1)
}

// Only a polled end may mark the history row as confirmed.
func TestEndConfirmedOnlyWhenPollingConfirms(t *testing.T) {
	polled := func(status int, body string) func(*probe) {
		return func(p *probe) {
			p.m.pollInterval = 10 * time.Millisecond
			p.c.WithHTTP(&http.Client{Transport: joinTransport(func(r *http.Request) (*http.Response, error) {
				if strings.HasSuffix(r.URL.Path, "/events") {
					return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
				}
				return http.DefaultTransport.RoundTrip(r)
			})})
		}
	}
	session := func(p *probe) *activeSession {
		p.m.mu.Lock()
		defer p.m.mu.Unlock()
		return p.m.activeByMeeting[no]
	}
	for _, tc := range []struct {
		reason    string
		prepare   func(*probe)
		stop      func(*probe)
		confirmed bool
	}{
		{"poll:meeting_status_ended", polled(200, `{"code":0,"data":{"status":3}}`), nil, true},
		{"poll:activity_ended", polled(200, `{"code":0,"data":{"items":[{"event_id":"e","event_type":"meeting_ended"}]}}`), nil, true},
		{"poll:api_error:121001", polled(200, `{"code":121001,"msg":"gone"}`), nil, true},
		{"empty_room_grace", func(p *probe) { p.emptyRoom(new(atomic.Bool)) }, nil, false},
		{"manual_leave", nil, func(p *probe) {
			if err := p.m.Leave(context.Background(), "a", no); err != nil {
				p.t.Fatal(err)
			}
		}, false},
		{"unknown", nil, func(p *probe) { session(p).cancel() }, false},
		{"max_duration", nil, nil, false},
		{"", nil, func(p *probe) { p.m.StopBot("a") }, false},
	} {
		t.Run("reason="+tc.reason, func(t *testing.T) {
			p := setupProbe(t)
			if tc.prepare != nil {
				tc.prepare(p)
			}
			if tc.reason == "max_duration" {
				p.save(store.MeetingRecord{ID: "long", BotID: "a", MeetingID: "9876543210", MeetingNo: no,
					Status: "active", JoinedAt: p.at.Add(40*time.Millisecond - maxMeetingDuration)})
				p.check(p.recover(), 1)
			} else if _, err := p.m.JoinByNumber(context.Background(), p.bot, p.c, no, "", "manual"); err != nil {
				t.Fatal(err)
			}
			if tc.stop != nil {
				tc.stop(p)
			}
			p.idle()
			rec := p.m.store.ListMeetings("a")[0]
			if rec.EndReason != tc.reason || rec.EndConfirmed != tc.confirmed || (rec.Status == "ended") != (tc.reason != "") {
				t.Fatalf("reason=%q confirmed=%v status=%s, want reason=%q confirmed=%v", rec.EndReason, rec.EndConfirmed, rec.Status, tc.reason, tc.confirmed)
			}
		})
	}
}
