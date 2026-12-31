package knowledge

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
)

const (
	archivePauseMaxTTL = 3600
	archiveControlBody = 1024
)

type archivePause struct {
	startedAt time.Time
	expiresAt time.Time
}

type archiveTimer interface {
	Stop() bool
}

// The override belongs to one manager. Only archive maintenance and its scan
// lane consult it. Neither the engine nor the scheduler waits for a resume.
// paused reads an atomic deadline so holding mu never blocks a background
// checkpoint or a foreground request.
type archiveControl struct {
	resume chan struct{}
	until  atomic.Pointer[archivePause]
	mu     sync.Mutex
	timer  archiveTimer
	// now and afterFunc are injected by deterministic expiry tests. The zero
	// values use the process clock and real timers.
	now       func() time.Time
	afterFunc func(time.Duration, func()) archiveTimer
	action    string
	actor     string
	reason    string
	actionAt  time.Time
	scans     map[context.Context]context.CancelFunc
	stopped   bool
}

func (a *archiveControl) clockNow() time.Time {
	if a.now != nil {
		return a.now()
	}
	return time.Now()
}

func (a *archiveControl) schedule(d time.Duration, fn func()) archiveTimer {
	if a.afterFunc != nil {
		return a.afterFunc(d, fn)
	}
	return time.AfterFunc(d, fn)
}

func (a *archiveControl) paused() bool {
	pause := a.until.Load()
	return pause != nil && a.clockNow().Before(pause.expiresAt)
}

// Register only scans that already honor cancellation between records. Never
// propagate a pause to ingestion, chat compression writes or live sweeps.
func (a *archiveControl) scan(ctx context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancel(ctx)
	a.mu.Lock()
	if a.stopped || a.paused() {
		cancel()
	} else {
		if a.scans == nil {
			a.scans = make(map[context.Context]context.CancelFunc)
		}
		a.scans[ctx] = cancel
	}
	a.mu.Unlock()
	return ctx, func() {
		cancel()
		a.mu.Lock()
		delete(a.scans, ctx)
		a.mu.Unlock()
	}
}

func (a *archiveControl) stop() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.stopped = true
	if a.timer != nil {
		a.timer.Stop()
	}
	for _, cancel := range a.scans {
		cancel()
	}
}

type archiveCommand struct {
	action, reason string
	seconds        int
}

type archiveStatus struct {
	Paused             bool   `json:"paused"`
	Source             string `json:"source"`
	RuntimePaused      bool   `json:"runtime_paused"`
	EnvironmentPaused  bool   `json:"environment_paused"`
	Environment        string `json:"environment_mode"`
	Remaining          int    `json:"remaining_seconds"`
	PausedAt           string `json:"paused_at,omitempty"`
	Expires            string `json:"expires_at,omitempty"`
	Action             string `json:"last_action,omitempty"`
	Actor              string `json:"last_actor,omitempty"`
	LastActionAt       string `json:"last_action_at,omitempty"`
	Reason             string `json:"reason,omitempty"`
	EnvironmentWarning string `json:"warning,omitempty"`
}

func archiveTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func archivePauseSource(runtime, environment bool) string {
	switch {
	case runtime && environment:
		return "both"
	case runtime:
		return "runtime"
	case environment:
		return "env"
	default:
		return "none"
	}
}

func (a *archiveControl) clearTimerLocked() {
	if a.timer != nil {
		a.timer.Stop()
		a.timer = nil
	}
}

