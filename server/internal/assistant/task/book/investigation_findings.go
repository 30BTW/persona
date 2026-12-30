package book

import (
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/closeoutgate"
	"github.com/nwverse/persona/server/internal/assistant/task/lifecycleapi"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/db"
)

type InvestigationFinding struct {
	ID      string `json:"id"`
	Summary string `json:"summary"`
	Next    string `json:"next"`
	Source  string `json:"source"`
}

type FindingDisposition struct {
	ID         string   `json:"id"`
	FollowUp   string   `json:"follow_up_todo_id,omitempty"`
	FollowUps  []string `json:"follow_up_todo_ids,omitempty"`
	WaitTarget string   `json:"wait_target,omitempty"`
	Done       string   `json:"done_evidence,omitempty"`
	Drop       string   `json:"owner_drop_decision_id,omitempty"`
	NeedsUser  string   `json:"needs_user_todo_id,omitempty"`
	DoneScoped bool     `json:"done_scoped,omitempty"` // evidence bound to the finding when done_when hits its cap (#33522)
}

type FindingReview struct {
	Version                        uint64               `json:"version"`
	Dispositions                   []FindingDisposition `json:"dispositions,omitempty"`
	ReportChannelUnavailableReason string               `json:"report_channel_unavailable_reason,omitempty"`
	Findings                       *[]json.RawMessage   `json:"findings,omitempty"`
}

type RecordedFinding struct {
	InvestigationFinding
	Disposition         FindingDisposition            `json:"disposition,omitempty"`
	ReportedAt          time.Time                     `json:"reported_at"`
	BindingVersion      uint64                        `json:"binding_version,omitempty"`
	OwnerAbandonments   map[string]db.TodoDecisionRow `json:"owner_abandoned_follow_ups,omitempty"`
	DeletedAbandonments map[string]string             `json:"deleted_abandoned_follow_ups,omitempty"`
}

func (f RecordedFinding) DeletedOwnerAbandonment(id string) bool {
	return taskapp.DeletedOwnerAbandonmentValid(f.OwnerAbandonments[id], f.DeletedAbandonments[id], f.ReportedAt)
}

// A nil report is the ordinary single-scope flow. Version zero with Required=true
// means the task was opted into investigation reports and the worker has not declared
// its findings yet.
type InvestigationFindings struct {
	Version                  uint64                  `json:"version"`
	Confirmed                uint64                  `json:"confirmed,omitempty"`
	Round                    int                     `json:"round"`
	Stale                    bool                    `json:"stale,omitempty"`
	Required                 bool                    `json:"required,omitempty"`
	SupervisorRecorded       bool                    `json:"supervisor_recorded,omitempty"`
	ChannelUnavailableReason string                  `json:"channel_unavailable_reason,omitempty"`
	ReportedAt               time.Time               `json:"reported_at,omitzero"`
	RestartAt                time.Time               `json:"user_check_restart_at,omitzero"`
	Worker                   SessionRef              `json:"worker,omitzero"`
	Items                    []RecordedFinding       `json:"items"`
	Rejections               *closeoutgate.Rejection `json:"closeout_rejections,omitempty"`
}

func (r *InvestigationFindings) Clone() *InvestigationFindings {
	if r == nil {
		return nil
	}
	copy := *r
	copy.Items = slices.Clone(r.Items)
	for i := range copy.Items {
		copy.Items[i].OwnerAbandonments = maps.Clone(copy.Items[i].OwnerAbandonments)
		copy.Items[i].DeletedAbandonments = maps.Clone(copy.Items[i].DeletedAbandonments)
	}
	copy.Rejections = r.Rejections.Clone()
	return &copy
}

func (d FindingDisposition) FollowUpIDs() []string {
	if len(d.FollowUps) > 0 {
		return d.FollowUps
	}
	if d.FollowUp != "" {
		return []string{d.FollowUp}
	}
	return nil
}

