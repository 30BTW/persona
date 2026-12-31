// Package healthtell is the assistant-side bridge for the CLAIMED official Health plugin. It owns the domain-neutral
// host action dispatch reached through extmgr's generic "host." namespace and the trusted host adapters the plugin
// calls. Health business rules and pages stay in the plugin; this package only authorizes and executes host-owned
// actions (conversation delivery, schedule tasks, view projection).
package healthtell

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/workouts"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/healthhost"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

const namespace = "health."

// TellPort is the subset of the Tell component the bridge needs.
type TellPort interface {
	SyncPreferences(assistantwire.HealthPreferencesSyncParams)
	DeliverClaimed(ctx context.Context, id, text, key string, receivedAt time.Time) (ClaimedDelivery, error)
	ClaimedReceipt(ctx context.Context, key string) (found bool, deliveryID string, accepted bool, at time.Time, err error)
}

// WorkoutTaskPort creates the Manager-owned deterministic schedule task.
type WorkoutTaskPort interface {
	EnsureClaimedTask(ctx context.Context, taskID, workoutID, title, activity, report string) (string, bool, error)
}

// StateFunc returns the host-owned enablement/notification gate snapshot.
type StateFunc func(context.Context) assistantwire.HealthStateResult

// Bridge dispatches host.health.* calls from the claimed plugin.
type Bridge struct {
	tell     TellPort
	workouts WorkoutTaskPort
	state    StateFunc
}

// New builds a bridge; nil ports fail their methods closed.
func NewBridge(tell TellPort, workoutTasks WorkoutTaskPort, state StateFunc) *Bridge {
	return &Bridge{tell: tell, workouts: workoutTasks, state: state}
}

// Request implements the component Request hook used by BusHub.request. It returns handled=false for other methods.
func (b *Bridge) Request(ctx context.Context, method string, params json.RawMessage) (any, bool, error) {
	if !strings.HasPrefix(method, "host."+namespace) {
		return nil, false, nil
	}
	if assistantwire.ExtensionCaller(ctx) != healthhost.ProviderID {
		return nil, true, &rpc.Error{Code: "permission_denied", Message: "health host action requires the claimed health extension"}
	}
	switch strings.TrimPrefix(method, "host."+namespace) {
	case "tell.deliver":
		out, err := b.tellDeliver(ctx, params)
		return out, true, err
	case "tell.receipt":
		out, err := b.tellReceipt(ctx, params)
		return out, true, err
	case "workout.task":
		out, err := b.workoutTask(ctx, params)
		return out, true, err
	case "preferences.sync":
		in, err := decode[assistantwire.HealthPreferencesSyncParams](params)
		if err != nil || !in.Valid() {
			return nil, true, &rpc.Error{Code: "invalid_params", Message: "a conversation preference and positive revision are required"}
		}
		if b.tell == nil {
			return nil, true, &rpc.Error{Code: "unavailable", Message: "health preferences unavailable"}
		}
		b.tell.SyncPreferences(in)
		return struct{}{}, true, nil
	case "state":
		out, err := b.healthState(ctx, params)
		return out, true, err
	default:
		return nil, true, &rpc.Error{Code: "unknown_method", Message: "unknown health host action"}
	}
}

func decode[T any](params json.RawMessage) (T, error) {
	var in T
	dec := json.NewDecoder(bytes.NewReader(params))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return in, &rpc.Error{Code: "invalid_params", Message: err.Error()}
	}
	return in, nil
}

func (b *Bridge) tellDeliver(ctx context.Context, params json.RawMessage) (any, error) {
	in, err := decode[assistantwire.HealthTellDeliverParams](params)
	if err != nil {
		return nil, err
	}
	if in.TellID == "" || in.Text == "" || in.IdempotencyKey == "" {
		return nil, &rpc.Error{Code: "invalid_params", Message: "tell id, text and idempotency key are required"}
	}
	if b.tell == nil {
		return nil, &rpc.Error{Code: "unavailable", Message: "health tell delivery unavailable"}
	}
	out, err := b.tell.DeliverClaimed(ctx, string(in.TellID), in.Text, in.IdempotencyKey, in.ReceivedAt)
	if errors.Is(err, ErrHealthDisabled) || errors.Is(err, ErrDeliveryWaits) {
		return assistantwire.HealthTellDeliverResult{Disabled: true}, nil
	}
	if err != nil {
		return nil, err
	}
	return assistantwire.HealthTellDeliverResult{
		Accepted:   out.accepted,
		Unknown:    out.unknown,
		DeliveryID: assistantwire.HealthDeliveryID(out.deliveryID),
		MachineID:  wireids.MachineID(out.machineID),
		SessionID:  wireids.SessionID(out.sessionID),
	}, nil
}

func (b *Bridge) tellReceipt(ctx context.Context, params json.RawMessage) (any, error) {
	in, err := decode[assistantwire.HealthTellReceiptParams](params)
	if err != nil {
		return nil, err
	}
	if in.Key == "" {
		return nil, &rpc.Error{Code: "invalid_params", Message: "key is required"}
	}
	if b.tell == nil {
		return nil, &rpc.Error{Code: "unavailable", Message: "health tell receipt unavailable"}
	}
	found, deliveryID, accepted, at, err := b.tell.ClaimedReceipt(ctx, in.Key)
	if err != nil {
		return nil, err
	}
	res := assistantwire.HealthTellReceiptResult{Found: found, DeliveryID: assistantwire.HealthDeliveryID(deliveryID), Accepted: accepted}
	if accepted {
		res.DeliveredAt = at.UTC().Format(time.RFC3339)
	}
	return res, nil
}

func (b *Bridge) workoutTask(ctx context.Context, params json.RawMessage) (any, error) {
	in, err := decode[assistantwire.HealthWorkoutTaskParams](params)
	if err != nil {
		return nil, err
	}
	if in.TaskID == "" || in.WorkoutID == "" || in.IdempotencyKey == "" {
		return nil, &rpc.Error{Code: "invalid_params", Message: "task id, workout id and idempotency key are required"}
	}
	if b.workouts == nil {
		return nil, &rpc.Error{Code: "unavailable", Message: "health workout scheduling unavailable"}
	}
	taskID, created, err := b.workouts.EnsureClaimedTask(ctx, string(in.TaskID), string(in.WorkoutID), in.Title, in.Activity, string(in.Report))
	if err != nil {
		return nil, err
	}
	return assistantwire.HealthWorkoutTaskResult{TaskID: assistantwire.HealthWorkoutTaskID(taskID), Created: created, Space: identity.SpaceHealth}, nil
}

func (b *Bridge) healthState(ctx context.Context, params json.RawMessage) (any, error) {
	if err := decodeEmpty(params); err != nil {
		return nil, err
	}
	if b.state == nil {
		return assistantwire.HealthStateResult{}, nil
	}
	return b.state(ctx), nil
}

// decodeEmpty requires the state request to carry no body fields.
func decodeEmpty(params json.RawMessage) error {
	_, err := decode[assistantwire.HealthStateParams](params)
	return err
}

var _ WorkoutTaskPort = (*workouts.Component)(nil)
var _ TellPort = (*Component)(nil)
