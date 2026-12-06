package assistant

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/views"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// A page's bound routine follows the page (#13020, docs/assistant/dashboards.md "The routine: schedule_routine.page_id"):
// removing the page turns its routine off, restoring the page turns it on again, and deleting the page for good
// (Delete now, the purge of Recently removed) deletes the routine with it. The owner's actions and the upkeep call these
// after the page's own change is stored; the routine side is kept here.

const (
	// pageRoutineMinMinutes is the minimum gap between two runs of a dashboard-bound routine (at most hourly).
	pageRoutineMinMinutes = 60
	// pageRoutineRunWindow is how long after a routine run starts its conversation may call page get/patch under its data grant.
	pageRoutineRunWindow = 2 * time.Hour
)

var (
	errPageRoutineTooOften    = i18n.Err("assistant-page-routine.too_often")
	errPageRoutineOptions     = i18n.Err("assistant-page-routine.page_options_fixed")
	errPageRoutinePageIDFixed = i18n.Err("assistant-page-routine.page_id_fixed")
)

func isCronOftenError(err error) bool {
	var msg *i18n.Message
	return errors.As(err, &msg) && msg.Key == "assistant-schedule.cron_often"
}

func writeTaskCheckError(w http.ResponseWriter, err error) {
	if errors.Is(err, errPageRoutineTooOften) {
		apierr.WriteCode(w, http.StatusBadRequest, "too_often", err)
		return
	}
	apierr.Write(w, http.StatusBadRequest, err)
}

// pageRoutineRemoved: page id went to Recently removed; its routine routineID ("" when none) stops.
func (s *Service) pageRoutineRemoved(ctx context.Context, id, routineID string) {
	if id == "" && routineID == "" {
		return
	}
	sc, err := s.lockedSchedule(ctx)
	if err != nil {
		s.logf("assistant pages: stop routine %s for removed page %s: %v", routineID, id, err)
		return
	}
	now := time.Now()
	tasks := slices.Clone(sc.tasks)
	changed := false
	for i := range tasks {
		t := &tasks[i]
		if (routineID != "" && t.ID == routineID) || (id != "" && t.PageID == id) {
			if t.Enabled {
				old := *t
				t.Enabled = false
				disabledTransition(old, t, now)
				changed = true
			}
		}
	}
	if changed {
		if err := s.saveLocked(sc, tasks); err != nil {
			s.logf("assistant pages: save stopped routine %s for page %s: %v", routineID, id, err)
			changed = false
		}
	}
	sc.mu.Unlock()
	if changed {
		s.broadcastSchedule()
	}
}

// pageRoutineRestored: page id came back from Recently removed; its routine routineID ("" when none) runs again.
func (s *Service) pageRoutineRestored(ctx context.Context, id, routineID string) {
	s.enablePageRoutine(ctx, id, routineID, time.Now())
}

// armPageRoutine enables and arms a page's bound routine (used on Keep and on Restore).
func (s *Service) armPageRoutine(ctx context.Context, id, routineID string, now time.Time) {
	s.enablePageRoutine(ctx, id, routineID, now)
}

func (s *Service) enablePageRoutine(ctx context.Context, id, routineID string, now time.Time) {
	if id == "" && routineID == "" {
		return
	}
	sc, err := s.lockedSchedule(ctx)
	if err != nil {
		s.logf("assistant pages: arm routine %s for page %s: %v", routineID, id, err)
		return
	}
	tasks := slices.Clone(sc.tasks)
	changed := false
	for i := range tasks {
		t := &tasks[i]
		if (routineID != "" && t.ID == routineID) || (id != "" && t.PageID == id) {
			if !t.Enabled {
				old := *t
				t.Enabled = true
				if t.Repeat == repeatInterval && !t.At.After(now) {
					t.At = now.Add(time.Duration(t.EveryMinutes) * time.Minute).UTC()
				}
				rearm(old, t, now)
				changed = true
			}
		}
	}
	if changed {
		if err := s.saveLocked(sc, tasks); err != nil {
			s.logf("assistant pages: save armed routine %s for page %s: %v", routineID, id, err)
			changed = false
		}
	}
	sc.mu.Unlock()
	if changed {
		s.broadcastSchedule()
	}
}

