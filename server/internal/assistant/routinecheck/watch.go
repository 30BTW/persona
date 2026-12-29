package routinecheck

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/parkwatch"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
)

var errInvalidWatchResult = parkwatch.ErrInvalidResult

// ErrWatchUnavailable reports that the computer cannot run this observation.
var ErrWatchUnavailable = parkwatch.ErrUnavailable

// ErrWatchNodeOffline reports that a known computer is currently disconnected or reconnecting.
var ErrWatchNodeOffline = parkwatch.ErrNodeOffline

// errWatchUpgradeRequired identifies a node that advertised watch support but lacks a required capability.
var errWatchUpgradeRequired = fmt.Errorf("%w: upgrade the node", ErrWatchUnavailable)

const (
	// WatchOfflineGrace bounds how long continuous transient node disconnects are tolerated
	// before a command watch alerts its supervisor or ends an AgentWait.
	WatchOfflineGrace = 10 * time.Minute
	// WatchOfflineRetryShort and WatchOfflineRetryMax schedule quicker retries while a node
	// is transiently offline so brief LAN drops recover promptly without hammering a down host.
	WatchOfflineRetryShort = 15 * time.Second
	WatchOfflineRetryMax   = 60 * time.Second
)

// IsTransientOffline reports whether err reflects a temporary node disconnect or reconnect
// rather than an online node that lacks watch capability or a broken watch command.
func IsTransientOffline(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, parkwatch.ErrNodeOffline) ||
		errors.Is(err, apierr.ErrOffline) ||
		errors.Is(err, apierr.ErrReconnecting) ||
		errors.Is(err, rpc.ErrClosed) ||
		errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.EPIPE) {
		return true
	}
	var remoteErr *rpc.Error
	return errors.As(err, &remoteErr) &&
		(remoteErr.Code == devicewire.CodeMachineOffline || remoteErr.Message == nodeproto.CodeRestarting)
}

func nodeDisconnected(machine string, devices any) bool {
	conn, ok := devices.(interface {
		Has(id string) bool
		Canonical(id string) string
		ConnectedNodeIDs() []string
	})
	if !ok || !conn.Has(machine) {
		return false
	}
	canonical := conn.Canonical(machine)
	if canonical == "" {
		canonical = machine
	}
	return !slices.Contains(conn.ConnectedNodeIDs(), canonical)
}

// RequireWatchCapabilities checks the features needed by the condition before calling the node.
func RequireWatchCapabilities(w *db.ParkWatchCondition, devices any) error {
	nodes, announced := devices.(interface {
		NodeAnnounced(id, capability string) bool
	})
	if !announced {
		return ErrWatchUnavailable
	}
	if !nodes.NodeAnnounced(w.Machine, nodeproto.ParkWatch) {
		if nodeDisconnected(w.Machine, devices) {
			return ErrWatchNodeOffline
		}
		if !nodes.NodeAnnounced(w.Machine, nodeproto.ParkWatch) {
			return ErrWatchUnavailable
		}
	}
	if (w.Trigger == "match_any" || w.Trigger == "match_regex") && !nodes.NodeAnnounced(w.Machine, nodeproto.ParkWatchPatterns) {
		if nodeDisconnected(w.Machine, devices) {
			return ErrWatchNodeOffline
		}
		if !nodes.NodeAnnounced(w.Machine, nodeproto.ParkWatchPatterns) {
			return fmt.Errorf("%w for %s", errWatchUpgradeRequired, w.Trigger)
		}
	}
	if strings.Contains(w.Command, ">") && !nodes.NodeAnnounced(w.Machine, nodeproto.ParkWatchSinkRedirects) {
		if nodeDisconnected(w.Machine, devices) {
			return ErrWatchNodeOffline
		}
		if !nodes.NodeAnnounced(w.Machine, nodeproto.ParkWatchSinkRedirects) {
			return fmt.Errorf("%w for watch output redirection", errWatchUpgradeRequired)
		}
	}
	return nil
}

