package readtools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

type scopeLines struct {
	Additions int64 `json:"additions"`
	Deletions int64 `json:"deletions"`
}

// A two-parent merge can be tied to the submitted tip. With one parent,
// GitHub can be pointing to a squash or just the last rebased commit. In
// that case the first-parent delta belongs to that commit alone.
func (c Request) scopeIntegration(ctx context.Context, r *pullScope, sha string) error {
	var commit struct {
		SHA     string         `json:"sha"`
		Parents []reviewCommit `json:"parents"`
		Stats   struct {
			Added   *int64 `json:"additions"`
			Removed *int64 `json:"deletions"`
			Total   *int64 `json:"total"`
		} `json:"stats"`
	}
	path := fmt.Sprintf("/repos/%s/commits/%s?per_page=1&page=1", r.Repo, sha)
	if err := c.scopeRead(ctx, path, &commit); err != nil {
		return err
	}
	stats := commit.Stats
	if commit.SHA != sha || len(commit.Parents) < 1 || len(commit.Parents) > 2 ||
		!fullCommit(commit.Parents[0].SHA) || commit.Parents[0].SHA == sha ||
		stats.Added == nil || stats.Removed == nil || stats.Total == nil ||
		*stats.Added < 0 || *stats.Removed < 0 || *stats.Total < *stats.Removed || *stats.Total-*stats.Removed != *stats.Added {
		return errScopeData
	}
	r.CommitLines = &scopeLines{Additions: *stats.Added, Deletions: *stats.Removed}
	r.Base, r.Tip = commit.Parents[0].SHA, sha
	r.Scope = "integration_commit_only"
	if len(commit.Parents) == 2 {
		second := commit.Parents[1].SHA
		if second != r.Head || second == r.Base || second == sha {
			return errScopeData
		}
		r.Scope = "merge_first_parent"
	}
	return nil
}

// Only metadata is decoded. In particular a path match can never cause
// GitHub patch text, commit messages or an embedded URL to leave this read.
type scopeFile struct {
	Name      string `json:"filename"`
	Previous  string `json:"previous_filename"`
	Status    string `json:"status"`
	Additions *int   `json:"additions"`
	Deletions *int   `json:"deletions"`
}

type scopeComparison struct {
	Status string       `json:"status"`
	Base   reviewCommit `json:"base_commit"`
	Common reviewCommit `json:"merge_base_commit"`
	Ahead  *int         `json:"ahead_by"`
	Behind *int         `json:"behind_by"`
	Files  []scopeFile  `json:"files"`
}

func (r *pullScope) acceptRelation(diff scopeComparison) error {
	if diff.Base.SHA != r.Base || !fullCommit(diff.Common.SHA) || diff.Ahead == nil || diff.Behind == nil ||
		*diff.Ahead < 0 || *diff.Behind < 0 || diff.Files == nil || len(diff.Files) > compareFileLimit {
		return errScopeData
	}
	r.Relation, r.Common, r.Ahead, r.Behind = diff.Status, diff.Common.SHA, *diff.Ahead, *diff.Behind
	if r.Scope != "current_base" && (r.Relation != "ahead" || r.Scope == "integration_commit_only" && r.Ahead != 1) {
		return errScopeData
	}
	switch r.Relation {
	case "ahead":
		if r.Common != r.Base || r.Ahead == 0 || r.Behind != 0 {
			return errScopeData
		}
	case "behind":
		if r.Common != r.Tip || r.Ahead != 0 || r.Behind == 0 || len(diff.Files) != 0 {
			return errScopeData
		}
	case "diverged":
		// For an open proposal this three-dot comparison is precisely
		// the change on the submitted side of the common ancestor.
		if r.Common == r.Tip || r.Common == r.Base || r.Ahead == 0 || r.Behind == 0 {
			return errScopeData
		}
	default:
		return errScopeData
	}
	return nil
}

func (c Request) scopeCompare(ctx context.Context, q scopeQuery, r *pullScope, account, pullID int64) error {
	files := []scopeFile{}
	if r.Base == r.Tip {
		r.Relation, r.Common = "identical", r.Tip
	} else {
		var diff scopeComparison
		path := fmt.Sprintf("/repos/%s/compare/%s...%s?per_page=1&page=1", r.Repo, r.Base, r.Tip)
		if err := c.scopeRead(ctx, path, &diff); err != nil {
			return err
		}
		if err := r.acceptRelation(diff); err != nil {
			return err
		}
		files = diff.Files
	}
	// Commit pagination does not paginate changed files. Hash the entire
	// bounded file set before slicing a response, independent of wire order.
	slices.SortFunc(files, func(a, b scopeFile) int { return strings.Compare(a.Name, b.Name) })
	hash := sha256.New()
	if err := json.NewEncoder(hash).Encode([]any{account, pullID, *r, files}); err != nil {
		return errScopeData
	}
	r.Revision = hex.EncodeToString(hash.Sum(nil))
	if q.revision != "" && r.Revision != q.revision {
		return errScopeChanged
	}
	items := make([]reviewFileWire, len(files))
	for i, f := range files {
		items[i] = reviewFileWire{Name: f.Name, Previous: f.Previous, Status: f.Status, Additions: f.Additions, Deletions: f.Deletions}
	}
	page, err := projectReviewFiles(reviewQuery{offset: q.offset}, items)
	if err != nil {
		if err == errReviewArgs {
			return errScopeArgs
		}
		return errScopeData
	}
	r.Changes = page
	if r.CommitLines != nil {
		stats := r.CommitLines
		if page.Additions > stats.Additions || page.Deletions > stats.Deletions ||
			page.Complete && (page.Additions != stats.Additions || page.Deletions != stats.Deletions) {
			return errScopeData
		}
	}
	switch {
	case r.Scope == "integration_commit_only":
		r.Comparison = "commit_only"
	case !page.Complete:
		r.Comparison = "file_limit"
	default:
		r.Delta = &scopeCounts{Files: page.Observed - r.Reported.Files, Additions: page.Additions - r.Reported.Additions,
			Deletions: page.Deletions - r.Reported.Deletions}
		r.Comparison = "different_totals"
		if *r.Delta == (scopeCounts{}) {
			r.Comparison = "same_totals"
		}
	}
	// Repository and branch names can expand when escaped. Reserve a
	// continuation for every withheld row, including very long paths.
	for len(r.text()) > maxReviewAnswerBytes {
		if len(r.Changes.Files) < 2 {
			return errScopeData
		}
		r.Changes.Files = r.Changes.Files[:len(r.Changes.Files)-1]
		r.Changes.Next = q.offset + len(r.Changes.Files)
	}
	return nil
}
