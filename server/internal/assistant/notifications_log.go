package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Durable log of notify_user and scheduled-task push records persisted in manager Postgres settings
// (`assistant.notifications`). Bounded by count and age so clients can display a unified timeline
// even when push grading is off or a scheduled task's conversation is not listed in sidebar Recent.

const (
	notificationsKey          = "assistant.notifications"
	maxNotificationRecords    = 200
	defaultNotificationLimit  = 100
	maxNotificationAge        = 30 * 24 * time.Hour
	maxNotificationTitleRunes = 160
	maxNotificationBodyRunes  = 600
	runNotificationPrefix     = "run:"
	// runNotificationDedupAfter spans runWatchTimeout (30m) plus doneDelay/jitter so notifications
	// emitted late in a long routine turn still correlate to their ScheduleRun.
	runNotificationDedupAfter = schedule.RunWatchTimeout + 5*time.Minute
	// pendingDeliveryFailureMaxAge bounds how long an early push.delivery_failed event waits in memory for its
	// corresponding recordNotification call before being swept.
	pendingDeliveryFailureMaxAge = 10 * time.Minute
)

var errNotificationsUnavailable = errors.New("assistant notifications unavailable")

type pendingDeliveryFailure struct {
	pushID  assistantwire.PushID
	outcome assistantwire.PushDeliveryOutcome
	reason  string
	level   string
	title   string
	body    string
	at      time.Time
}

type persistedNotifications struct {
	Items     []assistantwire.NotificationRecord `json:"items"`
	AckedRuns map[string]time.Time               `json:"acked_runs,omitempty"`
	// ReopenedRuns are scheduled runs the owner put back to unhandled: a run that needed nothing starts handled.
	ReopenedRuns map[string]time.Time `json:"reopened_runs,omitempty"`
}

type notificationBook struct {
	mu                sync.Mutex
	loaded            bool
	items             []assistantwire.NotificationRecord
	ackedRuns         map[string]time.Time
	reopenedRuns      map[string]time.Time
	pendingFailures   map[string]pendingDeliveryFailure
	quotesLoaded      bool
	ownerQuotes       []consumedOwnerQuote
	followupTurns     map[string]*deliveryFollowupTurn
	feishuCopied      map[string]time.Time
	p0FallbackClaimed map[string]time.Time
	deliveryWG        sync.WaitGroup
	// view is the log as of its last change, for readers that must not wait on mu while a Postgres write holds it
	// (notified_snapshot.go). nil until the log has been read once.
	view   atomic.Pointer[notificationView]
	warmMu sync.Mutex
	warmCh chan struct{} // closed when the read that fills view is over; nil when none is under way
}

// notificationView is an immutable copy of the log's records: never changed once published.
type notificationView struct {
	items []assistantwire.NotificationRecord
}

// publishViewLocked makes the log as it is now what lock-free readers see. mu is held.
func (s *Service) publishViewLocked() {
	s.notifs.view.Store(&notificationView{items: slices.Clone(s.notifs.items)})
}

type notificationEntry struct {
	id                   string
	pushID               assistantwire.PushID
	pushLevel            string
	kind                 assistantwire.NotificationKind
	source               string
	title                string
	body                 string
	at                   time.Time
	machineID            string
	sessionID            string
	conversationTitle    string
	todoID               string
	taskID               string
	taskTitle            string
	runID                string
	runStatus            assistantwire.NotificationRunStatus
	space                string
	spaceKnown           bool // space was told, not guessed: "" is then the main space (notified_snapshot.go)
	held                 bool
	heldReason           string
	deliverySuppressWake bool
	// deliveryFailed: the hub's push request itself failed, so nobody was told (deliveryReason says why).
	deliveryFailed bool
	deliveryReason string
	// needsOwner: a scheduled task's turn that asks the owner something, was cut off or is blocked; it starts unhandled
	// like a failed run (startingAck).
	needsOwner bool
}

func (s *Service) notificationRoutes() {
	s.handle("GET /api/v1/assistant/notifications", s.listNotifications)
	s.handle("POST /api/v1/assistant/notifications/{id}/ack", s.ackNotification)
}

func normalizeNotificationAck(ack assistantwire.NotificationAck) assistantwire.NotificationAck {
	if ack.State != "" {
		return ack
	}
	if !ack.At.IsZero() {
		return assistantwire.HandledNotificationAck(ack.At)
	}
	return assistantwire.UnhandledNotificationAck()
}

