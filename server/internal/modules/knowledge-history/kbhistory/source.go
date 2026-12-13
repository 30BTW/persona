package kbhistory

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
)

// ---- choosing what runs ----

// historyBlock is why a configured source does not run now ("" it can), as the selection sel reads now: "widened"
// when it reads more than the owner approved (the caller takes the approval back). info is what the hub says the
// connector offers (nil: not asked yet, so whether its anchors are still to gather is not known).
func (d *historyDriver) historyBlock(src assistantwire.KBHistorySource, info *assistantwire.ArchiveSource, e *kb.Engine, sel *kb.Selection, ret kb.Retention) (string, *Plan) {
	if src.SearchIndexNeeded() && !d.indexed() {
		return "needs_search_index", nil
	}
	p, ok, err := LoadPlan(d.data, src.Name)
	switch {
	case err != nil:
		return "plan_unreadable", nil
	case !ok:
		return "no_plan", nil
	case p.ApprovedAt == nil:
		return "not_approved", p
	case sel.Stopgap(): // what the selection reads is not known now: it waits, the approval kept
		return "selection_unavailable", p
	}
	w, err := widening(*p, sel, ret)
	if err != nil {
		return "plan_unreadable", nil
	}
	if w.Changed {
		return "widened", p
	}
	if state := d.completion(src.Name, p, info, e, sel, ret); state != "" {
		if state == "deferred" {
			if info != nil && d.deferredReleaseDue(src.Name, p, sel, ret, info) {
				return "", p
			}
			return "deferred", p
		}
		return state, p
	}
	return "", p
}

// deferredReleaseDue says whether waiting conversations should be tried again now: a person asked for it, or the
// source reports a read mode different from the one recorded when they were deferred. It checks both the source's
// last reported mode and each chat's own DeferredFill: a process that stopped after changing the source status but
// before requeuing every chat must not strand the ones still carrying the old mode.
func (d *historyDriver) deferredReleaseDue(source string, p *Plan, sel *kb.Selection, ret kb.Retention, info *assistantwire.ArchiveSource) bool {
	st := ReadStatus(d.data)[source]
	if st.RequeueDeferred {
		return true
	}
	if info == nil || info.HistoryFill == "" {
		return false
	}
	if st.HistoryFill != "" && st.HistoryFill != info.HistoryFill {
		return true
	}
	for _, r := range planReading(*p, sel, ret) {
		id := kb.ChatID(r.chat.FiledAs, r.chat.ID)
		var hs kb.HistoryState
		ok, err := ReadJSONFile(StatePathFor(d.data, id), &hs)
		if err == nil && ok && hs.State == kb.HistoryDeferred && Covers(hs.Plan, r.need) &&
			hs.DeferredFill != "" && hs.DeferredFill != info.HistoryFill {
			return true
		}
	}
	return false
}

// completion reads the authoritative checkpoints. Errors end scheduling without claiming
// success. Deferred chats take precedence so a mode change can still release them.
func (d *historyDriver) completion(source string, p *Plan, info *assistantwire.ArchiveSource, e *kb.Engine, sel *kb.Selection, ret kb.Retention) string {
	personal := false
	state := "done"
	for _, r := range planReading(*p, sel, ret) {
		var hs kb.HistoryState
		ok, err := ReadJSONFile(StatePathFor(d.data, kb.ChatID(r.chat.FiledAs, r.chat.ID)), &hs)
		if err != nil || !ok || !Covers(hs.Plan, r.need) {
			return ""
		}
		switch {
		case hs.State == kb.HistoryDeferred:
			state = "deferred"
		case !hs.Finished():
			return ""
		case hs.State == kb.HistoryError && state != "deferred":
			state = "error"
		}
		personal = personal || !r.need.Whole
	}
	if info != nil && info.HistoryAnchors {
		u := unlistedNeed(sel, ret, source)
		if personal || u.Read {
			cache, err := loadHistoryAnchors(d.data, source)
			if err != nil || !cache.Done || (u.Read && u.Days > 0 && e != nil && !cache.covers(e.CutoffFor(u.Days))) {
				return ""
			}
			// The last search page can be durable before the plan update,
			// even if every listed chat already finished.
			if u.Read && len(unlistedChats(p, cache.Anchors)) > 0 {
				return ""
			}
		}
	}
	return state
}

