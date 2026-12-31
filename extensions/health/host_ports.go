package main

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/devices"
)

// Plugin -> Manager host RPC methods. The strings mirror
// assistantwire.Health* in the server module; the plugin must not import server
// packages, so the JSON mirrors are declared here verbatim.
const (
	hostTellDeliverMethod = "host.health.tell.deliver"
	hostTellReceiptMethod = "host.health.tell.receipt"
	hostWorkoutTaskMethod = "host.health.workout.task"
	hostStateMethod       = "host.health.state"

	hostPreferencesSyncMethod  = "host.health.preferences.sync"
	hostPreferencesSyncTimeout = 2 * time.Second

	hostStateTTL = 10 * time.Second
)

var errHostHealthUnavailable = errors.New("health host state unavailable")

type hostTellDeliverParams struct {
	TellID         string `json:"tell_id"`
	Text           string `json:"text"`
	IdempotencyKey string `json:"idempotency_key"`
	Source         string `json:"source,omitempty"`
	Timezone       string `json:"timezone,omitempty"`
	// ReceivedAt tells the Manager the training day, and that this version holds
	// its left-over sentences back itself.
	ReceivedAt time.Time `json:"received_at"`
}

type hostTellDeliverResult struct {
	Accepted   bool   `json:"accepted"`
	Unknown    bool   `json:"unknown,omitempty"`
	Disabled   bool   `json:"disabled,omitempty"`
	DeliveryID string `json:"delivery_id,omitempty"`
	MachineID  string `json:"machine_id,omitempty"`
	SessionID  string `json:"session_id,omitempty"`
}

type hostTellReceiptParams struct {
	Key string `json:"key"`
}

type hostTellReceiptResult struct {
	Found       bool   `json:"found"`
	DeliveryID  string `json:"delivery_id,omitempty"`
	Accepted    bool   `json:"accepted,omitempty"`
	DeliveredAt string `json:"delivered_at,omitempty"`
}

type hostWorkoutTaskParams struct {
	TaskID         string `json:"task_id"`
	WorkoutID      string `json:"workout_id"`
	IdempotencyKey string `json:"idempotency_key"`
	Title          string `json:"title,omitempty"`
	Activity       string `json:"activity,omitempty"`
	TrainingDay    string `json:"training_day,omitempty"`
	Timezone       string `json:"timezone,omitempty"`
	Report         string `json:"report,omitempty"`
}

type hostWorkoutTaskResult struct {
	TaskID  string `json:"task_id"`
	Created bool   `json:"created"`
	Space   string `json:"space,omitempty"`
}

type hostHealthState struct {
	Enabled  bool   `json:"enabled"`
	Claimed  bool   `json:"claimed"`
	Standby  bool   `json:"standby,omitempty"`
	Quiet    bool   `json:"quiet,omitempty"`
	Timezone string `json:"timezone,omitempty"`

	// Nil means the host did not supply a choice to import.
	LegacyOngoingChat *bool `json:"legacy_ongoing_chat,omitempty"`
}

func syncConversationPreferences(ctx context.Context, hub *ext.Hub, prefs conversationPreferences) error {
	ctx, cancel := context.WithTimeout(ctx, hostPreferencesSyncTimeout)
	defer cancel()
	params := struct {
		OngoingMainChat bool  `json:"ongoing_main_chat"`
		Revision        int64 `json:"revision"`
	}{OngoingMainChat: prefs.OngoingMainChat, Revision: prefs.Revision}
	err := hub.Call(ctx, hostPreferencesSyncMethod, params, nil)
	var rpcErr *ext.Error
	if errors.As(err, &rpcErr) {
		switch rpcErr.Code {
		case wire.ErrorCodeUnknownMethod, wire.ErrorCodeUnsupported, "method_not_found":
			return nil
		}
	}
	return err
}

type healthStatePort interface {
	State(context.Context) (hostHealthState, error)
}