// pageRoutineDeleted: page id ("" when only the routine is known, as after a purge) is gone for good; its routine
// routineID ("" when none) goes too.
func (s *Service) pageRoutineDeleted(ctx context.Context, id, routineID string) {
	var ids []string
	if routineID != "" {
		ids = append(ids, routineID)
	}
	if id != "" {
		if sc, err := s.lockedSchedule(ctx); err == nil {
			for _, t := range sc.tasks {
				if t.PageID == id && !slices.Contains(ids, t.ID) {
					ids = append(ids, t.ID)
				}
			}
			sc.mu.Unlock()
		}
	}
	for _, rid := range ids {
		if _, err := s.deleteTask(ctx, rid); err != nil {
			s.logf("assistant pages: delete routine %s for page %s: %v", rid, id, err)
		}
	}
}

// pageRoutineUnbound clears a page's routine binding and data grant after routineID is deleted from Scheduled tasks.
func (s *Service) pageRoutineUnbound(ctx context.Context, routineID string) {
	if routineID == "" || !s.viewsComp().PagesManager() {
		return
	}
	st, ok := s.viewsComp().PageStore()
	if !ok {
		return
	}
	p, err := st.UnbindAssistantPageByRoutine(ctx, routineID, time.Now())
	if err != nil {
		s.logf("assistant pages: unbind routine %s: %v", routineID, err)
		return
	}
	if p == nil {
		return
	}
	if p.Status == db.AssistantPageDraft {
		if full, err := st.AssistantPage(ctx, p.ID); err == nil {
			s.viewsComp().RedrawPageOffer(ctx, full, nil)
		}
		return
	}
	s.viewsComp().PageChanged(p.ID, views.PageContent)
}

// cleanOrphanPageRoutines removes any page-bound routine whose dashboard page no longer exists. Called at hub start-up.
func (s *Service) cleanOrphanPageRoutines(ctx context.Context) {
	if !s.viewsComp().PagesManager() {
		return
	}
	st, ok := s.viewsComp().PageStore()
	if !ok {
		return
	}
	sc, err := s.lockedSchedule(ctx)
	if err != nil {
		return
	}
	type bound struct{ taskID, pageID string }
	var list []bound
	for _, t := range sc.tasks {
		if t.PageID != "" {
			list = append(list, bound{taskID: t.ID, pageID: t.PageID})
		}
	}
	sc.mu.Unlock()
	for _, b := range list {
		_, err := st.AssistantPage(ctx, b.pageID)
		if errors.Is(err, db.ErrAssistantPageNotFound) {
			if _, derr := s.deleteTask(ctx, b.taskID); derr != nil {
				s.logf("assistant pages: delete orphan routine %s (missing page %s): %v", b.taskID, b.pageID, derr)
			}
		} else if err != nil {
			s.logf("assistant pages: check orphan routine %s page %s: %v", b.taskID, b.pageID, err)
		}
	}
}

// peekSchedule returns the schedule's tasks, runs, and active sending flags without triggering loadSchedule's legacy
// migration write. Read-only discovery and grant checks use this so checking whether a caller is a page routine never
// mutates stored settings.
func (s *Service) peekSchedule(ctx context.Context) (tasks []Task, runs []ScheduleRun, sending map[string]bool, err error) {
	sc := &s.sched
	sc.mu.Lock()
	if sc.loaded {
		tasks = slices.Clone(sc.tasks)
		runs = slices.Clone(sc.runs)
		if len(sc.sending) > 0 {
			sending = make(map[string]bool, len(sc.sending))
			for k, v := range sc.sending {
				if v {
					sending[k] = true
				}
			}
		}
		sc.mu.Unlock()
		return tasks, runs, sending, nil
	}
	sc.mu.Unlock()

	st := s.store()
	if st == nil {
		return nil, nil, nil, nil
	}
	ok, err := st.Setting(ctx, tasksKey, &tasks)
	if err != nil {
		return nil, nil, nil, errScheduleUnavailable
	}
	if !ok || len(tasks) == 0 {
		return nil, nil, nil, nil
	}
	hasPageTask := false
	for _, t := range tasks {
		if t.PageID != "" {
			hasPageTask = true
			break
		}
	}
	if !hasPageTask {
		return tasks, nil, nil, nil
	}
	if _, err := st.Setting(ctx, runsKey, &runs); err != nil {
		return nil, nil, nil, errScheduleUnavailable
	}
	return tasks, runs, nil, nil
}

