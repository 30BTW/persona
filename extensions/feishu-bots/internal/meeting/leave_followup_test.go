package meeting

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
	"pgregory.net/rapid"
)

func TestRecoverPendingLocalLeave(t *testing.T) {
	for _, reason := range []string{"manual_leave", "max_duration", "empty_room_grace"} {
		t.Run(reason, func(t *testing.T) {
			p := setupProbe(t)
			p.save(store.MeetingRecord{ID: "local", BotID: "a", MeetingID: "9876543210", MeetingNo: no, JoinedAt: p.at, Status: "active", EndReason: reason})
			var attempts atomic.Int32
			p.c.WithHTTP(&http.Client{Transport: joinTransport(func(r *http.Request) (*http.Response, error) {
				if strings.HasSuffix(r.URL.Path, "/leave") && attempts.Add(1) == 1 {
					return nil, context.DeadlineExceeded
				}
				return http.DefaultTransport.RoundTrip(r)
			})})
			p.boot()
			p.check(p.recover(), 0)
			p.check(int(attempts.Load()), 2)
			p.check(int(p.leaves.Load()), 1)
			p.boot()
			p.check(p.recover(), 0)
			p.check(int(attempts.Load()), 2)
		})
	}
}

func TestLateManualLeaveWithinOccurrence(t *testing.T) {
	for _, cached := range []bool{true, false} {
		t.Run(map[bool]string{true: "scanned", false: "uncached"}[cached], func(t *testing.T) {
			p := setupProbe(t)
			start := p.at.Add(-45 * time.Minute)
			srv, calls := dedupFixture(t, p.at, start, p.event, no)
			defer srv.Close()
			p.c.WithBaseURL(srv.URL)
			if cached {
				b := p.bot
				b.Meeting.TitleKeywords = []string{"unmatched"}
				p.check(p.scan(b), 0)
			}
			rec, err := p.m.JoinByNumber(context.Background(), p.bot, p.c, no, "", "manual")
			if err != nil {
				t.Fatal(err)
			}
			if cached && (!rec.CalendarStartAt.Equal(start) || rec.CalendarEventID != p.event) {
				t.Error("missing calendar occurrence on manual join")
			}
			if err := p.m.Leave(context.Background(), "a", ""); err != nil {
				t.Fatal(err)
			}
			p.boot()
			p.check(p.scan(), 0)
			p.check(int(calls.Load()), 1)
			p.shutdown()
		})
	}
}

func TestTerminalHistoryBeforeRetry(t *testing.T) {
	for _, status := range []string{"pending", "unknown", "failed"} {
		for _, reason := range []string{"manual_leave", "event:vc.bot.meeting_ended_v1"} {
			t.Run(status+"/"+reason, func(t *testing.T) {
				p := setupProbe(t)
				occ := calendarOccurrence{botID: "a", eventID: p.event, meetingNo: no, startAt: p.at}
				if err := p.m.updateAutoJoinRecord(occ, func(r *store.AutoJoinRecord) { r.LastStatus = status; r.Attempts = 1 }); err != nil {
					t.Fatal(err)
				}
				p.save(store.MeetingRecord{ID: "manual", BotID: "a", MeetingNo: no, JoinedAt: p.at, EndedAt: p.at.Add(time.Minute), Status: "ended", EndReason: reason, EndConfirmed: reason != "manual_leave"})
				p.boot()
				p.check(p.scan(), 0)
				p.check(int(p.count.Load()), 0)
			})
		}
	}
}

func TestRecoveryLeaveOwnership(t *testing.T) {
	p := setupProbe(t)
	p.save(store.MeetingRecord{ID: "survivor", BotID: "a", MeetingNo: no, MeetingID: "9876543210", Status: "active", JoinedAt: p.at})
	p.save(store.MeetingRecord{ID: "pending", BotID: "a", MeetingNo: no, MeetingID: "9876543210", Status: "active", JoinedAt: p.at.Add(time.Second), EndReason: "manual_leave"})
	p.boot()
	p.check(p.recover(), 1)
	p.check(int(p.leaves.Load()), 0)
	p.check(len(p.m.ActiveMeetings("a")), 1)
}

