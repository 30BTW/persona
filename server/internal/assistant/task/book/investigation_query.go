package book

import (
	"encoding/json"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/closeoutgate"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/db"
)

// HasChildren reports whether any row names id as its parent.
func HasChildren(rows map[string]*Todo, id string) bool {
	if id == "" {
		return false
	}
	for _, row := range rows {
		if row != nil && row.PartOf == id {
			return true
		}
	}
	return false
}

// FollowUpFact projects the closeout facts for a parent/child pair.
func FollowUpFact(parent, target Todo, hasChildren bool) closeoutgate.FollowUp {
	doneWhen, criteria := []string(nil), []db.TodoCriterion(nil)
	var resumedAt *time.Time
	if target.Supervision != nil {
		doneWhen = target.Supervision.DoneWhen
		criteria = target.Supervision.Criteria
		resumedAt = target.Supervision.ResumedAt
	}
	return closeoutgate.NewFollowUp(target.ID, parent.ID, target.PartOf, target.Title, target.Notes,
		target.DoneBy, target.StartError, doneWhen, criteria, target.After, target.DoneAt,
		target.Cancelled(), target.IsConcern(),
		target.Supervision != nil && target.Supervision.Supervisor != "").
		WithBindRoot(parent.PartOf).WithCycleTimes(target.ReopenedAt, resumedAt).WithHasChildren(hasChildren)
}

// FindingDoneCovered reports whether a criterion is met or a follow-up row completes it.
func FindingDoneCovered(rows map[string]*Todo, parent Todo, supervision *Supervision, next string) bool {
	if supervision != nil && taskapp.FindingActionMet(supervision.Criteria, next) {
		return true
	}
	for _, target := range rows {
		if target != nil && FollowUpFact(parent, *target, HasChildren(rows, target.ID)).CompletedMet(next) {
			return true
		}
	}
	return false
}

// ReceivedFinding is a recorded finding that follows a todo.
type ReceivedFinding struct {
	parentID string
	finding  RecordedFinding
}

func (r ReceivedFinding) ParentID() string         { return r.parentID }
func (r ReceivedFinding) Finding() RecordedFinding { return r.finding }

// MarshalJSON writes the finding as todo_get shows it to a model.
func (r ReceivedFinding) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		ParentID  string          `json:"parent_todo_id"`
		FindingID string          `json:"finding_id"`
		Finding   RecordedFinding `json:"finding"`
	}{r.parentID, r.finding.ID, r.finding})
}

// HandoffHistory visits closed rows retained in history.
type HandoffHistory interface {
	VisitHandoffs(func(parentID string, supervision *Supervision))
}

func visitInvestigationFindings(rows map[string]*Todo, history HandoffHistory, visit func(parentID string, items []RecordedFinding)) {
	for _, row := range rows {
		if row != nil && row.Supervision != nil && row.Supervision.Investigation != nil {
			visit(row.ID, row.Supervision.Investigation.Items)
		}
	}
	if history != nil {
		history.VisitHandoffs(func(parentID string, supervision *Supervision) {
			if supervision != nil && supervision.Investigation != nil {
				visit(parentID, supervision.Investigation.Items)
			}
		})
	}
}

// ReceivedFindings returns findings whose follow-up ids include id.
func ReceivedFindings(rows map[string]*Todo, history HandoffHistory, id string) []ReceivedFinding {
	var out []ReceivedFinding
	visitInvestigationFindings(rows, history, func(parentID string, items []RecordedFinding) {
		for _, finding := range items {
			if slices.Contains(finding.Disposition.FollowUpIDs(), id) {
				out = append(out, ReceivedFinding{parentID: parentID, finding: finding.clone()})
			}
		}
	})
	return out
}

// FindingTargets returns all follow-up ids referenced by current and handoff findings.
func FindingTargets(rows map[string]*Todo, history HandoffHistory) map[string]bool {
	targets := map[string]bool{}
	visitInvestigationFindings(rows, history, func(_ string, items []RecordedFinding) {
		for _, finding := range items {
			for _, id := range finding.Disposition.FollowUpIDs() {
				targets[id] = true
			}
		}
	})
	return targets
}