// loadNotificationsLocked reads persisted notifications from Postgres once per process (retrying after a failed read).
func (s *Service) loadNotificationsLocked(ctx context.Context) error {
	if s.notifs.loaded {
		return nil
	}
	if s.store() == nil {
		s.notifs.loaded = true
		s.publishViewLocked()
		return nil
	}
	var saved persistedNotifications
	found, err := s.store().Setting(ctx, notificationsKey, &saved)
	if err != nil {
		return err
	}
	if found {
		for i := range saved.Items {
			saved.Items[i].Ack = normalizeNotificationAck(saved.Items[i].Ack)
		}
		s.notifs.items = saved.Items
		if len(saved.AckedRuns) > 0 {
			s.notifs.ackedRuns = saved.AckedRuns
		}
		if len(saved.ReopenedRuns) > 0 {
			s.notifs.reopenedRuns = saved.ReopenedRuns
		}
	}
	s.notifs.loaded = true
	s.publishViewLocked()
	return nil
}

// saveNotificationsLocked prunes stale entries and persists the bounded notification book.
// Refuses to write while unloaded so a failed initial read can never overwrite persisted history.
func (s *Service) saveNotificationsLocked(ctx context.Context, now time.Time) error {
	if !s.notifs.loaded {
		return errNotificationsUnavailable
	}
	cutoff := now.Add(-maxNotificationAge)
	s.notifs.items = slices.DeleteFunc(s.notifs.items, func(it assistantwire.NotificationRecord) bool {
		return !it.At.IsZero() && it.At.Before(cutoff)
	})
	if len(s.notifs.items) > maxNotificationRecords {
		s.notifs.items = append([]assistantwire.NotificationRecord(nil), s.notifs.items[len(s.notifs.items)-maxNotificationRecords:]...)
	}
	for id, at := range s.notifs.ackedRuns {
		if at.Before(cutoff) {
			delete(s.notifs.ackedRuns, id)
		}
	}
	for id, at := range s.notifs.reopenedRuns {
		if at.Before(cutoff) {
			delete(s.notifs.reopenedRuns, id)
		}
	}
	s.publishViewLocked() // before the write: a slow Postgres must not hold back a turn that only reads
	if s.store() == nil {
		return nil
	}
	return s.store().PutSetting(ctx, notificationsKey, persistedNotifications{
		Items:        s.notifs.items,
		AckedRuns:    s.notifs.ackedRuns,
		ReopenedRuns: s.notifs.reopenedRuns,
	})
}

// scheduledTaskForSession returns the scheduled task (id, title) whose own conversation is session, if any.
func (s *Service) scheduledTaskForSession(ctx context.Context, machine, session string) (id, title string, ok bool) {
	if session == "" {
		return "", "", false
	}
	sc, err := s.schedule().LockedSchedule(ctx)
	if err != nil {
		return "", "", false
	}
	defer sc.Mu.Unlock()
	l := s.lang(ctx)
	for _, t := range sc.Tasks {
		if t.RunSessionID == session && (machine == "" || t.RunMachineID == "" || t.RunMachineID == machine) {
			return t.ID, t.LabelIn(l), true
		}
	}
	return "", "", false
}

func scheduleRunEligible(run schedule.ScheduleRun) bool {
	return run.ID != "" && !run.OwnerSkipped && !run.ConditionSkipped && !run.Ended && run.Status != schedule.RunSkipped
}

func scheduleRunMatchesSession(run schedule.ScheduleRun, machine, session string) bool {
	if session == "" || run.SessionID != session {
		return false
	}
	return machine == "" || run.MachineID == "" || run.MachineID == machine
}

// scheduleRunForSession returns the latest executed ScheduleRun in (machine, session) that
// owns a turn starting at turnStart (when known) and finishing or notifying at at.
func (s *Service) scheduleRunForSession(ctx context.Context, machine, session string, turnStart, at time.Time) (schedule.ScheduleRun, bool) {
	if session == "" {
		return schedule.ScheduleRun{}, false
	}
	sc, err := s.schedule().LockedSchedule(ctx)
	if err != nil {
		return schedule.ScheduleRun{}, false
	}
	defer sc.Mu.Unlock()
	if at.IsZero() {
		at = time.Now().UTC()
	}
	ref := at
	if !turnStart.IsZero() {
		ref = turnStart
	}
	var best schedule.ScheduleRun
	found := false
	for _, run := range sc.Runs {
		if !scheduleRunEligible(run) || run.At.IsZero() || !scheduleRunMatchesSession(run, machine, session) {
			continue
		}
		if run.At.After(ref.Add(reportLead)) {
			continue
		}
		matched := false
		if !turnStart.IsZero() && turnStart.Sub(run.At) <= reportSlack {
			matched = true
		} else if delta := at.Sub(run.At); delta >= -reportLead && delta <= runNotificationDedupAfter {
			matched = true
		}
		if !matched {
			continue
		}
		if !found || run.At.After(best.At) {
			best = run
			found = true
		}
	}
	return best, found
}