// Covers: a read under plan covers need (nil plan: a state from before plans were kept, covering nothing).
func Covers(plan *kb.ReadPlan, need kb.ReadPlan) bool {
	return plan != nil && !need.Wider(*plan)
}

// revokeWidened takes the approval of the source's plan back when the selection now reads more than was approved,
// saying how many chats that is (0: nothing taken back).
func (d *historyDriver) revokeWidened(source string, sel *kb.Selection, ret kb.Retention) (int, error) {
	p, ok, err := LoadPlan(d.data, source)
	if err != nil || !ok {
		return 0, err
	}
	w, err := widening(*p, sel, ret)
	if err != nil {
		return 0, err
	}
	if !w.Changed {
		return 0, nil
	}
	if err := revokePlan(p); err != nil {
		return 0, err
	}
	if err := SavePlan(d.data, p); err != nil {
		return 0, err
	}
	return max(w.Count, 1), nil
}

// runOnce runs the sources that can run now, one after another under one lock and one backup, until none can.
func (d *historyDriver) runOnce(ctx context.Context) error {
	cfg := d.cfg(ctx)
	if !cfg.On() {
		return nil
	}
	if _, stopped := ReadStop(d.data); stopped {
		return nil
	}
	e, err := d.eng(ctx)
	if err != nil {
		return err
	}
	d.zone = e.Store.Zone()
	sel, ret := Selection(e)
	// Approved plans first (no call at all otherwise), then what the connectors offer, then what is left to do. A plan
	// the selection now reads more of than was approved loses its approval, and the owner is told.
	var approved []assistantwire.KBHistorySource
	for _, src := range cfg.Sources {
		why, _ := d.historyBlock(src, nil, e, sel, ret)
		if why == "widened" {
			d.source = src.Name
			if n, err := d.revokeWidened(src.Name, sel, ret); err == nil && n > 0 {
				h := halt(false, "plan_changed", "count", strconv.Itoa(n))
				d.log(LogLine{Event: "end", historyReason: h.why})
				if d.notify != nil {
					d.notify(ctx, src.Name, h.why)
				}
			}
			d.source = ""
			continue
		}
		if why == "" || why == "done" || why == "deferred" || why == "error" {
			approved = append(approved, src)
		}
	}
	if len(approved) == 0 {
		return nil
	}
	list, err := d.src.Archives(ctx)
	if err != nil {
		return fmt.Errorf("the connectors: %w", err)
	}
	infos := map[string]assistantwire.ArchiveSource{}
	for _, a := range list {
		if a.History {
			infos[a.ID] = a
		}
	}
	var runnable []assistantwire.KBHistorySource
	for _, src := range approved {
		info, ok := infos[src.Name]
		if !ok {
			d.setStatus(src.Name, func(st *SourceStatus) { st.State = "unavailable" })
			continue
		}
		if why, _ := d.historyBlock(src, &info, e, sel, ret); why == "" {
			runnable = append(runnable, src)
		}
	}
	if len(runnable) == 0 {
		return nil
	}
	d.zone = e.Store.Zone()
	if d.key, err = LogKey(d.data); err != nil {
		return err
	}
	now := d.now()
	lock, took, err := lockHistory(d.data, d.instance, now)
	if err != nil {
		if errors.Is(err, errHistoryLocked) || errors.Is(err, errHistoryLeased) {
			return nil // another process imports
		}
		return err
	}
	d.lock = lock
	defer func() {
		d.lock.release()
		d.lock = nil
		d.running.Store(nil)
	}()
	if took != nil {
		d.log(LogLine{Event: "takeover", historyReason: NewReason("stale_lease", "pid", strconv.Itoa(took.PID), "heartbeat", took.Heartbeat.UTC().Format(time.RFC3339))})
	}
	// The import rewrites day files: the data directory is backed up first, and nothing runs without a backup.
	path, err := backupKB(d.data, now)
	if err != nil {
		d.log(LogLine{Event: "backup", Result: "failed", historyReason: NewReason("backup_failed", "class", errClass(err))})
		return fmt.Errorf("backup before the import: %w", err)
	}
	d.log(LogLine{Event: "backup", Result: "ok", historyReason: NewReason("backup", "file", filepath.Base(path))})
	// A connector may have changed capabilities during backup. Keep the original snapshot if refresh fails or omits a source.
	if latest, err := d.src.Archives(ctx); err == nil {
		for _, info := range latest {
			infos[info.ID] = info
		}
	}
	for _, src := range runnable {
		info := infos[src.Name]
		sel, ret := Selection(e)
		if why, _ := d.historyBlock(src, &info, e, sel, ret); why != "" { // the plan or the selection changed while another source ran
			continue
		}
		err := d.runSource(ctx, src, info)
		var h *Halt
		switch {
		case err == nil:
		case errors.As(err, &h):
			switch {
			case h.stop:
				d.stopAll(ctx, h.why)
			default:
				d.log(LogLine{Event: "end", historyReason: h.why})
				if h.why.Code == "plan_changed" && d.notify != nil {
					d.notify(ctx, d.source, h.why)
				}
				stop, stopped := ReadStop(d.data)
				d.setStatus(src.Name, func(st *SourceStatus) {
					st.State, st.Until = "idle", time.Time{}
					if stopped { // a STOP made by hand or by kb_history_stop
						at := stop.At
						if at.IsZero() {
							at = d.now().UTC()
						}
						st.State, st.LastStop = "stopped", &Event{At: at, historyReason: stop.historyReason}
					}
				})
			}
			return nil
		default:
			return err
		}
	}
	return nil
}

