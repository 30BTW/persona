//go:build !assistant_shard || assistant_schedule

package assistant

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/prompts"
)

func sampleWorkout() platformtest.WorkoutUpload {
	now := time.Now().UTC().Truncate(time.Second)
	return platformtest.WorkoutUpload{ID: "12345678-1234-1234-1234-123456789abc", Title: "Workout report", Activity: "Running", EnabledAt: now.Add(-2 * time.Hour), Start: now.Add(-time.Hour), End: now, Duration: 3600}
}

// The extension's receipt was never written, the owner deletes the report, and the phone sends it again after a
// restart: on the real database the deleted report stays deleted.
func TestWorkoutReceiptSurvivesRestartAndDeletion(t *testing.T) {
	store := scheduleStore(t)
	ctx := t.Context()
	v := sampleWorkout()
	v.ID = strengthReportTestID("restart-" + randomHex(6))
	boot := func() *Service { // a new extension too: it has no receipt of anything before
		s := newServiceOn(t, newFakeHub(), store)
		newClaimedHealthExt(s)
		return s
	}
	platformtest.UploadWorkout(t, boot(), v)
	s := boot()
	platformtest.UploadWorkout(t, s, v)
	tasks := s.schedule().TasksView(ctx, nil)
	if len(tasks) != 1 || tasks[0].Space != SpaceHealth || tasks[0].Repeat != schedule.RepeatOnce {
		t.Fatalf("tasks: %+v", tasks)
	}
	if ok, err := s.schedule().DeleteTask(ctx, tasks[0].ID); err != nil || !ok {
		t.Fatalf("delete: %v %v", ok, err)
	}
	s = boot()
	platformtest.UploadWorkout(t, s, v)
	if tasks := s.schedule().TasksView(ctx, nil); len(tasks) != 0 {
		t.Fatal("retry recreated deleted report")
	}
}

// The schedule keeps a report whose receipt cannot be written.
func TestWorkoutReportStaysWhenItsReceiptCannotBeKept(t *testing.T) {
	st := &healthTellMemStore{}
	s := newServiceOn(t, newFakeHub(), st)
	newClaimedHealthExt(s)
	v := sampleWorkout()
	platformtest.UploadWorkout(t, s, v)
	for _, lost := range []bool{true, false} {
		if lost {
			st.LoseSettles = 1
		}
		_, err := s.schedule().DeleteTask(t.Context(), "workout-"+v.ID)
		if _, left := taskByID(s, "workout-"+v.ID); (err != nil) != lost || left != lost {
			t.Fatalf("receipt lost %v: delete error %v, report left %v", lost, err, left)
		}
	}
}

func TestGoldenWorkoutReport(t *testing.T) {
	golden(t, "workout_report", prompts.RenderWorkoutReport(prompts.WorkoutReport{Data: `{"activity":"Running","duration":600,"heart_rate":[]}`}))
}

func TestWorkoutUploadRequiresFullRole(t *testing.T) {
	s := newServiceOn(t, newFakeHub(), &memStore{})
	newClaimedHealthExt(s)
	for _, role := range []string{"answer", "read", "extension", "full"} {
		t.Run(role, func(t *testing.T) {
			// Invalid input reaches validation only after the role check; it never creates a task.
			r := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/health/workouts", strings.NewReader(`{}`))
			r.Header.Set(RoleHeader, role)
			w := httptest.NewRecorder()
			s.ServeHTTP(w, r)
			want := http.StatusForbidden
			if role == "full" {
				want = http.StatusBadRequest
			}
			if w.Code != want {
				t.Fatalf("status = %d, want %d: %s", w.Code, want, w.Body.String())
			}
		})
	}
}
