package readtools

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

const PullScopeTool = "github_pull_scope"

var (
	errScopeArgs    = errors.New("choose one repository and pull request, with the matching revision for a continuation")
	errScopeChanged = errors.New("the account, pull request or comparison changed, request the first page again")
	errScopeData    = errors.New("GitHub returned inconsistent pull request scope data")
	errScopeRead    = errors.New("GitHub could not verify both sides of this pull request")
)

type scopeQuery struct {
	repo           string
	number, offset int
	revision       string
}

func parseScope(raw json.RawMessage, validRepo func(string) bool) (scopeQuery, error) {
	var q scopeQuery
	fields := map[string]any{"repo": &q.repo, "number": &q.number, "offset": &q.offset, "revision": &q.revision}
	if !decodeReadFields(raw, 2048, fields) || !validRepo(q.repo) || len(q.repo) > 256 || q.number < 1 || q.number > 2147483647 ||
		q.offset < 0 || q.offset >= compareFileLimit {
		return scopeQuery{}, errScopeArgs
	}
	if q.offset != 0 || fields["revision"] == nil {
		if _, err := hex.DecodeString(q.revision); err != nil || len(q.revision) != 64 || strings.ToLower(q.revision) != q.revision {
			return scopeQuery{}, errScopeArgs
		}
	}
	return q, nil
}

type scopeCounts struct {
	Files     int   `json:"files"`
	Additions int64 `json:"additions"`
	Deletions int64 `json:"deletions"`
}

type pullScope struct {
	ID           string       `json:"id"`
	Repo         string       `json:"repo"`
	Number       int          `json:"number"`
	State        string       `json:"state"`
	BaseRef      string       `json:"base_branch"`
	ReportedBase string       `json:"reported_base"`
	Head         string       `json:"head"`
	Reported     scopeCounts  `json:"reported"`
	Scope        string       `json:"scope"`
	Base         string       `json:"comparison_base"`
	Tip          string       `json:"comparison_tip"`
	Relation     string       `json:"relation"`
	Common       string       `json:"merge_base"`
	Ahead        int          `json:"ahead"`
	Behind       int          `json:"behind"`
	CommitLines  *scopeLines  `json:"integration_commit_lines,omitempty"`
	Changes      reviewFiles  `json:"changes"`
	Comparison   string       `json:"count_comparison"`
	Delta        *scopeCounts `json:"observed_minus_reported,omitempty"`
	Revision     string       `json:"revision"`
}

func (r pullScope) text() string { b, _ := json.Marshal(r); return string(b) }
func (r pullScope) data() any    { return r }

// Keep the mutable pull fields separate from immutable evidence. The
// speculative merge_commit_sha of an open pull is deliberately ignored.
type scopeSnapshot struct {
	id                                             int64
	branch, reportedBase, head, state, integration string
	totals                                         scopeCounts
}