// stopAll stops the whole import for a person to look: STOP, a log line, the status and a push.
func (d *historyDriver) stopAll(ctx context.Context, why historyReason) {
	now := d.now()
	if err := WriteStop(d.data, Stop{At: now.UTC(), historyReason: why, By: "driver", Source: d.source}); err != nil {
		d.logf("kb history: write STOP: %v", err)
	}
	d.log(LogLine{Event: "stop", historyReason: why})
	d.setStatus(d.source, func(st *SourceStatus) {
		st.State = "stopped"
		st.LastStop = &Event{At: now.UTC(), historyReason: why}
		d.savePaceStates(st)
	})
	if d.notify != nil {
		d.notify(ctx, d.source, why)
	}
}

// ---- one source ----

// historyWork is a chat the run imports, with what the selection reads of it (as of the step).
type historyWork struct {
	chat     planChat
	id       string // the knowledge-base chat id
	need     kb.ReadPlan
	retryAt  time.Time
	retrying bool
	verified bool // current run received a usable page for this chat
}

func (d *historyDriver) runSource(ctx context.Context, src assistantwire.KBHistorySource, info assistantwire.ArchiveSource) error {
	d.source, d.info, d.halted, d.pausedSince, d.lastOK = src.Name, info, nil, time.Time{}, false
	d.sourceCfg = src
	name := src.Name
	d.running.Store(&name)
	status := d.status(src.Name)
	// A changed read mode releases every conversation deferred under the old one. Later requests are drained by the same writer.
	fillChanged := info.HistoryFill != "" && status.HistoryFill != "" && status.HistoryFill != info.HistoryFill
	requeueAll := status.RequeueDeferred || fillChanged
	if info.HistoryFill == "" && status.HistoryFill != "" {
		// Keep the last page-reported mode for pace selection and for the state written by this run.
		info.HistoryFill = status.HistoryFill
		d.info.HistoryFill = status.HistoryFill
	}
	d.localPaceUsed = status.LocalPace != nil || info.HistoryFill == "local"
	d.localAnchorSeedDisabled = false
	d.dualTrack = false
	d.verifiedChats = map[string]bool{}
	d.droppedMentions = map[string]map[int64]bool{}
	d.unreadableDuringSearch = map[string]bool{}
	defer func() {
		d.pollDeferred = nil
		d.localAnchorSeedDisabled = false
		d.dualTrack = false
		d.verifiedChats = nil
		d.droppedMentions = nil
		d.unreadableDuringSearch = nil
	}()
	// Do not clear RequeueDeferred or replace status.HistoryFill here: an interruption during the wait or
	// state loading must leave the release evidence for the next round. They are committed only after
	// every deferred chat below has been saved as running.
	// Both tracks carry over their own saved state: remotePacer governs history_anchors, archive_media and
	// non-local archive.history calls; localPacer governs archive.history only while fill is "local". A carried-over
	// source-level pause ("paused", e.g. retry_after) applies to both tracks immediately, while a track-local rest or
	// quiet period only holds back that track.
	now := d.now()
	d.remotePacer = newHistoryPacer(PaceFor(src), d.rng, d.zone, now, status.SlowUntil)
	d.remotePacer.slowPending = status.SlowPending
	if ps := status.Pace; ps != nil {
		d.remotePacer.restore(*ps, now)
		if !ps.PausedSince.IsZero() {
			d.pausedSince = ps.PausedSince
		}
	}
	d.localPacer = newHistoryPacer(localPaceFor(src), d.rng, d.zone, now, status.SlowUntil)
	d.localPacer.slowPending = status.SlowPending
	if lps := status.LocalPace; lps != nil {
		d.localPacer.restore(*lps, now)
		if !lps.PausedSince.IsZero() && (d.pausedSince.IsZero() || lps.PausedSince.Before(d.pausedSince)) {
			d.pausedSince = lps.PausedSince
		}
	}
	d.log(LogLine{Event: "start", historyReason: NewReason("start", "profile", d.remotePacer.pace.Profile)})
	d.setStatus(src.Name, func(st *SourceStatus) { st.State = "running"; st.Since = now.UTC() })
	if err := d.beat(true); err != nil {
		return err
	}
	if pauseEnd := carriedPauseUntil(status, now); pauseEnd.After(now) {
		d.log(LogLine{Event: "rest", historyReason: NewReason("carried_over", "state", "paused")})
		if err := d.wait(ctx, nil, pauseEnd.Sub(now), "paused", historyReason{}); err != nil {
			return err
		}
	}
	e, err := d.eng(ctx)
	if err != nil {
		return halt(false, "kb_unavailable")
	}
	var anchors *historyAnchorsCache
	if info.HistoryAnchors {
		anchors, err = loadHistoryAnchors(d.data, d.source)
		if err != nil {
			return halt(true, "anchors_unreadable")
		}
	}
	work, days, err := d.sourceWork(ctx, e, anchors, requeueAll, info.HistoryFill)
	if err != nil {
		return err
	}
	// Every deferred chat that was due has been saved as running. Only now is it safe to consume the release marker
	// and record the new source mode; dying before this point leaves both for the next round.
	if info.HistoryFill != "" || status.RequeueDeferred {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := updateStatus(d.data, src.Name, func(st *SourceStatus) {
			if info.HistoryFill != "" {
				st.HistoryFill = info.HistoryFill
			}
			st.acknowledgeRequeue(status)
		}); err != nil {
			return failed(ctx, "state_save_failed", err)
		}
	}
	var search *historyAnchorSearch
	if anchors != nil && days > 0 {
		anchors.reach(d.now(), e.CutoffFor(days), e.Store.Zone())
		if !anchors.Done {
			search = &historyAnchorSearch{cache: anchors, zone: e.Store.Zone()}
			// Keep the full status mirror, scheduling whole chats plus personal chats that already have unread
			// numeric anchor windows. Personal chats without ready anchors wait for stepAnchors to feed them or
			// for finishSearch once the anchor search completes.
			work = slices.DeleteFunc(work, func(w historyWork) bool {
				return !w.need.Whole && !d.personalReadyDuringSearch(e, w, anchors)
			})
		} else {
			if err := d.addUnlisted(ctx, anchors); err != nil {
				return err
			}
		}
	}
	d.rng.Shuffle(len(work), func(i, j int) { work[i], work[j] = work[j], work[i] })
	anchorTurn := false
	finishSearch := func() ([]historyWork, error) {
		if err := d.addUnlisted(ctx, search.cache); err != nil {
			return nil, err
		}
		if err := d.gate(ctx); err != nil {
			return nil, err
		}
		// Reconcile the updated plan and checkpoints. Never release chats
		// deferred during this run a second time.
		search = nil
		reloaded, _, err := d.sourceWork(ctx, e, anchors, false, "")
		if err != nil {
			return nil, err
		}
		d.rng.Shuffle(len(reloaded), func(i, j int) { reloaded[i], reloaded[j] = reloaded[j], reloaded[i] })
		return reloaded, nil
	}
	i := 0
	activatePersonalDuringSearch := func() error {
		if search == nil {
			return nil
		}
		if touched := search.takeTouched(); len(touched) > 0 {
			var err error
			work, err = d.enqueueReadyPersonalChats(e, work, anchors, touched)
			if err != nil {
				return err
			}
		}
		return nil
	}
	advanceLocalAnchors := func() error {
		if err := d.stepLocalAnchors(ctx, search); err != nil {
			return err
		}
		return activatePersonalDuringSearch()
	}

	advanceAnchors := func() error {
		d.inAnchorStep = true
		err := d.stepAnchors(ctx, search)
		d.inAnchorStep = false
		if errors.Is(err, errLocalWorkReady) {
			return activatePersonalDuringSearch()
		}
		if err != nil {
			return err
		}
		if search.cache.Done {
			var err error
			work, err = finishSearch()
			if err != nil {
				return err
			}
			i = 0
			return nil
		}
		return activatePersonalDuringSearch()
	}
	// A wait can occur inside a step that holds a pointer into work. Stage released
	// chats separately until that step has committed its own cursor and yielded.
	var pending []historyWork
	d.pollDeferred = func(ctx context.Context) (bool, error) {
		observed := d.status(name)
		if !observed.RequeueDeferred {
			return false, nil
		}
		if err := d.gate(ctx); err != nil {
			return false, err
		}
		p, ok, err := LoadPlan(d.data, name)
		if err != nil || !ok || p.ApprovedAt == nil {
			return false, halt(false, "plan_gone")
		}
		sel, ret := Selection(e)
		released, err := releaseDeferredChats(ctx, e, name, *p, sel, ret, d.now().UTC())
		if err != nil {
			return false, failed(ctx, "state_save_failed", err)
		}
		for _, w := range released {
			if search == nil || w.need.Whole || d.personalReadyDuringSearch(e, w, anchors) {
				pending = append(pending, w)
			}
		}
		if err := d.gate(ctx); err != nil {
			return false, err
		}
		if err := updateStatus(d.data, name, func(st *SourceStatus) { st.acknowledgeRequeue(observed) }); err != nil {
			return false, failed(ctx, "state_save_failed", err)
		}
		return len(pending) > 0, nil
	}
	for {
		if _, err := d.pollDeferred(ctx); err != nil {
			return err
		}
		if len(pending) > 0 {
			// Search completion or a touched anchor may already have restored a released chat.
			queued := make(map[string]bool, len(work))
			for _, w := range work {
				queued[w.id] = true
			}
			for _, w := range pending {
				if !queued[w.id] {
					work = append(work, w)
					queued[w.id] = true
				}
			}
			pending = nil
		}
		if len(work) == 0 && search == nil {
			break
		}

		// Dual-track scheduling: when local work (fast local anchor seeding or local archive.history) and remote
		// anchor search run side by side, each track runs on its own pacer so remote rests/quiet periods never
		// stall local reads, and local rests never stall remote anchor searches.
		needLocalSeed := search != nil && d.wantLocalAnchorSeed(search.cache)
		d.dualTrack = d.useLocalHistoryPace() && search != nil && (len(work) > 0 || needLocalSeed)
		if d.dualTrack {
			now := d.now()
			var next int
			var delay time.Duration
			if !needLocalSeed {
				next, delay = nextHistoryWork(work, i, now)
			}
			remoteAt, remoteHold := d.preparePacer(d.remotePacer, now)
			localAt, localHold := d.preparePacer(d.localPacer, now)
			workAt, workHold, workWaitPacer := localAt, localHold, d.localPacer
			if !needLocalSeed && delay > 0 {
				retryAt := now.Add(delay)
				if workHold == "" || retryAt.After(workAt) {
					workAt, workHold, workWaitPacer = retryAt, "retry_wait", nil
				}
			}
			switch {
			case workHold != "" && remoteHold != "":
				if !workAt.After(remoteAt) {
					if err := d.wait(ctx, workWaitPacer, workAt.Sub(now), workHold, historyReason{}); err != nil {
						return err
					}
				} else {
					if err := d.wait(ctx, d.remotePacer, remoteAt.Sub(now), remoteHold, historyReason{}); err != nil {
						return err
					}
				}
				continue
			case remoteHold == "" && (workHold != "" || !remoteAt.After(now) || remoteAt.Before(workAt)):
				if err := advanceAnchors(); err != nil {
					return err
				}
				continue
			case needLocalSeed:
				if err := advanceLocalAnchors(); err != nil {
					return err
				}
				continue
			default:
				i = next
				w := &work[i]
				c, need, ok := d.chatNeed(ctx, w.chat.ID)
				if !ok || !need.Read {
					work = append(work[:i], work[i+1:]...)
					continue
				}
				if !need.Whole {
					if anchors != nil && !anchors.covers(e.CutoffFor(need.Days)) && e.CutoffFor(need.Days).Before(anchors.since()) {
						if err := d.gate(ctx); err != nil {
							return err
						}
						anchors.reach(d.now(), e.CutoffFor(need.Days), e.Store.Zone())
						search = &historyAnchorSearch{cache: anchors, zone: e.Store.Zone()}
					}
					if !d.personalReadyDuringSearch(e, historyWork{chat: c, id: w.id, need: need}, anchors) {
						work = append(work[:i], work[i+1:]...)
						continue
					}
				}
				w.chat, w.need = c, need
				done, err := d.step(ctx, w, anchors)
				if err != nil {
					return err
				}
				if done {
					work = append(work[:i], work[i+1:]...)
					continue
				}
				i++
				continue
			}
		}

		// Retry deadlines are per chat. Even when every chat is waiting,
		// deferred or finished, the source still owes the remaining search.
		var next int
		var delay time.Duration
		if len(work) > 0 && !anchorTurn {
			next, delay = nextHistoryWork(work, i, d.now())
		}
		if search != nil && (anchorTurn || len(work) == 0 || delay > 0) {
			if err := advanceAnchors(); err != nil {
				return err
			}
			anchorTurn = false
			continue
		}
		if delay > 0 {
			// Keep the lease and backup for this run. The normal gate checks STOP during the wait.
			if err := d.wait(ctx, nil, delay, "retry_wait", historyReason{}); err != nil {
				return err
			}
			continue
		}
		i = next
		w := &work[i]
		pages := 1
		if search == nil {
			pages = d.pagePacer().switchPages()
		} else {
			anchorTurn = true
		}
		gone := false
		for n := 0; n < pages && !gone; n++ {
			// What is read comes from the selection as it is now: the owner may change it while the import runs.
			c, need, ok := d.chatNeed(ctx, w.chat.ID)
			if !ok || !need.Read {
				gone = true
				break
			}
			// A narrower selection can turn a whole chat into a personal
			// read whose cutoff the original search did not have to cover.
			if anchors != nil && !need.Whole && !anchors.covers(e.CutoffFor(need.Days)) {
				restartedSearch := false
				if search == nil || e.CutoffFor(need.Days).Before(anchors.since()) {
					if err := d.gate(ctx); err != nil {
						return err
					}
					anchors.reach(d.now(), e.CutoffFor(need.Days), e.Store.Zone())
					search = &historyAnchorSearch{cache: anchors, zone: e.Store.Zone()}
					anchorTurn = true
					restartedSearch = true
				}
				if !d.personalReadyDuringSearch(e, historyWork{chat: c, id: w.id, need: need}, anchors) {
					gone = true
					break
				}
				if restartedSearch {
					break
				}
			}
			w.chat, w.need = c, need
			wasLocal := d.useLocalHistoryPace()
			done, err := d.step(ctx, w, anchors)
			if err != nil {
				return err
			}
			gone = done
			if w.retrying || d.useLocalHistoryPace() != wasLocal || len(pending) > 0 || n+1 < pages && d.status(name).RequeueDeferred {
				break
			}
		}
		if gone {
			work = append(work[:i], work[i+1:]...)
			continue
		}
		i++
	}
	status = d.status(src.Name)
	if n := status.DeferredChats; n > 0 {
		d.log(LogLine{Event: "deferred", historyReason: NewReason("deferred", "chats", strconv.Itoa(n))})
		d.setStatus(src.Name, func(st *SourceStatus) { st.State = "deferred"; st.Until = time.Time{} })
		return nil
	}
	if status.ErrorChats > 0 {
		d.log(LogLine{Event: "error"})
		d.setStatus(src.Name, func(st *SourceStatus) { st.State, st.Until = "error", time.Time{} })
		return nil
	}
	d.log(LogLine{Event: "done"})
	d.setStatus(src.Name, func(st *SourceStatus) { st.State = "done" })
	return nil
}

