package prfacts

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

// Getter decodes a GitHub API path into out.
type Getter func(ctx context.Context, path string, out any) error

// SubmittedReview holds the latest qualifying current-head review submission timestamp and state.
type SubmittedReview struct {
	id          int64
	state       string
	submittedAt time.Time
}

func (r SubmittedReview) ID() int64              { return r.id }
func (r SubmittedReview) State() string          { return r.state }
func (r SubmittedReview) SubmittedAt() time.Time { return r.submittedAt }

// ActionableReview holds the latest active changes-requested review on the PR head.
type ActionableReview struct {
	id          int64
	author      string
	state       string
	body        string
	url         string
	submittedAt time.Time
}

func (r ActionableReview) ID() int64              { return r.id }
func (r ActionableReview) Author() string         { return r.author }
func (r ActionableReview) State() string          { return r.state }
func (r ActionableReview) Body() string           { return r.body }
func (r ActionableReview) URL() string            { return r.url }
func (r ActionableReview) SubmittedAt() time.Time { return r.submittedAt }

// FailingCheck summarizes current-head failing CI checks for Agent routing.
type FailingCheck struct {
	id         int64
	name       string
	conclusion string
	url        string
	summary    string
	count      int
	digest     string
}

func (f FailingCheck) ID() int64          { return f.id }
func (f FailingCheck) Name() string       { return f.name }
func (f FailingCheck) Conclusion() string { return f.conclusion }
func (f FailingCheck) URL() string        { return f.url }
func (f FailingCheck) Summary() string    { return f.summary }
func (f FailingCheck) Count() int         { return f.count }
func (f FailingCheck) Digest() string     { return f.digest }

// CommentReview captures one COMMENTED review row when feedback inspection is requested.
type CommentReview struct {
	id                int64
	body              string
	htmlURL           string
	authorAssociation string
	userLogin         string
	userType          string
	at                time.Time
	commitID          string
}

func (c CommentReview) ID() int64                 { return c.id }
func (c CommentReview) Body() string              { return c.body }
func (c CommentReview) HTMLURL() string           { return c.htmlURL }
func (c CommentReview) AuthorAssociation() string { return c.authorAssociation }
func (c CommentReview) UserLogin() string         { return c.userLogin }
func (c CommentReview) UserType() string          { return c.userType }
func (c CommentReview) At() time.Time             { return c.at }
func (c CommentReview) CommitID() string          { return c.commitID }

// GitHubFeedback holds auxiliary feedback paths and commented reviews from a GitHub PR read.
type GitHubFeedback struct {
	pullPath      string
	commentsPath  string
	author        string
	viewer        string
	viewerChecked bool
	reviews       []CommentReview
}

func (f GitHubFeedback) PullPath() string         { return f.pullPath }
func (f GitHubFeedback) CommentsPath() string     { return f.commentsPath }
func (f GitHubFeedback) Author() string           { return f.author }
func (f GitHubFeedback) Viewer() string           { return f.viewer }
func (f GitHubFeedback) ViewerChecked() bool      { return f.viewerChecked }
func (f GitHubFeedback) Reviews() []CommentReview { return f.reviews }

// GitHubPRStatus holds the decoded GitHub PR status, reviews, and check summary.
type GitHubPRStatus struct {
	title               string
	headOID             string
	mergeProof          *taskworkspace.MergeProof
	baseOID             string
	state               string
	draft               bool
	own                 bool
	review              string
	changesRequestedAt  *time.Time
	mergedAt            *time.Time
	checks              string
	conflicts           bool
	terminalAt          time.Time
	currentHeadReviewed *bool
	submittedReview     SubmittedReview
	actionableReview    ActionableReview
	failingCheck        FailingCheck
}

