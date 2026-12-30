package historyadapt

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
)

func (r *session) pressure() pressureSnapshot {
	s := probeSystemPressure(r.ctx)
	if h, ok := r.ctl.host.(hostPressureSource); ok {
		var totals pressureSnapshot
		s.DBForegroundWaiting, s.DBForegroundUtilization, totals.DBPoolSaturatedDelta, totals.DBLockContentionDelta, s.ForegroundActive = h.HostPressure(r.ctx)
		r.ctl.statusMu.Lock()
		defer r.ctl.statusMu.Unlock()
		if r.ctl.sample != nil {
			s.DBPoolSaturatedDelta = max(0, totals.DBPoolSaturatedDelta-r.ctl.sample.DBPoolSaturatedDelta)
			s.DBLockContentionDelta = max(0, totals.DBLockContentionDelta-r.ctl.sample.DBLockContentionDelta)
		}
		r.ctl.sample = &totals
	}
	return s
}

func (r *session) save(g *grant, fn func() error) error {
	return r.assets.CommitPage(r.ctx, assistantwire.KBHistoryCommit{Read: history.KBHistoryRead{Source: g.config.Name}, Revision: r.revision, Owner: g.owner, Media: g.media, Fence: g.fence, SaveSource: fn})
}

func (r *session) stop(g *grant, why historyReason) error {
	marker := history.KBHistoryStop{At: r.now().UTC(), By: "driver", Source: g.config.Name, Code: why.Code, Args: why.Args, Text: why.Text}
	err := r.save(g, func() error {
		if err := kb.WriteHistoryStop(r.assets.DataDir(), marker); err != nil {
			return err
		}
		r.stopped = &marker
		return nil
	})
	if r.stopped != nil || err != nil && r.current(g) == nil {
		if err != nil {
			r.closed()
		}
		r.ctl.stopped(r.ctx, g.config.Name, why)
	}
	return err
}

func (r *session) failedWrite(g *grant, code string, err error) error {
	if errors.Is(err, history.ErrHistoryNotApproved) || errors.Is(err, history.ErrHistoryReadChanged) || errors.Is(err, history.ErrDownloadAborted) || r.current(g) != nil {
		return err
	}
	r.ctl.host.Logf("history %s: %v", code, err)
	class := "error"
	if errors.Is(err, os.ErrPermission) {
		class = "permission"
	}
	stopErr := r.stop(g, newReason(code, "class", class, "source", g.config.Name))
	if r.stopped != nil {
		r.ctl.statusMu.Lock()
		defer r.ctl.statusMu.Unlock()
		if all, e := sourceStatus(r.assets.DataDir()); e == nil {
			markStopped(all, *r.stopped)
			stopErr = errors.Join(stopErr, saveStatus(r.assets.DataDir(), all))
		}
	}
	return errors.Join(err, stopErr)
}

func (r *session) control(op engineOp) (any, error) {
	data := r.assets.DataDir()
	switch op.Op {
	case "pressure":
		return r.pressure(), nil
	case "log":
		var l logLine
		if unpack(op.Args, &l) != nil {
			return nil, errStep
		}
		g := r.sources[l.Source]
		if g == nil {
			if l.Source != "" || l.Event != "backup" || r.lock == nil {
				return nil, errStep
			}
		} else {
			if err := r.checkControl(g); err != nil {
				return nil, err
			}
			l.Source, l.Chat, l.Result = g.config.Name, g.statusRef(l.Chat, true), g.restore(l.Result)
			g.resolve(&l.historyReason)
		}
		err := appendLog(data, r.ctl.host.Location(r.ctx), l)
		if err != nil && r.stopped == nil {
			if g == nil && len(r.order) > 0 {
				g = r.sources[r.order[0]]
			}
			if g != nil {
				return nil, r.failedWrite(g, "write_failed", err)
			}
		}
		return struct{}{}, err
	case "statusGet":
		var source string
		if unpack(op.Args, &source) != nil {
			return nil, errStep
		}
		return r.getStatus(r.sources[source])
	case "statusPatch":
		var req struct {
			Source      string
			State       map[string]json.RawMessage
			Merge, More bool
		}
		if unpack(op.Args, &req) != nil {
			return nil, errStep
		}
		return struct{}{}, r.patchStatus(r.sources[req.Source], req.State, req.Merge, req.More)
	}
	var q struct {
		Source string
		Reason historyReason
	}
	if unpack(op.Args, &q) != nil {
		return nil, errStep
	}
	g := r.sources[q.Source]
	if err := r.checkControl(g); err != nil {
		return nil, err
	}
	why := q.Reason
	if why.Text != "" {
		var ok bool
		if why.Text, ok = strings.CutPrefix(g.original[why.Text], "reason:"); !ok {
			return nil, errStep
		}
	}
	g.resolve(&why)
	switch op.Op {
	case "block":
		if !slices.Contains([]string{"", "error", "plan_changed", "plan_save_failed", "plan_unreadable", "no_plan", "not_approved", "plan_gone"}, why.Code) {
			return nil, errStep
		}
		show := r.ctl.recordBlock(data, g.config.Name, why, r.now(), r.ctl.host.Logf)
		g.blocked = historyReason{}
		if show {
			g.blocked = why
		}
		return show, nil
	case "notify":
		if why.Code != "" && reflect.DeepEqual(why, g.blocked) {
			r.ctl.stopped(r.ctx, g.config.Name, why)
			g.blocked = historyReason{}
		}
		return struct{}{}, nil
	case "stop":
		if r.leaseSource != g || r.stopped != nil || !slices.Contains(strings.Fields("write_failed state_unreadable anchors_unreadable anchors_save_failed source_pace source_stop pause_too_long call_timeout call_connection_closed call_no_code not_ready_after_call call_unknown_code slow_repeated very_slow_twice plan_save_failed"), why.Code) {
			return nil, errStep
		}
		return struct{}{}, r.stop(g, why)
	}
	return nil, errStep
}

