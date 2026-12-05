// Package runtimebusy reads a runtime's answers that mean "no room for another start right now" (#23413): the
// refusals of a start that a later start can retry without opening a second Agent. The hub queues such a task instead
// of failing it (assistant/runtime_busy_queue.go).
//
//persona:layer library
package runtimebusy

import (
	"encoding/json"
	"errors"
	"slices"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// codes are the coded refusals that always mean "no room right now, nothing was sent": the Antigravity companion's
// shared worker pool is full, it is restarting for an update, or other work did not settle in time.
var codes = []string{proto.CodeAgyPoolFull, proto.CodeAgyUpgrading, proto.CodeAgyColdStartTimeout}

// Refusal is the code of err when it is a runtime's refusal of a start for want of room right now: one of codes, or
// any other coded refusal whose data says both delivered "none" (nothing ran, so starting again cannot open a second
// Agent) and retryable true. A refusal that says it was delivered in any way, or retryable false, is never one, and
// neither is a cancelled start; ok is false for those and for any other error.
func Refusal(err error) (code string, ok bool) {
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code == "" || re.Code == "cancelled" {
		return "", false
	}
	var data struct {
		Delivered string `json:"delivered"`
		Retryable *bool  `json:"retryable"`
	}
	if len(re.Data) > 0 {
		_ = json.Unmarshal(re.Data, &data)
	}
	if data.Delivered != "" && data.Delivered != "none" || data.Retryable != nil && !*data.Retryable {
		return "", false
	}
	if slices.Contains(codes, re.Code) || data.Delivered == "none" && data.Retryable != nil && *data.Retryable {
		return re.Code, true
	}
	return "", false
}

// FullPool reports whether a start on launcher would have to wait for a slot in one of the worker pools the computer's
// runtimes reported (proto.MetricSample.RuntimePools, #23413): a pool that names the launcher and has
// busy + waiting >= limit. busy and limit are that pool's numbers. An empty launcher, or no pool that names it, is
// never full.
func FullPool(pools []proto.RuntimePool, launcher string) (busy, limit int, full bool) {
	if launcher == "" {
		return 0, 0, false
	}
	for _, p := range pools {
		if slices.Contains(p.Launchers, launcher) && p.Full() {
			return p.Busy + p.Waiting, p.Limit, true
		}
	}
	return 0, 0, false
}
