package historyadapt

import (
	"bytes"
	"cmp"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/internal/localpath"
)

// A read-only projection of legacy status. Updates below preserve unknown
// fields so an older manager can still read its own saved state.
type lineStatus struct {
	State                               string            `json:"state"`
	Since                               time.Time         `json:"since"`
	Until                               time.Time         `json:"until"`
	Calls                               int               `json:"calls"`
	LastCall                            *logLine          `json:"last_call"`
	LastSlow                            *statusEvent      `json:"last_slow"`
	LastPause                           *statusEvent      `json:"last_pause"`
	LastStop                            *statusEvent      `json:"last_stop"`
	RemoteLastSlow                      *statusEvent      `json:"remote_last_slow"`
	LocalLastSlow                       *statusEvent      `json:"local_last_slow"`
	SlowPending                         bool              `json:"slow_pending"`
	SlowUntil                           time.Time         `json:"slow_until"`
	Pace                                *historyPaceState `json:"pace"`
	LocalPace                           *historyPaceState `json:"local_pace"`
	Read, Written, Deferred, ErrorChats int               `json:"-"`
	BackoffResetVersion                 uint64            `json:"backoff_reset_version,omitempty"`
	BackoffResetID                      string            `json:"backoff_reset_id,omitempty"`
	RequeueDeferred                     bool              `json:"requeue_deferred,omitempty"`
	RequeueVersion                      uint64            `json:"requeue_version,omitempty"`
	progress                            time.Time
}
type statusEvent struct {
	At time.Time `json:"at"`
	historyReason
}
type historyPaceState struct {
	NotBefore      time.Time          `json:"not_before,omitzero"`
	Waiting        string             `json:"waiting,omitempty"` // resting, paused, quiet: what NotBefore ends
	PausedSince    time.Time          `json:"paused_since,omitzero"`
	LastCall       time.Time          `json:"last_call,omitzero"`
	Mult           float64            `json:"mult"`
	Recent         []bool             `json:"recent,omitempty"`
	RecentDeferred []string           `json:"recent_deferred,omitempty"`
	Normal         int                `json:"normal,omitempty"`
	WatchUntil     time.Time          `json:"watch_until,omitzero"`
	BatchLeft      int                `json:"batch_left"`
	NextLongRest   time.Time          `json:"next_long_rest,omitzero"`
	QuietDay       string             `json:"quiet_day,omitempty"`
	Quiet          [][2]time.Time     `json:"quiet,omitempty"`
	Day            string             `json:"day,omitempty"`
	Samples        map[string][]int64 `json:"samples,omitempty"`  // ms, a day's first calls by method
	Baseline       map[string]int64   `json:"baseline,omitempty"` // ms, by method
}

func readStatus(data string) map[string]lineStatus {
	var st map[string]lineStatus
	b, err := os.ReadFile(filepath.Join(data, "history", "status.json"))
	if err == nil {
		_ = json.Unmarshal(b, &st)
	}
	return st
}

type resumeInput struct {
	Source       string `json:"source"`
	Slow         *bool  `json:"slow"`
	ResetBackoff *bool  `json:"reset_backoff"`
	Reset        *bool  `json:"reset"`
	Requeue      bool   `json:"requeue_deferred"`
}

func resumeStatus(data string, a resumeInput) error {
	all, err := sourceStatus(data)
	if err != nil {
		return err
	}
	fields := all[a.Source]
	if fields == nil {
		fields = map[string]json.RawMessage{}
		all[a.Source] = fields
	}
	raw, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	var st lineStatus
	if err = json.Unmarshal(raw, &st); err != nil {
		return err
	}
	slow := a.Slow != nil && *a.Slow
	reset := cmp.Or(a.ResetBackoff, a.Reset)
	if !slow && (reset != nil && *reset || reset == nil && a.Slow != nil) {
		st.resetAdaptiveBackoff()
	}
	if a.Slow != nil || reset != nil && *reset {
		st.SlowPending, st.SlowUntil = slow, time.Time{}
	}
	for _, ps := range []*historyPaceState{st.Pace, st.LocalPace} {
		if ps != nil {
			ps.PausedSince = time.Time{}
		}
	}
	switch st.State {
	case "stopped", "not_approved", "no_plan", "plan_unreadable":
		st.State = "idle"
	}
	if a.Requeue {
		st.RequeueDeferred = true
		st.RequeueVersion++
	}
	raw, err = json.Marshal(st)
	if err != nil {
		return err
	}
	var changed map[string]json.RawMessage
	if err = json.Unmarshal(raw, &changed); err != nil {
		return err
	}
	for _, key := range strings.Fields("state until pace local_pace slow_pending slow_until requeue_deferred requeue_version backoff_reset_version backoff_reset_id") {
		if value, ok := changed[key]; ok && string(value) != "null" {
			fields[key] = value
		}
	}
	return saveStatus(data, all)
}

func saveStatus(data string, all map[string]map[string]json.RawMessage) error {
	b, err := json.Marshal(all)
	if err != nil {
		return err
	}
	return localpath.WriteAtomic(filepath.Join(data, "history", "status.json"), bytes.NewReader(b))
}

func sourceStatus(data string) (map[string]map[string]json.RawMessage, error) {
	all := map[string]map[string]json.RawMessage{}
	b, err := os.ReadFile(filepath.Join(data, "history", "status.json"))
	if errors.Is(err, os.ErrNotExist) {
		return all, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &all); err != nil {
		return nil, err
	}
	if all == nil {
		all = map[string]map[string]json.RawMessage{}
	}
	return all, nil
}

