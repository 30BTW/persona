package meeting

import (
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
)

// calendarOccurrence is the identity of one calendar instance for auto-join.
type calendarOccurrence struct {
	botID     string
	eventID   string
	meetingNo string
	startAt   time.Time
	endAt     time.Time
}

// calendarAutoAttemptLimit bounds automatic join requests whose outcome is
// unknown for one instance. An interrupted session starts a new budget.
const calendarAutoAttemptLimit = 2

// calendarJoinLead is how early scanning may join an instance.
const calendarJoinLead = 2 * time.Minute

// calendarLegacyWindow matches MeetingRecords written by 0.1.10 and earlier,
// which carried neither calendar_event_id nor end_reason.
const calendarLegacyWindow = 30 * time.Minute

// calendarRecoveryMaxWait caps how long calendar scanning waits for an
// in-flight RecoverActiveMeetings pass. Recovery normally finishes quickly;
// this only guards against a stuck client callback blocking scans forever.
const calendarRecoveryMaxWait = 90 * time.Second

// autoJoinKey builds the durable ledger key. Event-id instances are keyed by
// event id + start time so a recurring series that reuses one event id still
// gets distinct entries; empty event ids fall back to meeting number + start.
func autoJoinKey(botID, eventID, meetingNo string, startAt time.Time) string {
	botID = strings.TrimSpace(botID)
	eventID = strings.TrimSpace(eventID)
	meetingNo = feishu.ExtractMeetingNo(meetingNo)
	startUnix := strconv.FormatInt(startAt.UTC().Unix(), 10)
	if eventID != "" {
		return botID + "|ev|" + eventID + "|" + startUnix
	}
	return botID + "|no|" + meetingNo + "|" + startUnix
}

func occurrenceFromCalendar(botID string, mt feishu.CalendarMeeting) calendarOccurrence {
	return calendarOccurrence{
		botID:     strings.TrimSpace(botID),
		eventID:   strings.TrimSpace(mt.EventID),
		meetingNo: feishu.ExtractMeetingNo(mt.MeetingNo),
		startAt:   mt.StartAt.UTC(),
		endAt:     mt.EndAt.UTC(),
	}
}

// End time may change during a request and is never part of its identity.
func (occ calendarOccurrence) identity() calendarOccurrence {
	occ.endAt = time.Time{}
	return occ
}

// Use the last successful scan without adding calendar requests to manual joins.
// Ambiguous overlapping instances are left for history matching.
func (m *Manager) matchCalendar(rec *store.MeetingRecord) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var match *feishu.CalendarMeeting
	for i := range m.calendarMeetings[rec.BotID] {
		mt := &m.calendarMeetings[rec.BotID][i]
		if mt.MeetingNo != rec.MeetingNo || rec.JoinedAt.Before(mt.StartAt.Add(-calendarJoinLead)) || !rec.JoinedAt.Before(mt.EndAt) {
			continue
		}
		if match != nil {
			return
		}
		match = mt
	}
	if match != nil {
		rec.CalendarMatched = true
		rec.CalendarEventID = match.EventID
		rec.CalendarStartAt = match.StartAt
	}
}

func hasCalendarIdentity(rec store.MeetingRecord) bool {
	return rec.CalendarEventID != "" || !rec.CalendarStartAt.IsZero()
}

func occurrenceFromRecord(rec store.MeetingRecord) calendarOccurrence {
	start := rec.CalendarStartAt
	if start.IsZero() {
		start = rec.JoinedAt
	}
	return calendarOccurrence{
		botID:     strings.TrimSpace(rec.BotID),
		eventID:   strings.TrimSpace(rec.CalendarEventID),
		meetingNo: feishu.ExtractMeetingNo(rec.MeetingNo),
		startAt:   start.UTC(),
	}
}