func TestRecoveryLeaveExhausted(t *testing.T) {
	p := setupProbe(t)
	p.save(store.MeetingRecord{ID: "pending", BotID: "a", MeetingNo: no, MeetingID: "9876543210", Status: "active", JoinedAt: p.at, EndReason: "manual_leave"})
	var attempts atomic.Int32
	p.c.WithHTTP(&http.Client{Transport: joinTransport(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/leave") {
			attempts.Add(1)
			return nil, context.DeadlineExceeded
		}
		return http.DefaultTransport.RoundTrip(r)
	})})
	for range 2 {
		p.boot()
		p.check(p.recover(), 0)
		p.check(p.scan(), 0)
	}
	p.check(int(attempts.Load()), 3)
}

func TestCalendarLeaveInterleavings(t *testing.T) {
	p := setupProbe(t)
	rapid.Check(t, func(rt *rapid.T) {
		p.shutdown()
		p.dir = t.TempDir()
		p.boot()
		defer p.shutdown()
		closed, active := false, false
		spent := 0
		actions := rapid.SliceOfN(rapid.SampledFrom([]string{"scan", "manual", "leave", "cut", "end", "failure", "timeout", "restart", "next"}), 8, 24).Draw(rt, "actions")
		for _, action := range actions {
			switch action {
			case "scan", "failure", "timeout":
				before := p.count.Load()
				p.timeout.Store(action == "timeout")
				p.refuse.Store(action == "failure")
				joined := p.scan()
				p.timeout.Store(false)
				p.refuse.Store(false)
				calls := int(p.count.Load() - before)
				if (closed || active || spent >= 2) && calls != 0 {
					rt.Fatalf("unexpected auto join after %s: closed=%v active=%v spent=%d", action, closed, active, spent)
				}
				if action != "failure" {
					spent += calls
				}
				if spent > 2 {
					rt.Fatalf("spent %d automatic attempts", spent)
				}
				if joined > 0 {
					active = true
				}
			case "manual":
				if active {
					continue
				}
				if _, err := p.m.JoinByNumber(context.Background(), p.bot, p.c, no, "", "manual"); err != nil {
					rt.Fatal(err)
				}
				active = true
			case "leave", "cut":
				if !active {
					continue
				}
				before := p.leaves.Load()
				if action == "cut" {
					// Stop after the durable intent, before the watcher sends leave.
					rec := p.m.ActiveMeetings("a")[0]
					p.shutdown()
					rec.EndReason = "manual_leave"
					p.save(rec)
					p.boot()
					p.recover()
				} else if err := p.m.Leave(context.Background(), "a", ""); err != nil {
					rt.Fatal(err)
				}
				if p.leaves.Load() != before+1 {
					rt.Fatalf("missing or duplicate leave after %s", action)
				}
				closed, active = true, false
			case "end":
				if active {
					p.push()
					closed, active = true, false
				}
			case "restart":
				p.boot()
				p.recover()
			case "next":
				if active {
					p.push()
				}
				p.at = p.at.Add(24 * time.Hour)
				p.boot()
				spent, closed, active = 0, false, false
			}
			if got := len(p.m.ActiveMeetings("a")) > 0; got != active {
				rt.Fatalf("after %s active=%v want %v", action, got, active)
			}
		}
	})
}

// The process can exit between saving the active row and closing its ledger.
func TestRecoverAutoEmptyBeforeLedgerWrite(t *testing.T) {
	p := setupProbe(t)
	p.check(p.scan(), 1)
	p.shutdown()
	rec := p.m.store.ListMeetings("a")[0]
	rec.EndReason = "empty_room_grace"
	p.save(rec)
	p.boot()
	p.check(p.recover(), 0)
	p.check(int(p.leaves.Load()), 1)
	p.check(p.scan(), 0)
}
