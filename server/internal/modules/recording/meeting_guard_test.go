package recording

import (
	"net/http"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func keepPath(id string) string { return "/api/v1/recordings/" + id + "/keep" }

// guarded sets the owner's reminders (Host.MeetingGuard); the run's own clock never looks at them (guardEvery an hour),
// the test does, at the times it names (look).
func (h *hubFixture) guarded(quiet, limit time.Duration, autoEnd bool, more map[string]time.Duration) {
	h.t.Helper()
	h.s.mu.Lock()
	h.s.set.MeetingQuiet, h.s.set.MeetingLimit, h.s.set.MeetingQuietAutoEnd = quiet, limit, autoEnd
	h.s.mu.Unlock()
	times := map[string]time.Duration{"guardEvery": time.Hour}
	for k, v := range more {
		times[k] = v
	}
	recTimings(h.s, times, nil)
}

// heard waits until recording id's run has stored audio up to second at.
func (h *hubFixture) heard(id string, at float64) {
	h.t.Helper()
	waitFor(h.t, "the audio stored", func() bool {
		return h.runHas(id, func(r *hubRun) bool { return float64(r.edge)/16000 >= at })
	})
}

// look runs recording id's reminders at now.
func (h *hubFixture) look(id string, now time.Time) {
	h.t.Helper()
	r := h.s.hubRunOf(id)
	if r == nil {
		h.t.Fatalf("no live run of %s", id)
	}
	r.guardCheck(now)
}

// reminderPushes are the reminders pushed so far.
func (h *hubFixture) reminderPushes() []Notification {
	var out []Notification
	for _, n := range h.f.pushed() {
		if n.RecordingID != "" && n.Link == "/meetings" {
			out = append(out, n)
		}
	}
	return out
}

// No speech for the quiet minutes of audio: the recorder's socket gets the reminder once and the owner a push through
// the normal grading (P1, keyed by the recording and reason), which opens the Meetings page. Keep Recording silences it
// for guardKeep and counts the silence again from there, after which it reminds again.
func TestGuardRemindsAQuietMeetingOnceUntilKept(t *testing.T) {
	h := newHubFixture(t)
	h.guarded(time.Second, 0, false, map[string]time.Duration{"guardKeep": time.Minute})
	h.tr.set(func(f *fakeTranscriber) { f.live = jobScript{} })
	h.hubUpload(meetingRec, 1, map[string]any{"title": "Weekly sync"})
	p, _ := h.open(meetingRec, 0, nil)
	p.audio(0.5)
	h.heard(meetingRec, 0.5)
	now := time.Now()
	h.look(meetingRec, now)
	if n := len(h.reminderPushes()); n != 0 {
		t.Fatalf("reminded after half a second: %d", n)
	}
	p.audio(1)
	h.heard(meetingRec, 1.5)
	h.look(meetingRec, now)
	if r := p.wait("reminder", 1); r["reason"] != "quiet" {
		t.Fatalf("reminder: %v", r)
	}
	pushes := h.reminderPushes()
	if len(pushes) != 1 {
		t.Fatalf("pushes: %d", len(pushes))
	}
	if n := pushes[0]; n.RecordingID != meetingRec || n.Level != assistantwire.LevelP1 || n.RelatedKey != "meeting-reminder:"+meetingRec+":quiet" ||
		n.Kind != NotifyPush || n.Title == "" || n.Body == "" {
		t.Fatalf("push: %+v", n)
	}
	p.audio(1)
	h.heard(meetingRec, 2.5)
	h.look(meetingRec, now)
	if n := len(h.reminderPushes()); n != 1 {
		t.Fatalf("reminded %d times before Keep Recording", n)
	}
	if out := h.do("POST", keepPath(meetingRec), "", map[string]any{"reason": "quiet"}, http.StatusOK); out["kept"] != true {
		t.Fatalf("keep: %v", out)
	}
	later := time.Now().Add(2 * time.Minute) // past guardKeep
	p.audio(0.5)
	h.heard(meetingRec, 3)
	h.look(meetingRec, later)
	if n := len(h.reminderPushes()); n != 1 {
		t.Fatalf("reminded again within the quiet minutes counted from Keep Recording: %d", n)
	}
	p.audio(1)
	h.heard(meetingRec, 4)
	h.look(meetingRec, time.Now()) // silenced still
	if n := len(h.reminderPushes()); n != 1 {
		t.Fatalf("reminded while Keep Recording silences it: %d", n)
	}
	h.look(meetingRec, later)
	p.wait("reminder", 2)
}

// The limit of recording reminds once, whatever is said.
func TestGuardRemindsALongMeeting(t *testing.T) {
	h := newHubFixture(t)
	h.guarded(0, time.Second, false, nil)
	h.tr.set(func(f *fakeTranscriber) { f.live = jobScript{lines: mixedLines} })
	h.hubUpload(meetingRec, 1, nil)
	p, _ := h.open(meetingRec, 0, nil)
	p.audio(1.5)
	h.heard(meetingRec, 1.5)
	h.look(meetingRec, time.Now())
	if r := p.wait("reminder", 1); r["reason"] != "long" {
		t.Fatalf("reminder: %v", r)
	}
	p.audio(1)
	h.heard(meetingRec, 2.5)
	h.look(meetingRec, time.Now())
	if n := len(h.reminderPushes()); n != 1 {
		t.Fatalf("reminded %d times", n)
	}
}

// Speech holds the quiet reminder back: a caption counts as speech up to the live edge.
func TestGuardSpeechHoldsTheQuietReminder(t *testing.T) {
	h := newHubFixture(t)
	h.guarded(time.Second, 0, false, nil)
	h.tr.set(func(f *fakeTranscriber) { f.live = jobScript{} })
	h.hubUpload(meetingRec, 1, nil)
	p, _ := h.open(meetingRec, 0, nil)
	p.audio(1.5)
	h.heard(meetingRec, 1.5)
	r := h.s.hubRunOf(meetingRec)
	r.mu.Lock()
	r.interimLocked(1.2, "Let's start")
	r.mu.Unlock()
	h.look(meetingRec, time.Now())
	if n := len(h.reminderPushes()); n != 0 {
		t.Fatalf("reminded while someone speaks: %d", n)
	}
}

// With the auto-end on, a quiet reminder nobody answered ends the meeting guardAutoEnd later, as the hub's own end:
// the socket gets recording_stopped and the recording is complete. Keep Recording before that keeps it going.
func TestGuardAutoEndsAQuietMeetingNobodyAnswered(t *testing.T) {
	h := newHubFixture(t)
	h.guarded(time.Second, 0, true, nil) // guardAutoEnd: 10 minutes
	h.tr.set(func(f *fakeTranscriber) { f.live = jobScript{} })
	start := time.Now()
	for _, id := range []string{meetingOther, meetingRec} {
		h.hubUpload(id, 1, nil)
		p, _ := h.open(id, 0, nil)
		p.audio(1.5)
		h.heard(id, 1.5)
		h.look(id, start)
		p.wait("reminder", 1)
		if id == meetingOther {
			h.do("POST", keepPath(id), "", map[string]any{"reason": "quiet"}, http.StatusOK)
		}
	}
	h.look(meetingRec, start.Add(9*time.Minute))
	if rec := h.stored(meetingRec); rec.Complete {
		t.Fatal("ended before guardAutoEnd")
	}
	h.look(meetingOther, start.Add(11*time.Minute))
	h.look(meetingRec, start.Add(11*time.Minute))
	if rec := h.stored(meetingRec); !rec.Complete || !rec.Stopped() {
		t.Fatalf("not ended: complete %v, stopped %v", rec.Complete, rec.StoppedAt)
	}
	if rec := h.stored(meetingOther); rec.Complete || rec.Stopped() {
		t.Fatal("the kept meeting was ended")
	}
}

// Keep Recording: full credentials only, a known reason, a recording there is.
func TestGuardKeepRefusals(t *testing.T) {
	h := newHubFixture(t)
	h.hubUpload(meetingRec, 1, nil)
	h.do("POST", keepPath(meetingRec), "answer", map[string]any{"reason": "quiet"}, http.StatusForbidden)
	wantCode(t, h.do("POST", keepPath(meetingRec), "", map[string]any{"reason": "loud"}, http.StatusBadRequest), codeBadReminder)
	wantCode(t, h.do("POST", keepPath(meetingOther), "", map[string]any{"reason": "quiet"}, http.StatusNotFound), codeRecordingNotFound)
}

// The long reminder says how long in hours once it is an hour or more, as the apps do.
func TestReminderDurationInHours(t *testing.T) {
	for _, c := range []struct {
		l       i18n.Lang
		minutes int
		want    string
	}{
		{i18n.En, 45, "45 minutes"}, {i18n.En, 60, "1 hour"}, {i18n.En, 180, "3 hours"}, {i18n.En, 150, "2 h 30 min"},
		{i18n.ZhHans, 180, "3 小时"}, {i18n.ZhHans, 150, "2 小时 30 分钟"}, {i18n.Ja, 120, "2 時間"},
	} {
		if got := reminderDuration(c.l, c.minutes); got != c.want {
			t.Errorf("%s %d: %q, want %q", c.l, c.minutes, got, c.want)
		}
	}
}