func (s GitHubPRStatus) Title() string                         { return s.title }
func (s GitHubPRStatus) HeadOID() string                       { return s.headOID }
func (s GitHubPRStatus) MergeProof() *taskworkspace.MergeProof { return s.mergeProof }
func (s GitHubPRStatus) BaseOID() string                       { return s.baseOID }
func (s GitHubPRStatus) State() string                         { return s.state }
func (s GitHubPRStatus) Draft() bool                           { return s.draft }
func (s GitHubPRStatus) Own() bool                             { return s.own }
func (s GitHubPRStatus) Review() string                        { return s.review }
func (s GitHubPRStatus) ChangesRequestedAt() *time.Time        { return s.changesRequestedAt }
func (s GitHubPRStatus) MergedAt() *time.Time                  { return s.mergedAt }
func (s GitHubPRStatus) Checks() string                        { return s.checks }
func (s GitHubPRStatus) Conflicts() bool                       { return s.conflicts }
func (s GitHubPRStatus) TerminalAt() time.Time                 { return s.terminalAt }
func (s GitHubPRStatus) CurrentHeadReviewed() *bool            { return s.currentHeadReviewed }
func (s GitHubPRStatus) SubmittedReview() SubmittedReview      { return s.submittedReview }
func (s GitHubPRStatus) ActionableReview() ActionableReview    { return s.actionableReview }
func (s GitHubPRStatus) FailingCheck() FailingCheck            { return s.failingCheck }

// ReadPages reads all pages of a GitHub list endpoint (100 items per page, up to 100 pages).
func ReadPages[T any](ctx context.Context, get Getter, path string) ([]T, error) {
	const pageSize = 100
	const maxPages = 100
	first := fmt.Sprintf("%s?per_page=%d", path, pageSize)
	var all []T
	for page := 1; page <= maxPages; page++ {
		request := first
		if page > 1 {
			request += "&page=" + strconv.Itoa(page)
		}
		var rows []T
		if err := get(ctx, request, &rows); err != nil {
			return nil, fmt.Errorf("%s page %d: %w", path, page, err)
		}
		if rows == nil {
			return nil, fmt.Errorf("%s page %d: expected a list", path, page)
		}
		all = append(all, rows...)
		if len(rows) < pageSize {
			return all, nil
		}
	}
	return nil, fmt.Errorf("%s: pagination exceeded %d pages", path, maxPages)
}

