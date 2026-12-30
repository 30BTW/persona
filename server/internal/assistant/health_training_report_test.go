//go:build !assistant_shard || assistant_schedule

package assistant

import (
	"context"
	"crypto/sha256"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/settings/featurechoice/choicetest"
	"github.com/nwverse/persona/server/internal/assistant/settings/timezone"
	"github.com/nwverse/persona/server/internal/assistant/workouts"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// trainingChatPointer is the training chat's setting as it is stored.
type trainingChatPointer struct {
	Day       string `json:"day"`
	MachineID string `json:"machine_id"`
	SessionID string `json:"session_id"`
}

func strengthReportTestID(seed string) string {
	v := sha256.Sum256([]byte(seed))
	return fmt.Sprintf("%x-%x-%x-%x-%x", v[:4], v[4:6], v[6:8], v[8:10], v[10:16])
}

func checkDisabledWorkout(t *testing.T, s *Service, f *fakeHub, task schedule.Task, retried bool) {
	t.Helper()
	before := f.sent()
	if _, err := s.schedule().RunTask(task, time.Now(), time.Now(), true, retried); err == nil || err.Error() != "task space module is disabled" {
		t.Fatalf("running a workout with Health disabled returned %v, want a disabled task space error", err)
	}
	if f.sent() != before {
		t.Error("sent a workout report while Health was disabled")
	}
	if kept, ok := taskByID(s, task.ID); !ok || kept.Prompt != task.Prompt {
		t.Error("disabling Health lost or changed the stored workout report")
	}
}

func trainingReportFixture(t *testing.T) (*Service, *fakeHub, Store, schedule.Task, workouts.WorkoutReport) {
	t.Helper()
	s, f, _ := healthExecutionService(t)
	setSettings(t, s, func(v *Settings) { v.Zone = timezone.Named("Asia/Tokyo") })
	w := sampleWorkout()
	w.ID = strengthReportTestID("training-report-" + randomHex(6))
	w.Activity = assistantwire.WorkoutActivityStrength
	// The report arrives after local midnight, but belongs to the workout's start day.
	now := time.Now().UTC()
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 15, 0, 0, 0, time.UTC)
	if midnight.After(now) {
		midnight = midnight.Add(-24 * time.Hour)
	}
	w.Start, w.End = midnight.Add(-30*time.Minute), midnight.Add(40*time.Minute)
	w.EnabledAt = w.Start.Add(-time.Hour)
	w.Duration = w.End.Sub(w.Start).Seconds()
	day := w.Start.In(s.location(t.Context())).Format("2006-01-02")
	if ext, ok := s.ext.(*platformtest.ClaimedHealthCompatExt); ok {
		ext.WorkoutReport = func(id, _ string) (string, string, bool) {
			if id == w.ID {
				return "Strength report for " + id, day, true
			}
			return "", "", false
		}
	}
	if err := s.workouts().AcceptForTest(t.Context(), w); err != nil {
		t.Fatal(err)
	}
	task, ok := taskByID(s, "workout-"+w.ID)
	if !ok {
		t.Fatal("report task missing")
	}
	return s, f, s.store(), task, w
}

func putTrainingReportChat(t *testing.T, s *Service, f *fakeHub, day, sid string) {
	t.Helper()
	f.sessions["server"] = append(f.sessions["server"], proto.Session{SessionID: sid, Space: SpaceHealth, Assistant: true, Cwd: "/home/me/" + s.healthRel(), Launcher: "claude", Agent: "claude"})
	f.known[sid] = true
	s.healthTell().KeepTrainingChat(t.Context(), day, SessionRef{MachineID: "server", SessionID: sid}, true)
}

func TestStrengthReportContinuesTrainingChat(t *testing.T) {
	s, f, _, task, w := trainingReportFixture(t)
	day := w.Start.In(s.location(t.Context())).Format("2006-01-02")
	putTrainingReportChat(t, s, f, day, "training-source")
	before, _ := taskByID(s, task.ID)
	_, err := s.schedule().RunTask(task, time.Now(), time.Now(), true, false)
	if err != nil {
		t.Fatal(err)
	}
	p := f.lastSend(t)
	if p["session_id"] != "training-source" || p["resume_only"] != true || p["cwd"] != "/home/me/"+s.healthRel() {
		t.Fatalf("report target: %v", p)
	}
	runs := waitRuns(t, s, 1)
	if runs[0].Conversation != "source" {
		t.Fatalf("report run: %+v", runs[0])
	}
	after, _ := taskByID(s, task.ID)
	if before.SessionID != after.SessionID || before.Prompt != after.Prompt {
		t.Fatal("transient selection changed stored task")
	}
	if !s.fleet.done.ConsumeReportTurn("training-source", time.Now()) {
		t.Fatal("report completion push not marked")
	}
}