// notificationConversationTitle is how a notification names its conversation: the main conversation by that name, any
// other by its own title, and "" while it has none (the node then lists the directory's name, "assistant", which is no
// name for the owner). conversationName is the same rule for the model.
func notificationConversationTitle(c proto.Session, main string, l i18n.Lang) string {
	if main != "" && c.SessionID == main {
		return i18n.T(l, "assistant-feishu_cards.main_chat")
	}
	if t := strings.TrimSpace(c.Title); t != "" && t != "Claude Code" && t != path.Base(c.Cwd) {
		return t
	}
	return ""
}

// startingAck is a new record's state. A scheduled task's record starts handled unless it needs the owner: its run
// failed, nobody was told (the push failed), or the turn asks something, was cut off or is blocked (needsOwner). A
// routine run that went as planned is history, not a to-do; notify_user alerts always start unhandled (#22038).
func startingAck(rec assistantwire.NotificationRecord, needsOwner bool) assistantwire.NotificationAck {
	if rec.Kind != assistantwire.NotificationKindRoutinePush || needsOwner || rec.DeliveryFailed ||
		rec.RunStatus == assistantwire.NotificationRunStatusFailed {
		return assistantwire.UnhandledNotificationAck()
	}
	return assistantwire.HandledNotificationAck(rec.At)
}