// carriedPauseUntil returns the latest active source-level "paused" deadline persisted in status.json (e.g. a
// source retry_after or transient pause), or zero if none applies. Pacer-local "resting" or "quiet" waits remain on
// their own pacer so a remote quiet period never blocks local archive.history reads.
func carriedPauseUntil(status SourceStatus, now time.Time) time.Time {
	var end time.Time
	for _, ps := range []*historyPaceState{status.Pace, status.LocalPace} {
		if ps != nil && ps.Waiting == "paused" && ps.NotBefore.After(now) && ps.NotBefore.After(end) {
			end = ps.NotBefore
		}
	}
	return end
}

// sourceWork restores the queue and its status mirror from authoritative chat
// checkpoints. Live releases are merged separately between steps.
func (d *historyDriver) sourceWork(ctx context.Context, e *kb.Engine, anchors *historyAnchorsCache, requeueAll bool, fill string) ([]historyWork, int, error) {
	p, _, err := LoadPlan(d.data, d.source)
	if err != nil || p == nil {
		return nil, 0, halt(false, "plan_gone")
	}
	sel, ret := Selection(e)
	var work []historyWork
	days := 0
	if anchors != nil {
		if u := unlistedNeed(sel, ret, d.source); u.Read {
			days = u.Days
		}
	}
	mirror := map[string]historyChatStatus{}
	for _, r := range planReading(*p, sel, ret) {
		w := historyWork{chat: r.chat, id: kb.ChatID(r.chat.FiledAs, r.chat.ID), need: r.need}
		st, err := d.loadState(e, w)
		if err != nil {
			return nil, 0, halt(true, "state_unreadable", "chat", historyHash(d.key, w.chat.FiledAs, w.chat.ID))
		}
		ref := historyHash(d.key, w.chat.FiledAs, w.chat.ID)
		if st.State == kb.HistoryDeferred && (requeueAll || fill != "" && st.DeferredFill != "" && st.DeferredFill != fill) {
			// Both manual and mode-based releases enforce the same visibility boundary.
			releaseDeferred(&st)
			if err := d.saveState(ctx, e, w, &st); err != nil {
				return nil, 0, err
			}
		}
		mirror[ref] = chatProgress(st)
		active := !st.Finished() && st.State != kb.HistoryDeferred
		// An unfinished search must still converge for completion(). Once
		// complete, only a runnable personal read can extend its horizon.
		if anchors != nil && !r.need.Whole && (!anchors.Done || active) {
			days = max(days, r.need.Days)
		}
		if !active {
			continue
		}
		w.retryAt = st.RetryAt
		work = append(work, w)
	}
	d.replaceChatProgress(mirror)
	return work, days, nil
}