// RunWatch sends one bounded observation request to the selected node.
func RunWatch(ctx context.Context, w *db.ParkWatchCondition, call func(context.Context, string, string, any, any) error) (proto.RoutineCheckResult, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Duration(w.Timeout+3)*time.Second)
	defer cancel()
	var result proto.RoutineCheckResult
	err := call(ctx, w.Machine, proto.MethodWatchCheck, proto.RoutineCheckParams{Command: w.Command, Timeout: w.Timeout, Match: w.Match, MatchAny: w.MatchAny, MatchRegex: w.MatchRegex}, &result)
	return result, err
}

const (
	WatchScopeReviewer = "reviewer"
	WatchScopeOwner    = "owner"
)

// WatchReviewerAllowed recognizes a current internal approval of a read-only query.
func WatchReviewerAllowed(p assistantwire.WatchPermission, ix proto.Interaction, r proto.Resolution) bool {
	return r.AnsweredBy == proto.AnsweredByAssistant && r.Allow != nil && *r.Allow && !r.Late && !r.Dismiss && !r.Cancel &&
		!ix.DecisionClass.Valid() && p.Scope == WatchScopeReviewer && p.Reviewer != "" &&
		p.Requester == ix.SessionID && p.Reviewer != p.Requester
}

// ValidateWatch checks the condition and fills in default timing.
func ValidateWatch(w *db.ParkWatchCondition) error {
	if w == nil {
		return errors.New("evidence.watch is required")
	}
	if err := parkwatch.ValidateStallTiming(w.MaxWaitS, w.StallAfterS); err != nil {
		return err
	}
	risk, interval, timeout, err := parkwatch.ValidateNewMatch(w.Machine, w.Command, w.Trigger, w.Match, w.MatchAny, w.MatchRegex, w.ExitCode, w.Interval, w.Timeout)
	w.Risk, w.Interval, w.Timeout = risk, interval, timeout
	return err
}

// ValidateStoredWatch preserves the literal match semantics of existing watches.
func ValidateStoredWatch(w *db.ParkWatchCondition) error {
	if err := parkwatch.ValidateStallTiming(w.MaxWaitS, w.StallAfterS); err != nil {
		return err
	}
	risk, interval, timeout, err := parkwatch.Validate(w.Machine, w.Command, w.Trigger, w.Match, w.MatchAny, w.MatchRegex, w.ExitCode, w.Interval, w.Timeout)
	w.Risk, w.Interval, w.Timeout = risk, interval, timeout
	return err
}

// ObserveWatch evaluates one poll. Exit code 1 is a legal predicate for exit_code triggers; match and changed
// require a zero exit, and a nonzero exit there is an execution failure rather than a non-match/unchanged value.
// Parser diagnostics fail every trigger because they describe the command rather than the observed object.
// Terminal failures (parse/usage/invalid result) are marked so the caller can stop polling a broken command;
// transport failures stay retryable. A successful observation resets the streak and FailureTold so a repaired command
// can alert on a later episode. The first changed result establishes the baseline.
func ObserveWatch(w db.ParkWatchCondition, prev db.ParkWatchObservation, result proto.RoutineCheckResult, runErr error, now time.Time) db.ParkWatchObservation {
	offline := IsTransientOffline(runErr)
	observeErr := runErr
	if offline && !errors.Is(runErr, parkwatch.ErrNodeOffline) {
		observeErr = fmt.Errorf("%w: %w", parkwatch.ErrNodeOffline, runErr)
	}
	v := parkwatch.Observe(w.Trigger, w.ExitCode, prev.Baseline, result, observeErr)
	next := prev
	next.CheckedAt, next.Result, next.Hit = now, result, v.Hit()
	if next.Hit {
		// Stamp the hit itself, not the latest poll: a later non-matching observation must not move the
		// authorization window for the wake this hit raised.
		next.HitAt = now
	}
	next.FailureTerminal = v.Terminal()
	if v.FailureCode() != "" {
		next.Failure = &assistantwire.TodoWaitWatchFailure{Code: v.FailureCode(), Message: v.FailureMessage()}
		if offline {
			if prev.OfflineSince.IsZero() {
				next.OfflineSince = now
				next.Failures = 1
			} else {
				next.Failures++
			}
		} else {
			next.OfflineSince = time.Time{}
			if !prev.OfflineSince.IsZero() {
				next.Failures = 1
				next.FailureTold = false
			} else {
				next.Failures++
			}
		}
		return next
	}
	next.Failure, next.Failures, next.FailureTold, next.OfflineSince = nil, 0, false, time.Time{}
	if v.Baseline() != "" {
		next.Baseline = v.Baseline()
	}
	// Track when the reading last changed. The first successful observation stamps the clock;
	// a repeated hash keeps it, so the no-change stall guard can measure a frozen reading. This
	// compares the output hash directly rather than Baseline, which only the changed trigger sets.
	hash := result.OutputHash
	switch {
	case hash != "" && hash != prev.Result.OutputHash:
		next.LastChangeAt = now
	case !prev.LastChangeAt.IsZero():
		next.LastChangeAt = prev.LastChangeAt
	default:
		next.LastChangeAt = now
	}
	return next
}