type githubReviewRow struct {
	ID                int64  `json:"id"`
	Body              string `json:"body"`
	HTMLURL           string `json:"html_url"`
	AuthorAssociation string `json:"author_association"`
	User              struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"user"`
	State       string    `json:"state"`
	CommitID    string    `json:"commit_id"`
	SubmittedAt time.Time `json:"submitted_at"`
}

// ReadGitHubPRStatus fetches a pull request, its paginated reviews, commit statuses, and check runs.
func ReadGitHubPRStatus(ctx context.Context, get Getter, repo string, number int, wantFeedback bool) (GitHubPRStatus, GitHubFeedback, error) {
	path := fmt.Sprintf("/repos/%s/pulls/%d", repo, number)
	var pr struct {
		Number         int       `json:"number"`
		Title          string    `json:"title"`
		State          string    `json:"state"`
		Draft          bool      `json:"draft"`
		Merged         bool      `json:"merged"`
		MergedAt       time.Time `json:"merged_at"`
		MergeCommitSHA string    `json:"merge_commit_sha"`
		ClosedAt       time.Time `json:"closed_at"`
		Mergeable      *bool     `json:"mergeable"`
		MergeableState string    `json:"mergeable_state"`
		Head           struct {
			SHA string `json:"sha"`
		} `json:"head"`
		Base struct {
			SHA  string `json:"sha"`
			Repo struct {
				FullName string `json:"full_name"`
			} `json:"repo"`
		} `json:"base"`
		User struct {
			Login string `json:"login"`
		} `json:"user"`
		Reviewers []any `json:"requested_reviewers"`
		Teams     []any `json:"requested_teams"`
	}
	if err := get(ctx, path, &pr); err != nil {
		return GitHubPRStatus{}, GitHubFeedback{}, err
	}
	out := GitHubPRStatus{
		title:     pr.Title,
		headOID:   pr.Head.SHA,
		baseOID:   pr.Base.SHA,
		state:     pr.State,
		draft:     pr.Draft,
		review:    "pending",
		checks:    "none",
		conflicts: pr.MergeableState == "dirty" || pr.Mergeable != nil && !*pr.Mergeable,
	}
	if pr.Merged {
		out.state = "merged"
		out.terminalAt = pr.MergedAt
		if !pr.MergedAt.IsZero() {
			at := pr.MergedAt.UTC()
			out.mergedAt = &at
			if pr.Number == number && strings.EqualFold(pr.Base.Repo.FullName, repo) {
				id, link, err := repositorywire.ParseTaskLink(fmt.Sprintf("https://github.com/%s/pull/%d", repo, number))
				proof := taskworkspace.MergeProof{Repository: id, PRURL: link.CanonicalURL, HeadOID: repositorywire.CommitOID(pr.Head.SHA), ResultOID: repositorywire.CommitOID(pr.MergeCommitSHA), MergedAt: at}
				if err == nil && proof.Valid() {
					out.mergeProof = &proof
				}
			}
		}
	} else if pr.State == "closed" {
		out.terminalAt = pr.ClosedAt
	}
	if out.state != "open" {
		return out, GitHubFeedback{}, nil
	}
	viewerChecked := (out.draft || out.conflicts) && pr.User.Login != ""
	viewer := ""
	if viewerChecked {
		var u struct {
			Login string `json:"login"`
		}
		if err := get(ctx, "/user", &u); err == nil {
			viewer = strings.TrimSpace(u.Login)
		}
		out.own = viewer != "" && strings.EqualFold(viewer, pr.User.Login)
	}
	if pr.Head.SHA == "" {
		return GitHubPRStatus{}, GitHubFeedback{}, fmt.Errorf("PR has no head commit")
	}
	reviews, err := ReadPages[githubReviewRow](ctx, get, path+"/reviews")
	if err != nil {
		return GitHubPRStatus{}, GitHubFeedback{}, err
	}
	currentHeadReviewed := false
	out.currentHeadReviewed = &currentHeadReviewed
	latest := map[string]githubReviewRow{}
	for _, r := range reviews {
		switch r.State {
		case "APPROVED", "CHANGES_REQUESTED", "COMMENTED":
			if r.ID > 0 && r.User.Login != "" && !strings.EqualFold(r.User.Login, pr.User.Login) &&
				r.User.Type != "Bot" && r.CommitID == pr.Head.SHA && !r.SubmittedAt.IsZero() {
				currentHeadReviewed = true
			}
			if r.ID > 0 && r.User.Login != "" && r.CommitID == pr.Head.SHA && !r.SubmittedAt.IsZero() &&
				(r.SubmittedAt.After(out.submittedReview.submittedAt) ||
					r.SubmittedAt.Equal(out.submittedReview.submittedAt) && r.ID > out.submittedReview.id) {
				out.submittedReview = SubmittedReview{id: r.ID, state: r.State, submittedAt: r.SubmittedAt.UTC()}
			}
		}
		switch r.State {
		case "APPROVED", "CHANGES_REQUESTED", "DISMISSED":
			latest[r.User.Login] = r
		}
	}
	for _, r := range latest {
		if r.State == "APPROVED" {
			out.review = "approved"
		}
	}
	for _, r := range latest {
		if r.State == "CHANGES_REQUESTED" {
			out.review = "changes_requested"
			if strings.TrimSpace(r.User.Login) != "" && r.CommitID == pr.Head.SHA && !r.SubmittedAt.IsZero() &&
				(out.changesRequestedAt == nil || r.SubmittedAt.After(*out.changesRequestedAt) ||
					r.SubmittedAt.Equal(*out.changesRequestedAt) && r.ID > out.actionableReview.id) {
				at := r.SubmittedAt.UTC()
				out.changesRequestedAt = &at
				out.actionableReview = ActionableReview{
					id:          r.ID,
					author:      strings.TrimSpace(r.User.Login),
					state:       r.State,
					body:        strings.TrimSpace(r.Body),
					url:         strings.TrimSpace(r.HTMLURL),
					submittedAt: at,
				}
			}
		}
	}
	if out.review != "changes_requested" && len(pr.Reviewers)+len(pr.Teams) > 0 {
		out.review = "required"
	}
	checks, failing, err := readGitHubChecks(ctx, get, fmt.Sprintf("/repos/%s/commits/%s", repo, pr.Head.SHA))
	if err != nil {
		return GitHubPRStatus{}, GitHubFeedback{}, err
	}
	out.checks = checks
	out.failingCheck = failing
	var fb GitHubFeedback
	if wantFeedback {
		fb = GitHubFeedback{
			pullPath:      path,
			commentsPath:  fmt.Sprintf("/repos/%s/issues/%d/comments", repo, number),
			author:        pr.User.Login,
			viewer:        viewer,
			viewerChecked: viewerChecked,
		}
		for _, r := range reviews {
			if r.State == "COMMENTED" {
				fb.reviews = append(fb.reviews, CommentReview{
					id: r.ID, body: r.Body, htmlURL: r.HTMLURL, authorAssociation: r.AuthorAssociation,
					userLogin: r.User.Login, userType: r.User.Type, at: r.SubmittedAt, commitID: r.CommitID,
				})
			}
		}
	}
	return out, fb, nil
}

func readGitHubChecks(ctx context.Context, get Getter, commit string) (string, FailingCheck, error) {
	var status struct {
		State    string `json:"state"`
		Total    int    `json:"total_count"`
		Statuses []struct {
			ID          int64  `json:"id"`
			Context     string `json:"context"`
			State       string `json:"state"`
			Description string `json:"description"`
			TargetURL   string `json:"target_url"`
		} `json:"statuses"`
	}
	if err := get(ctx, commit+"/status", &status); err != nil {
		return "", FailingCheck{}, err
	}
	type failedCheckItem struct {
		id         int64
		name       string
		conclusion string
		url        string
		summary    string
	}
	checks := "none"
	var failedItems []failedCheckItem
	if status.Total > 0 {
		checks = CheckState(status.State)
		for _, st := range status.Statuses {
			if CheckState(st.State) != "failure" {
				continue
			}
			name := strings.TrimSpace(st.Context)
			if st.ID == 0 && name == "" {
				continue
			}
			failedItems = append(failedItems, failedCheckItem{
				id: st.ID, name: name, conclusion: strings.ToLower(strings.TrimSpace(st.State)),
				url: strings.TrimSpace(st.TargetURL), summary: strings.TrimSpace(st.Description),
			})
		}
	}
	type checkRun struct {
		ID         int64  `json:"id"`
		Name       string `json:"name"`
		Status     string `json:"status"`
		Conclusion string `json:"conclusion"`
		DetailsURL string `json:"details_url"`
		HTMLURL    string `json:"html_url"`
		Output     struct {
			Title   string `json:"title"`
			Summary string `json:"summary"`
		} `json:"output"`
	}
	type checkRunsPage struct {
		Total int        `json:"total_count"`
		Runs  []checkRun `json:"check_runs"`
	}
	const maxCheckRunPages = 10
	var firstChecks checkRunsPage
	if err := get(ctx, commit+"/check-runs?per_page=100&filter=latest", &firstChecks); err != nil {
		return "", FailingCheck{}, err
	}
	totalChecks := firstChecks.Total
	allRuns := make([]checkRun, 0, len(firstChecks.Runs))
	seenRunID := make(map[int64]bool, len(firstChecks.Runs))
	appendRuns := func(runs []checkRun) {
		for _, run := range runs {
			if run.ID > 0 {
				if seenRunID[run.ID] {
					continue
				}
				seenRunID[run.ID] = true
			}
			allRuns = append(allRuns, run)
		}
	}
	appendRuns(firstChecks.Runs)
	for page := 2; totalChecks > len(allRuns) && len(firstChecks.Runs) > 0 && page <= maxCheckRunPages; page++ {
		var next checkRunsPage
		if err := get(ctx, fmt.Sprintf("%s/check-runs?per_page=100&filter=latest&page=%d", commit, page), &next); err != nil {
			return "", FailingCheck{}, err
		}
		if next.Total > totalChecks {
			totalChecks = next.Total
		}
		if len(next.Runs) == 0 {
			break
		}
		before := len(allRuns)
		appendRuns(next.Runs)
		if len(allRuns) == before {
			break
		}
	}
	checksTruncated := totalChecks > len(allRuns) || (len(status.Statuses) > 0 && status.Total > len(status.Statuses))
	if totalChecks > len(allRuns) {
		checks = JoinCheckState(checks, "pending")
	}
	for _, run := range allRuns {
		state := "pending"
		if run.Status == "completed" {
			state = CheckState(run.Conclusion)
		}
		checks = JoinCheckState(checks, state)
		if state == "failure" {
			name := strings.TrimSpace(run.Name)
			if run.ID == 0 && name == "" {
				continue
			}
			failedItems = append(failedItems, failedCheckItem{
				id: run.ID, name: name, conclusion: strings.ToLower(strings.TrimSpace(run.Conclusion)),
				url:     cmp.Or(strings.TrimSpace(run.HTMLURL), strings.TrimSpace(run.DetailsURL)),
				summary: cmp.Or(strings.TrimSpace(run.Output.Title), strings.TrimSpace(run.Output.Summary)),
			})
		}
	}
	var failing FailingCheck
	if len(failedItems) > 0 {
		sort.Slice(failedItems, func(i, j int) bool {
			li, lj := strings.ToLower(failedItems[i].name), strings.ToLower(failedItems[j].name)
			if li != lj {
				return li < lj
			}
			if failedItems[i].name != failedItems[j].name {
				return failedItems[i].name < failedItems[j].name
			}
			return failedItems[i].id < failedItems[j].id
		})
		var names, digest []string
		for _, item := range failedItems {
			if item.name != "" && !slices.Contains(names, item.name) && len(names) < 3 {
				names = append(names, item.name)
			}
			if key := NormalizedFailingCheckIdentity(item.name, item.id); key != "" && !slices.Contains(digest, key) {
				digest = append(digest, key)
			}
		}
		sort.Strings(digest)
		digestStr := strings.Join(digest, ",")
		if checksTruncated {
			digestStr = "truncated"
		}
		failing = FailingCheck{
			id:         failedItems[0].id,
			name:       strings.Join(names, ", "),
			conclusion: failedItems[0].conclusion,
			url:        failedItems[0].url,
			summary:    failedItems[0].summary,
			count:      len(failedItems),
			digest:     digestStr,
		}
	}
	return checks, failing, nil
}

// NormalizedFailingCheckIdentity normalizes a failing check's name or falls back to its numeric ID.
func NormalizedFailingCheckIdentity(name string, id int64) string {
	if norm := strings.ToLower(strings.Join(strings.Fields(name), " ")); norm != "" {
		return norm
	}
	if id > 0 {
		return "id:" + strconv.FormatInt(id, 10)
	}
	return ""
}

// CheckState collapses GitHub status/conclusion strings to success, failure, or pending.
func CheckState(state string) string {
	switch strings.ToLower(state) {
	case "success", "neutral", "skipped":
		return "success"
	case "failure", "error", "cancelled", "timed_out", "action_required", "startup_failure", "stale":
		return "failure"
	default:
		return "pending"
	}
}

// JoinCheckState merges two check states by severity (failure > pending > success > none).
func JoinCheckState(a, b string) string {
	for _, state := range []string{"failure", "pending", "success"} {
		if a == state || b == state {
			return state
		}
	}
	return "none"
}