// pageRoutineTask returns a copy of task id from the schedule without triggering legacy migration writes.
func (s *Service) pageRoutineTask(ctx context.Context, id string) (Task, bool) {
	if id == "" {
		return Task{}, false
	}
	tasks, _, _, err := s.peekSchedule(ctx)
	if err != nil {
		return Task{}, false
	}
	for _, t := range tasks {
		if t.ID == id {
			return t, true
		}
	}
	return Task{}, false
}

// pageRoutineTimes is routine id's last and next run as the page shows them (taskView) and, when its last run failed,
// when that showed (Task.lastShown; zero otherwise); false when the schedule has no such task.
func (s *Service) pageRoutineTimes(ctx context.Context, id string) (lastRun, nextRun, failedAt time.Time, ok bool) {
	t, ok := s.taskView(ctx, id)
	if !ok {
		return time.Time{}, time.Time{}, time.Time{}, false
	}
	if t.LastStatus == runFailed {
		failedAt = t.lastShown()
	}
	return t.LastRun, t.NextRun, failedAt, true
}

// busyTaskRun is task id's running conversation when err is runTaskNow's refusal because it runs already
// (errTaskBusy); false for any other err, or while the task names no conversation of its own.
func (s *Service) busyTaskRun(ctx context.Context, id string, err error) (proto.Session, bool) {
	if !errors.Is(err, errTaskBusy) {
		return proto.Session{}, false
	}
	t, ok := s.taskView(ctx, id)
	if !ok || t.RunSessionID == "" {
		return proto.Session{}, false
	}
	machine := t.RunMachineID
	if machine == "" {
		machine = t.MachineID
	}
	return proto.Session{MachineID: machine, SessionID: t.RunSessionID}, true
}

// ---- routine conversation identification and data-only grant ----

// pageRoutineCaller is the verified active run of a routine bound to a kept dashboard page.
type pageRoutineCaller struct {
	machine string
	session string
	task    Task
	page    *db.AssistantPageRow
}

// originTaskRef returns the task id recorded in origins when session was started as a scheduled task's own conversation.
func (s *Service) originTaskRef(ctx context.Context, machine, session string) (ref string, isTask bool) {
	if session == "" {
		return "", false
	}
	b := &s.origins
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.originsLocked(ctx) {
		return "", false
	}
	o := b.m[session]
	if o == nil || o.Origin != OriginTask {
		return "", false
	}
	if o.MachineID != "" && machine != "" && !s.sameMachine(o.MachineID, machine) {
		return "", false
	}
	return o.Ref, true
}

// routineConversation: session on machine is a scheduled task's own conversation (Task.RunSessionID, non-source
// ScheduleRun, or OriginTask), or the schedule cannot be read.
func (s *Service) routineConversation(ctx context.Context, machine, session string) (bool, error) {
	sc, err := s.lockedSchedule(ctx)
	if err != nil {
		return false, err
	}
	for _, t := range sc.tasks {
		if t.RunSessionID == session && (t.RunMachineID == "" || s.sameMachine(t.RunMachineID, machine)) {
			sc.mu.Unlock()
			return true, nil
		}
		if t.SessionID == "" && t.LastSessionID == session && (t.RunMachineID == "" || s.sameMachine(t.RunMachineID, machine)) {
			sc.mu.Unlock()
			return true, nil
		}
	}
	for i := len(sc.runs) - 1; i >= 0; i-- {
		r := sc.runs[i]
		if r.Conversation != "source" && r.SessionID == session && (r.MachineID == "" || s.sameMachine(r.MachineID, machine)) {
			sc.mu.Unlock()
			return true, nil
		}
	}
	sc.mu.Unlock()
	if _, isTask := s.originTaskRef(ctx, machine, session); isTask {
		return true, nil
	}
	return false, nil
}