// A timer, a status read and a replacement command all check the current
// monotonic deadline under the same lock. A late callback cannot undo a renewal.
func (c *Component) archiveMaintenance(cmd archiveCommand, actor string) (archiveStatus, bool) {
	a := &c.archiveControl
	a.mu.Lock()
	if a.stopped {
		a.mu.Unlock()
		return archiveStatus{}, false
	}
	now := a.clockNow()
	current := a.until.Load()
	hadPause := current != nil
	expired := hadPause && !now.Before(current.expiresAt)
	expiredReason := ""
	if expired {
		expiredReason = a.reason
		a.clearTimerLocked()
		a.action, a.actor, a.actionAt = "expire", "timer", now
		a.until.Store(nil)
		current = nil
	}
	if cmd.action != "" {
		a.clearTimerLocked()
		a.action, a.actor, a.reason, a.actionAt = cmd.action, actor, cmd.reason, now
		a.until.Store(nil)
		current = nil
		if cmd.action == "pause" {
			pause := &archivePause{startedAt: now, expiresAt: now.Add(time.Duration(cmd.seconds) * time.Second)}
			a.until.Store(pause)
			current = pause
			a.timer = a.schedule(pause.expiresAt.Sub(now), func() {
				c.archiveMaintenance(archiveCommand{}, "timer")
			})
			for _, cancel := range a.scans {
				cancel()
			}
		}
	}
	action, actionActor, reason, actionAt := a.action, a.actor, a.reason, a.actionAt
	a.mu.Unlock()

	policy, _ := parseKBArchiveMaintenance(os.Getenv(kbArchiveMaintenanceEnv))
	runtimePaused := current != nil
	environmentPaused := policy.paused
	status := archiveStatus{
		Paused:            runtimePaused || environmentPaused,
		Source:            archivePauseSource(runtimePaused, environmentPaused),
		RuntimePaused:     runtimePaused,
		EnvironmentPaused: environmentPaused,
		Environment:       policy.mode,
		Action:            action,
		Actor:             actionActor,
		LastActionAt:      archiveTime(actionAt),
		Reason:            reason,
	}
	if environmentPaused {
		// A runtime resume cannot clear the static process policy. This stable
		// code tells an operator why paused remains true after a resume.
		status.EnvironmentWarning = "environment_pause_active"
	}
	if runtimePaused {
		status.Remaining = int((current.expiresAt.Sub(now) + time.Second - 1) / time.Second)
		status.PausedAt = archiveTime(current.startedAt)
		status.Expires = archiveTime(current.expiresAt)
	}
	if (expired || cmd.action == "resume") && current == nil && !environmentPaused {
		select {
		case a.resume <- struct{}{}:
		default:
		}
	}
	// Log outside the lock. The transition timestamp orders events even
	// when two callers reach the logger in the opposite order.
	if expired {
		c.host.Logf("kb: event=archive_maintenance action=expire actor=timer reason=%q environment=%s at=%s",
			expiredReason, policy.mode, now.UTC().Format(time.RFC3339Nano))
	}
	if cmd.action != "" {
		c.host.Logf("kb: event=archive_maintenance action=%s actor=%s ttl_seconds=%d reason=%q source=%s expires_at=%q at=%s",
			cmd.action, actor, cmd.seconds, cmd.reason, status.Source, status.Expires, now.UTC().Format(time.RFC3339Nano))
	}
	return status, true
}

// Reasons are short operational labels. Keep free-form payloads out of logs.
// An omitted or empty reason is allowed.
var archiveReason = lazyre.New(`^[A-Za-z][A-Za-z0-9 _-]{0,95}$`)

func (cmd *archiveCommand) decode(raw []byte) bool {
	if !json.Valid(raw) {
		return false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if start, _ := d.Token(); start != json.Delim('{') {
		return false
	}
	fields := map[string]any{"action": &cmd.action, "reason": &cmd.reason, "ttl_seconds": &cmd.seconds}
	seen := make(map[string]bool, len(fields))
	for d.More() {
		key, err := d.Token()
		name, ok := key.(string)
		destination, known := fields[name]
		if err != nil || !ok || !known || seen[name] || d.Decode(destination) != nil {
			return false
		}
		seen[name] = true // reject a second occurrence, including escaped spellings
	}
	if _, err := d.Token(); err != nil {
		return false
	}
	cmd.reason = strings.TrimSpace(cmd.reason)
	if cmd.reason != "" && !archiveReason.MatchString(cmd.reason) {
		return false
	}
	switch cmd.action {
	case "pause":
		return cmd.seconds >= 1 && cmd.seconds <= archivePauseMaxTTL
	case "resume":
		return !seen["ttl_seconds"] // TTL must be absent, even a null is invalid
	default:
		return false
	}
}

func (c *Component) archiveMaintenanceRoute(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	role, _, valid := assistantwire.SingleRoleHeader(r)
	if !valid || role != "full" || !assistantwire.DeviceRequest(r) || !c.full(r) {
		apierr.Write(w, http.StatusForbidden, i18n.Err("http-status.forbidden"))
		return
	}
	var cmd archiveCommand
	switch r.Method {
	case http.MethodGet:
	case http.MethodPost:
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, archiveControlBody))
		if err != nil {
			c.bodyError(w, err, i18n.Err("http-status.bad_request"))
			return
		}
		if !cmd.decode(raw) {
			apierr.WriteCode(w, http.StatusBadRequest, "invalid_archive_maintenance", i18n.Err("http-status.bad_request"))
			return
		}
	default:
		w.Header().Set("Allow", "GET, POST")
		apierr.Write(w, http.StatusMethodNotAllowed, i18n.Err("http-status.method_not_allowed"))
		return
	}
	actor := "hub"
	if r.Header.Get(assistantwire.DeviceIDHeader) != "" {
		actor = "device"
	}
	status, ok := c.archiveMaintenance(cmd, actor)
	if !ok {
		apierr.Write(w, http.StatusServiceUnavailable, errKBRouteNotOpen)
		return
	}
	apierr.WriteJSON(w, status)
}
