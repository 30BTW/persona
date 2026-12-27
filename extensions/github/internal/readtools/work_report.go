package readtools

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	WorkReportTool = "github_work_report"
	maxWorkDays    = 93
	maxWorkPulls   = 100
	maxAuditPulls  = 8
)

var (
	errWorkInput   = errors.New("choose one repository and an inclusive UTC date range of 1 to 93 days")
	errWorkData    = errors.New("GitHub returned incomplete or inconsistent contribution data")
	errWorkRead    = errors.New("GitHub could not verify the contribution report")
	errWorkSize    = errors.New("choose a shorter interval covering at most 100 pull requests")
	errWorkChanged = errors.New("the account or pull requests changed during the read, request another report")
)

type workQuery struct {
	repo, from, through string
	audit               bool
	start, end          time.Time
}

// decodeReadFields consumes known keys exactly once. The remaining map
// distinguishes absent optional arguments from explicit zero values.
func decodeReadFields(raw json.RawMessage, limit int, fields map[string]any) bool {
	if len(raw) == 0 || len(raw) > limit || !utf8.Valid(raw) {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if token, err := dec.Token(); err != nil || token != json.Delim('{') {
		return false
	}
	for dec.More() {
		token, err := dec.Token()
		key, ok := token.(string)
		var v json.RawMessage
		if err != nil || !ok || fields[key] == nil || dec.Decode(&v) != nil || bytes.Equal(v, []byte("null")) ||
			json.Unmarshal(v, fields[key]) != nil {
			return false
		}
		delete(fields, key)
	}
	if token, err := dec.Token(); err != nil || token != json.Delim('}') {
		return false
	}
	if _, err := dec.Token(); err != io.EOF {
		return false
	}
	return true
}

func parseWorkQuery(raw json.RawMessage, validRepo func(string) bool) (workQuery, error) {
	var q workQuery
	fields := map[string]any{"repo": &q.repo, "from": &q.from, "through": &q.through, "audit_commits": &q.audit}
	if !decodeReadFields(raw, 2048, fields) {
		return workQuery{}, errWorkInput
	}
	first, err := time.Parse(time.DateOnly, q.from)
	last, other := time.Parse(time.DateOnly, q.through)
	if err != nil || other != nil || first.Year() < 1 || last.Before(first) || !last.Before(first.AddDate(0, 0, maxWorkDays)) ||
		len(q.repo) > 256 || !validRepo(q.repo) {
		return workQuery{}, errWorkInput
	}
	q.start, q.end = first, last.AddDate(0, 0, 1)
	return q, nil
}

type workState string

const (
	workDraft  workState = "draft"
	workOpen   workState = "open"
	workMerged workState = "merged"
	workClosed workState = "closed_without_merge"
)

type workPull struct {
	Commits  *workCounts `json:"commits,omitempty"`
	Number   int         `json:"number"`
	State    workState   `json:"state"`
	Created  time.Time   `json:"opened_at"`
	MergedAt *time.Time  `json:"merged_at,omitempty"`
	issueID  int64
	updated  time.Time
}

type workReport struct {
	Commits *commitAudit `json:"commits,omitempty"`
	Repo    string       `json:"repo"`
	From    string       `json:"opened_from_utc"`
	Through string       `json:"opened_through_utc"`
	Total   int          `json:"total"`
	Drafts  int          `json:"drafts"`
	Open    int          `json:"open"`
	Merged  int          `json:"merged"`
	Closed  int          `json:"closed_without_merge"`
	Pulls   []workPull   `json:"pulls"`
}

func (r workReport) text() string {
	data, _ := json.Marshal(r)
	return string(data)
}
func (r workReport) data() any { return r }

type workSearchRow struct {
	ID      int64        `json:"id"`
	Number  int          `json:"number"`
	State   string       `json:"state"`
	Draft   *bool        `json:"draft"`
	User    reviewAuthor `json:"user"`
	Repo    string       `json:"repository_url"`
	Created time.Time    `json:"created_at"`
	Updated time.Time    `json:"updated_at"`
	Closed  *time.Time   `json:"closed_at"`
	Pull    struct {
		URL    string          `json:"url"`
		Merged json.RawMessage `json:"merged_at"`
	} `json:"pull_request"`
}

// Only compare the returned API URLs as data. All subsequent requests
// use our validated repository and the authenticated connector's host.
func (s workSearchRow) project(q workQuery, account int64) (workPull, error) {
	u, err := url.Parse(s.Repo)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		!strings.HasSuffix(strings.ToLower(u.Path), "/repos/"+strings.ToLower(q.repo)) ||
		s.Pull.URL != fmt.Sprintf("%s/pulls/%d", s.Repo, s.Number) || s.ID <= 0 || s.Number <= 0 || s.Draft == nil ||
		s.User.ID != account || s.Created.Before(q.start) || !s.Created.Before(q.end) || s.Updated.Before(s.Created) {
		return workPull{}, errWorkData
	}
	p := workPull{Number: s.Number, Created: s.Created.UTC(), issueID: s.ID, updated: s.Updated.UTC()}
	if json.Unmarshal(s.Pull.Merged, &p.MergedAt) != nil {
		return workPull{}, errWorkData
	}
	switch s.State {
	case "open":
		if s.Closed != nil || p.MergedAt != nil {
			return workPull{}, errWorkData
		}
		p.State = workOpen
		if *s.Draft {
			p.State = workDraft
		}
	case "closed":
		if s.Closed == nil || s.Closed.Before(p.Created) || s.Closed.After(s.Updated) {
			return workPull{}, errWorkData
		}
		p.State = workClosed
		if p.MergedAt != nil {
			if p.MergedAt.Before(p.Created) || p.MergedAt.After(s.Updated) {
				return workPull{}, errWorkData
			}
			stamp := p.MergedAt.UTC()
			p.MergedAt = &stamp
			p.State = workMerged
		}
	default:
		return workPull{}, errWorkData
	}
	return p, nil
}

func (c Request) workGet(ctx context.Context, path string, out any) (http.Header, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	code, headers, err := c(ctx, http.MethodGet, path, nil, out)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if code != http.StatusOK || err != nil {
		return nil, errWorkRead
	}
	return headers, nil
}

func (c Request) workAccount(ctx context.Context) (int64, error) {
	var me reviewAuthor
	if _, err := c.workGet(ctx, "/user", &me); err != nil {
		return 0, err
	}
	if me.ID <= 0 {
		return 0, errWorkData
	}
	return me.ID, nil
}

func (c Request) authoredPulls(ctx context.Context, q workQuery, account int64) ([]workPull, error) {
	var response struct {
		Total      *int            `json:"total_count"`
		Incomplete *bool           `json:"incomplete_results"`
		Items      []workSearchRow `json:"items"`
	}
	query := fmt.Sprintf("repo:%s is:pr author:@me created:%s..%s", q.repo, q.from, q.through)
	path := "/search/issues?q=" + url.QueryEscape(query) + "&sort=created&order=asc&per_page=100&page=1"
	headers, err := c.workGet(ctx, path, &response)
	if err != nil {
		return nil, err
	}
	if response.Total == nil || response.Incomplete == nil || *response.Incomplete || response.Items == nil {
		return nil, errWorkData
	}
	if *response.Total > maxWorkPulls {
		return nil, errWorkSize
	}
	pages, err := ListLastPage(strings.Join(headers.Values("Link"), ","))
	if err != nil || pages != 1 || *response.Total != len(response.Items) {
		return nil, errWorkData
	}
	seen := map[int]bool{}
	identities := map[int64]bool{}
	out := make([]workPull, 0, len(response.Items))
	for _, s := range response.Items {
		p, err := s.project(q, account)
		if err != nil || seen[p.Number] || identities[p.issueID] {
			return nil, errWorkData
		}
		seen[p.Number], identities[p.issueID] = true, true
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b workPull) int { return cmp.Or(a.Created.Compare(b.Created), cmp.Compare(a.Number, b.Number)) })
	return out, nil
}

