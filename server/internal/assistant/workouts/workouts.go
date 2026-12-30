package workouts

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/answerlang"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/prompts"
)

// workoutBodyMax bounds one uploaded report.
const workoutBodyMax = 1 << 20

// ErrInvalidReport is the extension's permanent refusal of a report: the phone drops it instead of sending it again.
var ErrInvalidReport = errors.New("invalid workout")

// sendReceipts is the Manager's send ledger (sent_messages, db/sent.go), which nothing expires.
type sendReceipts interface {
	ClaimSend(ctx context.Context, id, machine, session string) (string, error)
	SettleSend(ctx context.Context, id, state string) error
	ReadSendReceipt(ctx context.Context, id string) (db.SendReceipt, bool, error)
}

var _ sendReceipts = (*db.DB)(nil)

var errReceiptsUnavailable = errors.New("workout receipts unavailable")

// retiredID is the receipt that workoutID had its report task and the task went away.
func retiredID(workoutID string) string { return "health-workout:" + workoutID }

// KeepReceipt makes t's workout known for good before its task may be deleted or pruned, so an upload of it again adds no
// second task; a task that reports no workout has nothing to keep. The caller holds the schedule's lock and keeps the
// task when this fails, so it never asks the extension: the extension's own receipt may be missing just then, and
// asking would wait for the same lock. A task left from before the claim keeps the receipt the claim imports.
func (c *Component) KeepReceipt(ctx context.Context, t schedule.Task) error {
	if t.WorkoutID == "" {
		return nil
	}
	if c.workoutsBlocked(ctx) {
		return errWritesUnavailable
	}
	if c.authority == nil || !c.authority.HealthClaimed(ctx) {
		st := c.host.Store()
		if st == nil {
			return errors.New("workout storage unavailable")
		}
		return st.PutSetting(ctx, "health.workout.receipt."+t.WorkoutID, true)
	}
	receipts, ok := c.host.Store().(sendReceipts)
	if !ok {
		return errReceiptsUnavailable
	}
	if _, err := receipts.ClaimSend(ctx, retiredID(t.WorkoutID), "schedule", t.ID); err != nil {
		return err
	}
	return receipts.SettleSend(ctx, retiredID(t.WorkoutID), db.SendStateDelivered)
}

var errWritesUnavailable = errors.New("Health workout writes are unavailable")

func (c *Component) workoutsBlocked(ctx context.Context) bool {
	return c.authority != nil && c.authority.HealthWorkoutsBlocked(ctx)
}

// PromptNow is t with the Health module's strength report prompt assembled now, and the report's local start day
// (YYYY-MM-DD) for the training chat; t unchanged and "" when t is no workout report in the Health space or the module
// gives none.
func (c *Component) PromptNow(ctx context.Context, t schedule.Task) (schedule.Task, string) {
	if !t.HealthWorkoutReport() {
		return t, ""
	}
	p, ok, err := c.host.HealthWorkoutReport(ctx, t.WorkoutID, answerlang.Of(c.host.Hello(ctx).Locale))
	if err != nil {
		c.host.Logf("workout report %s: assembled prompt unavailable, using the stored one: %v", t.WorkoutID, err)
	}
	if ok && err == nil {
		t.Prompt, t.PromptSelections = p.Prompt, false
		return t, p.Start.In(c.host.Location(ctx)).Format("2006-01-02")
	}
	return t, ""
}

// Routes serves the upload's route, which only a device that may do everything (requestrole.Full) may use.
func (c *Component) Routes() { c.RoutesOn(c.host) }

// RoutesOn registers the workout routes through r. Production supplies the kernel-backed route port; component tests
// supply their fake Host. The route checks who sends and how much, and hands the report on as it came: the extension
// checks it, asks EnsureClaimedTask for its task and keeps its receipt.
func (c *Component) RoutesOn(r platform.Routes) {
	r.Handle("POST /api/v1/assistant/health/workouts", func(w http.ResponseWriter, r *http.Request) {
		blocked := c.workoutsBlocked(r.Context())
		if !blocked && (c.authority == nil || !c.authority.HealthClaimed(r.Context())) {
			http.NotFound(w, r) // nothing takes workouts
			return
		}
		if !requestrole.Full(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, workoutBodyMax))
		if err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				apierr.Write(w, http.StatusRequestEntityTooLarge, err)
			} else { // it broke off on its way: the phone sends it again
				apierr.Write(w, http.StatusServiceUnavailable, err)
			}
			return
		}
		if blocked {
			err = errWritesUnavailable
		} else {
			err = c.authority.SubmitClaimedWorkout(r.Context(), body)
		}
		switch {
		case errors.Is(err, ErrInvalidReport):
			apierr.Write(w, http.StatusBadRequest, err)
		case err != nil:
			apierr.Write(w, http.StatusServiceUnavailable, err)
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"accepted":true}`))
		}
	})
}

// EnsureClaimedTask is the WorkoutTaskPort implementation for the claimed plugin: it creates or returns the
// deterministic workout-<id> schedule task in the Health space. The plugin owns its durable business receipt and
// commits it only after this call succeeds; the Manager never replays history and never routes the task to main chat.
// A task the owner has since moved to another space or switched off is still the workout's: it is left as it is.
// A workout whose task went away (KeepReceipt) answers as one that has it, so the plugin commits its receipt and no
// second task is made.
// report is the validated report JSON document the plugin submitted; it seeds the task prompt so cardio workouts keep
// their measurements, while a strength task is re-rendered with the per-set context at PromptNow time.
func (c *Component) EnsureClaimedTask(ctx context.Context, taskID, workoutID, title, activity, report string) (string, bool, error) {
	if taskID == "" || workoutID == "" {
		return "", false, errors.New("workout task identity is required")
	}
	if c.workoutsBlocked(ctx) {
		return "", false, errWritesUnavailable
	}
	sc, err := c.host.LockedSchedule(ctx)
	if err != nil {
		return "", false, err
	}
	defer sc.Mu.Unlock()
	if i := sc.IndexLocked(taskID); i >= 0 {
		if sc.Tasks[i].WorkoutID != workoutID {
			return "", false, errors.New("workout task belongs to another workout")
		}
		return taskID, false, nil
	}
	receipts, ok := c.host.Store().(sendReceipts)
	if !ok {
		return "", false, errReceiptsUnavailable
	}
	if _, retired, err := receipts.ReadSendReceipt(ctx, retiredID(workoutID)); err != nil {
		return "", false, err
	} else if retired {
		return taskID, false, nil
	}
	now := time.Now().UTC()
	task := schedule.Task{
		ID: taskID, WorkoutID: workoutID, Title: title,
		Prompt:    prompts.RenderWorkoutReport(prompts.WorkoutReport{Data: report}),
		Repeat:    schedule.RepeatOnce,
		At:        now,
		Enabled:   true,
		Space:     identity.SpaceHealth,
		CreatedBy: "device",
		CreatedAt: now,
	}
	if err := c.host.SaveLocked(sc, append(slices.Clone(sc.Tasks), task)); err != nil {
		return "", false, err
	}
	return taskID, true, nil
}
