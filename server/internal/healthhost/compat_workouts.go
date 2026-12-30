package healthhost

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
)

const compatWorkoutsSuffix = "/assistant/health/workouts"

// ErrWorkoutRefused is the plugin's permanent refusal of a report.
var ErrWorkoutRefused = errors.New("health workout report refused")

// ClaimedWorkouts hands workout uploads to the claimed Health plugin, which checks them, asks for their task and keeps
// their receipts.
type ClaimedWorkouts struct {
	transport CompatTransport
}

// NewClaimedWorkouts adapts the extension transport when the composition provides one. A nil transport fails every
// upload retryably instead of acknowledging one that was not stored.
func NewClaimedWorkouts(source any) ClaimedWorkouts {
	transport, _ := source.(CompatTransport)
	return ClaimedWorkouts{transport: transport}
}

// SubmitClaimedWorkout answers nil once the plugin has the report's task and receipt. A plugin from before it made the
// task itself refuses an upload that names none, before it stores anything, so the phone keeps the report and sends it
// again after the plugin is updated.
func (c ClaimedWorkouts) SubmitClaimedWorkout(ctx context.Context, report []byte) error {
	if c.transport == nil {
		return errors.New("claimed Health workout transport is unavailable")
	}
	req, err := newCompatRequest(ctx, http.MethodPost, compatWorkoutsSuffix, bytes.NewReader(report))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	answer := httptest.NewRecorder()
	if err := dispatchCompat(c.transport, answer, req, compatWorkoutsSuffix); err != nil {
		return err
	}
	switch answer.Code {
	case http.StatusOK:
		return nil
	case http.StatusBadRequest:
		return ErrWorkoutRefused
	}
	return fmt.Errorf("health workout upload failed: status %d", answer.Code)
}