// Preflight validates one admission execution without evaluating its trigger. An exit_code watch may already observe
// its expected 0 or 1; match and changed must exit 0. Parse errors and invalid result shapes always reject
// admission. Polling handles temporary failures when no command result is available.
func PreflightWatch(w db.ParkWatchCondition, result proto.RoutineCheckResult, runErr error) error {
	if runErr != nil && !errors.Is(runErr, errWatchUpgradeRequired) && !errors.Is(runErr, errInvalidWatchResult) {
		var remoteErr *rpc.Error
		if !errors.As(runErr, &remoteErr) || IsTransientOffline(runErr) || errors.Is(runErr, context.DeadlineExceeded) || errors.Is(runErr, context.Canceled) ||
			remoteErr.Message == context.DeadlineExceeded.Error() || remoteErr.Message == context.Canceled.Error() {
			return nil
		}
	}
	return parkwatch.Preflight(w.Trigger, result, runErr)
}

// EpisodeDecision is the caller's row/park action after one observation; DecideEpisode makes one.
type EpisodeDecision struct {
	alert        bool
	terminalStop bool
	failedWait   bool
	wakeKey      string
	retryDelay   time.Duration
}

// Alert reports whether the observation raises the one failure alert of its episode.
func (d EpisodeDecision) Alert() bool { return d.alert }

// TerminalStop reports whether a terminal failure stops the watch.
func (d EpisodeDecision) TerminalStop() bool { return d.terminalStop }

// FailedWait reports whether an open AgentWait fails after the failure threshold.
func (d EpisodeDecision) FailedWait() bool { return d.failedWait }

// WakeKey is the row's wake key, or "" when the observation wakes nobody.
func (d EpisodeDecision) WakeKey() string { return d.wakeKey }

// NextDelay returns the delay before the next poll. Transient node disconnects retry faster
// than the steady-state watch interval so brief reconnects recover promptly.
func (d EpisodeDecision) NextDelay(intervalSec int) time.Duration {
	base := time.Duration(max(60, intervalSec)) * time.Second
	if d.retryDelay > 0 && d.retryDelay < base {
		return d.retryDelay
	}
	return base
}

// DecideEpisode maps an observation and the previous ledger to the poll row action. agentWait marks an AgentWait
// whose outcome is still open; transient node disconnects must persist across WatchOfflineGrace as well as three
// consecutive probes before escalating.
func DecideEpisode(o, prev db.ParkWatchObservation, agentWait bool) EpisodeDecision {
	transientOffline := !o.Hit && !o.OfflineSince.IsZero()
	thresholdMet := o.Failures >= 3
	if transientOffline {
		thresholdMet = thresholdMet && !o.CheckedAt.IsZero() && o.CheckedAt.Sub(o.OfflineSince) >= WatchOfflineGrace
	}
	d := EpisodeDecision{failedWait: agentWait && thresholdMet}
	if o.Hit {
		d.wakeKey = "hit@" + o.Result.OutputHash
	}
	if thresholdMet && !prev.FailureTold {
		d.alert = true
		if d.wakeKey == "" {
			d.wakeKey = "failures"
		}
	}
	if d.failedWait {
		d.wakeKey = ""
	} else if thresholdMet && o.FailureTerminal {
		d.terminalStop = true
	}
	if transientOffline && !d.failedWait && !d.alert && !o.FailureTold {
		if !o.CheckedAt.IsZero() && o.CheckedAt.Sub(o.OfflineSince) >= time.Minute {
			d.retryDelay = WatchOfflineRetryMax
		} else {
			d.retryDelay = WatchOfflineRetryShort
		}
	}
	return d
}

