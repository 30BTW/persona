package book

import (
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/deliveryverify"
	"github.com/nwverse/persona/server/internal/assistant/prfacts"
	"github.com/nwverse/persona/server/internal/assistant/prwait"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/lazyre"
)

func (t Todo) HasStructuredDelivery(brief briefs.TaskBrief) bool {
	return t.HasTaskRuntime() || brief.WorkModeWasDeclared() || brief.CompletionModeNow.Valid()
}

// stages.DeliveryStage is the stage bar's step a delivery shows at least (reports.go).
// displayStage projects progress for readers without advancing the task's recorded stage.
func (t Todo) DisplayStage(delivery *stages.TodoDelivery) string {
	if t.StageKind == "general" {
		return t.Stage
	}
	var prs taskview.PRProgress
	observe := func(p *stages.TodoPRStatus) {
		if p != nil && p.URL != "" {
			prs.Observe(p.State, p.Review, p.Checks, p.Draft, p.Conflicts)
		}
	}
	primary := t.PRStatus
	if t.PRURL != "" {
		primary = PrFacts(t, t.PRURL)
	}
	observe(primary)
	for i := range t.OtherPRs {
		observe(&t.OtherPRs[i])
	}
	floor := ""
	if delivery != nil {
		floor = stages.DeliveryStage(delivery.State)
	}
	return prs.Stage(t.Stage, floor, t.PRURL != "" && primary == nil || len(t.PRs) > len(t.OtherPRs))
}

func (t Todo) ObservedDeploymentWait() bool {
	wait := t.WaitState
	if !t.RuntimeObservedWait || wait == nil || wait.WaitingOn != assistantwire.WaitExternal || wait.Target.Kind != assistantwire.WaitTargetPR ||
		t.Delivery == nil || t.Delivery.State != stages.DeliveryMerged {
		return false
	}
	status, found := TodoObservedPRState(t, wait.Target.Ref)
	return found && status.State == "merged" || !found && repository.SamePR(t.PRURL, wait.Target.Ref)
}

// PrsPolled bounds the earlier PRs per task, including the rotating slot.
const PrsPolled = 4

// PolledPRs retains the current PR and bounded earlier sample (#7935), then includes a typed wait's source if needed.
// A bound source outside that sample adds at most one read, never displacing another open or unknown PR.
func PolledPRs(t Todo) []string {
	return PolledPRsExcept(t, nil)
}

func TodoParking(t Todo) *TaskReview {
	if t.Supervision == nil {
		return nil
	}
	return t.Supervision.Parking()
}

func PolledPRsExcept(t Todo, excluded map[string]bool) []string {
	return ObservedPRsExcept(t, excluded, 0)
}

// Criterion-only reference PRs are updated by Inbox events, outside this delivery sample.
func ObservedPRsExcept(t Todo, excluded map[string]bool, round uint64) []string {
	var out []string
	if t.PRURL != "" && !excluded[taskapp.NormalizePRURL(t.PRURL)] {
		out = append(out, t.PRURL)
	}
	known := map[string]stages.TodoPRStatus{}
	for _, f := range t.OtherPRs {
		known[f.URL] = f
	}
	earlier := prfacts.PollHistory(t.PRs, PrsPolled, round, func(u string) bool {
		if u == t.PRURL || excluded[taskapp.NormalizePRURL(u)] || !CiPRURL.MatchString(u) && !OtherReviewCandidate(u) {
			return false
		}
		if f, ok := known[u]; ok && (f.State == "merged" || f.State == "closed") {
			// A reopened concern gets one fresh look at its previous generation's terminal PRs.
			return t.IsConcern() && t.ReopenedAt != nil && f.CheckedAt.Before(*t.ReopenedAt)
		}
		return true
	})
	out = append(out, earlier...)
	if r := TodoParking(t); r != nil && r.Evidence != nil {
		for i := len(t.PRs) - 1; i >= 0; i-- {
			u := t.PRs[i]
			if excluded[taskapp.NormalizePRURL(u)] || slices.Contains(out, u) || !ParkWaitsOnPR(r, u) {
				continue
			}
			if f, ok := known[u]; !ok || f.State != "merged" && f.State != "closed" || f.CheckedAt.Before(r.At) {
				out = append(out, u)
			}
			break
		}
		if u := ExternalParkPRURL(r); u != "" && !slices.ContainsFunc(out, func(known string) bool {
			return taskapp.NormalizePRURL(known) == u
		}) {
			out = append(out, u)
		}
	}
	return out
}

