package donealert

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func newSettledBook(t *testing.T, at time.Time) (*Book, int) {
	t.Helper()
	b := &Book{}
	b.Working("m/s1", at)
	gen := b.Ended("m/s1", at.Add(90*time.Second), false)
	return b, gen
}

// The assistant's own notify_user push holds the finished push for exactly askedWindow, checked at the settle moment.
func TestBookAskedWindow(t *testing.T) {
	at := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	done := proto.Session{Status: proto.StatusDone}

	t.Run("within three minutes drops", func(t *testing.T) {
		now := at.Add(150 * time.Second)
		b, gen := newSettledBook(t, at)
		b.NoteAsked("s1", now.Add(-2*time.Minute-59*time.Second))
		v, _ := b.SettleTurn("m/s1", "s1", gen, done, false, false, now, time.Hour)
		if v != FinishDrop {
			t.Fatalf("verdict = %v, want FinishDrop", v)
		}
	})

	t.Run("past three minutes pushes", func(t *testing.T) {
		b, gen := newSettledBook(t, at)
		now := at.Add(150 * time.Second)
		b.NoteAsked("s1", now.Add(-3*time.Minute-time.Second))
		v, _ := b.SettleTurn("m/s1", "s1", gen, done, false, false, now, time.Hour)
		if v != FinishPush {
			t.Fatalf("verdict = %v, want FinishPush", v)
		}
	})

	t.Run("without a mark pushes", func(t *testing.T) {
		b, gen := newSettledBook(t, at)
		v, _ := b.SettleTurn("m/s1", "s1", gen, done, false, false, at.Add(150*time.Second), time.Hour)
		if v != FinishPush {
			t.Fatalf("verdict = %v, want FinishPush", v)
		}
	})
}

// Report marks follow the lead/slack windows and are consumed once.
func TestBookReportTurn(t *testing.T) {
	at := time.Date(2026, 12, 28, 11, 0, 0, 0, time.UTC)

	t.Run("a timely mark is consumed", func(t *testing.T) {
		b := &Book{}
		b.NoteReportTurn("s1", at.Add(10*time.Second))
		if !b.ConsumeReportTurn("s1", at) {
			t.Fatal("timely report mark not consumed")
		}
		if reportMarked(b, "s1") {
			t.Fatal("consumed mark still present")
		}
	})

	t.Run("a mark after the lead belongs to the next turn and is kept", func(t *testing.T) {
		b := &Book{}
		b.NoteReportTurn("s1", at.Add(ReportLead+time.Second))
		if b.ConsumeReportTurn("s1", at) {
			t.Fatal("mark after the lead consumed for the old turn")
		}
		if !reportMarked(b, "s1") {
			t.Fatal("mark for the next turn was dropped")
		}
	})

	t.Run("a mark older than slack is dropped", func(t *testing.T) {
		b := &Book{}
		b.NoteReportTurn("s1", at.Add(-reportSlack-time.Second))
		if b.ConsumeReportTurn("s1", at) {
			t.Fatal("stale mark consumed")
		}
		if reportMarked(b, "s1") {
			t.Fatal("stale mark not pruned")
		}
	})

	t.Run("zero start does not consume", func(t *testing.T) {
		b := &Book{}
		b.NoteReportTurn("s1", at)
		if b.ConsumeReportTurn("s1", time.Time{}) {
			t.Fatal("zero start consumed the mark")
		}
		if !reportMarked(b, "s1") {
			t.Fatal("mark lost for a zero start")
		}
	})

	t.Run("missing mark", func(t *testing.T) {
		b := &Book{}
		if b.ConsumeReportTurn("s1", at) {
			t.Fatal("missing mark reported as consumed")
		}
	})

	t.Run("old marks are pruned on the next note", func(t *testing.T) {
		b := &Book{}
		b.NoteReportTurn("old", at.Add(-2*time.Hour))
		b.NoteReportTurn("new", at)
		if reportMarked(b, "old") {
			t.Fatal("old mark survived the one-hour prune")
		}
		if !reportMarked(b, "new") {
			t.Fatal("new mark missing")
		}
	})

	t.Run("empty session is ignored", func(t *testing.T) {
		b := &Book{}
		b.NoteReportTurn("", at)
		if reportMarked(b, "") {
			t.Fatal("empty session stored a mark")
		}
	})
}

func reportMarked(b *Book, session string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, ok := b.report[session]
	return ok
}