func validScopeRef(ref string) bool {
	if len(ref) > 256 || !safeFileName(ref) || strings.ContainsAny(ref, " ~^:?*[\\") ||
		strings.Contains(ref, "..") || strings.Contains(ref, "@{") || strings.HasSuffix(ref, ".") {
		return false
	}
	for part := range strings.SplitSeq(ref, "/") {
		if strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

func (c Request) scopeRead(ctx context.Context, path string, out any) error {
	if _, err := c.reviewGET(ctx, path, out); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errScopeRead
	}
	return nil
}

func (c Request) scopeSnapshot(ctx context.Context, q scopeQuery) (scopeSnapshot, error) {
	var pull struct {
		ID     int64        `json:"id"`
		Number int          `json:"number"`
		State  string       `json:"state"`
		Draft  *bool        `json:"draft"`
		Merged *bool        `json:"merged"`
		Merge  string       `json:"merge_commit_sha"`
		Head   reviewCommit `json:"head"`
		Base   struct {
			Ref  string `json:"ref"`
			SHA  string `json:"sha"`
			Repo struct {
				FullName string `json:"full_name"`
			} `json:"repo"`
		} `json:"base"`
		Files   *int   `json:"changed_files"`
		Added   *int64 `json:"additions"`
		Removed *int64 `json:"deletions"`
	}
	if err := c.scopeRead(ctx, fmt.Sprintf("/repos/%s/pulls/%d", q.repo, q.number), &pull); err != nil {
		return scopeSnapshot{}, err
	}
	if pull.ID <= 0 || pull.Number != q.number || !strings.EqualFold(pull.Base.Repo.FullName, q.repo) ||
		!fullCommit(pull.Base.SHA) || !fullCommit(pull.Head.SHA) || !validScopeRef(pull.Base.Ref) ||
		pull.Files == nil || *pull.Files < 0 || pull.Added == nil || *pull.Added < 0 || pull.Removed == nil || *pull.Removed < 0 ||
		pull.Draft == nil || pull.Merged == nil || (pull.State != "open" && pull.State != "closed") {
		return scopeSnapshot{}, errScopeData
	}
	p := scopeSnapshot{id: pull.ID, branch: pull.Base.Ref, reportedBase: pull.Base.SHA, head: pull.Head.SHA, state: pull.State,
		totals: scopeCounts{Files: *pull.Files, Additions: *pull.Added, Deletions: *pull.Removed}}
	switch {
	case *pull.Merged:
		if pull.State != "closed" || !fullCommit(pull.Merge) {
			return scopeSnapshot{}, errScopeData
		}
		p.state, p.integration = "merged", pull.Merge
	case pull.State == "open" && *pull.Draft:
		p.state = "draft"
	}
	return p, nil
}

// Resolve a named branch, not a similarly named tag or a prefix match.
// Encode its path segments independently and verify the returned full ref.
func (c Request) scopeBranch(ctx context.Context, repo, branch string) (string, error) {
	segments := strings.Split(branch, "/")
	for i := range segments {
		segments[i] = url.PathEscape(segments[i])
	}
	path := "/repos/" + repo + "/git/ref/heads/" + strings.Join(segments, "/")
	var ref struct {
		Ref    string `json:"ref"`
		Object struct {
			Type string `json:"type"`
			SHA  string `json:"sha"`
		} `json:"object"`
	}
	if err := c.scopeRead(ctx, path, &ref); err != nil {
		return "", err
	}
	if ref.Ref != "refs/heads/"+branch || ref.Object.Type != "commit" || !fullCommit(ref.Object.SHA) {
		return "", errScopeData
	}
	return ref.Object.SHA, nil
}

func (c Request) pullScope(ctx context.Context, raw json.RawMessage, validRepo func(string) bool) (answer, error) {
	q, err := parseScope(raw, validRepo)
	if err != nil {
		return nil, err
	}
	who, err := c.reviewer(ctx)
	if err != nil {
		return nil, err
	}
	p, err := c.scopeSnapshot(ctx, q)
	if err != nil {
		return nil, err
	}
	r := pullScope{ID: ThreadID(q.repo, q.number), Repo: q.repo, Number: q.number, State: p.state, BaseRef: p.branch,
		ReportedBase: p.reportedBase, Head: p.head, Reported: p.totals}
	if p.integration != "" {
		if err := c.scopeIntegration(ctx, &r, p.integration); err != nil {
			return nil, err
		}
	} else {
		r.Scope, r.Tip = "current_base", p.head
		r.Base, err = c.scopeBranch(ctx, q.repo, p.branch)
		if err != nil {
			return nil, err
		}
	}
	if err := c.scopeCompare(ctx, q, &r, who, p.id); err != nil {
		return nil, err
	}
	if r.Scope == "current_base" {
		latest, err := c.scopeBranch(ctx, q.repo, p.branch)
		if err != nil {
			return nil, err
		}
		if latest != r.Base {
			return nil, errScopeChanged
		}
	}
	last, err := c.scopeSnapshot(ctx, q)
	if err != nil {
		return nil, err
	}
	if last != p {
		return nil, errScopeChanged
	}
	owner, err := c.reviewer(ctx)
	if err != nil {
		return nil, err
	}
	if owner != who {
		return nil, errScopeChanged
	}
	return r, nil
}