// recordNotification appends a notify_user or scheduled-task push record to the durable log and broadcasts an update.
func (s *Service) recordNotification(ctx context.Context, in notificationEntry) {
	title := clip(strings.TrimSpace(in.title), maxNotificationTitleRunes)
	body := clip(strings.TrimSpace(in.body), maxNotificationBodyRunes)
	if title == "" && body == "" {
		return
	}
	id := in.id
	if id == "" {
		id = "ntf_" + randomHex(8)
	}
	at := in.at.UTC()
	if in.at.IsZero() {
		at = time.Now().UTC()
	}
	todoID := in.todoID
	if todoID == "" && in.machineID != "" && in.sessionID != "" {
		if t, ok := s.todoOfSession(ctx, in.machineID, in.sessionID); ok {
			todoID = t.ID
		}
	}
	taskID, taskTitle := in.taskID, in.taskTitle
	if (taskID == "" || taskTitle == "") && in.sessionID != "" {
		if tid, title, ok := s.scheduledTaskForSession(ctx, in.machineID, in.sessionID); ok {
			if taskID == "" {
				taskID = tid
			}
			if taskTitle == "" {
				taskTitle = title
			}
		}
	}
	runID, runStatus := in.runID, in.runStatus
	if runID == "" && taskID != "" && in.sessionID != "" {
		if run, ok := s.scheduleRunForSession(ctx, in.machineID, in.sessionID, time.Time{}, at); ok {
			runID = run.ID
			if runStatus == "" {
				if st := assistantwire.NotificationRunStatus(run.Status); st.Valid() {
					runStatus = st
				}
			}
		}
	}
	convTitle := in.conversationTitle
	if convTitle == "" && in.machineID != "" && in.sessionID != "" {
		if c, ok := s.session(ctx, in.machineID, in.sessionID); ok {
			convTitle = clip(notificationConversationTitle(c, s.settings(ctx).Main, s.lang(ctx)), maxNotificationTitleRunes)
		}
	}

	rec := assistantwire.NotificationRecord{
		ID:                   assistantwire.NotificationID(id),
		Kind:                 in.kind,
		Source:               in.source,
		Title:                title,
		Body:                 body,
		At:                   at,
		MachineID:            wireids.MachineID(in.machineID),
		SessionID:            wireids.SessionID(in.sessionID),
		ConversationTitle:    convTitle,
		TodoID:               wireids.TodoID(todoID),
		TaskID:               assistantwire.ScheduledTaskID(taskID),
		TaskTitle:            clip(strings.TrimSpace(taskTitle), maxNotificationTitleRunes),
		RunID:                assistantwire.ScheduleRunID(runID),
		RunStatus:            runStatus,
		Space:                in.space,
		SpaceKnown:           in.spaceKnown,
		Held:                 in.held,
		HeldReason:           in.heldReason,
		PushID:               in.pushID,
		PushLevel:            in.pushLevel,
		DeliverySuppressWake: in.deliverySuppressWake,
	}
	if in.deliveryFailed {
		rec.DeliveryFailed = true
		rec.DeliveryOutcome = assistantwire.PushDeliveryOutcomeUnknown
		rec.DeliveryReason = clip(strings.TrimSpace(in.deliveryReason), maxNotificationBodyRunes)
	}

	var triggerFollowup bool
	s.notifs.mu.Lock()
	if err := s.loadNotificationsLocked(ctx); err != nil {
		s.notifs.mu.Unlock()
		s.logf("assistant: load notifications: %v", err)
		return
	}
	if pending, ok := s.takePendingFailureLocked(rec.ID, rec.PushID, rec.At); ok {
		if pending.pushID != "" {
			rec.PushID = pending.pushID
		}
		if rec.PushLevel == "" && pending.level != "" {
			rec.PushLevel = pending.level
		}
		rec.DeliveryFailed = true
		rec.DeliveryOutcome = pending.outcome
		rec.DeliveryReason = pending.reason
		triggerFollowup = true
	}
	rec.Ack = startingAck(rec, in.needsOwner)
	if idx := slices.IndexFunc(s.notifs.items, func(x assistantwire.NotificationRecord) bool { return x.ID == rec.ID }); idx >= 0 {
		existing := s.notifs.items[idx]
		// The owner's (or the first write's) state stays, unless this write learns nobody was told.
		if !rec.DeliveryFailed || existing.DeliveryFailed {
			rec.Ack = existing.Ack
		}
		if !rec.DeliveryFailed && existing.DeliveryFailed {
			rec.DeliveryFailed = existing.DeliveryFailed
			rec.DeliveryOutcome = existing.DeliveryOutcome
			rec.DeliveryReason = existing.DeliveryReason
		}
		if rec.PushID == "" && existing.PushID != "" {
			rec.PushID = existing.PushID
		}
		if rec.PushLevel == "" && existing.PushLevel != "" {
			rec.PushLevel = existing.PushLevel
		}
		if existing.DeliveryFollowupSent {
			rec.DeliveryFollowupSent = true
		}
		if existing.DeliverySuppressWake {
			rec.DeliverySuppressWake = true
		}
		if rec.FallbackChannel == "" && existing.FallbackChannel != "" {
			rec.FallbackChannel = existing.FallbackChannel
		}
		if rec.FallbackStatus == "" && existing.FallbackStatus != "" {
			rec.FallbackStatus = existing.FallbackStatus
			rec.FallbackReason = existing.FallbackReason
		}
		if rec.DeliveryFailed && (!rec.DeliveryFollowupSent || (rec.PushLevel == assistantwire.LevelP0 && rec.FallbackStatus == "")) {
			triggerFollowup = true
		}
		s.notifs.items[idx] = rec
	} else {
		s.notifs.items = append(s.notifs.items, rec)
	}
	if err := s.saveNotificationsLocked(ctx, rec.At); err != nil {
		s.logf("assistant: save notifications: %v", err)
	}
	s.notifs.mu.Unlock()
	s.broadcastEvent(ctx, assistantwire.NotificationsChangedEvent{Type: assistantwire.EventNotificationsChanged})
	if triggerFollowup {
		s.dispatchDeliveryFailureFollowupAsync(ctx, rec.ID)
	}
}

func pendingFailureKey(prefix, value string) string { return prefix + ":" + value }

func (s *Service) prunePendingFailuresLocked(now time.Time) {
	if len(s.notifs.pendingFailures) == 0 {
		return
	}
	cutoff := now.Add(-pendingDeliveryFailureMaxAge)
	for k, v := range s.notifs.pendingFailures {
		if v.at.Before(cutoff) {
			delete(s.notifs.pendingFailures, k)
		}
	}
	if len(s.notifs.pendingFailures) > maxNotificationRecords*2 {
		// Drop the oldest entries if a flood of unmatched failures arrives.
		for len(s.notifs.pendingFailures) > maxNotificationRecords {
			var oldestKey string
			var oldestAt time.Time
			for k, v := range s.notifs.pendingFailures {
				if oldestKey == "" || v.at.Before(oldestAt) {
					oldestKey, oldestAt = k, v.at
				}
			}
			delete(s.notifs.pendingFailures, oldestKey)
		}
	}
}

