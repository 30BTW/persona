package readtools

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// GitHub lists up to 250 commits on a pull request. Never present a
// truncated list or silently fall back to the repository default branch.
const (
	workCommitPage   = 100
	maxBranchCommits = 250
)

var errWorkAuditSize = errors.New("commit auditing supports up to eight pull requests with up to 250 commits each, choose a shorter interval or request the summary")

type workCounts struct {
	Unique        int `json:"unique"`
	Owner         int `json:"authored_by_me"`
	Other         int `json:"other_linked_authors"`
	Unlinked      int `json:"unlinked_authors"`
	Merges        int `json:"merge_commits"`
	OwnerNonMerge int `json:"my_non_merge_commits"`
}

type commitAudit struct {
	workCounts
	Appearances  int `json:"appearances"`
	Shared       int `json:"present_in_multiple_pulls"`
	InMerged     int `json:"in_merged_pulls"`
	OnlyUnmerged int `json:"only_in_unmerged_pulls"`
	InBoth       int `json:"in_both"`
}

type workBranch struct {
	ID       int64
	Number   int
	State    string
	Draft    *bool
	Merged   *bool
	MergedAt *time.Time `json:"merged_at"`
	Created  time.Time  `json:"created_at"`
	User     reviewAuthor
	Commits  *int
	Head     reviewCommit
	Base     struct {
		reviewCommit
		Repo struct {
			Name string `json:"full_name"`
		}
	}
}

type branchStamp struct {
	id         int64
	base, head string
	count      int
}

func workPullPath(repo string, number int) string {
	return fmt.Sprintf("/repos/%s/pulls/%d", repo, number)
}

func (c Request) verifyWorkBranch(ctx context.Context, repo string, p workPull, account int64) (branchStamp, error) {
	var row workBranch
	if _, err := c.workGet(ctx, workPullPath(repo, p.Number), &row); err != nil {
		return branchStamp{}, err
	}
	if row.ID <= 0 || row.Number != p.Number || row.User.ID != account || !strings.EqualFold(row.Base.Repo.Name, repo) ||
		!fullCommit(row.Head.SHA) || !fullCommit(row.Base.SHA) || row.Commits == nil || *row.Commits < 0 ||
		row.Draft == nil || row.Merged == nil || !row.Created.Equal(p.Created) {
		return branchStamp{}, errWorkData
	}
	// Search exposes the issue's database ID. The pull detail has a
	// different ID. Verify each separately across its own two reads.
	open := p.State == workOpen || p.State == workDraft
	if open && row.State != "open" || !open && row.State != "closed" ||
		open && *row.Draft != (p.State == workDraft) || *row.Merged != (p.State == workMerged) ||
		(p.MergedAt == nil) != (row.MergedAt == nil) || p.MergedAt != nil && !p.MergedAt.Equal(*row.MergedAt) {
		return branchStamp{}, errWorkChanged
	}
	if *row.Commits > maxBranchCommits {
		return branchStamp{}, errWorkAuditSize
	}
	return branchStamp{row.ID, row.Base.SHA, row.Head.SHA, *row.Commits}, nil
}

type workCommit struct {
	SHA string `json:"sha"`
	// Author is the account linked by GitHub. Neither a committer nor
	// raw Git names, messages, trailers or email addresses establish it.
	Author  *reviewAuthor  `json:"author"`
	Parents []reviewCommit `json:"parents"`
}

type commitEvidence struct {
	owner   int64
	parents string
	merge   bool
}

func evidence(row workCommit) (commitEvidence, error) {
	if !fullCommit(row.SHA) || row.Parents == nil || len(row.Parents) > 100 {
		return commitEvidence{}, errWorkData
	}
	var out commitEvidence
	if row.Author != nil {
		if row.Author.ID <= 0 {
			return commitEvidence{}, errWorkData
		}
		out.owner = row.Author.ID
	}
	var parents strings.Builder
	for _, p := range row.Parents {
		if !fullCommit(p.SHA) || p.SHA == row.SHA {
			return commitEvidence{}, errWorkData
		}
		parents.WriteString(p.SHA)
	}
	out.merge = len(row.Parents) > 1
	out.parents = parents.String()
	return out, nil
}

func (s *workCounts) add(e commitEvidence, account int64) {
	s.Unique++
	if e.merge {
		s.Merges++
	}
	switch e.owner {
	case account:
		s.Owner++
		if !e.merge {
			s.OwnerNonMerge++
		}
	case 0:
		s.Unlinked++
	default:
		s.Other++
	}
}

type contribution struct {
	evidence         commitEvidence
	uses             int
	merged, unmerged bool
}

type contributions map[string]contribution

func (c Request) auditBranch(ctx context.Context, repo string, p workPull, stamp branchStamp, all contributions, account int64) (*workCounts, error) {
	counts := &workCounts{}
	seen := map[string]bool{}
	pages := max(1, (stamp.count+workCommitPage-1)/workCommitPage)
	for page := 1; page <= pages; page++ {
		path := fmt.Sprintf("%s/commits?per_page=%d&page=%d", workPullPath(repo, p.Number), workCommitPage, page)
		var batch []workCommit
		header, err := c.workGet(ctx, path, &batch)
		if err != nil {
			return nil, err
		}
		last, err := ListLastPage(strings.Join(header.Values("Link"), ","))
		if err != nil || batch == nil || len(batch) != min(workCommitPage, stamp.count-len(seen)) ||
			page < pages && last != pages || page == pages && last != 1 && last != pages {
			return nil, errWorkData
		}
		for _, row := range batch {
			entry, err := evidence(row)
			if err != nil || seen[row.SHA] {
				return nil, errWorkData
			}
			seen[row.SHA] = true
			info := all[row.SHA]
			if info.uses > 0 && info.evidence != entry {
				return nil, errWorkChanged
			}
			info.evidence = entry
			info.uses++
			if p.State == workMerged {
				info.merged = true
			} else {
				info.unmerged = true
			}
			all[row.SHA] = info
			counts.add(entry, account)
		}
	}
	if counts.Unique != stamp.count || stamp.count > 0 && !seen[stamp.head] {
		return nil, errWorkChanged
	}
	return counts, nil
}

func (c Request) auditWork(ctx context.Context, repo string, rows []workPull, account int64) (*commitAudit, error) {
	if len(rows) > maxAuditPulls {
		return nil, errWorkAuditSize
	}
	snapshots := make([]branchStamp, len(rows))
	all := contributions{}
	for i, p := range rows {
		s, err := c.verifyWorkBranch(ctx, repo, p, account)
		if err != nil {
			return nil, err
		}
		snapshots[i] = s
		rows[i].Commits, err = c.auditBranch(ctx, repo, p, s, all, account)
		if err != nil {
			return nil, err
		}
	}
	// Revisit earlier pulls too. A change while a later branch was being
	// paged would otherwise produce apparently consistent mixed totals.
	for i, p := range rows {
		current, err := c.verifyWorkBranch(ctx, repo, p, account)
		if err != nil {
			return nil, err
		}
		if current != snapshots[i] {
			return nil, errWorkChanged
		}
	}
	result := &commitAudit{}
	for _, info := range all {
		result.add(info.evidence, account)
		result.Appearances += info.uses
		if info.uses > 1 {
			result.Shared++
		}
		if info.merged {
			result.InMerged++
		} else {
			result.OnlyUnmerged++
		}
		if info.merged && info.unmerged {
			result.InBoth++
		}
	}
	return result, nil
}