// FailureAlertDetail renders the one supervisor signal detail for a failed episode.
func FailureAlertDetail(o db.ParkWatchObservation, threshold int, limit int) string {
	if o.Hit || o.Failures < threshold {
		return ""
	}
	if !o.OfflineSince.IsZero() {
		elapsed := o.CheckedAt.Sub(o.OfflineSince).Round(time.Minute)
		return textfmt.Clip(fmt.Sprintf(
			"Watch computer stayed offline across %d consecutive checks (%s) and could not run the watch. Last diagnostic: %s",
			o.Failures, elapsed, o.FailureMessage()), limit)
	}
	return textfmt.Clip(fmt.Sprintf(
		"Watch command failed %d consecutive times and cannot satisfy the wait; the command may be broken. Last diagnostic: %s",
		o.Failures, o.FailureMessage()), limit)
}

// DecodeStoredWatch unmarshals and validates a persisted park watch condition and prior observation.
func DecodeStoredWatch(condRaw, obsRaw json.RawMessage) (db.ParkWatchCondition, db.ParkWatchObservation, error) {
	var w db.ParkWatchCondition
	var prev db.ParkWatchObservation
	if err := json.Unmarshal(condRaw, &w); err != nil {
		return w, prev, fmt.Errorf("%w: stored condition: %v", errInvalidWatchResult, err)
	}
	if err := json.Unmarshal(obsRaw, &prev); err != nil {
		return w, prev, fmt.Errorf("%w: stored observation: %v", errInvalidWatchResult, err)
	}
	if err := ValidateStoredWatch(&w); err != nil {
		return w, prev, fmt.Errorf("%w: %v", errInvalidWatchResult, err)
	}
	return w, prev, nil
}

// PendingWatchError formats the admission error when a watch command waits on an approval card.
func PendingWatchError(id string, agent bool) error {
	if agent {
		return fmt.Errorf("watch pending approval %s by your supervisor; not parked; retry after approval", id)
	}
	return fmt.Errorf("watch pending approval %s; not parked; retry after approval, or withdraw it with ask_user_withdraw (interaction_id %s) if it is no longer needed", id, id)
}

// SameWatchRound compares two parking round timestamps at PostgreSQL microsecond resolution.
func SameWatchRound(a, b time.Time) bool {
	return !a.IsZero() && a.Truncate(time.Microsecond).Equal(b.Truncate(time.Microsecond))
}