// Only the status and log of our own just-written stop may still be flushed.
func (r *session) checkControl(g *grant) error {
	if g != nil && r.stopped != nil && r.stopped.Source == g.config.Name && r.ctx.Err() == nil {
		if st, ok := r.assets.ReadStop(); ok && reflect.DeepEqual(st, *r.stopped) {
			return g.fence(nil)
		}
	}
	return r.current(g)
}

// Display events, chat mirrors and unknown fields never go back over the wire.
// The engine only consumes the counters and its own pacing and turn inputs.
const stateKeys = "state since until calls slow_until slow_pending pace local_pace history_fill requeue_deferred requeue_version backoff_reset_version backoff_reset_id cursor_batch_anchor pressure_level pressure_reason read written deferred deferred_chats retry_chats error_chats turn"
const displayKeys = "last_call last_slow last_pause last_stop remote_last_slow local_last_slow chats"

func (g *grant) statusRef(ref string, restore bool) string {
	if ref == "" {
		return ""
	}
	if restore {
		id := g.original[ref]
		if g.aliases["order:"+id] != ref && !strings.HasPrefix(id, "old:") {
			return ""
		}
		return strings.TrimPrefix(id, "old:")
	}
	if id := g.aliases["order:"+ref]; id != "" {
		return id
	}
	// Preserve the insertion point when the old turn left the listing.
	if id := g.aliases["old:"+ref]; id != "" {
		return id
	}
	before := 0
	for _, c := range g.chats {
		if g.original[c.rank] < ref {
			before++
		}
	}
	id := fmt.Sprintf("%012d-%s", 2*before, rand.Text())
	g.aliases["old:"+ref], g.original[id] = id, "old:"+ref
	return id
}

func (g *grant) statusRefs(fields map[string]json.RawMessage, restore bool) error {
	for k, raw := range fields {
		var target any
		switch k {
		case "state", "pressure_level", "pressure_reason", "history_fill":
			var value string
			if json.Unmarshal(raw, &value) != nil {
				return errStep
			}
			if restore {
				value = g.restore(value)
			} else {
				value = g.code(value)
			}
			fields[k], _ = json.Marshal(value)
		case "since", "until", "slow_until":
			target = new(time.Time)
		case "slow_pending", "requeue_deferred":
			target = new(bool)
		case "calls", "read", "written", "deferred", "deferred_chats", "retry_chats", "error_chats", "requeue_version", "backoff_reset_version":
			target = new(uint64)
		case "turn", "cursor_batch_anchor", "backoff_reset_id":
			var ref string
			if json.Unmarshal(raw, &ref) != nil {
				return errStep
			}
			id := g.statusRef(ref, restore)
			if id == "" && ref != "" {
				return errStep
			}
			fields[k], _ = json.Marshal(id)
		}
		if target != nil && json.Unmarshal(raw, target) != nil {
			return errStep
		}
	}
	for _, k := range []string{"pace", "local_pace"} {
		if raw := fields[k]; raw != nil && string(raw) != "null" {
			var pace historyPaceState
			if json.Unmarshal(raw, &pace) != nil {
				return errStep
			}
			for _, day := range []string{pace.Day, pace.QuietDay} {
				if _, err := time.Parse(time.DateOnly, day); day != "" && err != nil {
					return errStep
				}
			}
			for _, method := range append(slices.Collect(maps.Keys(pace.Samples)), slices.Collect(maps.Keys(pace.Baseline))...) {
				switch method {
				case "history", "history_anchors", "archive_media", "history_chats":
				default:
					return errStep
				}
			}
			if restore {
				pace.Waiting = g.restore(pace.Waiting)
			} else {
				pace.Waiting = g.code(pace.Waiting)
			}
			for i, v := range pace.RecentDeferred {
				pace.RecentDeferred[i] = g.statusRef(v, restore)
			}
			fields[k], _ = json.Marshal(pace)
		}
	}
	return nil
}

