package assistant

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

const quietBriefingWorkdays = 3

func (t Task) stockBriefing() bool {
	if !t.Facts || t.Report || t.Repeat != repeatDaily || t.RunIf != nil || t.PageID != "" || t.TodoID != "" ||
		t.Space != "" || t.SessionID != "" || t.Delivery != nil || t.PromptSelections || t.Inbox == inboxEvery ||
		t.StateNote != nil && t.StateNote.Text != "" {
		return false
	}
	switch t.ID {
	case "morning":
		return t.Prompt == prompts.RenderMorningRoutine()
	case "evening":
		return t.Prompt == prompts.RenderEveningRoutine()
	default:
		return false
	}
}

func (r ScheduleRun) quietBriefingSkip() bool {
	return r.Status == runSkipped && r.Quiet && r.ConditionSkipped
}

func quietBriefingReason(lang i18n.Lang) string {
	return i18n.T(lang, "assistant-schedule.briefing_no_updates")
}

// quietBriefingPreflight lets the briefing module gather its facts once. The callback checks the inputs outside
// the fixed facts and permits a skip only when the existing schedule store has saved its history row.
func (s *Service) quietBriefingPreflight(ctx context.Context, t Task, run ScheduleRun, loc *time.Location) func() bool {
	if run.Manual || run.Retried || run.Due.IsZero() || !t.stockBriefing() {
		return nil
	}
	return func() bool {
		return s.otherBriefingInputsQuiet(ctx, t, run.At) && s.recordQuietBriefingSkip(ctx, run, loc)
	}
}

func (s *Service) otherBriefingInputsQuiet(ctx context.Context, t Task, at time.Time) bool {
	s.accept.mu.Lock()
	acceptReady := s.accept.loaded
	s.accept.mu.Unlock()
	if !acceptReady || !s.todosLoaded() || !s.inboxBookLoaded() {
		return false
	}
	if s.inboxHasBriefingUpdates(at.Add(-24 * time.Hour)) {
		return false
	}
	// The stock prompts can query calendars, messages and mail beyond the fixed snapshot. The connector snapshot
	// omits unreadable providers and has no history or tomorrow coverage. Only skip when those external inputs
	// are absent. Calling a phone calendar could wake the phone, so read only its advertised capabilities here.
	var connectors struct {
		Connectors []string `json:"connectors"`
		LarkCLI    bool     `json:"lark_cli"`
	}
	if err := s.appCall(ctx, AppConnectors, ConnectorsSignedIn, struct{}{}, &connectors); err != nil ||
		connectors.Connectors == nil || len(connectors.Connectors) != 0 || connectors.LarkCLI {
		return false
	}
	var phone struct {
		Tools []proto.Tool `json:"tools"`
	}
	if err := s.appCall(ctx, assistantwire.AppPhone, assistantwire.PhoneTools, struct{}{}, &phone); err != nil || phone.Tools == nil ||
		slices.ContainsFunc(phone.Tools, func(tool proto.Tool) bool { return tool.Name == "phone_calendar_events" }) {
		return false
	}
	if alerts, err := s.readSourceSyncFacts(ctx, at, s.botLang(ctx), true); err != nil || len(alerts) != 0 {
		return false
	}
	if t.ID == "evening" && s.kbReady(ctx) {
		if _, err := s.knowledge.Get(ctx); err != nil {
			return false
		}
	}
	if t.RunSessionID != "" && s.sessionBusy(ctx, t.RunMachineID, t.RunSessionID) {
		return false
	}
	devices := s.devices(ctx)
	if len(devices) == 0 {
		return false
	}
	for _, d := range devices {
		list, muted, err := s.sessionsMuted(ctx, d.ID)
		if err != nil {
			return false
		}
		for _, c := range list {
			if c.Assistant || muted[c.SessionID] || c.HiddenByDirectory() || c.FoldedUnder() != "" || c.IsSubagent || c.IsCodexSubagent() {
				continue
			}
			c.State = c.FoldedState()
			if snapshotAgentGroup(c, at) != snapshotAgentOutside {
				return false
			}
		}
	}
	return ctx.Err() == nil
}

// quietBriefingFloorDue requires three distinct consecutive scheduled weekdays in the owner's time zone.
// A recorded miss or a gap on a scheduled weekday breaks the sequence. Weekend skips do not count.
func quietBriefingFloorDue(runs []ScheduleRun, t Task, due time.Time, loc *time.Location) bool {
	latest := map[string]ScheduleRun{}
	var lastNonQuiet time.Time
	for _, r := range runs {
		if r.RefID != t.ID || r.Manual || r.Retried || r.Due.IsZero() || !r.Due.Before(due) {
			continue
		}
		if !r.quietBriefingSkip() && r.Due.After(lastNonQuiet) {
			lastNonQuiet = r.Due
		}
		date := r.Due.In(loc).Format(time.DateOnly)
		if !r.Due.Before(latest[date].Due) {
			latest[date] = r
		}
	}
	day, count := due.In(loc), 0
	for range quietBriefingWorkdays * 7 { // a daily schedule can be narrowed to one weekday per week
		day = day.AddDate(0, 0, -1)
		wd := day.Weekday()
		if wd == time.Saturday || wd == time.Sunday || len(t.Weekdays) != 0 && !slices.Contains(t.Weekdays, int(wd)) {
			continue
		}
		r := latest[day.Format(time.DateOnly)]
		if !r.quietBriefingSkip() || !r.Due.After(lastNonQuiet) {
			return false
		}
		count++
		if count == quietBriefingWorkdays {
			return true
		}
	}
	return false
}

func briefingHasScheduledFollowup(tasks []Task, run ScheduleRun, loc *time.Location) bool {
	days := 1
	if run.RefID == "evening" {
		days = 2 // the evening review also covers tomorrow's schedule
	}
	end := dayStart(run.At.In(loc).AddDate(0, 0, days))
	return slices.ContainsFunc(tasks, func(t Task) bool {
		return t.Enabled && t.Repeat == repeatOnce && !t.At.IsZero() && t.At.Before(end)
	})
}

func (s *Service) recordQuietBriefingSkip(ctx context.Context, run ScheduleRun, loc *time.Location) bool {
	run.ID = "run_" + randomHex(4)
	run.Status, run.Error = runSkipped, quietBriefingReason(s.lang(ctx))
	// The existing condition-skip bit keeps this out of missed runs and failure streaks, including on downgrade.
	run.Quiet, run.ConditionSkipped = true, true
	sc, err := s.lockedSchedule(ctx)
	if err != nil {
		return false
	}
	i := sc.indexLocked(run.RefID)
	if ctx.Err() != nil || i < 0 || !sc.tasks[i].stockBriefing() ||
		quietBriefingFloorDue(sc.runs, sc.tasks[i], run.Due, loc) || briefingHasScheduledFollowup(sc.tasks, run, loc) {
		sc.mu.Unlock()
		return false
	}
	tasks := slices.Clone(sc.tasks)
	if !tasks[i].LastRun.After(run.of) {
		tasks[i].ended(run.Status, run.Error, run.of)
	}
	err = s.saveScheduleLocked(sc, tasks, []ScheduleRun{run})
	sc.mu.Unlock()
	if err != nil {
		return false
	}
	s.snapshotOld()
	s.broadcastSchedule()
	return true
}