// ParseWatchControlRequest checks owner access and decodes the park_at round for watch control routes.
func ParseWatchControlRequest(w http.ResponseWriter, r *http.Request, lang i18n.Lang, isFull bool) (time.Time, bool) {
	if !isFull {
		apierr.Write(w, http.StatusForbidden, errors.New(i18n.T(lang, "assistant-schedule.watch_control_owner")))
		return time.Time{}, false
	}
	var input struct {
		ParkAt time.Time `json:"park_at"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&input); err != nil || input.ParkAt.IsZero() {
		apierr.Write(w, http.StatusBadRequest, errors.New(i18n.T(lang, "assistant-schedule.watch_control_round")))
		return time.Time{}, false
	}
	return input.ParkAt, true
}

// WriteWatchControlError writes a localized watch-control HTTP error response.
func WriteWatchControlError(w http.ResponseWriter, status int, lang i18n.Lang, key string) {
	apierr.Write(w, status, errors.New(i18n.T(lang, key)))
}

// WatchControlHost supplies the service callbacks for POST /api/v1/todos/{id}/watch/{check,stop}.
type WatchControlHost interface {
	Lang(context.Context) i18n.Lang
	IsFull(*http.Request) bool
	LoadTodos(context.Context) error
	LockWrite() func()
	LookupWatch(id string, parkAt time.Time) (todoID string, watch *db.ParkWatchCondition, until time.Time, ok bool)
	HasStore() bool
	AuthorizeCheck(ctx context.Context, id string, parkAt time.Time, watch *db.ParkWatchCondition) (allowed bool, risk, reason string, err error)
	PutWatch(ctx context.Context, row db.ParkWatchRow) error
	StopLedger(ctx context.Context, id string, parkAt time.Time) error
	ControlWatch(ctx context.Context, id string, parkAt time.Time, stop bool, now time.Time) (bool, error)
	StartSweep(ctx context.Context, now time.Time)
	Logf(string, ...any)
}

// ServeWatchControl handles POST /api/v1/todos/{id}/watch/{check,stop}.
func ServeWatchControl(w http.ResponseWriter, r *http.Request, action string, h WatchControlHost) {
	lang := h.Lang(r.Context())
	parkAt, ok := ParseWatchControlRequest(w, r, lang, h.IsFull(r))
	if !ok {
		return
	}
	if err := h.LoadTodos(r.Context()); err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, err)
		return
	}
	stopped := action == "stop"
	if stopped {
		defer h.LockWrite()()
	}
	todoID, watch, until, found := h.LookupWatch(r.PathValue("id"), parkAt)
	if !found || watch == nil {
		WriteWatchControlError(w, http.StatusConflict, lang, "assistant-schedule.watch_control_inactive")
		return
	}
	if !h.HasStore() {
		WriteWatchControlError(w, http.StatusServiceUnavailable, lang, "assistant-schedule.watch_control_unavailable")
		return
	}
	now := time.Now().UTC()
	if !stopped {
		if !now.Before(until) {
			WriteWatchControlError(w, http.StatusConflict, lang, "assistant-schedule.watch_control_inactive")
			return
		}
		allowed, risk, reason, authErr := h.AuthorizeCheck(r.Context(), todoID, parkAt, watch)
		if authErr != nil {
			h.Logf("task %s: manual watch check authorization failed (%s): %v", todoID, reason, authErr)
			apierr.Write(w, http.StatusInternalServerError, authErr)
			return
		}
		if !allowed {
			h.Logf("task %s: manual watch check refused (%s): computer %s, command %q", todoID, reason, watch.Machine, textfmt.Clip(watch.Command, 500))
			key := "assistant-schedule.watch_control_approval_required"
			if risk == "forbidden" {
				key = "assistant-schedule.watch_control_forbidden"
			}
			WriteWatchControlError(w, http.StatusForbidden, lang, key)
			return
		}
	}
	condition, _ := json.Marshal(watch)
	if err := h.PutWatch(r.Context(), db.ParkWatchRow{TodoID: todoID, ParkAt: parkAt, Machine: watch.Machine, Command: watch.Command, Condition: condition, Until: until, NextAt: now}); err != nil {
		apierr.Write(w, http.StatusInternalServerError, err)
		return
	}
	if stopped {
		if err := h.StopLedger(r.Context(), todoID, parkAt); err != nil {
			apierr.Write(w, http.StatusInternalServerError, err)
			return
		}
		// The ledger revokes the watch first. A failed job-row update is repaired
		// when the scheduler sees WatchStopped; it must never revive the watch.
		if _, err := h.ControlWatch(r.Context(), todoID, parkAt, true, now); err != nil {
			h.Logf("task %s: stop watch job: %v", todoID, err)
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	changed, err := h.ControlWatch(r.Context(), todoID, parkAt, false, now)
	if err != nil {
		apierr.Write(w, http.StatusInternalServerError, err)
		return
	}
	if !changed {
		WriteWatchControlError(w, http.StatusConflict, lang, "assistant-schedule.watch_control_inactive")
		return
	}
	h.StartSweep(context.WithoutCancel(r.Context()), now)
	w.WriteHeader(http.StatusAccepted)
}