// hostStateClient caches the gate snapshot briefly and coalesces concurrent
// refreshes with a single flight. A failed lookup is never cached: callers fail
// closed and retry on the next round.
type hostStateClient struct {
	hub *ext.Hub
	ttl time.Duration

	mu      sync.Mutex
	cached  hostHealthState
	expires time.Time
	flight  *hostStateFlight
}

type hostStateFlight struct {
	done  chan struct{}
	state hostHealthState
	err   error
}

var _ healthStatePort = (*hostStateClient)(nil)

func newHostStateClient(hub *ext.Hub) *hostStateClient {
	return &hostStateClient{hub: hub, ttl: hostStateTTL}
}

func (c *hostStateClient) State(ctx context.Context) (hostHealthState, error) {
	if c == nil || c.hub == nil {
		return hostHealthState{}, errHostHealthUnavailable
	}
	ttl := c.ttl
	if ttl <= 0 {
		ttl = hostStateTTL
	}

	c.mu.Lock()
	if time.Now().Before(c.expires) {
		state := c.cached
		c.mu.Unlock()
		return state, nil
	}
	if f := c.flight; f != nil {
		c.mu.Unlock()
		select {
		case <-f.done:
			return f.state, f.err
		case <-ctx.Done():
			return hostHealthState{}, ctx.Err()
		}
	}
	f := &hostStateFlight{done: make(chan struct{})}
	c.flight = f
	c.mu.Unlock()

	state, err := c.fetch(ctx)

	c.mu.Lock()
	if err == nil {
		c.cached = state
		c.expires = time.Now().Add(ttl)
	}
	f.state = state
	f.err = err
	c.flight = nil
	close(f.done)
	c.mu.Unlock()
	return state, err
}

func (c *hostStateClient) fetch(ctx context.Context) (hostHealthState, error) {
	var state hostHealthState
	if err := c.hub.Call(ctx, hostStateMethod, struct{}{}, &state); err != nil {
		return hostHealthState{}, err
	}
	return state, nil
}

// hostTellDelivery adapts the devices TellDelivery port to the Manager's
// trusted conversation pipeline.
type hostTellDelivery struct {
	hub *ext.Hub
}

var _ devices.TellDelivery = (*hostTellDelivery)(nil)

func (d *hostTellDelivery) DeliverTell(ctx context.Context, cmd devices.TellDeliveryCommand) (devices.TellDeliveryResult, error) {
	var res hostTellDeliverResult
	err := d.hub.Call(ctx, hostTellDeliverMethod, hostTellDeliverParams{
		TellID:         cmd.TellID,
		Text:           cmd.Text,
		IdempotencyKey: cmd.IdempotencyKey,
		Source:         string(cmd.Source),
		Timezone:       cmd.UserTimezone,
		ReceivedAt:     cmd.ReceivedAt,
	}, &res)
	if err != nil {
		return devices.TellDeliveryResult{}, err
	}
	switch {
	case res.Disabled:
		return devices.TellDeliveryResult{}, devices.ErrDeliveryDisabled
	case res.Unknown:
		return devices.TellDeliveryResult{Unknown: true}, devices.ErrDeliveryUnknown
	case !res.Accepted:
		return devices.TellDeliveryResult{}, devices.ErrUnavailable
	default:
		return devices.TellDeliveryResult{Accepted: true, DeliveryID: res.DeliveryID}, nil
	}
}

func (d *hostTellDelivery) TellDeliveryReceipt(ctx context.Context, key string) (devices.TellDeliveryReceipt, bool, error) {
	var res hostTellReceiptResult
	if err := d.hub.Call(ctx, hostTellReceiptMethod, hostTellReceiptParams{Key: key}, &res); err != nil {
		return devices.TellDeliveryReceipt{}, false, err
	}
	receipt := devices.TellDeliveryReceipt{Key: key, DeliveryID: res.DeliveryID, Accepted: res.Accepted}
	if res.DeliveredAt != "" {
		if at, err := time.Parse(time.RFC3339, res.DeliveredAt); err == nil {
			receipt.DeliveredAt = at
		}
	}
	return receipt, res.Found, nil
}