func (s *Service) takePendingFailureLocked(id assistantwire.NotificationID, pushID assistantwire.PushID, now time.Time) (pendingDeliveryFailure, bool) {
	s.prunePendingFailuresLocked(now)
	if len(s.notifs.pendingFailures) == 0 {
		return pendingDeliveryFailure{}, false
	}
	if id != "" {
		k := pendingFailureKey("ntf", string(id))
		if f, ok := s.notifs.pendingFailures[k]; ok {
			delete(s.notifs.pendingFailures, k)
			if f.pushID != "" {
				delete(s.notifs.pendingFailures, pendingFailureKey("push", string(f.pushID)))
			}
			return f, true
		}
	}
	if pushID != "" {
		k := pendingFailureKey("push", string(pushID))
		if f, ok := s.notifs.pendingFailures[k]; ok {
			delete(s.notifs.pendingFailures, k)
			return f, true
		}
	}
	return pendingDeliveryFailure{}, false
}

// PushDeliveryFailed handles the hub's asynchronous push.delivery_failed event: it logs the failure, marks the
// matching durable notification record as delivery failed, runs the one-shot P0 Feishu bot DM fallback when
// applicable, and follows up in the originating conversation once (respecting anti-loop rules).
func (s *Service) PushDeliveryFailed(ctx context.Context, ev PushDeliveryFailed) {
	reason := clip(strings.TrimSpace(ev.Reason), maxNotificationBodyRunes)
	outcome := ev.Outcome
	if !outcome.Valid() {
		outcome = assistantwire.PushDeliveryOutcomeUnknown
	}
	s.logf("assistant: push delivery failed (push_id=%s notification_id=%s related_key=%s level=%s outcome=%s refused=%d unknown=%d reason=%s)",
		ev.PushID, ev.NotificationID, ev.RelatedKey, ev.Level, outcome, ev.RefusedCount, ev.UnknownCount, reason)

	if ev.NotificationID == "" && ev.PushID == "" {
		return
	}
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	now := time.Now().UTC()

	var matchedID assistantwire.NotificationID
	s.notifs.mu.Lock()
	if err := s.loadNotificationsLocked(wctx); err != nil {
		s.notifs.mu.Unlock()
		s.logf("assistant: load notifications for delivery failure: %v", err)
		return
	}
	idx := -1
	if ev.NotificationID != "" {
		idx = slices.IndexFunc(s.notifs.items, func(x assistantwire.NotificationRecord) bool { return x.ID == ev.NotificationID })
	}
	if idx < 0 && ev.PushID != "" {
		idx = slices.IndexFunc(s.notifs.items, func(x assistantwire.NotificationRecord) bool { return x.PushID == ev.PushID })
	}
	if idx < 0 {
		if ev.NotificationID == "" && ev.Level == assistantwire.LevelP0 && (strings.TrimSpace(ev.Title) != "" || strings.TrimSpace(ev.Body) != "") {
			id := assistantwire.NotificationID("ntf_push_" + string(ev.PushID))
			rec := assistantwire.NotificationRecord{
				ID:              id,
				Kind:            assistantwire.NotificationKindNotifyUser,
				Source:          "p0_push",
				Title:           clip(strings.TrimSpace(ev.Title), maxNotificationTitleRunes),
				Body:            clip(strings.TrimSpace(ev.Body), maxNotificationBodyRunes),
				At:              now,
				PushID:          ev.PushID,
				PushLevel:       assistantwire.LevelP0,
				DeliveryFailed:  true,
				DeliveryOutcome: outcome,
				DeliveryReason:  reason,
				Ack:             assistantwire.UnhandledNotificationAck(),
			}
			s.notifs.items = append(s.notifs.items, rec)
			matchedID = id
			if err := s.saveNotificationsLocked(wctx, now); err != nil {
				s.logf("assistant: save synthesized P0 notification after delivery failure: %v", err)
			}
			s.notifs.mu.Unlock()
			s.broadcastEvent(wctx, assistantwire.NotificationsChangedEvent{Type: assistantwire.EventNotificationsChanged})
			s.processNotificationDeliveryFailure(wctx, matchedID)
			return
		}
		if s.notifs.pendingFailures == nil {
			s.notifs.pendingFailures = map[string]pendingDeliveryFailure{}
		}
		entry := pendingDeliveryFailure{
			pushID:  ev.PushID,
			outcome: outcome,
			reason:  reason,
			level:   ev.Level,
			title:   ev.Title,
			body:    ev.Body,
			at:      now,
		}
		if ev.NotificationID != "" {
			s.notifs.pendingFailures[pendingFailureKey("ntf", string(ev.NotificationID))] = entry
		}
		if ev.PushID != "" {
			s.notifs.pendingFailures[pendingFailureKey("push", string(ev.PushID))] = entry
		}
		s.prunePendingFailuresLocked(now)
		s.notifs.mu.Unlock()
		return
	}
	if ev.PushID != "" {
		s.notifs.items[idx].PushID = ev.PushID
	}
	if ev.Level != "" && s.notifs.items[idx].PushLevel == "" {
		s.notifs.items[idx].PushLevel = ev.Level
	}
	if !s.notifs.items[idx].DeliveryFailed {
		s.notifs.items[idx].Ack = assistantwire.UnhandledNotificationAck() // nobody was told: it needs the owner now
	}
	s.notifs.items[idx].DeliveryFailed = true
	s.notifs.items[idx].DeliveryOutcome = outcome
	s.notifs.items[idx].DeliveryReason = reason
	matchedID = s.notifs.items[idx].ID
	if err := s.saveNotificationsLocked(wctx, now); err != nil {
		s.logf("assistant: save notifications after delivery failure: %v", err)
	}
	s.notifs.mu.Unlock()
	s.broadcastEvent(wctx, assistantwire.NotificationsChangedEvent{Type: assistantwire.EventNotificationsChanged})
	s.processNotificationDeliveryFailure(wctx, matchedID)
}