// lookupAutoJoinRecord reads the ledger entry for an occurrence. When the
// calendar provider omits event_id but an earlier attempt stored one (or vice
// versa), the meeting-number + start-time identity is the fallback.
func (m *Manager) lookupAutoJoinRecord(occ calendarOccurrence) (store.AutoJoinRecord, bool) {
	if m.store == nil {
		return store.AutoJoinRecord{}, false
	}
	if rec, ok := m.store.GetAutoJoinRecord(autoJoinKey(occ.botID, occ.eventID, occ.meetingNo, occ.startAt)); ok {
		return rec, true
	}
	// Cross-identity fallback: same bot + meeting number + same start time.
	for _, rec := range m.store.ListAutoJoinRecords() {
		if rec.BotID != occ.botID || rec.MeetingNo != occ.meetingNo || (rec.EventID != "" && occ.eventID != "" && rec.EventID != occ.eventID) {
			continue
		}
		if rec.StartAt.Equal(occ.startAt) {
			return rec, true
		}
	}
	return store.AutoJoinRecord{}, false
}

// updateAutoJoinRecord applies mutate to the ledger entry for occ, creating a
// minimal entry when absent, and persists it. The returned error means the
// intent could not be durably recorded and callers must not perform the external
// action they were about to take.
func (m *Manager) updateAutoJoinRecord(occ calendarOccurrence, mutate func(*store.AutoJoinRecord)) error {
	if m.store == nil {
		return nil
	}
	// Serialize read-modify-write so a late join result cannot overwrite
	// a concurrent leave or confirmed end for the same occurrence.
	m.calendarWriteMu.Lock()
	defer m.calendarWriteMu.Unlock()
	return m.updateAutoJoinRecordLocked(occ, mutate)
}

func (m *Manager) updateAutoJoinRecordLocked(occ calendarOccurrence, mutate func(*store.AutoJoinRecord)) error {
	key := autoJoinKey(occ.botID, occ.eventID, occ.meetingNo, occ.startAt)
	rec, ok := m.store.GetAutoJoinRecord(key)
	if !ok {
		// Reuse an entry found via the meeting-number/start-time fallback so a
		// provider changing event_id between scans does not fork the ledger.
		if existing, found := m.lookupAutoJoinRecord(occ); found {
			rec = existing
			key = existing.Key
		}
	}
	if rec.Key == "" {
		rec = store.AutoJoinRecord{
			Key:       key,
			BotID:     occ.botID,
			EventID:   occ.eventID,
			MeetingNo: occ.meetingNo,
			StartAt:   occ.startAt,
		}
	} else if strings.TrimSpace(rec.EventID) == "" && occ.eventID != "" {
		rec.EventID = occ.eventID
	}
	if rec.Left || rec.DefinitiveEnd {
		return nil
	}
	mutate(&rec)
	rec.UpdatedAt = time.Time{} // Let the store timestamp this change.
	return m.store.UpsertAutoJoinRecord(rec)
}

// autoJoinDecisionLocked returns why scanning must skip this occurrence, or the
// number of attempts already spent on it.
//
// The ledger answers only three questions: did the user leave, was the end
// confirmed, and how many attempts are left. Whether the bot is in the meeting
// comes from live sessions and from active history awaiting recovery.
func (m *Manager) autoJoinDecisionLocked(occ calendarOccurrence) (why string, spent int) {
	rec, known := m.lookupAutoJoinRecord(occ)
	switch {
	case rec.Left:
		return "user_left", 0
	case rec.DefinitiveEnd:
		return "definitive_end", 0
	}
	if _, inFlight := m.autoJoinInFlight[occ.identity()]; inFlight || m.isMeetingHeldByActiveOrJoining("", occ.meetingNo) {
		return "in_meeting", 0
	}
	hist, attended := m.meetingRecordFallback(occ)
	if attended && (hist.Status == "active" || hist.Status == "joining") {
		return "awaiting_recovery", 0
	}
	if attended && terminalHistory(hist) {
		// Mirror it so history eviction cannot reopen the instance.
		_ = m.updateAutoJoinRecordLocked(occ, func(l *store.AutoJoinRecord) {
			l.DefinitiveEnd = true
			l.Left = hist.EndReason == "manual_leave"
			l.LastStatus = "ended"
		})
		return "definitive_end", 0
	}
	if known && rec.LastStatus != "active" {
		// A pending entry with no request in flight survived a crash or a failed
		// write. Its outcome is unknown, so it counts but does not block forever.
		if rec.Attempts >= calendarAutoAttemptLimit {
			return "attempt_limit", 0
		}
		return "", rec.Attempts
	}
	// Either the last join succeeded and no terminal decision followed, or the
	// history predates the ledger. History tells how that session closed.
	switch {
	case !attended:
		return "", 0
	case known && isInterruptedEndReason(hist.EndReason):
		return "", 0
	case rec.Attempts >= calendarAutoAttemptLimit:
		return "attempt_limit", 0
	}
	// Ambiguous end, such as an unconfirmed push from an old version: one retry.
	return "", calendarAutoAttemptLimit - 1
}

