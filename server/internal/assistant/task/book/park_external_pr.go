package book

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/parkwatch"
	"github.com/nwverse/persona/server/internal/assistant/prwait"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/lazyre"
)

func ExternalPREvent(event string) bool {
	return event == prwait.PREventMerged || event == prwait.PREventTerminal || event == prwait.PREventTerminalOrReview
}

func GithubParkPRURL(raw string) string {
	source := taskapp.PRObjectURL(raw) // the PR itself: not a page below it (#24499)
	if m := CiPRURL.FindStringSubmatch(source); m == nil || m[0] != source {
		return ""
	} else if _, err := strconv.Atoi(m[2]); err != nil {
		return ""
	}
	return source
}

// A PR may be the reference for a different external dependency. Only an explicit PR event enrolls the link.
func ExternalParkPRURL(r *TaskReview) string {
	if r == nil || r.Handoff != nil || r.Evidence == nil || !ExternalPREvent(ParkPREvent(r)) ||
		!(r.WaitingOn == ParkExternalEvent && r.Evidence.Kind == ParkExternalEvent ||
			r.WaitingOn == ParkSomeoneElse && r.Evidence.Kind == "merge_review" && r.Evidence.PREvent == prwait.PREventMerged) {
		return ""
	}
	if source := GithubParkPRURL(r.Evidence.URL); source != "" {
		return source
	}
	source := taskapp.NormalizePRURL(r.Evidence.URL)
	if parkwatch.SourceURL(source) && repository.OtherReviewLink(source) {
		return source
	}
	return ""
}

func ParkPREvent(r *TaskReview) string {
	if r == nil || r.Evidence == nil {
		return ""
	}
	return r.Evidence.PREvent
}

// ExternalPRObservation travels with the park even when the task has no stage PR.
type ExternalPRObservation struct {
	URL                 string                   `json:"url"`
	State               string                   `json:"state"`
	CheckedAt           time.Time                `json:"checked_at"`
	HeadOID             string                   `json:"head_oid,omitempty"`
	Conflicts           bool                     `json:"conflicts,omitempty"`
	Review              stages.PrSubmittedReview `json:"review,omitzero"`
	Delivers            bool                     `json:"delivers,omitempty"` // the task delivers this PR: its conflicts are the task's own
	ReadySince          time.Time                `json:"ready_since,omitzero"`
	CurrentHeadReviewed *bool                    `json:"current_head_reviewed,omitempty"`
	PendingSince        time.Time                `json:"pending_since,omitzero"`
}

func (o ExternalPRObservation) terminalWakes(r *TaskReview) bool {
	return o.State == "merged" || o.State == "closed" && ParkPREvent(r) != prwait.PREventMerged
}

func (o ExternalPRObservation) conflictWakes() bool {
	return o.State == "open" && o.Conflicts && o.HeadOID != "" && o.Delivers
}

func (o ExternalPRObservation) ReviewWakes(r *TaskReview) bool {
	return o.State == "open" && r != nil && r.Evidence != nil && r.Evidence.PREvent == prwait.PREventTerminalOrReview &&
		o.HeadOID != "" && o.Review.ID > 0 && o.Review.SubmittedAt.After(r.At) && !o.Review.SubmittedAt.After(o.CheckedAt)
}

func (o ExternalPRObservation) Wakes(r *TaskReview) bool {
	return o.terminalWakes(r) || ParkPREvent(r) != prwait.PREventMerged && o.conflictWakes() || o.ReviewWakes(r)
}

func (o ExternalPRObservation) WakesWithoutRouted(r *TaskReview, conflictRouted, reviewRouted bool) bool {
	return o.terminalWakes(r) || (ParkPREvent(r) != prwait.PREventMerged && !conflictRouted && o.conflictWakes()) || (!reviewRouted && o.ReviewWakes(r))
}

func (v *Supervision) ExternalPRWakeFrom(held *TaskReview, status stages.TodoPRStatus) bool {
	r := v.ExternalPRWake()
	return r != nil && held != nil && r.At.Equal(held.At) && r.ExternalPR.CheckedAt.Equal(status.CheckedAt)
}

func (v *Supervision) ExternalPRWake() *TaskReview {
	if v == nil || v.State != ReviewPending || v.PendingSince == nil || len(v.Reviews) == 0 {
		return nil
	}
	r := &v.Reviews[len(v.Reviews)-1]
	if r.ExternalPR != nil && r.ExternalPR.PendingSince.Equal(v.PendingSince.Truncate(time.Microsecond)) {
		return r
	}
	return nil
}

func (v *Supervision) ExternalPRConflictWoke(prURL, headOID string) bool {
	r := v.ExternalPRWake()
	if r == nil || r.ExternalPR == nil || r.ExternalPR.State != "open" || !r.ExternalPR.Conflicts || headOID == "" || !r.ExternalPR.Delivers && r.ExternalPR.ReviewWakes(r) {
		return false // whether the wake told this conflict (detail), also one saved before Delivers; a review wake without Delivers told only the review
	}
	return r.ExternalPR.HeadOID == headOID && taskapp.NormalizePRURL(r.ExternalPR.URL) == taskapp.NormalizePRURL(prURL)
}

func (o ExternalPRObservation) Detail(r *TaskReview) string {
	if o.State == "open" {
		hasReview := o.ReviewWakes(r)
		hasConflict := o.conflictWakes()
		switch {
		case hasConflict && hasReview:
			return fmt.Sprintf("The bound PR has merge conflicts at head %s and a new review (%s#pullrequestreview-%d). Reassess the task against its criteria.", o.HeadOID, o.URL, o.Review.ID)
		case hasReview:
			return fmt.Sprintf("A new review was submitted on the bound PR: %s#pullrequestreview-%d. Reassess the task against its criteria.", o.URL, o.Review.ID)
		default: // a conflict, also one recorded before an observation said whether the task delivers the PR
			return fmt.Sprintf("The bound PR has merge conflicts at head %s: %s. Reassess the task against its criteria.", o.HeadOID, o.URL)
		}
	}
	return fmt.Sprintf("The bound PR is %s: %s. Reassess the task against its criteria.", o.State, o.URL)
}

var CiPRURL = lazyre.New(`https://github\.com/([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)/pull/([1-9][0-9]*)\b`)

// OtherReviewCandidate also admits plain web links so a Node adapter can confirm their kind.
func OtherReviewCandidate(url string) bool {
	return repository.OtherReviewLink(url) || repository.CheckLinkInput(repository.LinkInput{URL: url}) == nil
}

// ExternalIssueObservation is the last read of the issue a park waits on.
type ExternalIssueObservation struct {
	URL       string    `json:"url"`
	State     string    `json:"state"`
	CheckedAt time.Time `json:"checked_at"`
}

// GithubIssueURL is raw as a canonical GitHub issue URL when raw itself is one ("" otherwise): an issue URL quoted
// inside another URL (a query parameter, a longer path) names no issue to watch. A query, a fragment or a trailing
// slash is dropped; a number too large to read is refused.
func GithubIssueURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" && u.Scheme != "http" || !strings.EqualFold(u.Host, "github.com") && !strings.EqualFold(u.Host, "www.github.com") {
		return ""
	}
	source := "https://github.com" + strings.TrimSuffix(u.EscapedPath(), "/")
	m := CiIssueURL.FindStringSubmatch(source)
	if m == nil || m[0] != source {
		return ""
	}
	if _, err := strconv.Atoi(m[2]); err != nil {
		return ""
	}
	return source
}