func sessionRunBounds(runs []schedule.ScheduleRun, target schedule.ScheduleRun) (prevAt, nextAt time.Time) {
	if target.SessionID == "" || target.At.IsZero() {
		return time.Time{}, time.Time{}
	}
	for _, other := range runs {
		if other.ID == target.ID || !scheduleRunEligible(other) || other.At.IsZero() {
			continue
		}
		if !scheduleRunMatchesSession(other, target.MachineID, target.SessionID) {
			continue
		}
		if other.At.Before(target.At) {
			if prevAt.IsZero() || other.At.After(prevAt) {
				prevAt = other.At
			}
		} else if other.At.After(target.At) {
			if nextAt.IsZero() || other.At.Before(nextAt) {
				nextAt = other.At
			}
		}
	}
	return prevAt, nextAt
}

func notificationCoversRun(items []assistantwire.NotificationRecord, run schedule.ScheduleRun, prevRunAt, nextRunAt time.Time) bool {
	for _, it := range items {
		if run.ID != "" && string(it.RunID) == run.ID {
			return true
		}
		// A notification explicitly linked to a different run never masks this run.
		if it.RunID != "" {
			continue
		}
		if run.SessionID == "" || string(it.SessionID) != run.SessionID || run.At.IsZero() || it.At.IsZero() {
			continue
		}
		if run.MachineID != "" && it.MachineID != "" && string(it.MachineID) != run.MachineID {
			continue
		}
		delta := it.At.Sub(run.At)
		if delta < -reportLead || delta > runNotificationDedupAfter {
			continue
		}
		if !nextRunAt.IsZero() && !it.At.Before(nextRunAt) {
			continue
		}
		if delta < 0 && !prevRunAt.IsZero() && !it.At.Before(prevRunAt) {
			continue
		}
		return true
	}
	return false
}

