package assistantwire

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Strong identifier types for the Health host RPC contract. They remain JSON strings on the wire but keep the
// Manager-side boundary typed so task, tell and delivery ids cannot be confused with arbitrary text.
type (
	// HealthTellID is the plugin-owned fact id.
	HealthTellID string
	// HealthDeliveryID names the host's send receipt: the plugin's idempotency key.
	HealthDeliveryID string
	// HealthWorkoutID is the plugin's durable workout report id.
	HealthWorkoutID string
	// HealthWorkoutTaskID is the deterministic schedule task id (workout-<workout id>).
	HealthWorkoutTaskID string
)

// Health host-call contract. The claimed official Health plugin calls these methods over its process connection
// (ext.Hub.Call) through the generic domain-neutral "host." prefix in extmgr. extmgr only authenticates the exact
// active claimed installation and forwards the call in-process; all Health orchestration lives in the assistant's
// health host package. The plugin module defines its own JSON mirrors because it may not import server packages.
const (
	// HealthTellDeliverMethod asks the Manager to send one plugin-owned Tell into the trusted Health conversation
	// pipeline. The Manager owns target selection, reservation and send; the plugin keeps the business fact.
	HealthTellDeliverMethod = "host.health.tell.deliver"
	// HealthTellReceiptMethod looks up the original send answer after a lost acknowledgement.
	HealthTellReceiptMethod = "host.health.tell.receipt"
	// HealthWorkoutTaskMethod creates or returns the deterministic workout schedule task.
	HealthWorkoutTaskMethod = "host.health.workout.task"
	// HealthStateMethod reports the owner's current Health enablement and notification gates so the plugin can
	// pause its own reminder/tell workers without the host interpreting occurrence or tell business state.
	HealthStateMethod = "host.health.state"
	// HealthPreferencesSyncMethod publishes a committed preference without granting any routing authority.
	HealthPreferencesSyncMethod = "host.health.preferences.sync"
)

// HealthTellDeliverParams is one trusted delivery request. Session, machine and approval fields are deliberately
// absent: the Manager chooses and reserves the destination itself, and no tool argument can supply one.
type HealthTellDeliverParams struct {
	TellID         HealthTellID `json:"tell_id"`
	Text           string       `json:"text"`
	IdempotencyKey string       `json:"idempotency_key"`
	Source         string       `json:"source,omitempty"`
	Timezone       string       `json:"timezone,omitempty"`
	// ReceivedAt is when the owner said it, which picks the day's training chat. A plugin from before the Manager kept
	// send receipts leaves it out; its sentences may be left over from then, so they wait.
	ReceivedAt time.Time `json:"received_at,omitzero"`
}

// HealthTellDeliverResult distinguishes acceptance from an unknown outcome and reports the reserved destination.
// Disabled means nothing was sent and the sentence waits without using an attempt.
type HealthTellDeliverResult struct {
	Accepted   bool              `json:"accepted"`
	Unknown    bool              `json:"unknown,omitempty"`
	Disabled   bool              `json:"disabled,omitempty"`
	DeliveryID HealthDeliveryID  `json:"delivery_id,omitempty"`
	MachineID  wireids.MachineID `json:"machine_id,omitempty"`
	SessionID  wireids.SessionID `json:"session_id,omitempty"`
}

// HealthTellReceiptParams looks up one idempotency key.
type HealthTellReceiptParams struct {
	Key string `json:"key"`
}

// HealthTellReceiptResult is the stored original delivery answer. Found without Accepted is a send still in doubt; not
// Found is proof that nothing went out. DeliveredAt is when the accepted send went out, RFC3339 UTC.
type HealthTellReceiptResult struct {
	Found       bool             `json:"found"`
	DeliveryID  HealthDeliveryID `json:"delivery_id,omitempty"`
	Accepted    bool             `json:"accepted,omitempty"`
	DeliveredAt string           `json:"delivered_at,omitempty"`
}

// HealthWorkoutTaskParams is the deterministic task identity the plugin submits after validating a workout report.
type HealthWorkoutTaskParams struct {
	TaskID         HealthWorkoutTaskID `json:"task_id"`
	WorkoutID      HealthWorkoutID     `json:"workout_id"`
	IdempotencyKey string              `json:"idempotency_key"`
	Title          string              `json:"title,omitempty"`
	Activity       string              `json:"activity,omitempty"`
	TrainingDay    string              `json:"training_day,omitempty"`
	Timezone       string              `json:"timezone,omitempty"`
	// Report is the validated workout report JSON document (the first JSON value
	// the plugin decoded). The schedule task embeds it verbatim in the report
	// prompt so cardio workouts keep duration, distance, heart rate and splits.
	// It is a named document type rather than a weak json.RawMessage field.
	Report HealthWorkoutReportDocument `json:"report,omitempty"`
}

// HealthWorkoutReportDocument is the validated workout report JSON document. It
// stays a named string on the wire so the contract keeps the raw-JSON value
// without introducing a weak json.RawMessage field.
type HealthWorkoutReportDocument string

// HealthWorkoutTaskResult returns the durable schedule task and whether this call created it.
type HealthWorkoutTaskResult struct {
	TaskID  HealthWorkoutTaskID `json:"task_id"`
	Created bool                `json:"created"`
	Space   string              `json:"space,omitempty"`
}

// HealthStateParams is an empty request; the extension id is authenticated in the context.
type HealthStateParams struct{}

// HealthStateResult is the host-owned gate snapshot for the plugin workers. Standby and quiet mirror the legacy
// Health module's notification policy; timezone is the owner's IANA zone for occurrence scheduling.
type HealthStateResult struct {
	Enabled  bool   `json:"enabled"`
	Claimed  bool   `json:"claimed"`
	Standby  bool   `json:"standby,omitempty"`
	Quiet    bool   `json:"quiet,omitempty"`
	Timezone string `json:"timezone,omitempty"`
	// LegacyOngoingChat is for one-time import only. Omit it if the profile could not be read.
	LegacyOngoingChat proto.OptionalBool `json:"legacy_ongoing_chat,omitzero"`
}

// HealthPreferencesSyncParams deliberately carries no conversation identity.
type HealthPreferencesSyncParams struct {
	OngoingMainChat proto.OptionalBool `json:"ongoing_main_chat"`
	Revision        int64              `json:"revision"`
}

// Valid distinguishes a saved opt-out from a missing preference.
func (p HealthPreferencesSyncParams) Valid() bool {
	return p.Revision > 0 && (p.OngoingMainChat == proto.BoolTrue || p.OngoingMainChat == proto.BoolFalse)
}

// HealthConversationPreferences is the read-only snapshot. Before import the extension has no revision.
type HealthConversationPreferences struct {
	HealthPreferencesSyncParams
	Initialized bool `json:"initialized"`
}
