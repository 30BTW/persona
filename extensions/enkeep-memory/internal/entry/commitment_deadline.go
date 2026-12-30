package entry

import (
	"regexp"
	"strings"
	"time"
)

const commitmentGraceDays = 3

// The legacy fact's When is the date of the event itself. Only take a deadline
// from its text when an exact date is identified as the due date.
var commitmentDueDate = regexp.MustCompile(`(?i)\b(?:due(?:\s+on)?|by)\s+([0-9]{4}-[0-9]{2}-[0-9]{2})\b|([0-9]{4}-[0-9]{2}-[0-9]{2})\s*(?:之前|前|截止|到期)|(?:截止(?:到)?|最迟)\s*([0-9]{4}-[0-9]{2}-[0-9]{2})`)

// CommitmentDueDate reads an explicitly worded deadline in an older commitment.
func CommitmentDueDate(text string) string {
	var day string
	for _, match := range commitmentDueDate.FindAllStringSubmatch(text, -1) {
		for _, date := range match[1:] {
			if date == "" {
				continue
			}
			if day != "" && day != date {
				return "" // competing dates are ambiguous
			}
			day = date
		}
	}
	return day
}

// PastDeadlineGrace uses local calendar days. The due day and the following
// three days are still within the grace period.
func PastDeadlineGrace(due, today string) bool {
	deadline, err := time.Parse(time.DateOnly, strings.TrimSpace(due))
	if err != nil {
		return false
	}
	asOf, err := time.Parse(time.DateOnly, today)
	return err == nil && asOf.After(deadline.AddDate(0, 0, commitmentGraceDays))
}

// PastCommitmentGrace reports whether an open, unpinned commitment has aged
// out of active use. An explicit date makes a commitment time-bound.
func PastCommitmentGrace(e *Entry, today string) bool {
	if e == nil || e.Pinned {
		return false
	}
	if cm := e.Commitment; cm != nil {
		return cm.Done == "" && PastDeadlineGrace(cm.Due, today)
	}
	return e.Facet == World && e.Type == "commitment" && PastDeadlineGrace(CommitmentDueDate(e.Shown()), today)
}