func (r *session) getStatus(g *grant) (any, error) {
	if err := r.checkControl(g); err != nil {
		return nil, err
	}
	all, err := sourceStatus(r.assets.DataDir())
	if err != nil {
		return nil, r.failedWrite(g, "write_failed", err)
	}
	g.observed = all[g.config.Name]
	if g.observed == nil {
		g.observed = map[string]json.RawMessage{}
	}
	out := maps.Clone(g.observed)
	maps.DeleteFunc(out, func(k string, _ json.RawMessage) bool { return !slices.Contains(strings.Fields(stateKeys), k) })
	return out, g.statusRefs(out, false)
}

func (r *session) patchStatus(g *grant, fields map[string]json.RawMessage, merge, more bool) error {
	if err := r.checkControl(g); err != nil {
		return err
	}
	if g.observed == nil || fields == nil {
		return errStep
	}
	if err := g.statusRefs(fields, true); err != nil {
		return err
	}
	for k, raw := range fields {
		if !slices.Contains(strings.Fields(stateKeys+" "+displayKeys), k) {
			return errStep
		}
		switch k {
		case "chats":
			var chats map[string]json.RawMessage
			if json.Unmarshal(raw, &chats) != nil {
				return errStep
			}
			out := g.mirror
			if out == nil {
				out = map[string]json.RawMessage{}
				if merge && g.observed[k] != nil && json.Unmarshal(g.observed[k], &out) != nil {
					return errStep
				}
				if out == nil {
					out = map[string]json.RawMessage{}
				}
			}
			for ref, state := range chats {
				id := g.original[ref]
				if id == "" || g.aliases["order:"+id] != ref {
					return errStep
				}
				var entry map[string]json.RawMessage
				if json.Unmarshal(state, &entry) != nil {
					return errStep
				}
				if field := entry["reason"]; field != nil {
					var reason string
					if json.Unmarshal(field, &reason) != nil {
						return errStep
					}
					entry["reason"], _ = json.Marshal(g.restore(reason))
					state, _ = json.Marshal(entry)
				}
				out[id] = state
			}
			if more {
				g.mirror = out
				return nil
			}
			g.mirror = nil
			fields[k], _ = json.Marshal(out)
		case "last_call":
			var l logLine
			if unpack(raw, &l) != nil || l.Source != g.ref {
				return errStep
			}
			l.Source, l.Chat, l.Result = g.config.Name, g.statusRef(l.Chat, true), g.restore(l.Result)
			g.resolve(&l.historyReason)
			fields[k], _ = json.Marshal(l)
		}
	}
	write := func() error {
		all, err := sourceStatus(r.assets.DataDir())
		if err != nil {
			return err
		}
		st := all[g.config.Name]
		if st == nil {
			st = map[string]json.RawMessage{}
			all[g.config.Name] = st
		}
		if !reflect.DeepEqual(st, g.observed) {
			return fmt.Errorf("history status changed: %w", history.ErrHistoryReadChanged)
		}
		for _, k := range strings.Fields(stateKeys) {
			delete(st, k)
		}
		maps.Copy(st, fields)
		g.observed = nil
		if r.stopped != nil {
			markStopped(all, *r.stopped)
		}
		return saveStatus(r.assets.DataDir(), all)
	}
	r.ctl.statusMu.Lock()
	if r.stopped != nil {
		defer r.ctl.statusMu.Unlock()
		return g.fence(write)
	}
	err := r.save(g, write)
	r.ctl.statusMu.Unlock()
	if err != nil {
		return r.failedWrite(g, "write_failed", err)
	}
	return nil
}