// hostTaskCaller is the subset of *ext.Hub the workout task port uses; tests substitute a stand-in.
type hostTaskCaller interface {
	Call(ctx context.Context, method string, params, out any) error
}

// hostWorkoutTasks adapts the deterministic workout task port.
type hostWorkoutTasks struct {
	hub hostTaskCaller
}

var _ devices.WorkoutTaskPort = (*hostWorkoutTasks)(nil)

func (p *hostWorkoutTasks) EnsureWorkoutTask(ctx context.Context, task devices.WorkoutTask) (devices.WorkoutTaskConfirmation, error) {
	params := hostWorkoutTaskParams{
		TaskID:         task.ID,
		WorkoutID:      task.WorkoutID,
		IdempotencyKey: task.IdempotencyKey,
		Title:          task.Title,
		Activity:       task.Activity,
		TrainingDay:    task.TrainingDay.Date,
		Report:         task.ReportDocument,
	}
	var res hostWorkoutTaskResult
	err := p.hub.Call(ctx, hostWorkoutTaskMethod, params, &res)
	if err != nil && params.Report != "" && hostTaskRejectsReport(err) {
		// An older hub decodes with DisallowUnknownFields and rejects the additive report field as
		// invalid_params. Retry once without it so the task and its receipt are still created; capability is
		// detected from the wire error, never from a version string. Other errors (unavailable, network) do not
		// degrade, and a hub that accepts report succeeds on the first call with the full payload.
		params.Report = ""
		err = p.hub.Call(ctx, hostWorkoutTaskMethod, params, &res)
	}
	if err != nil {
		return devices.WorkoutTaskConfirmation{}, err
	}
	if res.TaskID == "" {
		return devices.WorkoutTaskConfirmation{}, devices.ErrDeliveryUnknown
	}
	return devices.WorkoutTaskConfirmation{TaskID: res.TaskID, Created: res.Created}, nil
}

// hostTaskRejectsReport reports the strict-decoder rejection an older hub returns for the unknown report field.
// Code is the stable wire contract; the decoder message is intentionally not matched.
func hostTaskRejectsReport(err error) bool {
	var wireErr *ext.Error
	return errors.As(err, &wireErr) && wireErr.Code == "invalid_params"
}

func (svc *service) hostInstallationRef() string {
	svc.runtimeMu.RLock()
	defer svc.runtimeMu.RUnlock()
	return svc.hostInstallation
}

func (svc *service) setHostInstallation(ref string) {
	svc.runtimeMu.Lock()
	defer svc.runtimeMu.Unlock()
	svc.hostInstallation = ref
}

func (svc *service) stateGate() healthStatePort {
	svc.runtimeMu.RLock()
	defer svc.runtimeMu.RUnlock()
	return svc.hostState
}

// reminderSendAllowed applies single-worker ownership (the plugin may only
// send when it holds the claimed authority), host enablement and the
// standby/quiet-push gates. A failed state lookup fails closed. In LEGACY
// authority Claimed is false even when Enabled is true, because the host's
// legacy workers own sending; the plugin must stay idle.
func (svc *service) reminderSendAllowed(ctx context.Context) bool {
	gate := svc.stateGate()
	if gate == nil {
		return false
	}
	state, err := gate.State(ctx)
	if err != nil {
		return false
	}
	return state.Claimed && state.Enabled && !state.Standby && !state.Quiet
}

// tellDeliveryAllowed gates the Tell background loop with the same single
// worker ownership and enablement. Standby/quiet only suppress notifications,
// not owner conversation messages.
func (svc *service) tellDeliveryAllowed(ctx context.Context) bool {
	gate := svc.stateGate()
	if gate == nil {
		return false
	}
	state, err := gate.State(ctx)
	if err != nil {
		return false
	}
	return state.Claimed && state.Enabled
}