// pageRoutineTaskFor identifies the page-bound routine whose own conversation is (machine, session), if any.
func (s *Service) pageRoutineTaskFor(ctx context.Context, machine, session string) (Task, bool, error) {
	if session == "" {
		return Task{}, false, nil
	}
	tasks, runs, _, err := s.peekSchedule(ctx)
	if err != nil {
		return Task{}, false, err
	}
	byID := make(map[string]Task)
	for _, t := range tasks {
		if t.PageID == "" {
			continue
		}
		byID[t.ID] = t
		if t.RunSessionID == session && (t.RunMachineID == "" || machine == "" || s.sameMachine(t.RunMachineID, machine)) {
			return t, true, nil
		}
		if t.SessionID == "" && t.LastSessionID == session && (t.RunMachineID == "" || machine == "" || s.sameMachine(t.RunMachineID, machine)) {
			return t, true, nil
		}
	}
	if len(byID) == 0 {
		return Task{}, false, nil
	}
	for i := len(runs) - 1; i >= 0; i-- {
		r := runs[i]
		if r.Conversation == "source" || r.SessionID != session {
			continue
		}
		if r.MachineID != "" && machine != "" && !s.sameMachine(r.MachineID, machine) {
			continue
		}
		if t, ok := byID[r.RefID]; ok {
			return t, true, nil
		}
	}
	if ref, ok := s.originTaskRef(ctx, machine, session); ok && ref != "" {
		if t, found := byID[ref]; found {
			return t, true, nil
		}
	}
	return Task{}, false, nil
}

// pageRoutineOf is pageRoutineTaskFor for the page tool: the id of the page-bound routine whose own conversation is
// (machine, session), and its page's id.
func (s *Service) pageRoutineOf(ctx context.Context, machine, session string) (id, pageID string, ok bool, err error) {
	t, ok, err := s.pageRoutineTaskFor(ctx, machine, session)
	return t.ID, t.PageID, ok, err
}

// pageRoutineGrant is pageRoutineCallerOf for the page tool: the page the run may read and patch, and the run's
// conversation (its machine canonical).
func (s *Service) pageRoutineGrant(ctx context.Context, machine, session, id, routinePage, action, pageID string, listing bool) (*db.AssistantPageRow, string, string, error) {
	rc, err := s.pageRoutineCallerOf(ctx, machine, session, id, routinePage, action, pageID, listing)
	return rc.page, rc.machine, rc.session, err
}

// isPageRoutineConversation reports whether (machine, session) belongs to a page-bound routine's own conversation.
func (s *Service) isPageRoutineConversation(ctx context.Context, machine, session string) bool {
	_, ok, err := s.pageRoutineTaskFor(ctx, machine, session)
	return err == nil && ok
}

// isPageRoutineSession reports whether session (on any machine) belongs to a page-bound routine's own conversation.
func (s *Service) isPageRoutineSession(ctx context.Context, session string) bool {
	return s.isPageRoutineConversation(ctx, "", session)
}

// latestPageRoutineRun returns the (machine, session, startedAt) of task t's latest started run.
func (s *Service) latestPageRoutineRun(runs []ScheduleRun, sending bool, t Task) (machine, session string, startedAt time.Time, ok bool) {
	for i := len(runs) - 1; i >= 0; i-- {
		r := runs[i]
		if r.RefID != t.ID || r.Status == runSkipped || r.SessionID == "" || r.Conversation == "source" {
			continue
		}
		at := r.At
		if at.IsZero() {
			at = r.of
		}
		// While a resumed run is mid-dispatch, t.LastRun has already advanced ahead of the previous run's history entry.
		if sending && t.LastRun.After(at) && r.SessionID == t.RunSessionID &&
			(r.MachineID == "" || t.RunMachineID == "" || s.sameMachine(r.MachineID, t.RunMachineID)) {
			at = t.LastRun
		}
		return cmp.Or(r.MachineID, t.RunMachineID), r.SessionID, at, true
	}
	if !t.LastRun.IsZero() {
		sess := cmp.Or(t.LastSessionID, t.RunSessionID)
		if sess != "" {
			return t.RunMachineID, sess, t.LastRun, true
		}
	}
	return "", "", time.Time{}, false
}

