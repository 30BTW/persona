package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

const maxSettingCASAttempts = 16

var (
	errRelayCASConflict    = errors.New("conversation relay update kept conflicting")
	errScheduleCASConflict = errors.New("schedule update kept conflicting")
)

func marshalCanonicalJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return b
}

func settingJSONEqual(a, b any) bool {
	return bytes.Equal(marshalCanonicalJSON(a), marshalCanonicalJSON(b))
}

func cloneViaJSON[T any](v T) T {
	raw, err := json.Marshal(v)
	if err != nil {
		return v
	}
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		return v
	}
	return out
}

func cloneTasks(in []Task) []Task {
	if in == nil {
		return []Task{}
	}
	out := cloneViaJSON(in)
	if out == nil {
		return []Task{}
	}
	return out
}

func cloneRuns(in []ScheduleRun) []ScheduleRun {
	if in == nil {
		return []ScheduleRun{}
	}
	out := cloneViaJSON(in)
	if out == nil {
		return []ScheduleRun{}
	}
	return out
}

func cloneRelayState(in relayState) relayState {
	out := cloneViaJSON(in)
	normalizeRelayStateMaps(&out)
	return out
}

func normalizeRelayStateMaps(rs *relayState) {
	if rs.Queue == nil {
		rs.Queue = map[string][]relayMsg{}
	}
	if rs.Hops == nil {
		rs.Hops = map[string]relayHop{}
	}
	if rs.Spawned == nil {
		rs.Spawned = map[string]spawnedConv{}
	}
	if rs.LegacyBackground == nil {
		rs.LegacyBackground = map[string]bool{}
	}
	if rs.SupervisePending == nil {
		rs.SupervisePending = map[string]superviseSignal{}
	}
}

func cloneFailureNoticeBook(in failureNoticeBook) failureNoticeBook {
	out := cloneViaJSON(in)
	out.init()
	return out
}

// mergeJSONObject applies only the JSON fields changed from base to target onto fresh.
// Unchanged fields keep fresh's values so two concurrent writers modifying different fields preserve both.
func mergeJSONObject[T any](base, target, fresh T) T {
	var baseMap, targetMap, freshMap map[string]json.RawMessage
	if err := json.Unmarshal(marshalCanonicalJSON(base), &baseMap); err != nil {
		return target
	}
	if err := json.Unmarshal(marshalCanonicalJSON(target), &targetMap); err != nil {
		return target
	}
	if err := json.Unmarshal(marshalCanonicalJSON(fresh), &freshMap); err != nil {
		return target
	}
	if freshMap == nil {
		freshMap = map[string]json.RawMessage{}
	}
	for k, bv := range baseMap {
		tv, ok := targetMap[k]
		if !ok {
			delete(freshMap, k)
		} else if !bytes.Equal(bv, tv) {
			freshMap[k] = tv
		}
	}
	for k, tv := range targetMap {
		if _, existed := baseMap[k]; !existed {
			freshMap[k] = tv
		}
	}
	mergedRaw, err := json.Marshal(freshMap)
	if err != nil {
		return target
	}
	var out T
	if err := json.Unmarshal(mergedRaw, &out); err != nil {
		return target
	}
	return out
}