func (r *InvestigationFindings) CurrentGeneration(t Todo, v *Supervision) bool {
	return taskapp.InvestigationReportCurrentGeneration(r.Version, r.Round, v.Round, r.ReportedAt, r.RestartAt, t.ReopenedAt, r.Worker.MachineID, r.Worker.SessionID, len(t.Agents), func(i int) (bool, time.Time, string, string) {
		a := t.Agents[i]
		return a.Active(), a.LinkedAt, a.MachineID, a.SessionID
	})
}

func (r *InvestigationFindings) Current(t Todo, v *Supervision) bool {
	return !r.Stale && r.CurrentGeneration(t, v)
}

func (r *InvestigationFindings) UnreportedEmpty() bool {
	return r == nil || closeoutgate.UnreportedInvestigation(r.Version, r.Confirmed, r.Round, r.Stale, r.Required, r.Items != nil, r.ReportedAt, r.Worker.MachineID, r.Worker.SessionID, len(r.Items))
}

func (r *InvestigationFindings) Review(t Todo, v *Supervision, in FindingReview, allowStale bool) error {
	if r.UnreportedEmpty() {
		return errors.New("this task has no investigation findings report to review")
	}
	if r.Version == 0 || r.Version != in.Version || (!r.Current(t, v) && !allowStale) {
		return errors.New("the investigation findings changed or have not been reported for this round. Review the current version")
	}
	wasStale := !r.Current(t, v)
	ids := make([]string, len(r.Items))
	for i, f := range r.Items {
		ids[i] = f.ID
	}
	waitIDs, missing, err := taskapp.ReviewFindingDispositions(ids, len(in.Dispositions),
		func(i int) (string, string, []string, string, string, string, string) {
			d := in.Dispositions[i]
			return d.ID, d.FollowUp, d.FollowUps, d.WaitTarget, d.Done, d.Drop, d.NeedsUser
		},
		func(idx int, followUp string, followUps []string, waitTarget, done, drop, needsUser string) {
			prevIDs := r.Items[idx].Disposition.FollowUpIDs()
			nextDisp := FindingDisposition{ID: ids[idx], FollowUp: followUp, FollowUps: followUps, WaitTarget: waitTarget, Done: done, Drop: drop, NeedsUser: needsUser}
			nextIDs := nextDisp.FollowUpIDs()
			if !slices.Equal(prevIDs, nextIDs) {
				r.Items[idx].BindingVersion++
				for _, oldID := range prevIDs {
					if !slices.Contains(nextIDs, oldID) {
						delete(r.Items[idx].OwnerAbandonments, oldID)
						delete(r.Items[idx].DeletedAbandonments, oldID)
					}
				}
			}
			r.Items[idx].Disposition = nextDisp
		})
	if err != nil {
		return err
	}
	if err := lifecycleapi.ValidateReviewedFindings(wasStale, waitIDs, missing); err != nil {
		return err
	}
	if wasStale {
		r.Stale, r.Round = false, v.Round
		r.ReportedAt = taskapp.StaleReportFloor(r.ReportedAt, t.ReopenedAt, len(t.Agents), func(i int) (bool, time.Time) {
			return t.Agents[i].Active(), t.Agents[i].LinkedAt
		})
	}
	r.Confirmed = in.Version
	return nil
}

func (t Todo) HasStaleInvestigationReport() bool {
	return t.DoneAt == nil && t.Supervision != nil && t.Supervision.Investigation != nil && t.Supervision.Investigation.Version > 0 && t.Supervision.Investigation.Stale
}

func (v *Supervision) HandoffOnly() *Supervision {
	if v == nil || v.Investigation == nil {
		return nil
	}
	items := slices.DeleteFunc(slices.Clone(v.Investigation.Items), func(f RecordedFinding) bool { return len(f.Disposition.FollowUpIDs()) == 0 })
	if len(items) == 0 {
		return nil
	}
	return &Supervision{Investigation: &InvestigationFindings{Version: v.Investigation.Version, Confirmed: v.Investigation.Confirmed, Items: items}}
}
