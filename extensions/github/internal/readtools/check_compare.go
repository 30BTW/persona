package readtools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

const CheckCompareTool = "github_check_compare"

var (
	errCheckArgs   = errors.New("choose one repository, pull request and section with the matching revision to continue")
	errCheckMerged = errors.New("choose an unmerged pull request to compare its head with the live target branch")
)

type checkQuery struct {
	scopeQuery
	section string
}

func parseCheckQuery(raw json.RawMessage, validRepo func(string) bool) (checkQuery, error) {
	q := checkQuery{section: "attention"}
	fields := map[string]any{"repo": &q.repo, "number": &q.number, "offset": &q.offset, "revision": &q.revision, "section": &q.section}
	if !decodeReadFields(raw, 2048, fields) || !validRepo(q.repo) || len(q.repo) > 256 || q.number < 1 || q.number > 2147483647 ||
		q.offset < 0 || q.offset >= 4*maxCheckSource {
		return checkQuery{}, errCheckArgs
	}
	if q.offset > 0 || fields["revision"] == nil {
		if _, err := hex.DecodeString(q.revision); err != nil || len(q.revision) != 64 || strings.ToLower(q.revision) != q.revision {
			return checkQuery{}, errCheckArgs
		}
	}
	switch q.section {
	case "attention", "all", "unpaired", "pending", "failed", "cancelled", "changes":
		return q, nil
	}
	return checkQuery{}, errCheckArgs
}

type checkComparison struct {
	ID           string         `json:"id"`
	Repo         string         `json:"repo"`
	Number       int            `json:"number"`
	State        string         `json:"state"`
	Branch       string         `json:"target_branch"`
	Head         string         `json:"head"`
	Target       string         `json:"target"`
	Scope        string         `json:"scope"`
	HeadTotals   checkTotals    `json:"head_totals"`
	TargetTotals checkTotals    `json:"target_totals"`
	Summary      pairingSummary `json:"comparison"`
	Section      string         `json:"section"`
	Matches      int            `json:"matches"`
	Offset       int            `json:"offset"`
	Next         int            `json:"next_offset,omitempty"`
	Revision     string         `json:"revision"`
	Rows         []checkPair    `json:"rows"`
}

func (r checkComparison) text() string { raw, _ := json.Marshal(r); return string(raw) }
func (r checkComparison) data() any    { return r }

func (r *checkComparison) page(q checkQuery, viewer, pullID int64, head, target []observedCheck) error {
	r.HeadTotals, r.TargetTotals = countChecks(head), countChecks(target)
	summary, pairs := pairChecks(head, target)
	r.Summary = summary
	r.Section, r.Offset = q.section, q.offset
	// Fingerprint the complete unfiltered evidence and requested section.
	// A change on a later page must invalidate earlier continuations.
	hash := sha256.New()
	if err := json.NewEncoder(hash).Encode([]any{"check-compare-v1", viewer, pullID, r.Repo, r.Number, r.State,
		r.Branch, r.Head, r.Target, q.section, pairs}); err != nil {
		return errCheckData
	}
	r.Revision = hex.EncodeToString(hash.Sum(nil))
	if q.revision != "" && q.revision != r.Revision {
		return errCheckChanged
	}
	r.Rows = []checkPair{}
	for _, p := range pairs {
		if !p.included(q.section) {
			continue
		}
		if r.Matches >= q.offset && len(r.Rows) < 20 {
			r.Rows = append(r.Rows, p)
		}
		r.Matches++
	}
	if q.offset != 0 && q.offset >= r.Matches {
		return errCheckArgs
	}
	// Large matrix labels may need a shorter page after JSON escaping.
	// Keep labels intact so two distinct names cannot appear identical.
	for {
		if end := q.offset + len(r.Rows); end < r.Matches {
			r.Next = end
		}
		raw, err := json.Marshal(r)
		if err != nil {
			return errCheckData
		}
		if len(raw) <= maxReviewAnswerBytes {
			return nil
		}
		if len(r.Rows) <= 1 {
			return errCheckLimit
		}
		r.Rows = r.Rows[:len(r.Rows)-1]
	}
}

// Read the target as a branch, never a tag or the speculative test merge.
// These are mutable observations even for immutable commit IDs. Verify
// each data set twice as well as the pull, live branch and viewer.
func (c Request) checkCompare(ctx context.Context, raw json.RawMessage, validRepo func(string) bool) (answer, error) {
	q, err := parseCheckQuery(raw, validRepo)
	if err != nil {
		return nil, err
	}
	who, err := c.reviewer(ctx)
	if err != nil {
		return nil, err
	}
	pull, err := c.scopeSnapshot(ctx, q.scopeQuery)
	if err != nil {
		return nil, err
	}
	if pull.integration != "" {
		return nil, errCheckMerged
	}
	target, err := c.scopeBranch(ctx, q.repo, pull.branch)
	if err != nil {
		return nil, err
	}
	var source, base []observedCheck
	for pass := 0; pass < 2; pass++ {
		head, err := c.checksAt(ctx, q.repo, pull.head)
		if err != nil {
			return nil, err
		}
		other := head
		if target != pull.head {
			other, err = c.checksAt(ctx, q.repo, target)
			if err != nil {
				return nil, err
			}
		}
		if pass == 0 {
			source, base = head, other
		} else if !slices.Equal(head, source) || !slices.Equal(other, base) {
			return nil, errCheckChanged
		}
	}
	live, err := c.scopeBranch(ctx, q.repo, pull.branch)
	if err != nil {
		return nil, err
	}
	if live != target {
		return nil, errCheckChanged
	}
	again, err := c.scopeSnapshot(ctx, q.scopeQuery)
	if err != nil {
		return nil, err
	}
	if again != pull {
		return nil, errCheckChanged
	}
	viewer, err := c.reviewer(ctx)
	if err != nil {
		return nil, err
	}
	if viewer != who {
		return nil, errCheckChanged
	}
	r := checkComparison{ID: ThreadID(q.repo, q.number), Repo: q.repo, Number: q.number, State: pull.state, Branch: pull.branch,
		Head: pull.head, Target: target, Scope: "latest_observed_checks_and_statuses"}
	if err := r.page(q, who, pull.id, source, base); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return r, nil
}
