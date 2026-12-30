package stages

import (
	"bytes"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/prfacts"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

// TodoPRStatus keeps forge observations beside the existing stage/delivery. A ready,
// open PR with no working Agent is a view of that state, not another task lifecycle.
type TodoPRStatus struct {
	URL                string     `json:"url"`
	Title              string     `json:"title,omitempty"`
	HeadOID            string     `json:"head_oid,omitempty"`
	BaseOID            string     `json:"base_oid,omitempty"`
	State              string     `json:"state"`
	Draft              bool       `json:"draft"`
	Own                bool       `json:"own,omitempty"`
	Review             string     `json:"review"`
	ChangesRequestedAt *time.Time `json:"changes_requested_at,omitempty"`
	MergedAt           *time.Time `json:"merged_at,omitempty"` // see DatedMerge; absent on merges observed before it was kept
	Checks             string     `json:"checks"`
	Conflicts          bool       `json:"conflicts"`
	Mergeable          bool       `json:"mergeable,omitempty"`
	CheckedAt          time.Time  `json:"checked_at"`
	FailureEpisodeAt   time.Time  `json:"failure_episode_at,omitempty"` // failure episode start for stable CI event identity; zero before arming

	// The rest belongs to one observation and is not kept with the stage.
	TerminalAt          time.Time                 `json:"-"` // forge time for a merge or close, when known
	MergeProof          *taskworkspace.MergeProof `json:"-"` // kept on matching workspace operations, outside stage facts
	CurrentHeadReviewed *bool                     `json:"-"` // nil when the provider did not verify current-head review facts
	SubmittedReview     PrSubmittedReview         `json:"-"` // consumed by the park in the same pass, separate from the stage's review summary
	ActionableReview    PrActionableReview        `json:"-"` // current-head changes_requested for opt-in Agent routing
	FailingCheck        PrFailingCheck            `json:"-"` // current-head failing CI summary for opt-in Agent routing
}

// DatedMerge dates p's merge against previous saved facts (prfacts.DatedMerge).
func (p TodoPRStatus) DatedMerge(previous *TodoPRStatus) TodoPRStatus {
	var prevState, prevChecks string
	var prevMerged *time.Time
	var prevEpisode time.Time
	if previous != nil {
		prevState, prevChecks = previous.State, previous.Checks
		prevMerged, prevEpisode = previous.MergedAt, previous.FailureEpisodeAt
	}
	p.MergedAt = prfacts.DatedMerge(p.State, p.MergedAt, p.TerminalAt, p.CheckedAt, prevState, prevMerged)
	p.FailureEpisodeAt = prfacts.FailureEpisodeAt(p.Checks, prevChecks, prevEpisode, p.CheckedAt)
	return p
}

// SameRuntimeFacts reports whether p says of the work what o says.
func (p TodoPRStatus) SameRuntimeFacts(o TodoPRStatus) bool {
	return p.State == o.State && p.HeadOID == o.HeadOID && p.Draft == o.Draft &&
		p.Checks == o.Checks && p.Review == o.Review && p.Conflicts == o.Conflicts && p.Mergeable == o.Mergeable
}

// SameListedFacts reports whether p shows what o shows in the to-do list, whenever each was checked.
func (p TodoPRStatus) SameListedFacts(o TodoPRStatus) bool {
	p.CheckedAt = o.CheckedAt
	a, errA := json.Marshal(p)
	b, errB := json.Marshal(o)
	return errA == nil && errB == nil && bytes.Equal(a, b)
}

// PrSubmittedReview is a review submitted on the current head.
type PrSubmittedReview struct {
	State       string    `json:"state,omitempty"`
	ID          int64     `json:"id"`
	SubmittedAt time.Time `json:"submitted_at"`
}

// PrActionableReview is a review of the current head that asks for changes.
type PrActionableReview struct {
	ID          int64
	Author      string
	State       string
	Body        string
	URL         string
	SubmittedAt time.Time
}

// PrFailingCheck summarizes the failing checks of the current head.
type PrFailingCheck struct {
	Branch     string
	ID         int64
	Name       string
	Conclusion string
	URL        string
	Summary    string
	Count      int
	Digest     string
}

// NeedsWork reports whether the PR needs its Agent before anyone can merge it.
func (p TodoPRStatus) NeedsWork() bool {
	return p.Draft || p.Conflicts || p.Review == "changes_requested" || p.Checks == "failure" || p.Checks == "failing"
}

// supersededBy reports whether next may replace p: a later observation, and never one that undoes a merge.
func (p *TodoPRStatus) supersededBy(next TodoPRStatus) bool {
	return p == nil || !next.CheckedAt.Before(p.CheckedAt) && (p.State != "merged" || next.State == "merged")
}