func markStopped(all map[string]map[string]json.RawMessage, stop history.KBHistoryStop) {
	fields := all[stop.Source]
	if fields == nil {
		fields = map[string]json.RawMessage{}
		all[stop.Source] = fields
	}
	fields["state"] = json.RawMessage(`"stopped"`)
	delete(fields, "until")
	if stop.Code == "write_failed" {
		delete(fields, "turn")
	}
	fields["last_stop"], _ = json.Marshal(statusEvent{At: stop.At, historyReason: stopReason(stop)})
}

// resetAdaptiveBackoff restores the base interval on one track and clears a local resting deadline. An empty
// waiting value is how older status documents record a carried-over rest. Source pauses ("paused", including
// 429 / Retry-After) and scheduled "quiet" periods are deliberately left untouched, as are unknown future values.
func (ps *historyPaceState) resetAdaptiveBackoff(clearResting bool) {
	if ps == nil {
		return
	}
	ps.Mult = 1
	if !clearResting {
		return
	}
	switch ps.Waiting {
	case "", "resting":
		ps.NotBefore = time.Time{}
		ps.Waiting = ""
	}
}

// resetAdaptiveBackoff applies an explicit normal resume to both tracks and records the request for a writer that
// is already running. The version is additive and optional in status.json; the reset fields themselves are what
// older versions read. When a paused top-level state has no paused track (an older document), keep its resting
// deadlines; when any track carries the pause, other tracks may clear their ordinary local rests.
func (st *lineStatus) resetAdaptiveBackoff() {
	clearResting := st.State != "paused" || st.hasPausedPace()
	st.Pace.resetAdaptiveBackoff(clearResting)
	st.LocalPace.resetAdaptiveBackoff(clearResting)
	if st.State == "resting" {
		if wait, until := st.remainingPacedWait(); wait != "" {
			st.State, st.Until = wait, until
		} else {
			st.State, st.Until = "idle", time.Time{}
		}
	}
	st.BackoffResetVersion++
	st.BackoffResetID = rand.Text()
}

func (st *lineStatus) hasPausedPace() bool {
	for _, ps := range []*historyPaceState{st.Pace, st.LocalPace} {
		if ps != nil && ps.Waiting == "paused" {
			return true
		}
	}
	return false
}

// remainingPacedWait returns the surviving blocking wait after resting tracks are cleared: a source-wide pause
// takes precedence (using the latest deadline, matching carriedPauseUntil), otherwise the earliest remaining wait.
func (st *lineStatus) remainingPacedWait() (string, time.Time) {
	var bestState string
	var bestUntil time.Time
	for _, ps := range []*historyPaceState{st.Pace, st.LocalPace} {
		if ps == nil || ps.Waiting == "" {
			continue
		}
		if ps.Waiting == "paused" {
			if bestState != "paused" || ps.NotBefore.After(bestUntil) {
				bestState, bestUntil = "paused", ps.NotBefore.UTC()
			}
			continue
		}
		if bestState == "paused" {
			continue
		}
		if bestState == "" || (!ps.NotBefore.IsZero() && (bestUntil.IsZero() || ps.NotBefore.Before(bestUntil))) {
			bestState, bestUntil = ps.Waiting, ps.NotBefore.UTC()
		}
	}
	return bestState, bestUntil
}

// The status lock serializes block notifications and explicit resume.
type alertKey struct{ data, source, state, code string }

func (a *controls) clearBlocks(data, source string) {

	for key := range a.seen {
		if key.data == data && key.source == source {
			delete(a.seen, key)
		}
	}
}

// A withdrawn plan becomes not_approved on the next poll. A missing plan
// likewise becomes no_plan. Keep the more specific cause in LastStop.
func blockState(code string) string {
	switch code {
	case "plan_changed":
		return "not_approved"
	case "plan_gone":
		return "no_plan"
	case "plan_save_failed":
		return "stopped"
	}
	return code
}

func (a *controls) recordBlock(data, source string, why historyReason, now time.Time, logf func(string, ...any)) bool {
	a.statusMu.Lock()
	defer a.statusMu.Unlock()
	if why.Code == "" {
		a.clearBlocks(data, source)
		return false
	}
	state := blockState(why.Code)
	key := alertKey{data, source, state, why.Code}
	if a.seen == nil {
		a.seen = make(map[alertKey]bool)
	}
	repeated := a.seen[key]
	a.seen[key] = true
	// Suppress the less specific follow-up even when status cannot be saved.
	if state == "not_approved" || state == "no_plan" {
		a.seen[alertKey{data, source, state, state}] = true
	}
	st := readStatus(data)[source]
	if st.State == state && st.LastStop != nil && (st.LastStop.Code == why.Code || why.Code == state && blockState(st.LastStop.Code) == state) {
		return false
	}
	fields, err := sourceStatus(data)
	if err == nil {
		if fields[source] == nil {
			fields[source] = map[string]json.RawMessage{}
		}
		row := fields[source]
		row["state"], _ = json.Marshal(state)
		delete(row, "until")
		row["last_stop"], _ = json.Marshal(statusEvent{At: now.UTC(), historyReason: why})
		err = saveStatus(data, fields)
	}
	if err != nil && !repeated {
		logf("kb history: save blocked status: %v", err)
	}
	return !repeated
}