// chatProgress is the status.json view of a chat state.
func chatProgress(st kb.HistoryState) historyChatStatus {
	return historyChatStatus{State: OrText(st.State, "pending"), Read: st.Read, Written: st.Written, Deferred: st.Deferred,
		RetryWaiting: st.Retries > 0 && st.State == kb.HistoryRunning, Reason: st.DeferredReason, UpdatedAt: st.UpdatedAt}
}

// enqueueReadyPersonalChats appends approved personal chats from touched that now have unread numeric anchor
// windows and are not already active in work. Unlisted chats are intentionally ignored until anchors.Done triggers
// addUnlisted.
func (d *historyDriver) enqueueReadyPersonalChats(e *kb.Engine, work []historyWork, anchors *historyAnchorsCache, touched []string) ([]historyWork, error) {
	if anchors == nil || len(touched) == 0 {
		return work, nil
	}
	p, ok, err := LoadPlan(d.data, d.source)
	if err != nil || !ok {
		return work, nil
	}
	inWork := make(map[string]bool, len(work))
	for _, w := range work {
		inWork[w.chat.ID] = true
	}
	sel, ret := Selection(e)
	for _, chatID := range touched {
		if inWork[chatID] {
			continue
		}
		c := chatOf(p, chatID)
		if c == nil {
			continue // unlisted chats wait for addUnlisted at anchors.Done
		}
		need := Need(sel, ret, d.source, *c)
		if !need.Read || need.Whole {
			continue
		}
		w := historyWork{chat: *c, id: kb.ChatID(c.FiledAs, c.ID), need: need}
		st, err := d.loadState(e, w)
		if err != nil {
			return nil, halt(true, "state_unreadable", "chat", historyHash(d.key, w.chat.FiledAs, w.chat.ID))
		}
		if !d.personalStateReadyDuringSearch(e, w, st, anchors) {
			continue
		}
		w.retryAt = st.RetryAt
		w.verified = d.verifiedChats[w.id]
		work = append(work, w)
		inWork[chatID] = true
	}
	return work, nil
}

// chatNeed is the plan's chat and what the selection reads of it now; false when the plan no longer has it.
func (d *historyDriver) chatNeed(ctx context.Context, id string) (planChat, kb.ReadPlan, bool) {
	p, ok, err := LoadPlan(d.data, d.source)
	if err != nil || !ok {
		return planChat{}, kb.ReadPlan{}, false
	}
	c := chatOf(p, id)
	e, err := d.eng(ctx)
	if c == nil || err != nil {
		return planChat{}, kb.ReadPlan{}, false
	}
	sel, ret := Selection(e)
	return *c, Need(sel, ret, d.source, *c), true
}