func TestStrengthReportStartsTrainingChat(t *testing.T) {
	for _, gone := range []bool{false, true} {
		t.Run(map[bool]string{false: "no-pointer", true: "source-refused"}[gone], func(t *testing.T) {
			s, f, d, task, w := trainingReportFixture(t)
			day := w.Start.In(s.location(t.Context())).Format("2006-01-02")
			if gone {
				putTrainingReportChat(t, s, f, day, "gone-training")
				f.known["gone-training"] = false
			}
			sess, err := s.schedule().RunTask(task, time.Now(), time.Now(), true, false)
			if err != nil {
				t.Fatal(err)
			}
			var kept trainingChatPointer
			if ok, err := d.Setting(t.Context(), "health.training_chat", &kept); err != nil || !ok || kept.Day != day || kept.SessionID != sess.SessionID || kept.SessionID == "gone-training" || kept.MachineID != "server" {
				t.Fatalf("new training pointer: %+v %v", kept, err)
			}
			if p := f.lastSend(t); p["session_id"] != nil || p["cwd"] != "/home/me/"+s.healthRel() {
				t.Fatalf("new report chat: %v", p)
			}
			runs := waitRuns(t, s, 1)
			if runs[0].Conversation != "new" || gone && runs[0].ConversationReason != "source_unavailable" {
				t.Fatalf("report fallback: %+v", runs[0])
			}
		})
	}
}

func TestStrengthReportReplacesDeletedTrainingChat(t *testing.T) {
	s, f, d, task, workout := trainingReportFixture(t)
	day := workout.Start.In(s.location(t.Context())).Format("2006-01-02")
	putTrainingReportChat(t, s, f, day, "deleted-training-report")
	if w := serve(s, "DELETE", "/api/v1/assistant/conversations/deleted-training-report", `{"machine_id":"server"}`); w.Code != 200 {
		t.Fatalf("delete: %d %s", w.Code, w.Body)
	}
	sess, err := s.schedule().RunTask(task, time.Now(), time.Now(), true, false)
	if err != nil {
		t.Fatal(err)
	}
	var kept trainingChatPointer
	if ok, err := d.Setting(t.Context(), "health.training_chat", &kept); err != nil || !ok || kept.SessionID != sess.SessionID || kept.SessionID == "deleted-training-report" || kept.Day != day {
		t.Fatalf("deleted report chat was not replaced: %+v %v", kept, err)
	}
	if p := f.lastSend(t); p["session_id"] != nil {
		t.Fatalf("report continued deleted chat: %v", p)
	}
}

func TestNonStrengthReportUnchanged(t *testing.T) {
	for _, absent := range []bool{false, true} {
		t.Run(map[bool]string{false: "running", true: "strength-unclaimed"}[absent], func(t *testing.T) {
			s, f, _ := healthExecutionService(t)
			w := sampleWorkout()
			if absent {
				w.Activity = assistantwire.WorkoutActivityStrength
			}
			if err := s.workouts().AcceptForTest(context.Background(), w); err != nil {
				t.Fatal(err)
			}
			if absent {
				s.SetExtensions(nil)
			}
			task, ok := taskByID(s, "workout-"+w.ID)
			if !ok {
				t.Fatal("task missing")
			}
			day := w.Start.In(s.location(t.Context())).Format("2006-01-02")
			putTrainingReportChat(t, s, f, day, "unrelated-training")
			var kept trainingChatPointer
			if _, err := s.store().Setting(t.Context(), "health.training_chat", &kept); err != nil {
				t.Fatal(err)
			}
			got, selectedDay := s.workouts().PromptNow(t.Context(), task)
			if got.Prompt != task.Prompt || selectedDay != "" {
				t.Fatal("ordinary stored prompt changed")
			}
			if absent {
				checkDisabledWorkout(t, s, f, task, false)
			} else {
				if _, err := s.schedule().RunTask(task, time.Now(), time.Now(), true, false); err != nil {
					t.Fatal(err)
				}
				if p := f.lastSend(t); p["session_id"] != nil {
					t.Fatalf("non-strength used training pointer: %v", p)
				}
			}
			var after trainingChatPointer
			if _, err := s.store().Setting(t.Context(), "health.training_chat", &after); err != nil || after != kept {
				t.Fatalf("ordinary report changed pointer: %+v %v", after, err)
			}
		})
	}
}

func TestHealthMainChatContinuesStrengthAndAerobicReports(t *testing.T) {
	s, f, d, strength, _ := trainingReportFixture(t)
	ctx := t.Context()
	setSettings(t, s, func(v *Settings) {
		v.Features = choicetest.Labs(assistantwire.UILabs{HealthMainChat: assistantwire.LabOn})
	})
	const sid = "ongoing-workout-chat"
	putTrainingReportChat(t, s, f, "2001-01-01", sid)
	if err := d.PutSetting(ctx, "health.main_chat", SessionRef{MachineID: "server", SessionID: sid}); err != nil {
		t.Fatal(err)
	}
	aerobic := sampleWorkout()
	aerobic.ID = strengthReportTestID("aerobic-ongoing-" + randomHex(6))
	if err := s.workouts().AcceptForTest(ctx, aerobic); err != nil {
		t.Fatal(err)
	}
	report, ok := taskByID(s, "workout-"+aerobic.ID)
	if !ok {
		t.Fatal("aerobic workout did not enqueue a report")
	}
	for i, task := range []schedule.Task{strength, report} {
		if _, err := s.schedule().RunTask(task, time.Now(), time.Now(), true, false); err != nil {
			t.Fatal(err)
		}
		waitRuns(t, s, i+1)
		if p := f.lastSend(t); p["session_id"] != sid || p["resume_only"] != true {
			t.Fatalf("workout %s did not continue the ongoing chat: %v", task.ID, p)
		}
	}
}