func runToNotification(run schedule.ScheduleRun, acked, reopened map[string]time.Time) assistantwire.NotificationRecord {
	var ack assistantwire.NotificationAck
	if at, ok := acked[run.ID]; ok && !at.IsZero() {
		ack = assistantwire.HandledNotificationAck(at)
	} else if _, ok := reopened[run.ID]; ok || run.Status == schedule.RunFailed {
		ack = assistantwire.UnhandledNotificationAck()
	} else {
		ack = assistantwire.HandledNotificationAck(run.At) // ran and told nobody anything: nothing to do
	}
	return assistantwire.NotificationRecord{
		ID:        assistantwire.NotificationID(runNotificationPrefix + run.ID),
		Kind:      assistantwire.NotificationKindRoutinePush,
		Source:    "schedule_run",
		Title:     clip(strings.TrimSpace(run.Title), maxNotificationTitleRunes),
		Body:      clip(strings.TrimSpace(run.Error), maxNotificationBodyRunes),
		At:        run.At.UTC(),
		MachineID: wireids.MachineID(run.MachineID),
		SessionID: wireids.SessionID(run.SessionID),
		TaskID:    assistantwire.ScheduledTaskID(run.RefID),
		TaskTitle: clip(strings.TrimSpace(run.Title), maxNotificationTitleRunes),
		RunID:     assistantwire.ScheduleRunID(run.ID),
		RunStatus: assistantwire.NotificationRunStatus(run.Status),
		Ack:       ack,
	}
}

func (s *Service) listNotifications(w http.ResponseWriter, r *http.Request) {
	if !userOnly(w, r) {
		return
	}
	limit := defaultNotificationLimit
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			apierr.Write(w, http.StatusBadRequest, errors.New("limit must be a positive integer"))
			return
		}
		limit = min(n, maxNotificationRecords)
	}

	ctx := r.Context()
	s.notifs.mu.Lock()
	if err := s.loadNotificationsLocked(ctx); err != nil {
		s.notifs.mu.Unlock()
		apierr.Write(w, http.StatusServiceUnavailable, err)
		return
	}
	recorded := append([]assistantwire.NotificationRecord(nil), s.notifs.items...)
	ackedRuns := maps.Clone(s.notifs.ackedRuns)
	reopenedRuns := maps.Clone(s.notifs.reopenedRuns)
	s.notifs.mu.Unlock()

	// Merge recent scheduled runs that have no dedicated notification record yet (e.g., historical runs or
	// runs mirrored directly to a channel), skipping owner/condition skips, ended markers, runs that ended as nothing to
	// report (schedule_quiet.go) and dashboard routines.
	var runEntries []assistantwire.NotificationRecord
	if sc, err := s.schedule().LockedSchedule(ctx); err == nil {
		pageTasks := make(map[string]bool)
		for _, t := range sc.Tasks {
			if t.PageID != "" {
				pageTasks[t.ID] = true
			}
		}
		for i := len(sc.Runs) - 1; i >= 0; i-- {
			run := sc.Runs[i]
			if run.ID == "" || run.OwnerSkipped || run.ConditionSkipped || run.Ended || run.Quiet || pageTasks[run.RefID] {
				continue
			}
			if run.SessionID == "" && run.Status != schedule.RunFailed {
				continue
			}
			prevAt, nextAt := sessionRunBounds(sc.Runs, run)
			if notificationCoversRun(recorded, run, prevAt, nextAt) {
				continue
			}
			runEntries = append(runEntries, runToNotification(run, ackedRuns, reopenedRuns))
		}
		sc.Mu.Unlock()
	}

	out := make([]assistantwire.NotificationRecord, 0, len(recorded)+len(runEntries))
	out = append(out, recorded...)
	out = append(out, runEntries...)
	main, lang := s.settings(ctx).Main, s.lang(ctx)
	mainName := i18n.T(lang, "assistant-feishu_cards.main_chat")
	for i := range out {
		if main != "" && string(out[i].SessionID) == main {
			// Named here, in the reader's language: records written before carry the node's title, the directory's name.
			out[i].ConversationTitle = mainName
			continue
		}
		if out[i].ConversationTitle == "" && out[i].MachineID != "" && out[i].SessionID != "" {
			if c, ok := s.session(ctx, string(out[i].MachineID), string(out[i].SessionID)); ok {
				out[i].ConversationTitle = clip(notificationConversationTitle(c, main, lang), maxNotificationTitleRunes)
			}
		}
	}
	slices.SortFunc(out, func(a, b assistantwire.NotificationRecord) int {
		if !a.At.Equal(b.At) {
			if a.At.After(b.At) {
				return -1
			}
			return 1
		}
		return strings.Compare(string(b.ID), string(a.ID))
	})
	if len(out) > limit {
		out = out[:limit]
	}
	apierr.WriteJSON(w, assistantwire.NotificationsResponse{Notifications: out})
}