func terminalHistory(rec store.MeetingRecord) bool {
	return rec.EndConfirmed || isDefinitiveEndReason(rec.EndReason)
}

// meetingRecordFallback finds the attendance history for this occurrence. Rows
// with an exact start time match on it. Older rows match by meeting number and
// time, and must not belong to a previous meeting that closed before this one.
// Different non-empty event ids never match. An active row wins over closed ones.
func (m *Manager) meetingRecordFallback(occ calendarOccurrence) (store.MeetingRecord, bool) {
	if m.store == nil {
		return store.MeetingRecord{}, false
	}
	windowStart := occ.startAt.Add(-calendarLegacyWindow)
	windowEnd := occ.endAt
	if windowEnd.IsZero() {
		windowEnd = occ.startAt.Add(calendarLegacyWindow)
	}
	var best store.MeetingRecord
	found := false
	for _, rec := range m.store.ListMeetings(occ.botID) {
		if rec.Status == "failed" {
			continue
		}
		eid := strings.TrimSpace(rec.CalendarEventID)
		if eid != "" && occ.eventID != "" && eid != occ.eventID {
			continue
		}
		exact := !rec.CalendarStartAt.IsZero()
		// The number may change while the event and its start stay the same.
		sameEvent := exact && eid != "" && eid == occ.eventID
		if !sameEvent && feishu.ExtractMeetingNo(rec.MeetingNo) != occ.meetingNo {
			continue
		}
		if exact {
			if !rec.CalendarStartAt.Equal(occ.startAt) {
				continue
			}
		} else if rec.JoinedAt.Before(windowStart) || !rec.JoinedAt.Before(windowEnd) || closedBefore(rec, occ.startAt) {
			continue
		}
		if rec.Status == "active" || rec.Status == "joining" {
			return rec, true
		}
		if !found || (!terminalHistory(best) && (terminalHistory(rec) || rec.JoinedAt.After(best.JoinedAt))) {
			best = rec
			found = true
		}
	}
	return best, found
}

// closedBefore reports whether a row without a calendar start belongs to a
// meeting that finished before start. A join within the scan lead time is
// already this occurrence, even if it closed again before the start.
func closedBefore(rec store.MeetingRecord, start time.Time) bool {
	return !rec.EndedAt.IsZero() && !rec.EndedAt.After(start) && rec.JoinedAt.Before(start.Add(-calendarJoinLead))
}

// reserveAutoJoin serializes the eligibility check with consuming an attempt.
// No network call holds this lock. A concurrent end must win over a late scan.
func (m *Manager) reserveAutoJoin(occ calendarOccurrence) (string, error) {
	m.calendarWriteMu.Lock()
	defer m.calendarWriteMu.Unlock()
	if m.store == nil {
		return "store_unavailable", nil
	}
	why, spent := m.autoJoinDecisionLocked(occ)
	if why != "" {
		return why, nil
	}
	if err := m.updateAutoJoinRecordLocked(occ, func(rec *store.AutoJoinRecord) {
		rec.Attempts = spent + 1
		rec.LastStatus = "pending"
	}); err != nil {
		return "", err
	}
	m.autoJoinInFlight[occ.identity()] = struct{}{}
	return "", nil
}

