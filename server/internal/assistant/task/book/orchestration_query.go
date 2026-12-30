package book

import (
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/autopull"
	"github.com/nwverse/persona/server/internal/assistant/tododir"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// MatchesSupervisorDirection reports whether row belongs to self/closed direction.
func MatchesSupervisorDirection(row Todo, self, closedDir string, leaders []string) bool {
	supervisor := ""
	if row.Supervision != nil {
		supervisor = row.Supervision.Supervisor
	}
	return tododir.MatchesSupervisorDirection(supervisor, row.DirectionID, row.Origin, self, closedDir, leaders)
}

// DirectionIdle reports whether an open task is parked or waiting on the owner/delivery.
func DirectionIdle(row *Todo) bool {
	if row == nil {
		return true
	}
	if v := row.Supervision; v != nil {
		if v.Parking() != nil || v.State == ReviewNeedsUser || v.Waits != nil {
			return true
		}
	}
	return row.Delivery != nil && row.Delivery.Held()
}

// EffectiveItemType is row's "personal" or "task" classification (#15758): the explicit one when it is set, else task
// when it has task work. Internal Kind values such as "concern" are left alone.
func EffectiveItemType(row Todo, linkedWork bool) string {
	if explicit := strings.TrimSpace(row.ItemType); explicit == db.ItemTypePersonal || explicit == db.ItemTypeTask {
		return explicit
	}
	if HasTaskWork(row, linkedWork) {
		return db.ItemTypeTask
	}
	return db.ItemTypePersonal
}

// HasTaskWork reports whether row carries a sign of task work: bound agents, a plan, done_when criteria, a part_of
// parent, prerequisites or a waiting_kind, which the personal checklist cannot show (#26743), a task origin
// conversation, bound repositories, task kind, or a supervisor.
func HasTaskWork(row Todo, linkedWork bool) bool {
	return len(row.Agents) > 0 || row.PlanID != "" || row.PartOf != "" || len(row.After) > 0 ||
		row.WaitingKind != "" || row.Origin != "" || linkedWork || row.Kind == db.ItemTypeTask ||
		(row.Supervision != nil && (len(row.Supervision.DoneWhen) > 0 || row.Supervision.HasDoneWhen || strings.TrimSpace(row.Supervision.Supervisor) != "")) ||
		(row.Brief != nil && len(row.Brief.DoneWhen) > 0)
}

// RepoTaskIDs returns direction-bound non-cancelled concern/personal rows.
func RepoTaskIDs(rows map[string]*Todo, dirID string, leaders []string) []string {
	out := make([]string, 0)
	for _, row := range rows {
		if row == nil || row.Cancelled() || row.IsConcern() || row.ItemType == db.ItemTypePersonal ||
			!MatchesSupervisorDirection(*row, dirID, dirID, leaders) {
			continue
		}
		if row.ID != "" {
			out = append(out, row.ID)
		}
	}
	return out
}

// ActiveGroupAgents returns, by to-do id, the active agents of the open tasks that take a direction slot.
func ActiveGroupAgents(rows map[string]*Todo) map[string][]TodoAgent {
	out := map[string][]TodoAgent{}
	for _, row := range rows {
		if row == nil || row.DoneAt != nil || row.Cancelled() || DirectionIdle(row) {
			continue
		}
		for _, agent := range row.Agents {
			if agent.Active() {
				out[row.ID] = append(out[row.ID], agent)
			}
		}
	}
	return out
}

// QualityRecords projects direction rows into replenish quality records.
func QualityRecords(rows map[string]*Todo, dirID string, leaders []string, now time.Time) []autopull.QualityRecord {
	records := make([]autopull.QualityRecord, 0)
	for _, row := range rows {
		if row == nil || row.IsConcern() || !MatchesSupervisorDirection(*row, dirID, dirID, leaders) {
			continue
		}
		var supervisorUpdated time.Time
		if row.Supervision != nil {
			supervisorUpdated = row.Supervision.UpdatedAt
		}
		records = append(records, autopull.NewQualityRecord(
			row.ID,
			row.DoneAt != nil && !row.Cancelled() && row.DoneBy != db.DoneByCancelled && row.StartError == "",
			autopull.HasReplenishMarker(row.Notes),
			row.Cancelled() || row.CancelledAt != nil || row.DoneBy == db.DoneByCancelled || row.StartError != "" ||
				(row.Supervision != nil && (row.Supervision.State == ReviewCancelled || row.Supervision.State == ReviewParked)) ||
				(row.SomedayUntil != nil && row.SomedayUntil.After(now)),
			OwnCopy(row.CancelledAt), OwnCopy(row.DoneAt), supervisorUpdated, row.UpdatedAt, row.CreatedAt,
		))
	}
	return records
}

// PullCandidates classifies a direction's open rows for autopull before session eligibility: every one is ready or
// not. resting counts those not ready that nobody works on, and pendingDecision tells that one waits for the owner.
// Rows not ready carry only the ids and agents a pending card is matched by.
func PullCandidates(rows map[string]*Todo, dirID string, leaders []string, policy string, now time.Time) (ready, notReady []Todo, resting int, pendingDecision bool) {
	for _, row := range rows {
		if row == nil || !MatchesSupervisorDirection(*row, dirID, dirID, leaders) {
			continue
		}
		if row.DoneAt != nil || row.Cancelled() || row.IsConcern() || isAskTodo(row.ID) || strings.TrimSpace(row.MergedInto) != "" {
			continue
		}
		if (row.Supervision != nil && (row.Supervision.State == ReviewNeedsUser || row.Supervision.Waits != nil)) ||
			(row.WaitState != nil && row.WaitState.WaitingOn == assistantwire.WaitUser) {
			pendingDecision = true
		}
		// Judged on the row, not on its copy: Supervision.Clone aligns the criteria with done_when, which would hide a
		// criterion that no longer matches it.
		if AutopullStructurallyReady(*row, policy, now) {
			ready = append(ready, CopyTodo(row))
			continue
		}
		notReady = append(notReady, Todo{ID: row.ID, PlanID: row.PlanID, Agents: CopyAgents(row.Agents)})
		phase := strings.TrimSpace(string(row.Phase))
		if !TodoHasActiveAgent(*row) && !row.PlanPending && (phase == "" || row.Phase == assistantwire.TaskPhaseWaiting) {
			resting++
		}
	}
	return ready, notReady, resting, pendingDecision
}

// HasBoostedReady reports whether a direction has an owner-requested ready row.
func HasBoostedReady(rows map[string]*Todo, dirID string, leaders []string, policy string, now time.Time) bool {
	for _, row := range rows {
		if row != nil && row.OwnerRequested && !row.OwnerPriorityOverride &&
			MatchesSupervisorDirection(*row, dirID, dirID, leaders) &&
			AutopullStructurallyReady(*row, policy, now) {
			return true
		}
	}
	return false
}

// BacklogCandidates returns eligible backlog rows before readiness probing.
func BacklogCandidates(rows map[string]*Todo, self, excludeID, taskDir string, leaders []string, now time.Time) []Todo {
	out := make([]Todo, 0)
	for _, row := range rows {
		if row == nil || row.ID == excludeID || row.DoneAt != nil || row.Cancelled() || row.IsConcern() ||
			row.StartError != "" || (row.SomedayUntil != nil && row.SomedayUntil.After(now)) ||
			TodoHasActiveAgent(*row) ||
			(row.Supervision != nil && (row.Supervision.Parking() != nil ||
				row.Supervision.State == ReviewNeedsUser || row.Supervision.Waits != nil)) ||
			!MatchesSupervisorDirection(*row, self, taskDir, leaders) {
			continue
		}
		out = append(out, CopyTodo(row))
	}
	return out
}

// PatrolTasks returns the open task rows used to build work-queue patrol lines.
func PatrolTasks(rows map[string]*Todo) []Todo {
	out := make([]Todo, 0)
	for _, row := range rows {
		if row == nil || row.DoneAt != nil || row.Cancelled() || row.IsConcern() || isAskTodo(row.ID) ||
			strings.TrimSpace(row.MergedInto) != "" || EffectiveItemType(*row, false) == db.ItemTypePersonal {
			continue
		}
		out = append(out, CopyTodo(row))
	}
	return out
}

// BusyTasks returns the open tasks an agent works on now, with only their id, title and creation time.
func BusyTasks(rows map[string]*Todo) []Todo {
	var out []Todo
	for _, row := range rows {
		if row == nil || row.DoneAt != nil || row.Cancelled() || DirectionIdle(row) || !TodoHasActiveAgent(*row) {
			continue
		}
		out = append(out, Todo{ID: row.ID, Title: row.Title, CreatedAt: row.CreatedAt})
	}
	return out
}

// PipelineScanIDs returns all row ids for pipeline timeout recovery.
func PipelineScanIDs(rows map[string]*Todo) []string {
	out := make([]string, 0, len(rows))
	for id := range rows {
		out = append(out, id)
	}
	return out
}

// OpenTodos copies every row that is not done.
func OpenTodos(rows map[string]*Todo) []Todo {
	var out []Todo
	for _, row := range rows {
		if row != nil && row.DoneAt == nil {
			out = append(out, CopyTodo(row))
		}
	}
	return out
}

// OpenWork copies the rows neither done nor cancelled, by id; the owner's ask rows only when withAsks is set.
func OpenWork(rows map[string]*Todo, withAsks bool) []Todo {
	var out []Todo
	for _, row := range rows {
		if row != nil && row.DoneAt == nil && !row.Cancelled() && (withAsks || !isAskTodo(row.ID)) {
			out = append(out, CopyTodo(row))
		}
	}
	slices.SortFunc(out, func(a, b Todo) int { return strings.Compare(a.ID, b.ID) })
	return out
}

// AutopullStructurallyReady reports whether a row is structurally eligible for autopull.
func AutopullStructurallyReady(row Todo, policy string, now time.Time) bool {
	if row.DoneAt != nil || row.Cancelled() || row.StartError != "" || row.IsConcern() || isAskTodo(row.ID) ||
		strings.TrimSpace(row.MergedInto) != "" || strings.TrimSpace(string(row.Phase)) != "" ||
		TodoHasActiveAgent(row) || row.PlanPending ||
		(row.SomedayUntil != nil && row.SomedayUntil.After(now)) || row.ItemType == db.ItemTypePersonal ||
		strings.TrimSpace(row.WaitingKind) != "" || strings.TrimSpace(row.WaitingOn) != "" ||
		(row.WaitState != nil && (row.WaitState.WaitingOn != "" || strings.TrimSpace(row.WaitState.Reason) != "" ||
			(!row.WaitState.Until.IsZero() && row.WaitState.Until.After(now)))) ||
		(row.Supervision != nil && (row.Supervision.Parking() != nil || row.Supervision.Waits != nil ||
			strings.TrimSpace(row.Supervision.State) != "")) ||
		(row.Delivery != nil && row.Delivery.Held()) || row.ExternalRun != nil || row.Responsible != nil ||
		row.Audience == db.AudienceHuman || row.Thread != nil || row.Source != nil || strings.TrimSpace(row.InboxItem) != "" {
		return false
	}
	return !AutopullTextBlocked(row, policy)
}

// AutopullTextBlocked reports whether the row's category or wording keeps it from being pulled without the owner.
func AutopullTextBlocked(row Todo, policy string) bool {
	texts := []string{row.Title, row.Notes}
	if row.Brief != nil {
		texts = append(append(texts, row.Brief.Goal, row.Brief.Reason), row.Brief.Criteria...)
	}
	if row.Supervision != nil {
		texts = append(texts, row.Supervision.DoneWhen...)
		for _, criterion := range row.Supervision.Criteria {
			texts = append(texts, criterion.Criterion)
		}
	}
	return autopull.CategoryBlocked(string(row.CategoryID)) || autopull.MatchesRiskPhrase(policy, texts...)
}