func (s *Service) ackNotification(w http.ResponseWriter, r *http.Request) {
	if !userOnly(w, r) {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		apierr.Write(w, http.StatusBadRequest, errors.New("notification id is required"))
		return
	}
	state := assistantwire.NotificationAckHandled
	if r.Body != nil {
		raw, err := io.ReadAll(io.LimitReader(r.Body, 1024))
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if len(strings.TrimSpace(string(raw))) > 0 {
			var in assistantwire.NotificationAckRequest
			if err := json.Unmarshal(raw, &in); err != nil {
				apierr.Write(w, http.StatusBadRequest, err)
				return
			}
			if in.State != "" {
				if !in.State.Valid() {
					apierr.Write(w, http.StatusBadRequest, errors.New("invalid notification ack state"))
					return
				}
				state = in.State
			}
		}
	}

	ctx := r.Context()
	now := time.Now().UTC()

	if runID, isRun := strings.CutPrefix(id, runNotificationPrefix); isRun {
		if runID == "" {
			apierr.Write(w, http.StatusNotFound, errors.New("notification not found"))
			return
		}
		var foundRun schedule.ScheduleRun
		found := false
		if sc, err := s.schedule().LockedSchedule(ctx); err == nil {
			for i := len(sc.Runs) - 1; i >= 0; i-- {
				if sc.Runs[i].ID == runID {
					foundRun = sc.Runs[i]
					found = true
					break
				}
			}
			sc.Mu.Unlock()
		}
		if !found {
			apierr.Write(w, http.StatusNotFound, errors.New("notification not found"))
			return
		}
		s.notifs.mu.Lock()
		if err := s.loadNotificationsLocked(ctx); err != nil {
			s.notifs.mu.Unlock()
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		if s.notifs.ackedRuns == nil {
			s.notifs.ackedRuns = map[string]time.Time{}
		}
		if s.notifs.reopenedRuns == nil {
			s.notifs.reopenedRuns = map[string]time.Time{}
		}
		prevAcked, prevReopened := maps.Clone(s.notifs.ackedRuns), maps.Clone(s.notifs.reopenedRuns)
		if state == assistantwire.NotificationAckHandled {
			s.notifs.ackedRuns[runID] = now
			delete(s.notifs.reopenedRuns, runID)
		} else {
			delete(s.notifs.ackedRuns, runID)
			s.notifs.reopenedRuns[runID] = now
		}
		if err := s.saveNotificationsLocked(ctx, now); err != nil {
			s.notifs.ackedRuns, s.notifs.reopenedRuns = prevAcked, prevReopened
			s.notifs.mu.Unlock()
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		rec := runToNotification(foundRun, s.notifs.ackedRuns, s.notifs.reopenedRuns)
		s.notifs.mu.Unlock()
		s.broadcastEvent(ctx, assistantwire.NotificationsChangedEvent{Type: assistantwire.EventNotificationsChanged})
		apierr.WriteJSON(w, assistantwire.NotificationAckResponse{Notification: rec})
		return
	}

	s.notifs.mu.Lock()
	if err := s.loadNotificationsLocked(ctx); err != nil {
		s.notifs.mu.Unlock()
		apierr.Write(w, http.StatusServiceUnavailable, err)
		return
	}
	targetID := assistantwire.NotificationID(id)
	idx := slices.IndexFunc(s.notifs.items, func(x assistantwire.NotificationRecord) bool { return x.ID == targetID })
	if idx < 0 {
		s.notifs.mu.Unlock()
		apierr.Write(w, http.StatusNotFound, errors.New("notification not found"))
		return
	}
	prevAck := s.notifs.items[idx].Ack
	if state == assistantwire.NotificationAckHandled {
		s.notifs.items[idx].Ack = assistantwire.HandledNotificationAck(now)
	} else {
		s.notifs.items[idx].Ack = assistantwire.UnhandledNotificationAck()
	}
	rec := s.notifs.items[idx]
	if err := s.saveNotificationsLocked(ctx, now); err != nil {
		s.notifs.items[idx].Ack = prevAck
		s.notifs.mu.Unlock()
		apierr.Write(w, http.StatusServiceUnavailable, err)
		return
	}
	s.notifs.mu.Unlock()
	s.broadcastEvent(ctx, assistantwire.NotificationsChangedEvent{Type: assistantwire.EventNotificationsChanged})
	apierr.WriteJSON(w, assistantwire.NotificationAckResponse{Notification: rec})
}