func samePulls(a, b workPull) bool {
	return a.issueID == b.issueID && a.Number == b.Number && a.State == b.State && a.Created.Equal(b.Created) &&
		a.updated.Equal(b.updated) && (a.MergedAt == nil && b.MergedAt == nil || a.MergedAt != nil && b.MergedAt != nil && a.MergedAt.Equal(*b.MergedAt))
}

func (c Request) work(ctx context.Context, raw json.RawMessage, validRepo func(string) bool) (answer, error) {
	q, err := parseWorkQuery(raw, validRepo)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	account, err := c.workAccount(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := c.authoredPulls(ctx, q, account)
	if err != nil {
		return nil, err
	}
	report := workReport{Repo: q.repo, From: q.from, Through: q.through, Total: len(rows), Pulls: rows}
	for _, p := range rows {
		switch p.State {
		case workDraft:
			report.Drafts++
		case workOpen:
			report.Open++
		case workMerged:
			report.Merged++
		case workClosed:
			report.Closed++
		}
	}
	if q.audit {
		report.Commits, err = c.auditWork(ctx, q.repo, rows, account)
		if err != nil {
			return nil, err
		}
	}
	again, err := c.authoredPulls(ctx, q, account)
	if err != nil {
		return nil, err
	}
	if !slices.EqualFunc(rows, again, samePulls) {
		return nil, errWorkChanged
	}
	if current, err := c.workAccount(ctx); err != nil {
		return nil, err
	} else if current != account {
		return nil, errWorkChanged
	}
	return report, nil
}