// PrFacts are t's last observed facts for PR url, however it is spelled: its current PR's, or an earlier one's.
func PrFacts(t Todo, url string) *stages.TodoPRStatus {
	return stages.FactsOf(url, t.PRURL, t.PRStatus, t.OtherPRs)
}

// CIGoesToAgent: the PR status hands t's CI failures on url to its Agent, once the task neither waits nor asks. direct is
// the setting that hands PR events to the Agent without the Inbox.
func (t Todo) CIGoesToAgent(url string, forward, parked, direct bool) bool {
	supervised := t.Supervision != nil || forward && (t.Origin != "" || slices.ContainsFunc(t.Agents, func(a TodoAgent) bool { return a.ReleasedAt == nil && a.DismissedAt == nil }))
	return supervised && (forward || parked || direct && taskapp.SamePR(url, t.PRURL))
}

// ParkWaitsOnPR adapts the full review's park facts to the pure PR-wait rule.
func ParkWaitsOnPR(r *TaskReview, urls ...string) bool {
	if r == nil {
		return false
	}
	var evidence *prwait.ParkEvidence
	if r.Evidence != nil {
		evidence = prwait.NewParkEvidence(r.Evidence.Kind, r.Evidence.URL, r.Evidence.Ready)
	}
	review := prwait.NewParkReview(r.WaitingOn, r.Reason, evidence, r.Automatic != nil, ExternalParkPRURL(r) != "")
	return prwait.ParkWaitsOnPR(review, urls...)
}

// AcceptanceRecheckStatus is a read projection of the review ledger, not separate state.
type AcceptanceRecheckStatus struct {
	Reason      string    `json:"reason"`
	RequestedAt time.Time `json:"requested_at"`
	Queued      bool      `json:"queued"`
}

// DeliveryRecheck belongs to the accepted review in the existing durable ledger.
// A subsequent accepted review supersedes it; ordinary reads never create a request.
type DeliveryRecheck struct {
	Key      string          `json:"key"`
	At       time.Time       `json:"at"`
	Reason   string          `json:"reason"`
	Delivery *ReviewDelivery `json:"delivery"`
	QueuedAt *time.Time      `json:"queued_at,omitempty"`
}

func OwnerDeliveryReview(v *Supervision) *TaskReview {
	if v == nil {
		return nil
	}
	for i := len(v.Reviews) - 1; i >= 0; i-- {
		if v.Reviews[i].Verdict == ReviewAccepted {
			if v.Reviews[i].UserCheck {
				return &v.Reviews[i]
			}
			return nil
		}
	}
	return nil
}

func PendingDeliveryRecheck(v *Supervision) *DeliveryRecheck {
	if r := OwnerDeliveryReview(v); r != nil {
		return r.DeliveryRecheck
	}
	return nil
}

var CiIssueURL = lazyre.New(`https://github\.com/([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)/issues/([1-9][0-9]*)\b`)

// ReviewDelivery identifies the delivery inputs used outside the closure transaction.
type ReviewDelivery struct {
	Gate             string                              `json:"gate,omitempty"`
	ExternalDeploy   bool                                `json:"external_deploy,omitempty"`
	DeliveryPRWaived bool                                `json:"delivery_pr_waived,omitempty"`
	RepoRevision     *int64                              `json:"repo_revision,omitempty"`
	Stage            *db.TodoReviewStage                 `json:"stage,omitempty"`
	CompletionMode   assistantwire.CompletionMode        `json:"completion_mode,omitempty"`
	DeliverySnapshot bool                                `json:"delivery_snapshot,omitempty"`
	DeliveryPRs      []string                            `json:"delivery_prs,omitempty"`
	DeliveryIssues   []string                            `json:"delivery_issues,omitempty"`
	PRHeads          map[string]string                   `json:"pr_heads,omitempty"`
	OwnerAttestation *assistantwire.TodoOwnerAttestation `json:"owner_attestation,omitempty"`
	UncheckedPRs     []string                            `json:"-"` // observations, stored in TaskReview.DeliveryVerification
}

// WithUncheckedPRs records the acceptance-time observation even when the optional
// closeout report is absent or describes a different result.
func (p *ReviewDelivery) WithUncheckedPRs(report *assistantwire.DeliveryVerification, now time.Time) *assistantwire.DeliveryVerification {
	if p == nil {
		return report
	}
	return deliveryverify.WithUncheckedPRs(report, p.UncheckedPRs, taskapp.NormalizePRURL, now)
}