// mergeTasksDelta replays the diff (base -> target) onto fresh without clobbering unrelated tasks
// added, edited, or deleted by another writer.
func mergeTasksDelta(base, target, fresh []Task) []Task {
	baseByID := make(map[string]Task, len(base))
	for _, t := range base {
		baseByID[t.ID] = t
	}
	targetByID := make(map[string]Task, len(target))
	for _, t := range target {
		targetByID[t.ID] = t
	}
	deleted := map[string]bool{}
	for id := range baseByID {
		if _, ok := targetByID[id]; !ok {
			deleted[id] = true
		}
	}
	out := make([]Task, 0, len(fresh)+len(target))
	seen := make(map[string]bool, len(fresh)+len(target))
	for _, ft := range fresh {
		if deleted[ft.ID] {
			continue
		}
		seen[ft.ID] = true
		bt, hadBase := baseByID[ft.ID]
		tt, hasTarget := targetByID[ft.ID]
		switch {
		case hasTarget && hadBase && !settingJSONEqual(bt, tt):
			if settingJSONEqual(bt, ft) {
				out = append(out, tt)
			} else {
				merged := mergeJSONObject(bt, tt, ft)
				// Never regress LastRun/status markers backwards if another writer already recorded a newer run.
				if ft.LastRun.After(merged.LastRun) {
					merged.LastRun = ft.LastRun
					merged.StatusRun = ft.StatusRun
					merged.LastStatus = ft.LastStatus
					merged.LastError = ft.LastError
					if ft.LastSessionID != "" {
						merged.LastSessionID = ft.LastSessionID
					}
				}
				out = append(out, merged)
			}
		case hasTarget && !hadBase:
			out = append(out, tt)
		default:
			out = append(out, ft)
		}
	}
	for _, tt := range target {
		if _, hadBase := baseByID[tt.ID]; !hadBase && !seen[tt.ID] {
			out = append(out, tt)
			seen[tt.ID] = true
		}
	}
	return out
}

// mergeRunsDelta replays newly added and modified ScheduleRun entries from (base -> target) onto fresh
// and trims according to tasks, preserving runs recorded concurrently by another writer.
func mergeRunsDelta(base, target, fresh []ScheduleRun, tasks []Task) []ScheduleRun {
	baseByID := make(map[string]ScheduleRun, len(base))
	for _, r := range base {
		baseByID[r.ID] = r
	}
	targetByID := make(map[string]ScheduleRun, len(target))
	for _, r := range target {
		targetByID[r.ID] = r
	}
	out := make([]ScheduleRun, 0, len(fresh)+len(target))
	seen := make(map[string]bool, len(fresh)+len(target))
	for _, fr := range fresh {
		seen[fr.ID] = true
		br, hadBase := baseByID[fr.ID]
		tr, hasTarget := targetByID[fr.ID]
		if hasTarget && hadBase && !settingJSONEqual(br, tr) {
			if settingJSONEqual(br, fr) {
				out = append(out, tr)
			} else {
				out = append(out, mergeJSONObject(br, tr, fr))
			}
			continue
		}
		out = append(out, fr)
	}
	for _, tr := range target {
		if _, hadBase := baseByID[tr.ID]; !hadBase && !seen[tr.ID] {
			out = append(out, tr)
			seen[tr.ID] = true
		}
	}
	return trimRuns(out, tasks)
}

func mergeMapDelta[V any](base, target, fresh map[string]V) map[string]V {
	if len(base) == 0 && len(target) == 0 && len(fresh) == 0 {
		return nil
	}
	out := maps.Clone(fresh)
	if out == nil {
		out = map[string]V{}
	}
	for k := range base {
		if _, ok := target[k]; !ok {
			delete(out, k)
		}
	}
	for k, tv := range target {
		bv, existed := base[k]
		if !existed || !settingJSONEqual(bv, tv) {
			out[k] = cloneViaJSON(tv)
		}
	}
	return out
}

// mergeRelayQueueSlice replays per-message additions, updates, and removals from (base -> target) onto fresh.
func mergeRelayQueueSlice(conv string, base, target, fresh []relayMsg) []relayMsg {
	if settingJSONEqual(base, fresh) {
		return cloneViaJSON(target)
	}
	keyOf := func(m relayMsg) string {
		if id := relayMsgID(conv, m); id != "" {
			return id
		}
		return string(marshalCanonicalJSON(m))
	}
	baseIdx := make(map[string]relayMsg, len(base))
	for _, m := range base {
		baseIdx[keyOf(m)] = m
	}
	targetIdx := make(map[string]relayMsg, len(target))
	for _, m := range target {
		targetIdx[keyOf(m)] = m
	}
	out := make([]relayMsg, 0, len(fresh)+len(target))
	seen := make(map[string]bool, len(fresh)+len(target))
	for _, fm := range fresh {
		k := keyOf(fm)
		bm, hadBase := baseIdx[k]
		tm, hasTarget := targetIdx[k]
		if hadBase && !hasTarget && sameRelayHeadContent(bm, fm) {
			continue // remove only the content generation our mutation selected
		}
		seen[k] = true
		if hadBase && hasTarget && !settingJSONEqual(bm, tm) {
			out = append(out, tm)
		} else {
			out = append(out, fm)
		}
	}
	for _, tm := range target {
		k := keyOf(tm)
		if _, hadBase := baseIdx[k]; !hadBase && !seen[k] {
			out = append(out, tm)
			seen[k] = true
		}
	}
	return out
}