// releaseAutoJoin ends the in-flight guard after the outcome was recorded.
func (m *Manager) releaseAutoJoin(occ calendarOccurrence) {
	m.calendarWriteMu.Lock()
	defer m.calendarWriteMu.Unlock()
	delete(m.autoJoinInFlight, occ.identity())
}

// confirmJoinFromHistory records that a join succeeded when the process stopped
// after saving the meeting row but before saving the outcome.
func (m *Manager) confirmJoinFromHistory(occ calendarOccurrence) {
	if rec, ok := m.lookupAutoJoinRecord(occ); !ok || rec.LastStatus == "active" {
		return
	}
	if err := m.markJoinOutcome(occ, "active"); err != nil {
		m.logf("feishu-bots [%s]: record recovered calendar join failed: %v", occ.botID, err)
	}
}

// rollbackJoinAttempt reverses the consumed attempt for an unsent or explicitly rejected join.
// If this write fails, the entry stays pending and costs one unknown attempt.
func (m *Manager) rollbackJoinAttempt(occ calendarOccurrence) error {
	return m.updateAutoJoinRecord(occ, func(rec *store.AutoJoinRecord) {
		if rec.Attempts > 0 {
			rec.Attempts--
		}
		rec.LastStatus = "failed"
	})
}

// markJoinOutcome records the known result of an automatic join.
func (m *Manager) markJoinOutcome(occ calendarOccurrence, status string) error {
	return m.updateAutoJoinRecord(occ, func(rec *store.AutoJoinRecord) {
		rec.LastStatus = status
	})
}

// markLeftIntent durably records a user leave before the leave API call.
func (m *Manager) markLeftIntent(occ calendarOccurrence) error {
	return m.updateAutoJoinRecord(occ, func(rec *store.AutoJoinRecord) {
		rec.Left = true
		rec.DefinitiveEnd = true
		rec.LastStatus = "left"
	})
}

// Replay the same decision if the process stopped after saving the row
// but before updating the ledger. A manual empty room permits one auto join.
func (m *Manager) recordCalendarEnd(rec store.MeetingRecord) {
	if !hasCalendarIdentity(rec) {
		return
	}
	occ := occurrenceFromRecord(rec)
	var err error
	switch {
	case rec.EndReason == "manual_leave":
		err = m.markLeftIntent(occ)
	case !rec.CalendarMatched || rec.EndConfirmed:
		err = m.markFinalEnd(occ)
	}
	if err != nil {
		m.logf("feishu-bots: persist calendar end failed: %v", err)
	}
}

// markFinalEnd runs after the watcher has committed to finalization.
func (m *Manager) markFinalEnd(occ calendarOccurrence) error {
	return m.updateAutoJoinRecord(occ, func(rec *store.AutoJoinRecord) {
		rec.DefinitiveEnd = true
		rec.LastStatus = "ended"
	})
}

// isInterruptedEndReason reports whether recovery closed the row because it
// could not resume the session. That says nothing about the meeting itself.
func isInterruptedEndReason(reason string) bool {
	return strings.HasPrefix(reason, "recover_stale:")
}

// isDefinitiveEndReason reports whether an ended record reflects an explicit
// leave or a polled end that auto-join must not reverse. Push reasons are not
// proof: before end confirmation existed, one unverified push wrote them. New
// versions mark a confirmed end with MeetingRecord.EndConfirmed instead.
func isDefinitiveEndReason(reason string) bool {
	r := strings.ToLower(strings.TrimSpace(reason))
	switch r {
	case "manual_leave", "poll:meeting_status_ended", "poll:activity_ended",
		"recover_stale:confirmed_end", "recover_stale:expired":
		return true
	}
	code, ok := strings.CutPrefix(r, "poll:api_error:")
	if !ok {
		return false
	}
	switch code {
	case "http_404", "ended_text", "121001", "121002", "121004", "121005", "121006", "121008", "131006":
		return true
	}
	return false
}
