package stages

import (
	"cmp"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/textfmt"
)

// News gives emit what open PR p, seen before as prev, says anew to who decides on its task: a review, a conflict or the
// checks' outcome, each with a key of its own. url is the PR's normalized address. claimed: its CI failures are told
// elsewhere.
func (p TodoPRStatus) News(prev *TodoPRStatus, url string, claimed bool, emit func(summary, key string)) {
	headPart := cmp.Or(strings.TrimSpace(p.HeadOID), "nohead")
	if p.Review == "approved" {
		reviewChanged := prev == nil ||
			prev.Review != "approved" ||
			(p.HeadOID != "" && prev.HeadOID != p.HeadOID) ||
			(p.SubmittedReview.ID > 0 && p.SubmittedReview.ID != prev.SubmittedReview.ID)
		if reviewChanged {
			key := "pr:" + url + ":approved@" + headPart
			if p.SubmittedReview.ID > 0 {
				key += fmt.Sprintf(":rev:%d", p.SubmittedReview.ID)
			}
			summary := fmt.Sprintf("PR %s was approved (checks: %s).", p.URL, cmp.Or(p.Checks, "none"))
			emit(summary, key)
		}
	}

	if p.Review == "changes_requested" {
		reviewChanged := prev == nil ||
			prev.Review != "changes_requested" ||
			(p.HeadOID != "" && prev.HeadOID != p.HeadOID) ||
			(p.ChangesRequestedAt != nil && (prev.ChangesRequestedAt == nil || !p.ChangesRequestedAt.Equal(*prev.ChangesRequestedAt))) ||
			(p.ActionableReview.ID > 0 && p.ActionableReview.ID != prev.ActionableReview.ID)
		if reviewChanged {
			key := "pr:" + url + ":changes_requested@" + headPart
			switch {
			case p.ActionableReview.ID > 0:
				key += fmt.Sprintf(":rev:%d", p.ActionableReview.ID)
			case p.ChangesRequestedAt != nil:
				key += ":" + p.ChangesRequestedAt.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)
			}
			summary := fmt.Sprintf("PR %s has changes requested", p.URL)
			if p.ActionableReview.Author != "" {
				summary += " by " + p.ActionableReview.Author
			}
			if p.ActionableReview.Body != "" {
				summary += ": " + textfmt.Clip(textfmt.OneLine(p.ActionableReview.Body), 240)
			} else {
				summary += "."
			}
			emit(summary, key)
		}
	}

	if p.Conflicts && p.HeadOID != "" && (prev == nil || !prev.Conflicts || prev.HeadOID != p.HeadOID) {
		summary := fmt.Sprintf("PR %s at head %s now has merge conflicts.", p.URL, textfmt.Short(p.HeadOID))
		emit(summary, "pr:"+url+":conflict@"+p.HeadOID)
	}

	if prev != nil && p.Checks != prev.Checks && (p.Checks == "success" || p.Checks == "failure" && !claimed) {
		summary := fmt.Sprintf("PR %s CI checks changed from %s to %s.", p.URL, cmp.Or(prev.Checks, "none"), p.Checks)
		emit(summary, "pr:"+url+":checks:"+p.Checks+"@"+headPart)
	}
}