func mergeRelayQueueMapDelta(base, target, fresh map[string][]relayMsg) map[string][]relayMsg {
	out := make(map[string][]relayMsg, len(fresh))
	for k, v := range fresh {
		out[k] = cloneViaJSON(v)
	}
	for k, bq := range base {
		tq, ok := target[k]
		if !ok {
			if fq, exists := out[k]; exists {
				merged := mergeRelayQueueSlice(k, bq, nil, fq)
				if len(merged) == 0 {
					delete(out, k)
				} else {
					out[k] = merged
				}
			}
			continue
		}
		if !settingJSONEqual(bq, tq) {
			merged := mergeRelayQueueSlice(k, bq, tq, out[k])
			if len(merged) == 0 {
				delete(out, k)
			} else {
				out[k] = merged
			}
		}
	}
	for k, tq := range target {
		if _, existed := base[k]; !existed {
			merged := mergeRelayQueueSlice(k, nil, tq, out[k])
			if len(merged) == 0 {
				delete(out, k)
			} else {
				out[k] = merged
			}
		}
	}
	return out
}

func mergeFanoutDelta(base, target, fresh map[string]map[string]time.Time) map[string]map[string]time.Time {
	if len(base) == 0 && len(target) == 0 && len(fresh) == 0 {
		return nil
	}
	out := make(map[string]map[string]time.Time, len(fresh))
	for k, v := range fresh {
		out[k] = maps.Clone(v)
	}
	keys := map[string]bool{}
	for k := range base {
		keys[k] = true
	}
	for k := range target {
		keys[k] = true
	}
	for k := range keys {
		merged := mergeMapDelta(base[k], target[k], out[k])
		if len(merged) == 0 {
			delete(out, k)
		} else {
			out[k] = merged
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// mergeRelayStateDelta replays only the per-key mutations from (base -> target) onto fresh.
func mergeRelayStateDelta(base, target, fresh relayState) relayState {
	normalizeRelayStateMaps(&fresh)
	out := relayState{
		DeploymentFailures: mergeMapDelta(base.DeploymentFailures, target.DeploymentFailures, fresh.DeploymentFailures),
		CardWakes:          mergeMapDelta(base.CardWakes, target.CardWakes, fresh.CardWakes),
		Queue:              mergeRelayQueueMapDelta(base.Queue, target.Queue, fresh.Queue),
		Hops:               mergeMapDelta(base.Hops, target.Hops, fresh.Hops),
		SupervisePending:   mergeMapDelta(base.SupervisePending, target.SupervisePending, fresh.SupervisePending),
		LegacyBackground:   mergeMapDelta(base.LegacyBackground, target.LegacyBackground, fresh.LegacyBackground),
		Spawned:            mergeMapDelta(base.Spawned, target.Spawned, fresh.Spawned),
		Spoke:              mergeMapDelta(base.Spoke, target.Spoke, fresh.Spoke),
		Later:              mergeRelayQueueMapDelta(base.Later, target.Later, fresh.Later),
		LaterSends:         mergeMapDelta(base.LaterSends, target.LaterSends, fresh.LaterSends),
		Handed:             mergeMapDelta(base.Handed, target.Handed, fresh.Handed),
		Fanout:             mergeFanoutDelta(base.Fanout, target.Fanout, fresh.Fanout),
	}
	normalizeRelayStateMaps(&out)
	return out
}

func mergeFailureNoticeBookDelta(base, target, fresh failureNoticeBook) failureNoticeBook {
	out := failureNoticeBook{
		Sequences: mergeMapDelta(base.Sequences, target.Sequences, fresh.Sequences),
		Outcomes:  mergeMapDelta(base.Outcomes, target.Outcomes, fresh.Outcomes),
		Settled:   mergeMapDelta(base.Settled, target.Settled, fresh.Settled),
	}
	out.init()
	return out
}

// commitRelayLocked persists candidate to assistant.relay using row-revision CAS when the store supports it,
// re-reading and replaying the per-key delta on revision conflict rather than overwriting concurrent updates.
// Caller must hold s.relays.mu and ensure s.relays.loaded is true.
func (s *Service) commitRelayLocked(ctx context.Context, candidate relayState) (relayState, error) {
	b := &s.relays
	st := s.store()
	if st == nil {
		b.st = candidate
		return candidate, nil
	}
	ls := s.relayLaterStore()
	savedLater, savedLaterSends := candidate.Later, candidate.LaterSends
	if ls != nil {
		candidate.Later, candidate.LaterSends = nil, nil
	}
	finish := func(cur relayState) relayState {
		b.persisted = cloneRelayState(cur)
		if ls != nil {
			cur.Later, cur.LaterSends = savedLater, savedLaterSends
		}
		b.st = cur
		return cur
	}
	cas, ok := st.(settingRevisionCAS)
	if !ok {
		if err := st.PutSetting(ctx, relayKey, candidate); err != nil {
			s.observeStoreWriteErr(err)
			return relayState{}, err
		}
		return finish(candidate), nil
	}
	base := b.persisted
	if ls != nil {
		base.Later, base.LaterSends = nil, nil
	}
	target := cloneRelayState(candidate)
	cur, rev := target, b.rev
	for range maxSettingCASAttempts {
		newRev, saved, err := cas.CompareSettingRevision(ctx, relayKey, rev, cur)
		if err != nil {
			s.observeStoreWriteErr(err)
			return relayState{}, err
		}
		if saved {
			b.rev = newRev
			return finish(cur), nil
		}
		var fresh relayState
		freshRev, _, err := cas.SettingWithRevision(ctx, relayKey, &fresh)
		if err != nil {
			return relayState{}, err
		}
		if ls != nil {
			if len(fresh.Later) > 0 || len(fresh.LaterSends) > 0 {
				if savedLater, savedLaterSends, err = importLegacyRelayLater(ctx, s, ls, fresh.Later, fresh.LaterSends, savedLater, savedLaterSends); err != nil {
					return relayState{}, err
				}
			}
			fresh.Later, fresh.LaterSends = nil, nil
		}
		cur = mergeRelayStateDelta(base, target, fresh)
		if ls != nil {
			cur.Later, cur.LaterSends = nil, nil
		}
		rev = freshRev
	}
	return relayState{}, errRelayCASConflict
}

// saveRunsLocked persists sc.runs using row-revision CAS with conflict re-read and replay when supported.
// Caller must hold sc.mu.
func (s *Service) saveRunsLocked(ctx context.Context, sc *schedule) error {
	st := s.store()
	if st == nil {
		return nil
	}
	cas, ok := st.(settingRevisionCAS)
	if !ok {
		err := st.PutSetting(ctx, runsKey, sc.runs)
		s.observeStoreWriteErr(err)
		return err
	}
	base := sc.persistedRuns
	target := cloneRuns(sc.runs)
	cur := target
	for range maxSettingCASAttempts {
		newRev, saved, err := cas.CompareSettingRevision(ctx, runsKey, sc.runsRev, cur)
		if err != nil {
			s.observeStoreWriteErr(err)
			return err
		}
		if saved {
			sc.runsRev = newRev
			sc.runs = cur
			sc.persistedRuns = cloneRuns(cur)
			return nil
		}
		var fresh []ScheduleRun
		freshRev, _, err := cas.SettingWithRevision(ctx, runsKey, &fresh)
		if err != nil {
			return err
		}
		cur = mergeRunsDelta(base, target, fresh, sc.tasks)
		sc.runsRev = freshRev
	}
	return errScheduleCASConflict
}

func wrapScheduleSaveErr(err error) error {
	if errors.Is(err, db.ErrWriterLeaseLost) {
		return errors.Join(errScheduleSave, err)
	}
	return errScheduleSave
}

// saveTasksAndRunsCASLocked persists tasks (and optionally addedRuns atomically) via row-revision CAS,
// re-reading and replaying the diff on revision conflict. Caller must hold sc.mu.
func (s *Service) saveTasksAndRunsCASLocked(ctx context.Context, sc *schedule, cas settingRevisionCAS, tasks []Task, addedRuns []ScheduleRun) error {
	baseTasks := sc.persistedTasks
	targetTasks := cloneTasks(tasks)
	curTasks := targetTasks
	if len(addedRuns) > 0 {
		batch, ok := cas.(settingBatchRevisionCAS)
		if !ok {
			return errScheduleSave
		}
		baseRuns := sc.persistedRuns
		targetRuns := trimRuns(append(slices.Clone(sc.runs), addedRuns...), curTasks)
		curRuns := cloneRuns(targetRuns)
		for range maxSettingCASAttempts {
			revs, saved, err := batch.CompareSettingsRevisions(ctx,
				map[string]int64{tasksKey: sc.tasksRev, runsKey: sc.runsRev},
				map[string]any{tasksKey: curTasks, runsKey: curRuns})
			if err != nil {
				s.observeStoreWriteErr(err)
				s.logf("save tasks and intentional skips: %v", err)
				return wrapScheduleSaveErr(err)
			}
			if saved {
				sc.tasksRev = revs[tasksKey]
				sc.runsRev = revs[runsKey]
				sc.tasks = curTasks
				sc.persistedTasks = cloneTasks(curTasks)
				sc.runs = curRuns
				sc.persistedRuns = cloneRuns(curRuns)
				return nil
			}
			var freshTasks []Task
			freshTasksRev, _, err := cas.SettingWithRevision(ctx, tasksKey, &freshTasks)
			if err != nil {
				s.logf("reload tasks after conflict: %v", err)
				return errScheduleSave
			}
			var freshRuns []ScheduleRun
			freshRunsRev, _, err := cas.SettingWithRevision(ctx, runsKey, &freshRuns)
			if err != nil {
				s.logf("reload schedule runs after conflict: %v", err)
				return errScheduleSave
			}
			curTasks = mergeTasksDelta(baseTasks, targetTasks, freshTasks)
			curRuns = mergeRunsDelta(baseRuns, targetRuns, freshRuns, curTasks)
			sc.tasksRev = freshTasksRev
			sc.runsRev = freshRunsRev
		}
		return errScheduleSave
	}

	for range maxSettingCASAttempts {
		newRev, saved, err := cas.CompareSettingRevision(ctx, tasksKey, sc.tasksRev, curTasks)
		if err != nil {
			s.observeStoreWriteErr(err)
			s.logf("save tasks: %v", err)
			return wrapScheduleSaveErr(err)
		}
		if saved {
			sc.tasksRev = newRev
			sc.tasks = curTasks
			sc.persistedTasks = cloneTasks(curTasks)
			return nil
		}
		var freshTasks []Task
		freshRev, _, err := cas.SettingWithRevision(ctx, tasksKey, &freshTasks)
		if err != nil {
			s.logf("reload tasks after conflict: %v", err)
			return errScheduleSave
		}
		curTasks = mergeTasksDelta(baseTasks, targetTasks, freshTasks)
		sc.tasksRev = freshRev
	}
	return errScheduleSave
}