// pageRoutineCallerOf re-checks the data-only grant of a run of routine id, bound to page routinePage, from the hub's
// own records (never an argument): Dashboards on, built-in manager, not a refused conversation class, action in {get, patch} for its own
// page (when !listing), caller is the conversation of the routine's latest started run within 2 hours of start, the
// page's routine_id equals the routine, the page is kept and not paused, and the data grant row exists.
func (s *Service) pageRoutineCallerOf(ctx context.Context, machine, session, id, routinePage, action, pageID string, listing bool) (pageRoutineCaller, error) {
	if !s.viewsComp().PagesManager() {
		return pageRoutineCaller{}, views.RefusePage("dashboards are the built-in assistant's; conversations of this manager do not use them.")
	}
	st, ok := s.viewsComp().PageStore()
	if !ok {
		return pageRoutineCaller{}, views.RefusePage("dashboards need the assistant's database, which this process does not have.")
	}
	if !s.viewsComp().DashboardsOn(ctx) {
		return pageRoutineCaller{}, views.RefusePage("Dashboards are off. Only the owner turns them on, in Settings › Assistant.")
	}
	if machine == "" || session == "" {
		return pageRoutineCaller{}, views.RefusePage("only a routine's assistant conversation may refresh a dashboard.")
	}
	if _, guest, err := s.guestOf(ctx, machine, session); err != nil || guest {
		return pageRoutineCaller{}, views.RefusePage("a meeting guest does not write dashboards.")
	}
	if s.outwardReader(ctx, machine, session) {
		return pageRoutineCaller{}, views.RefusePage("a conversation that writes to other people does not write dashboards.")
	}
	if s.isBackground(ctx, s.supervisionHoldKey(ctx, session)) {
		return pageRoutineCaller{}, views.RefusePage("the background supervisor does not write dashboards.")
	}
	if !listing {
		if c, ok := s.session(ctx, machine, session); !ok || !c.Assistant {
			return pageRoutineCaller{}, views.RefusePage("only an assistant conversation may refresh a dashboard.")
		}
		if action != "get" && action != "patch" {
			return pageRoutineCaller{}, fmt.Errorf("forbidden: a dashboard routine may only call page get and page patch on its own page (%s)", routinePage)
		}
		if !views.PageIDPattern.MatchString(pageID) {
			return pageRoutineCaller{}, errors.New("id: the pg_ id of this routine's page is required")
		}
		if pageID != routinePage {
			return pageRoutineCaller{}, fmt.Errorf("forbidden: this routine may only access its own page (%s), not %s", routinePage, pageID)
		}
	}

	tasks, runs, sending, err := s.peekSchedule(ctx)
	if err != nil {
		return pageRoutineCaller{}, err
	}
	var cur Task
	found := false
	for _, t := range tasks {
		if t.ID == id {
			cur = t
			found = true
			break
		}
	}
	if !found || cur.PageID != routinePage {
		return pageRoutineCaller{}, errors.New("no_grant: this routine is no longer bound to this page")
	}
	runMachine, runSession, startedAt, hasRun := s.latestPageRoutineRun(runs, sending[cur.ID], cur)

	now := time.Now()
	if !hasRun || runSession != session || (runMachine != "" && !s.sameMachine(runMachine, machine)) || startedAt.IsZero() || now.Sub(startedAt) > pageRoutineRunWindow {
		return pageRoutineCaller{}, errors.New("not_current_run: only the routine's latest run within 2 hours of starting may update this page")
	}

	p, err := st.AssistantPage(ctx, cur.PageID)
	if err != nil {
		return pageRoutineCaller{}, views.PageWriteError(err)
	}
	if p.RoutineID != cur.ID {
		return pageRoutineCaller{}, errors.New("no_grant: this routine is not bound to this page")
	}
	switch {
	case p.Status == db.AssistantPageDraft:
		return pageRoutineCaller{}, views.PageWriteError(db.ErrAssistantPageNotKept)
	case p.Status == db.AssistantPageRemoved:
		return pageRoutineCaller{}, views.PageWriteError(db.ErrAssistantPageRemoved)
	case p.Paused:
		return pageRoutineCaller{}, views.PageWriteError(db.ErrAssistantPagePaused)
	}
	granted, err := st.HasAssistantPageDataGrant(ctx, p.ID, db.AssistantPageGrantRoutine, cur.ID)
	if err != nil {
		return pageRoutineCaller{}, err
	}
	if !granted {
		return pageRoutineCaller{}, errors.New("no_grant: this routine does not have a data grant for this page")
	}
	return pageRoutineCaller{
		machine: s.canonicalMachine(machine),
		session: session,
		task:    cur,
		page:    p,
	}, nil
}

// ---- routine run preparation and skip checks ----

