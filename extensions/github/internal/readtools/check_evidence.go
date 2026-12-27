package readtools

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxCheckPages  = 3
	checkPageSize  = 100
	maxCheckSource = maxCheckPages * checkPageSize
)

var (
	errCheckData    = errors.New("GitHub returned incomplete or inconsistent check data")
	errCheckLimit   = errors.New("the commit has more than 300 check runs or status contexts")
	errCheckChanged = errors.New("the viewer, pull request, target or checks changed, start a new comparison")
	errCheckRead    = errors.New("GitHub could not read both sets of checks and commit statuses")
)

// Deliberately omit run output, annotations, URLs and status descriptions.
// The existing github_checks tool remains the separate route for logs.
type checkBatch struct {
	Total      *int   `json:"total_count"`
	SHA        string `json:"sha"`
	Repository struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
	Runs []struct {
		ID         int64  `json:"id"`
		Head       string `json:"head_sha"`
		Name       string `json:"name"`
		Status     string `json:"status"`
		Conclusion string `json:"conclusion"`
		App        *struct {
			ID int64 `json:"id"`
		} `json:"app"`
	} `json:"check_runs"`
	Statuses []struct {
		ID      int64  `json:"id"`
		Context string `json:"context"`
		State   string `json:"state"`
	} `json:"statuses"`
}

func checkLabel(s string, limit int) bool {
	if len(s) > limit || strings.TrimSpace(s) == "" || !utf8.ValidString(s) {
		return false
	}
	return strings.IndexFunc(s, func(r rune) bool {
		return r == utf8.RuneError || unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp)
	}) < 0
}

func (p checkBatch) project(repo, sha string, runs bool) ([]observedCheck, error) {
	var list []observedCheck
	if runs {
		if p.Runs == nil || p.Statuses != nil {
			return nil, errCheckData
		}
		for _, r := range p.Runs {
			if r.ID <= 0 || r.Head != sha || !checkLabel(r.Name, 2048) || !checkLabel(r.Status, 48) ||
				(r.Conclusion != "" && !checkLabel(r.Conclusion, 48)) || (r.Status == "completed") != (r.Conclusion != "") {
				return nil, errCheckData
			}
			record := observedCheck{Source: "check_run", Name: r.Name, ID: r.ID, Status: r.Status, Conclusion: r.Conclusion}
			if r.App != nil {
				if r.App.ID <= 0 {
					return nil, errCheckData
				}
				record.Publisher = r.App.ID
			}
			list = append(list, record)
		}
	} else {
		if p.Statuses == nil || p.Runs != nil || p.SHA != sha || !strings.EqualFold(p.Repository.FullName, repo) {
			return nil, errCheckData
		}
		for _, s := range p.Statuses {
			if s.ID <= 0 || !checkLabel(s.Context, 2048) || !checkLabel(s.State, 48) {
				return nil, errCheckData
			}
			list = append(list, observedCheck{Source: "commit_status", Name: s.Context, ID: s.ID, Status: s.State})
		}
	}
	return list, nil
}

// The endpoint and every page number are constructed locally. Only use
// a Link header to check page counts, never as a destination.
func (c Request) checkSource(ctx context.Context, repo, sha string, runs bool) ([]observedCheck, error) {
	endpoint := "status?"
	if runs {
		endpoint = "check-runs?filter=latest&"
	}
	ids := map[int64]bool{}
	contexts := map[string]bool{}
	var all []observedCheck
	total := -1
	for page := 1; page <= maxCheckPages; page++ {
		path := fmt.Sprintf("/repos/%s/commits/%s/%sper_page=%d&page=%d", repo, sha, endpoint, checkPageSize, page)
		var batch checkBatch
		h, err := c.reviewGET(ctx, path, &batch)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, errCheckRead
		}
		if batch.Total == nil || *batch.Total < 0 {
			return nil, errCheckData
		}
		if *batch.Total > maxCheckSource {
			return nil, errCheckLimit
		}
		if total >= 0 && *batch.Total != total {
			return nil, errCheckChanged
		}
		total = *batch.Total
		if link := strings.Join(h.Values("Link"), ","); link != "" {
			last, err := ListLastPage(link)
			pages := max(1, (total+checkPageSize-1)/checkPageSize)
			if err != nil || last > pages || page < pages && last != pages {
				return nil, errCheckData
			}
		}
		size := min(checkPageSize, total-len(all))
		if runs && len(batch.Runs) != size || !runs && len(batch.Statuses) != size {
			return nil, errCheckData
		}
		list, err := batch.project(repo, sha, runs)
		if err != nil {
			return nil, err
		}
		for _, item := range list {
			if ids[item.ID] {
				return nil, errCheckData
			}
			ids[item.ID] = true
			if !runs {
				k := item.key().name
				if contexts[k] {
					return nil, errCheckData
				}
				contexts[k] = true
			}
		}
		all = append(all, list...)
		if len(all) == total {
			slices.SortFunc(all, func(a, b observedCheck) int { return cmp.Compare(a.ID, b.ID) })
			return all, nil
		}
	}
	return nil, errCheckLimit
}

func (c Request) checksAt(ctx context.Context, repo, sha string) ([]observedCheck, error) {
	runs, err := c.checkSource(ctx, repo, sha, true)
	if err != nil {
		return nil, err
	}
	statuses, err := c.checkSource(ctx, repo, sha, false)
	if err != nil {
		return nil, err
	}
	return append(runs, statuses...), nil
}