// preparePageRoutineRun checks whether a page-bound routine may run right now and renders its run header.
// When the page is a draft, paused, removed, missing, unbound, or lacks a grant, skipErr is non-nil and the run is
// skipped in history without pushing.
func (s *Service) preparePageRoutineRun(ctx context.Context, t Task) (header string, skipErr error) {
	if !s.viewsComp().PagesManager() {
		return "", i18n.Err("assistant-page-routine.skip_unavailable")
	}
	st, ok := s.viewsComp().PageStore()
	if !ok {
		return "", i18n.Err("assistant-page-routine.skip_unavailable")
	}
	p, err := st.AssistantPage(ctx, t.PageID)
	if errors.Is(err, db.ErrAssistantPageNotFound) {
		return "", i18n.Err("assistant-page-routine.skip_missing")
	}
	if err != nil {
		return "", i18n.Err("assistant-page-routine.skip_unavailable")
	}
	if p.RoutineID != t.ID {
		return "", i18n.Err("assistant-page-routine.skip_unbound")
	}
	switch {
	case p.Status == db.AssistantPageDraft:
		return "", i18n.Err("assistant-page-routine.skip_draft")
	case p.Status == db.AssistantPageRemoved:
		return "", i18n.Err("assistant-page-routine.skip_removed")
	case p.Paused:
		return "", i18n.Err("assistant-page-routine.skip_paused")
	}
	granted, err := st.HasAssistantPageDataGrant(ctx, p.ID, db.AssistantPageGrantRoutine, t.ID)
	if err != nil {
		return "", i18n.Err("assistant-page-routine.skip_unavailable")
	}
	if !granted {
		return "", i18n.Err("assistant-page-routine.skip_no_grant")
	}
	data := prompts.PageRoutineRun{
		Language: string(s.lang(ctx)),
		PageID:   p.ID,
		Title:    p.Title,
		HasView:  views.HasNonNullJSON(p.View) && !bytes.Equal(bytes.TrimSpace(p.View), []byte("{}")),
	}
	if views.HasNonNullJSON(p.Watch) {
		if w, err := wire.ParsePageWatch(p.Watch); err == nil {
			data.Question = w.Question
			data.Display = string(w.Display)
			data.Unit = w.Unit
			data.Columns = w.Columns
		}
	}
	return prompts.RenderPageRoutineRun(data), nil
}

// ---- watch draft preview card helpers ----

// pageRoutineRule is routine id's rule in the owner's words for a watch draft's preview (pageWatchScheduleText); "" or
// an id the schedule does not have is no routine.
func (s *Service) pageRoutineRule(ctx context.Context, id string, l i18n.Lang) string {
	var task *Task
	if id != "" {
		if t, ok := s.pageRoutineTask(ctx, id); ok {
			task = &t
		}
	}
	return pageWatchScheduleText(task, l)
}

// pageWatchScheduleText formats a bound routine's rule in the owner's language, or "Not scheduled yet" when none is bound.
func pageWatchScheduleText(t *Task, l i18n.Lang) string {
	if t == nil {
		return views.PageRoutineWord(l, "preview_not_scheduled")
	}
	switch t.Repeat {
	case repeatCron:
		if text := cronText(t.Cron, l); text != "" {
			return text
		}
		return t.Cron
	case repeatInterval:
		if t.EveryMinutes%60 == 0 {
			return views.PageRoutineWord(l, "freq_every_hours", i18n.Args{"count": t.EveryMinutes / 60})
		}
		return views.PageRoutineWord(l, "freq_every_minutes", i18n.Args{"count": t.EveryMinutes})
	case repeatDaily:
		switch {
		case len(t.Weekdays) == 0 || len(t.Weekdays) == 7:
			return views.PageRoutineWord(l, "freq_daily", i18n.Args{"time": t.Time})
		case len(t.Weekdays) == 5 && !slices.Contains(t.Weekdays, 6) && !slices.Contains(t.Weekdays, 7):
			return views.PageRoutineWord(l, "freq_weekdays", i18n.Args{"time": t.Time})
		default:
			names := make([]string, 0, len(t.Weekdays))
			for _, d := range t.Weekdays {
				if d >= 1 && d <= 7 {
					names = append(names, i18n.T(l, fmt.Sprintf("assistant-page-routine.freq_day_%d", d)))
				}
			}
			days := strings.Join(names, views.PageRoutineWord(l, "freq_day_sep"))
			return views.PageRoutineWord(l, "freq_days_at", i18n.Args{"days": days, "time": t.Time})
		}
	}
	return views.PageRoutineWord(l, "preview_not_scheduled")
}
