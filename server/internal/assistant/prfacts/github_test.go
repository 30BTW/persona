package prfacts_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/prfacts"
	"pgregory.net/rapid"
)

func httpGetter(srv *httptest.Server) prfacts.Getter {
	return func(ctx context.Context, path string, out any) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+path, nil)
		if err != nil {
			return err
		}
		resp, err := srv.Client().Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("status %d", resp.StatusCode)
		}
		return json.NewDecoder(resp.Body).Decode(out)
	}
}

func TestReadGitHubPRStatusBlockersAndMergeTime(t *testing.T) {
	wantMerged := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	for _, tc := range []struct {
		name, pr, reviews, statuses, runs string
		wantTitle, wantHead, wantState    string
		wantDraft, wantConflicts          bool
		wantReview, wantChecks            string
		wantMergedAt                      *time.Time
	}{
		{
			name:    "ready with review, checks and conflicts",
			pr:      `{"state":"open","draft":false,"mergeable_state":"dirty","head":{"sha":"head"},"requested_reviewers":[{}]}`,
			reviews: `[]`, statuses: `{"state":"success","total_count":1}`,
			runs:     `{"total_count":2,"check_runs":[{"status":"completed","conclusion":"failure"},{"status":"in_progress"}]}`,
			wantHead: "head", wantState: "open", wantReview: "required", wantChecks: "failure", wantConflicts: true,
		},
		{
			name: "explicitly unmergeable", pr: `{"state":"open","mergeable":false,"head":{"sha":"head"}}`,
			reviews: `[]`, statuses: `{"total_count":0}`, runs: `{"check_runs":[]}`,
			wantHead: "head", wantState: "open", wantReview: "pending", wantChecks: "none", wantConflicts: true,
		},
		{
			name: "mergeability not computed", pr: `{"state":"open","mergeable":null,"mergeable_state":"unknown","head":{"sha":"head"}}`,
			reviews: `[]`, statuses: `{"total_count":0}`, runs: `{"check_runs":[]}`,
			wantHead: "head", wantState: "open", wantReview: "pending", wantChecks: "none",
		},
		{
			name: "blocked without conflicts", pr: `{"state":"open","mergeable":true,"mergeable_state":"blocked","head":{"sha":"head"}}`,
			reviews: `[]`, statuses: `{"total_count":0}`, runs: `{"check_runs":[]}`,
			wantHead: "head", wantState: "open", wantReview: "pending", wantChecks: "none",
		},
		{
			name:     "latest review per reviewer",
			pr:       `{"state":"open","head":{"sha":"head"}}`,
			reviews:  `[{"user":{"login":"reviewer"},"state":"CHANGES_REQUESTED"},{"user":{"login":"reviewer"},"state":"APPROVED"}]`,
			statuses: `{"state":"pending","total_count":0}`,
			runs:     `{"total_count":1,"check_runs":[{"status":"completed","conclusion":"neutral"}]}`,
			wantHead: "head", wantState: "open", wantReview: "approved", wantChecks: "success",
		},
		{
			name:     "draft with requested changes",
			pr:       `{"state":"open","draft":true,"head":{"sha":"head"}}`,
			reviews:  `[{"user":{"login":"reviewer"},"state":"CHANGES_REQUESTED"}]`,
			statuses: `{"state":"pending","total_count":1}`, runs: `{"check_runs":[]}`,
			wantHead: "head", wantState: "open", wantDraft: true, wantReview: "changes_requested", wantChecks: "pending",
		},
		{
			name: "merged needs no commit endpoints", pr: `{"state":"closed","merged":true,"title":"Improve search","merged_at":"2026-03-04T13:06:07+08:00"}`,
			wantTitle: "Improve search", wantState: "merged", wantReview: "pending", wantChecks: "none", wantMergedAt: &wantMerged,
		},
		{
			name: "closed without merge", pr: `{"state":"closed","merged":false,"closed_at":"2026-03-04T13:06:08+08:00"}`,
			wantState: "closed", wantReview: "pending", wantChecks: "none",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var pullReads atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body string
				switch r.URL.RequestURI() {
				case "/repos/example/app/pulls/12":
					pullReads.Add(1)
					body = tc.pr
				case "/repos/example/app/pulls/12/reviews?per_page=100":
					body = tc.reviews
				case "/repos/example/app/commits/head/status":
					body = tc.statuses
				case "/repos/example/app/commits/head/check-runs?per_page=100&filter=latest":
					body = tc.runs
				default:
					t.Errorf("unexpected request: %s", r.URL)
					http.Error(w, "unexpected", http.StatusNotFound)
					return
				}
				_, _ = fmt.Fprint(w, body)
			}))
			defer srv.Close()
			got, _, err := prfacts.ReadGitHubPRStatus(context.Background(), httpGetter(srv), "example/app", 12, false)
			if err != nil {
				t.Fatalf("ReadGitHubPRStatus: %v", err)
			}
			if count := pullReads.Load(); count != 1 {
				t.Fatalf("read pull request %d times, want once", count)
			}
			if (got.CurrentHeadReviewed() != nil) != (tc.wantState == "open") {
				t.Fatalf("current-head review observation mismatch: %v", got.CurrentHeadReviewed())
			}
			if got.Title() != tc.wantTitle || got.HeadOID() != tc.wantHead || got.State() != tc.wantState ||
				got.Draft() != tc.wantDraft || got.Review() != tc.wantReview || got.Checks() != tc.wantChecks || got.Conflicts() != tc.wantConflicts {
				t.Fatalf("got status %+v, mismatch", got)
			}
			if (got.MergedAt() == nil) != (tc.wantMergedAt == nil) || (got.MergedAt() != nil && !got.MergedAt().Equal(*tc.wantMergedAt)) {
				t.Fatalf("merged_at = %v, want %v", got.MergedAt(), tc.wantMergedAt)
			}
		})
	}
}

func TestPRReviewWakeForgeEvidence(t *testing.T) {
	type reviewRow struct {
		State       string `json:"state"`
		CommitID    string `json:"commit_id,omitempty"`
		SubmittedAt string `json:"submitted_at,omitempty"`
		User        struct {
			Login string `json:"login,omitempty"`
		} `json:"user"`
	}
	makeReview := func(login, state, commit, at string) reviewRow {
		r := reviewRow{State: state, CommitID: commit, SubmittedAt: at}
		r.User.Login = login
		return r
	}
	marshalReviews := func(t *testing.T, rows []reviewRow) string {
		t.Helper()
		b, err := json.Marshal(rows)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	const (
		head = "abc123"
		t1   = "2026-11-17T01:02:03Z"
		t2   = "2026-11-17T02:03:04Z"
		t3   = "2026-11-17T03:04:05Z"
	)
	cases := []struct {
		name          string
		reviews       func(*testing.T) string
		secondPage    string
		wantPageError bool
		wantAt        string
		wantReview    string
	}{
		{
			name: "current head active request",
			reviews: func(t *testing.T) string {
				return marshalReviews(t, []reviewRow{makeReview("reviewer-a", "CHANGES_REQUESTED", head, t1)})
			},
			wantAt:     t1,
			wantReview: "changes_requested",
		},
		{
			name: "latest active request across reviewers",
			reviews: func(t *testing.T) string {
				return marshalReviews(t, []reviewRow{
					makeReview("reviewer-a", "CHANGES_REQUESTED", head, t1),
					makeReview("reviewer-b", "CHANGES_REQUESTED", head, t3),
					makeReview("reviewer-c", "CHANGES_REQUESTED", head, t2),
				})
			},
			wantAt:     t3,
			wantReview: "changes_requested",
		},
		{
			name: "later approval clears request",
			reviews: func(t *testing.T) string {
				return marshalReviews(t, []reviewRow{
					makeReview("reviewer-a", "CHANGES_REQUESTED", head, t1),
					makeReview("reviewer-a", "APPROVED", head, t2),
				})
			},
			wantReview: "approved",
		},
		{
			name: "later dismissal clears request",
			reviews: func(t *testing.T) string {
				return marshalReviews(t, []reviewRow{
					makeReview("reviewer-a", "CHANGES_REQUESTED", head, t1),
					makeReview("reviewer-a", "DISMISSED", head, t2),
				})
			},
			wantReview: "pending",
		},
		{
			name: "old head request has no wake time",
			reviews: func(t *testing.T) string {
				return marshalReviews(t, []reviewRow{makeReview("reviewer-a", "CHANGES_REQUESTED", "oldhead", t1)})
			},
			wantReview: "changes_requested",
		},
		{
			name: "missing commit has no wake time",
			reviews: func(t *testing.T) string {
				return marshalReviews(t, []reviewRow{makeReview("reviewer-a", "CHANGES_REQUESTED", "", t1)})
			},
			wantReview: "changes_requested",
		},
		{
			name: "missing submission time has no wake time",
			reviews: func(t *testing.T) string {
				return marshalReviews(t, []reviewRow{makeReview("reviewer-a", "CHANGES_REQUESTED", head, "")})
			},
			wantReview: "changes_requested",
		},
		{
			name: "missing login has no wake time",
			reviews: func(t *testing.T) string {
				return marshalReviews(t, []reviewRow{makeReview("", "CHANGES_REQUESTED", head, t1)})
			},
			wantReview: "changes_requested",
		},
		{
			name: "blank login has no wake time",
			reviews: func(t *testing.T) string {
				return marshalReviews(t, []reviewRow{makeReview("  \t", "CHANGES_REQUESTED", head, t1)})
			},
			wantReview: "changes_requested",
		},
		{
			name: "commented does not clear active request",
			reviews: func(t *testing.T) string {
				return marshalReviews(t, []reviewRow{
					makeReview("reviewer-a", "CHANGES_REQUESTED", head, t1),
					makeReview("reviewer-a", "COMMENTED", head, t2),
				})
			},
			wantAt:     t1,
			wantReview: "changes_requested",
		},
		{
			name: "later approval clears a request on the first page",
			reviews: func(t *testing.T) string {
				rows := make([]reviewRow, 100)
				for i := range rows {
					rows[i] = makeReview("reviewer-a", "COMMENTED", head, t1)
				}
				rows[0] = makeReview("reviewer-a", "CHANGES_REQUESTED", head, t1)
				return marshalReviews(t, rows)
			},
			secondPage: `[{"user":{"login":"reviewer-a"},"state":"APPROVED","commit_id":"abc123","submitted_at":"2026-11-17T03:04:05Z"}]`,
			wantReview: "approved",
		},
		{
			name: "incomplete list provides no verdict",
			reviews: func(t *testing.T) string {
				rows := make([]reviewRow, 100)
				rows[0] = makeReview("reviewer-a", "APPROVED", head, t1)
				return marshalReviews(t, rows)
			},
			wantPageError: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reviews := tc.reviews(t)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body string
				switch r.URL.RequestURI() {
				case "/repos/example/app/pulls/12":
					body = `{"state":"open","head":{"sha":"` + head + `"}}`
				case "/repos/example/app/pulls/12/reviews?per_page=100":
					body = reviews
				case "/repos/example/app/pulls/12/reviews?per_page=100&page=2":
					if tc.wantPageError {
						http.Error(w, "reviews unavailable", http.StatusServiceUnavailable)
						return
					}
					body = tc.secondPage
				case "/repos/example/app/commits/abc123/status":
					body = `{"state":"success","total_count":0}`
				case "/repos/example/app/commits/abc123/check-runs?per_page=100&filter=latest":
					body = `{"total_count":0,"check_runs":[]}`
				default:
					t.Errorf("unexpected request: %s", r.URL)
					http.Error(w, "unexpected", http.StatusNotFound)
					return
				}
				_, _ = fmt.Fprint(w, body)
			}))
			defer srv.Close()

			got, _, err := prfacts.ReadGitHubPRStatus(context.Background(), httpGetter(srv), "example/app", 12, false)
			if tc.wantPageError {
				if err == nil || got.Review() != "" || got.ChangesRequestedAt() != nil {
					t.Fatalf("incomplete reviews gave status %+v and error %v", got, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("ReadGitHubPRStatus: %v", err)
			}
			if got.Review() != tc.wantReview {
				t.Errorf("review label = %q, want %q", got.Review(), tc.wantReview)
			}
			if tc.wantAt == "" {
				if got.ChangesRequestedAt() != nil {
					t.Errorf("changes_requested_at unexpectedly present: %v", got.ChangesRequestedAt())
				}
				return
			}
			if got.ChangesRequestedAt() == nil {
				t.Fatalf("changes_requested_at missing")
			}
			gotAt := got.ChangesRequestedAt().UTC().Format(time.RFC3339)
			if gotAt != tc.wantAt || strings.TrimSpace(gotAt) != gotAt {
				t.Errorf("changes_requested_at = %q, want %q", gotAt, tc.wantAt)
			}
		})
	}
}

func TestReadGitHubChecksJudgesEachCheckByNewestRun(t *testing.T) {
	const head = "99311779420c"
	const gha = `"app":{"id":15368,"slug":"github-actions"},`
	const sameWorkflow = `{"total_count":6,"workflow_runs":[` +
		`{"id":50183511792,"workflow_id":453312575,"check_suite_id":135632156295},` +
		`{"id":50183507852,"workflow_id":453312575,"check_suite_id":135632146933},` +
		`{"id":50175109987,"workflow_id":453312575,"check_suite_id":135610381257},` +
		`{"id":50175107366,"workflow_id":453312575,"check_suite_id":135610374775},` +
		`{"id":1000,"workflow_id":453312575,"check_suite_id":10},` +
		`{"id":2000,"workflow_id":453312575,"check_suite_id":20}]}`
	cases := []struct {
		name            string
		pages           []string
		wantChecks      string
		wantFailingName string
		wantFailingID   int64
		wantFailingCnt  int
		wantDigest      string
		wantActionsReqs int
	}{
		{
			name: "superseded cancelled run with newer green run (newer first)",
			pages: []string{`{"total_count":4,"check_runs":[` +
				`{` + gha + `"id":154762491437,"name":"Go archguard Delta Gate","status":"completed","conclusion":"success","started_at":"2026-12-17T23:30:03Z","completed_at":"2026-12-17T23:36:29Z","check_suite":{"id":135632156295}},` +
				`{` + gha + `"id":154762314751,"name":"Python Static Delta Guards","status":"completed","conclusion":"success","started_at":"2026-12-17T23:29:43Z","completed_at":"2026-12-17T23:30:00Z","check_suite":{"id":135632156295}},` +
				`{` + gha + `"id":154762314640,"name":"Go archguard Delta Gate","status":"completed","conclusion":"cancelled","started_at":"2026-12-17T23:29:41Z","completed_at":"2026-12-17T23:29:40Z","check_suite":{"id":135632146933}},` +
				`{` + gha + `"id":154762296376,"name":"Python Static Delta Guards","status":"completed","conclusion":"cancelled","started_at":"2026-12-17T23:29:39Z","completed_at":"2026-12-17T23:29:40Z","check_suite":{"id":135632146933}}` +
				`]}`},
			wantChecks:      "success",
			wantActionsReqs: 1,
		},
		{
			name: "superseded cancelled run with newer green run (older first)",
			pages: []string{`{"total_count":2,"check_runs":[` +
				`{` + gha + `"id":154733094499,"name":"Go archguard Delta Gate","status":"completed","conclusion":"cancelled","started_at":"2026-12-17T22:39:45Z","completed_at":"2026-12-17T22:39:44Z","check_suite":{"id":135610374775}},` +
				`{` + gha + `"id":154733447326,"name":"Go archguard Delta Gate","status":"completed","conclusion":"success","started_at":"2026-12-17T22:40:27Z","completed_at":"2026-12-17T22:48:17Z","check_suite":{"id":135610381257}}` +
				`]}`},
			wantChecks:      "success",
			wantActionsReqs: 1,
		},
		{
			name: "superseded cancelled run while newer run is queued without started_at",
			pages: []string{`{"total_count":2,"check_runs":[` +
				`{` + gha + `"id":200,"name":"Go archguard Delta Gate","status":"queued","check_suite":{"id":20}},` +
				`{` + gha + `"id":100,"name":"Go archguard Delta Gate","status":"completed","conclusion":"cancelled","started_at":"2026-12-17T22:39:45Z","completed_at":"2026-12-17T22:39:44Z","check_suite":{"id":10}}` +
				`]}`},
			wantChecks:      "pending",
			wantActionsReqs: 1,
		},
		{
			name: "superseded cancelled run while newer run is queued with earlier timestamp than cancellation stamp",
			pages: []string{`{"total_count":2,"check_runs":[` +
				`{` + gha + `"id":200,"name":"Go archguard Delta Gate","status":"queued","started_at":"2026-12-17T22:39:44Z","check_suite":{"id":20}},` +
				`{` + gha + `"id":100,"name":"Go archguard Delta Gate","status":"completed","conclusion":"cancelled","started_at":"2026-12-17T22:39:45Z","completed_at":"2026-12-17T22:39:45Z","check_suite":{"id":10}}` +
				`]}`},
			wantChecks:      "pending",
			wantActionsReqs: 1,
		},
		{
			name: "newest run failed after older cancelled run",
			pages: []string{`{"total_count":2,"check_runs":[` +
				`{` + gha + `"id":100,"name":"Go archguard Delta Gate","status":"completed","conclusion":"cancelled","started_at":"2026-12-17T22:39:45Z","check_suite":{"id":10}},` +
				`{` + gha + `"id":200,"name":"Go archguard Delta Gate","status":"completed","conclusion":"failure","started_at":"2026-12-17T22:40:27Z","check_suite":{"id":20},"html_url":"https://github.com/example/app/runs/200","output":{"title":"archguard failed"}}` +
				`]}`},
			wantChecks:      "failure",
			wantFailingName: "Go archguard Delta Gate",
			wantFailingID:   200,
			wantFailingCnt:  1,
			wantDigest:      "go archguard delta gate",
			wantActionsReqs: 1,
		},
		{
			name: "cancelled run with no newer run stays failure",
			pages: []string{`{"total_count":1,"check_runs":[` +
				`{` + gha + `"id":100,"name":"Go archguard Delta Gate","status":"completed","conclusion":"cancelled","started_at":"2026-12-17T22:39:45Z","check_suite":{"id":10}}` +
				`]}`},
			wantChecks:      "failure",
			wantFailingName: "Go archguard Delta Gate",
			wantFailingID:   100,
			wantFailingCnt:  1,
			wantDigest:      "go archguard delta gate:cancelled",
		},
		{
			name: "timed out run is not a real failure either",
			pages: []string{`{"total_count":2,"check_runs":[` +
				`{` + gha + `"id":100,"name":"Go Tests","status":"completed","conclusion":"timed_out","started_at":"2026-12-17T22:39:45Z","check_suite":{"id":10}},` +
				`{` + gha + `"id":101,"name":"Lint","status":"completed","conclusion":"failure","started_at":"2026-12-17T22:39:45Z","check_suite":{"id":10}}` +
				`]}`},
			wantChecks:      "failure",
			wantFailingName: "Go Tests, Lint",
			wantFailingID:   100,
			wantFailingCnt:  2,
			wantDigest:      "go tests:cancelled,lint",
		},
		{
			name: "mixed checks report only the genuinely failing check",
			pages: []string{`{"total_count":3,"check_runs":[` +
				`{` + gha + `"id":201,"name":"Go archguard Delta Gate","status":"completed","conclusion":"success","started_at":"2026-12-17T22:40:27Z","check_suite":{"id":20}},` +
				`{` + gha + `"id":101,"name":"Go archguard Delta Gate","status":"completed","conclusion":"cancelled","started_at":"2026-12-17T22:39:45Z","check_suite":{"id":10}},` +
				`{` + gha + `"id":202,"name":"Lint","status":"completed","conclusion":"failure","started_at":"2026-12-17T22:40:10Z","check_suite":{"id":20}}` +
				`]}`},
			wantChecks:      "failure",
			wantFailingName: "Lint",
			wantFailingID:   202,
			wantFailingCnt:  1,
			wantDigest:      "lint",
			wantActionsReqs: 1,
		},
		{
			name: "same check earlier success then newer cancelled stays failure",
			pages: []string{`{"total_count":2,"check_runs":[` +
				`{` + gha + `"id":100,"name":"Go Tests","status":"completed","conclusion":"success","started_at":"2026-12-17T22:39:00Z","completed_at":"2026-12-17T22:40:00Z","check_suite":{"id":10}},` +
				`{` + gha + `"id":200,"name":"Go Tests","status":"completed","conclusion":"cancelled","started_at":"2026-12-17T22:41:00Z","completed_at":"2026-12-17T22:41:00Z","check_suite":{"id":20}}` +
				`]}`},
			wantChecks:      "failure",
			wantFailingName: "Go Tests",
			wantFailingID:   200,
			wantFailingCnt:  1,
			wantDigest:      "go tests:cancelled",
		},
		{
			name: "newer skipped run does not supersede older executed cancelled run",
			pages: []string{`{"total_count":2,"check_runs":[` +
				`{` + gha + `"id":100,"name":"Go Tests","status":"completed","conclusion":"cancelled","started_at":"2026-12-17T22:39:00Z","completed_at":"2026-12-17T22:40:00Z","check_suite":{"id":10}},` +
				`{` + gha + `"id":200,"name":"Go Tests","status":"completed","conclusion":"skipped","started_at":"2026-12-17T22:41:00Z","completed_at":"2026-12-17T22:40:59Z","check_suite":{"id":20}}` +
				`]}`},
			wantChecks:      "failure",
			wantFailingName: "Go Tests",
			wantFailingID:   100,
			wantFailingCnt:  1,
			wantDigest:      "go tests:cancelled",
		},
		{
			name: "newer skipped run supersedes never-ran cancelled run",
			pages: []string{`{"total_count":2,"check_runs":[` +
				`{` + gha + `"id":100,"name":"Go Tests","status":"completed","conclusion":"cancelled","started_at":"2026-12-17T22:39:00Z","completed_at":"2026-12-17T22:39:00Z","check_suite":{"id":10}},` +
				`{` + gha + `"id":200,"name":"Go Tests","status":"completed","conclusion":"skipped","started_at":"2026-12-17T22:40:00Z","completed_at":"2026-12-17T22:39:59Z","check_suite":{"id":20}}` +
				`]}`},
			wantChecks:      "success",
			wantActionsReqs: 1,
		},
		{
			name: "superseded cancelled run across pages is not truncated",
			pages: []string{
				`{"total_count":2,"check_runs":[{` + gha + `"id":100,"name":"Go Tests","status":"completed","conclusion":"cancelled","started_at":"2026-12-17T22:39:00Z","check_suite":{"id":10}}]}`,
				`{"total_count":2,"check_runs":[{` + gha + `"id":200,"name":"Go Tests","status":"completed","conclusion":"success","started_at":"2026-12-17T22:40:00Z","check_suite":{"id":20}}]}`,
			},
			wantChecks:      "success",
			wantActionsReqs: 1,
		},
		{
			name: "different github apps with same check name stay distinct",
			pages: []string{`{"total_count":2,"check_runs":[` +
				`{"id":100,"name":"build","status":"completed","conclusion":"failure","started_at":"2026-12-17T22:39:00Z","app":{"id":1,"slug":"app-a"}},` +
				`{"id":200,"name":"build","status":"completed","conclusion":"success","started_at":"2026-12-17T22:40:00Z","app":{"id":2,"slug":"app-b"}}` +
				`]}`},
			wantChecks:      "failure",
			wantFailingName: "build",
			wantFailingID:   100,
			wantFailingCnt:  1,
			wantDigest:      "build",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var actionsReqs atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.RequestURI() {
				case "/repos/example/app/pulls/12":
					_, _ = fmt.Fprintf(w, `{"state":"open","head":{"sha":%q}}`, head)
				case "/repos/example/app/pulls/12/reviews?per_page=100":
					_, _ = fmt.Fprint(w, `[]`)
				case "/repos/example/app/commits/" + head + "/status":
					_, _ = fmt.Fprint(w, `{"state":"success","total_count":0}`)
				case "/repos/example/app/commits/" + head + "/check-runs?per_page=100&filter=latest":
					_, _ = fmt.Fprint(w, tc.pages[0])
				case "/repos/example/app/commits/" + head + "/check-runs?per_page=100&filter=latest&page=2":
					if len(tc.pages) > 1 {
						_, _ = fmt.Fprint(w, tc.pages[1])
						return
					}
					http.Error(w, "unexpected page 2", http.StatusNotFound)
				case "/repos/example/app/actions/runs?head_sha=" + head + "&per_page=100":
					actionsReqs.Add(1)
					_, _ = fmt.Fprint(w, sameWorkflow)
				default:
					http.Error(w, "unexpected: "+r.URL.RequestURI(), http.StatusNotFound)
				}
			}))
			defer srv.Close()

			got, _, err := prfacts.ReadGitHubPRStatus(context.Background(), httpGetter(srv), "example/app", 12, false)
			if err != nil {
				t.Fatalf("ReadGitHubPRStatus: %v", err)
			}
			if int(actionsReqs.Load()) != tc.wantActionsReqs {
				t.Fatalf("actions/runs requests = %d, want %d", actionsReqs.Load(), tc.wantActionsReqs)
			}
			if got.Checks() != tc.wantChecks {
				t.Fatalf("Checks() = %q, want %q (failing=%+v)", got.Checks(), tc.wantChecks, got.FailingCheck())
			}
			fc := got.FailingCheck()
			if fc.Name() != tc.wantFailingName || fc.ID() != tc.wantFailingID || fc.Count() != tc.wantFailingCnt || fc.Digest() != tc.wantDigest {
				t.Fatalf("FailingCheck() = %+v, want name=%q id=%d count=%d digest=%q",
					fc, tc.wantFailingName, tc.wantFailingID, tc.wantFailingCnt, tc.wantDigest)
			}
		})
	}
}

func readCheckRunsFixture(t *testing.T, status string, pages ...string) prfacts.GitHubPRStatus {
	t.Helper()
	return readCheckRunsFixtureWithWorkflows(t, status, nil, nil, pages...)
}

func readCheckRunsFixtureWithWorkflows(t *testing.T, status string, workflowHandler func(w http.ResponseWriter, r *http.Request), actionsReqs *atomic.Int32, pages ...string) prfacts.GitHubPRStatus {
	t.Helper()
	const head = "c0ffee1234567890"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		base := "/repos/example/app/commits/" + head
		actionsBase := "/repos/example/app/actions/runs?head_sha=" + head + "&per_page=100"
		switch uri := r.URL.RequestURI(); {
		case uri == "/repos/example/app/pulls/12":
			_, _ = fmt.Fprintf(w, `{"state":"open","head":{"sha":%q}}`, head)
		case uri == "/repos/example/app/pulls/12/reviews?per_page=100":
			_, _ = fmt.Fprint(w, `[]`)
		case uri == base+"/status":
			_, _ = fmt.Fprint(w, status)
		case uri == base+"/check-runs?per_page=100&filter=latest":
			_, _ = fmt.Fprint(w, pages[0])
		case strings.HasPrefix(uri, base+"/check-runs?per_page=100&filter=latest&page="):
			var n int
			_, _ = fmt.Sscanf(strings.TrimPrefix(uri, base+"/check-runs?per_page=100&filter=latest&page="), "%d", &n)
			if n-1 < len(pages) {
				_, _ = fmt.Fprint(w, pages[n-1])
				return
			}
			_, _ = fmt.Fprint(w, `{"total_count":0,"check_runs":[]}`)
		case uri == actionsBase || strings.HasPrefix(uri, actionsBase+"&page="):
			if actionsReqs != nil {
				actionsReqs.Add(1)
			}
			if workflowHandler != nil {
				workflowHandler(w, r)
				return
			}
			http.Error(w, "unexpected actions/runs: "+uri, http.StatusNotFound)
		default:
			http.Error(w, "unexpected: "+uri, http.StatusNotFound)
		}
	}))
	defer srv.Close()
	got, _, err := prfacts.ReadGitHubPRStatus(context.Background(), httpGetter(srv), "example/app", 12, false)
	if err != nil {
		t.Fatalf("ReadGitHubPRStatus: %v", err)
	}
	return got
}

func checkRunJSON(id int64, name, status, conclusion, started, completed string, suite, workflowRun int64) string {
	s := fmt.Sprintf(`{"id":%d,"name":%q,"status":%q,"app":{"id":15368,"slug":"github-actions"},"check_suite":{"id":%d},`+
		`"details_url":"https://github.com/example/app/actions/runs/%d/job/%d","html_url":"https://github.com/example/app/actions/runs/%d/job/%d"`,
		id, name, status, suite, workflowRun, id, workflowRun, id)
	if conclusion != "" {
		s += fmt.Sprintf(`,"conclusion":%q`, conclusion)
	}
	if started != "" {
		s += fmt.Sprintf(`,"started_at":%q`, started)
	}
	if completed != "" {
		s += fmt.Sprintf(`,"completed_at":%q`, completed)
	}
	return s + "}"
}

func checkRunsPageJSON(total int, runs ...string) string {
	return fmt.Sprintf(`{"total_count":%d,"check_runs":[%s]}`, total, strings.Join(runs, ","))
}

func TestReadGitHubChecksCrossWorkflowSameNameKeepsRealFailure(t *testing.T) {
	const noStatus = `{"state":"success","total_count":0}`
	for _, order := range []string{"failure first", "success first"} {
		t.Run(order, func(t *testing.T) {
			fail := checkRunJSON(101, "build", "completed", "failure", "2026-12-17T10:00:00Z", "2026-12-17T10:03:00Z", 10, 1000)
			pass := checkRunJSON(201, "build", "completed", "success", "2026-12-17T10:01:00Z", "2026-12-17T10:05:00Z", 20, 2000)
			runs := []string{fail, pass}
			if order == "success first" {
				runs = []string{pass, fail}
			}
			got := readCheckRunsFixture(t, noStatus, checkRunsPageJSON(2, runs...))
			if got.Checks() != "failure" || got.FailingCheck().Name() != "build" || got.FailingCheck().Digest() != "build" {
				t.Fatalf("Checks()=%q failing=%q digest=%q, want failure/build/build",
					got.Checks(), got.FailingCheck().Name(), got.FailingCheck().Digest())
			}
		})
	}
}

func TestReadGitHubChecksNewerSkippedRunDoesNotHideRealFailure(t *testing.T) {
	const noStatus = `{"state":"success","total_count":0}`
	fail := checkRunJSON(154843173420, "Lint", "completed", "failure", "2026-12-18T02:12:22Z", "2026-12-18T02:12:36Z", 135693207904, 50207393646)
	skip := checkRunJSON(154847986879, "Lint", "completed", "skipped", "2026-12-18T02:22:21Z", "2026-12-18T02:22:20Z", 135696876830, 50208835319)
	got := readCheckRunsFixture(t, noStatus, checkRunsPageJSON(2, skip, fail))
	if got.Checks() != "failure" || got.FailingCheck().Name() != "Lint" {
		t.Fatalf("Checks()=%q failing=%q, want failure/Lint", got.Checks(), got.FailingCheck().Name())
	}
}

func TestReadGitHubChecksMatrixSiblingsSameNameKeepRealFailure(t *testing.T) {
	const noStatus = `{"state":"success","total_count":0}`
	for _, tc := range []struct {
		name       string
		conclusion string
	}{
		{"failed sibling", "failure"},
		{"cancelled sibling in same suite", "cancelled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := checkRunJSON(101, "test (ubuntu)", "completed", tc.conclusion, "2026-12-17T10:00:00Z", "2026-12-17T10:02:00Z", 10, 1000)
			pass := checkRunJSON(102, "test (ubuntu)", "completed", "success", "2026-12-17T10:00:05Z", "2026-12-17T10:03:00Z", 10, 1000)
			got := readCheckRunsFixture(t, noStatus, checkRunsPageJSON(2, pass, bad))
			if got.Checks() != "failure" {
				t.Fatalf("Checks()=%q, want failure", got.Checks())
			}
		})
	}
}

func TestReadGitHubChecksVerdictIndependentOfListingOrder(t *testing.T) {
	const noStatus = `{"state":"success","total_count":0}`
	const sameWorkflow = `{"total_count":3,"workflow_runs":[{"id":1000,"workflow_id":1001,"check_suite_id":10},{"id":1500,"workflow_id":1001,"check_suite_id":15},{"id":2000,"workflow_id":1001,"check_suite_id":20}]}`
	for _, tc := range []struct {
		name  string
		first string
		want  string
	}{
		{"failure plus cancelled before start plus success", "failure", "failure"},
		{"two superseded cancelled plus success", "cancelled", "success"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := checkRunJSON(50, "e2e", "completed", tc.first, "2026-12-17T10:00:25Z", "2026-12-17T10:00:40Z", 10, 1000)
			a := checkRunJSON(100, "e2e", "completed", "cancelled", "2026-12-17T10:00:30Z", "2026-12-17T10:00:30Z", 15, 1500)
			b := checkRunJSON(200, "e2e", "completed", "success", "2026-12-17T10:00:20Z", "2026-12-17T10:00:35Z", 20, 2000)
			perms := [][]string{{a, b, c}, {a, c, b}, {b, a, c}, {b, c, a}, {c, a, b}, {c, b, a}}
			for i, p := range perms {
				got := readCheckRunsFixtureWithWorkflows(t, noStatus, func(w http.ResponseWriter, _ *http.Request) {
					_, _ = fmt.Fprint(w, sameWorkflow)
				}, nil, checkRunsPageJSON(3, p...))
				if got.Checks() != tc.want {
					t.Fatalf("permutation %d: Checks()=%q, want %q", i, got.Checks(), tc.want)
				}
			}
		})
	}
}

func TestReadGitHubChecksTimedOutJobNotHiddenBySameNamedJobInOtherWorkflow(t *testing.T) {
	const noStatus = `{"state":"success","total_count":0}`
	const distinctWorkflows = `{"total_count":2,"workflow_runs":[{"id":1000,"workflow_id":1001,"check_suite_id":10},{"id":2000,"workflow_id":2002,"check_suite_id":20}]}`
	timedOut := `{"id":101,"name":"build","status":"completed","conclusion":"cancelled","app":{"id":15368,"slug":"github-actions"},"check_suite":{"id":10},` +
		`"details_url":"https://github.com/example/app/actions/runs/1000/job/101","html_url":"https://github.com/example/app/actions/runs/1000/job/101",` +
		`"started_at":"2026-12-17T10:00:10Z","completed_at":"2026-12-17T10:30:12Z","output":{"title":"The job has exceeded the maximum execution time of 30m0s"}}`
	release := checkRunJSON(201, "build", "completed", "success", "2026-12-17T10:01:00Z", "2026-12-17T10:05:00Z", 20, 2000)
	for name, runs := range map[string][]string{"release first": {release, timedOut}, "ci first": {timedOut, release}} {
		t.Run(name, func(t *testing.T) {
			var actionsReqs atomic.Int32
			got := readCheckRunsFixtureWithWorkflows(t, noStatus, func(w http.ResponseWriter, _ *http.Request) {
				_, _ = fmt.Fprint(w, distinctWorkflows)
			}, &actionsReqs, checkRunsPageJSON(2, runs...))
			if actionsReqs.Load() != 1 {
				t.Fatalf("actions/runs requests = %d, want 1", actionsReqs.Load())
			}
			fc := got.FailingCheck()
			if got.Checks() != "failure" || fc.Name() != "build" || fc.Digest() != "build:cancelled" {
				t.Fatalf("Checks()=%q name=%q digest=%q, want failure/build/build:cancelled", got.Checks(), fc.Name(), fc.Digest())
			}
		})
	}
}

func TestReadGitHubChecksPendingWorkflowRunWithoutMatchingJob(t *testing.T) {
	const noStatus = `{"state":"success","total_count":0}`
	oldGate := checkRunJSON(101, "Go archguard Delta Gate", "completed", "cancelled",
		"2026-12-28T08:11:27Z", "2026-12-28T08:11:27Z", 10, 1000)
	oldChecks := checkRunJSON(102, "Go archguard Checks", "completed", "cancelled",
		"2026-12-28T08:11:26Z", "2026-12-28T08:11:26Z", 10, 1000)
	newOtherJob := checkRunJSON(201, "Python Static Delta Guards", "completed", "success",
		"2026-12-28T08:16:05Z", "2026-12-28T08:16:22Z", 20, 2000)
	newUnrelatedJob := checkRunJSON(203, "Core UI Governance", "completed", "success",
		"2026-12-28T08:16:05Z", "2026-12-28T08:16:22Z", 20, 2000)
	newSameName := checkRunJSON(202, "Go archguard Delta Gate", "in_progress", "",
		"2026-12-28T08:35:38Z", "", 20, 2000)
	realFailure := checkRunJSON(301, "TestDistBudget measured ceiling", "completed", "failure",
		"2026-12-28T08:17:24Z", "2026-12-28T08:18:45Z", 30, 3000)
	ranCancelledGate := checkRunJSON(104, "Python Static Delta Guards", "completed", "cancelled",
		"2026-12-28T18:54:35Z", "2026-12-28T18:57:36Z", 10, 1000)
	timeoutGate := checkRunJSON(103, "iOS build", "completed", "cancelled",
		"2026-12-28T08:00:00Z", "2026-12-28T08:30:00Z", 10, 1000)

	workflowRuns := func(newWorkflowID int64, newStatus string) string {
		return fmt.Sprintf(`{"total_count":3,"workflow_runs":[`+
			`{"id":1000,"workflow_id":1001,"check_suite_id":10,"status":"completed","conclusion":"cancelled","created_at":"2026-12-28T08:11:24Z"},`+
			`{"id":2000,"workflow_id":%d,"check_suite_id":20,"status":%q,"created_at":"2026-12-28T08:16:00Z"},`+
			`{"id":3000,"workflow_id":446121730,"check_suite_id":30,"status":"completed","conclusion":"failure","created_at":"2026-12-28T08:11:24Z"}]}`,
			newWorkflowID, newStatus)
	}

	cases := []struct {
		name        string
		runs        []string
		newWorkflow int64
		newStatus   string
		workflowErr bool
		wantChecks  string
		wantID      int64
		wantName    string
		wantDigest  string
		wantCount   int
		wantReqs    int32
	}{
		{
			name: "all old jobs cancelled while replacement run is running before same-name job appears",
			runs: []string{newOtherJob, oldGate, oldChecks}, newWorkflow: 1001, newStatus: "in_progress",
			wantChecks: "pending", wantReqs: 1,
		},
		{
			name: "replacement run is queued before same-name job appears",
			runs: []string{newOtherJob, oldGate, oldChecks}, newWorkflow: 1001, newStatus: "queued",
			wantChecks: "pending", wantReqs: 1,
		},
		{
			name: "completed replacement run without same-name job stays failure",
			runs: []string{newOtherJob, oldGate, oldChecks}, newWorkflow: 1001, newStatus: "completed",
			wantChecks: "failure", wantID: 102,
			wantDigest: "go archguard checks:cancelled,go archguard delta gate:cancelled", wantCount: 2, wantReqs: 1,
		},
		{
			name: "ran job cancelled after minutes while replacement run is active",
			runs: []string{newUnrelatedJob, ranCancelledGate}, newWorkflow: 1001, newStatus: "in_progress",
			wantChecks: "pending", wantReqs: 1,
		},
		{
			name: "real timeout cancellation is waiting while replacement runs",
			runs: []string{newOtherJob, timeoutGate}, newWorkflow: 1001, newStatus: "in_progress",
			wantChecks: "pending", wantReqs: 1,
		},
		{
			name: "real timeout cancellation is failure after replacement completes without same-name check",
			runs: []string{newOtherJob, timeoutGate}, newWorkflow: 1001, newStatus: "completed",
			wantChecks: "failure", wantID: 103, wantDigest: "ios build:cancelled", wantCount: 1, wantReqs: 1,
		},
		{
			name:       "timeout cancellation without replacement run fails immediately",
			runs:       []string{timeoutGate},
			wantChecks: "failure", wantID: 103, wantDigest: "ios build:cancelled", wantCount: 1, wantReqs: 0,
		},
		{
			name: "same-name job in another workflow does not wait for this workflow",
			runs: []string{newSameName, oldGate}, newWorkflow: 2002, newStatus: "in_progress",
			wantChecks: "failure", wantID: 101, wantDigest: "go archguard delta gate:cancelled", wantCount: 1, wantReqs: 1,
		},
		{
			name: "real failure beside pending replacement keeps failing",
			runs: []string{newOtherJob, oldGate, oldChecks, realFailure}, newWorkflow: 1001, newStatus: "in_progress",
			wantChecks: "failure", wantID: 301, wantName: "TestDistBudget", wantDigest: "testdistbudget measured ceiling",
			wantCount: 1, wantReqs: 1,
		},
		{
			name: "workflow lookup failure keeps cancelled failure",
			runs: []string{newOtherJob, oldGate}, newWorkflow: 1001, newStatus: "in_progress", workflowErr: true,
			wantChecks: "failure", wantID: 101, wantDigest: "go archguard delta gate:cancelled", wantCount: 1, wantReqs: 1,
		},
		{
			name:       "cancelled run without replacement run does not call workflow API",
			runs:       []string{oldGate},
			wantChecks: "failure", wantID: 101, wantDigest: "go archguard delta gate:cancelled", wantCount: 1, wantReqs: 0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var actionsReqs atomic.Int32
			var handler func(http.ResponseWriter, *http.Request)
			if tc.wantReqs > 0 {
				handler = func(w http.ResponseWriter, _ *http.Request) {
					if tc.workflowErr {
						http.Error(w, "server error", http.StatusInternalServerError)
						return
					}
					_, _ = fmt.Fprint(w, workflowRuns(tc.newWorkflow, tc.newStatus))
				}
			}
			got := readCheckRunsFixtureWithWorkflows(t, noStatus, handler, &actionsReqs,
				checkRunsPageJSON(len(tc.runs), tc.runs...))
			if got.Checks() != tc.wantChecks {
				t.Fatalf("Checks()=%q, want %q (failing=%+v)", got.Checks(), tc.wantChecks, got.FailingCheck())
			}
			fc := got.FailingCheck()
			if fc.ID() != tc.wantID || fc.Count() != tc.wantCount || fc.Digest() != tc.wantDigest {
				t.Fatalf("FailingCheck()=%+v, want id=%d count=%d digest=%q", fc, tc.wantID, tc.wantCount, tc.wantDigest)
			}
			if tc.wantName != "" && !strings.Contains(fc.Name(), tc.wantName) {
				t.Fatalf("FailingCheck().Name()=%q, want contains %q", fc.Name(), tc.wantName)
			}
			if int32(actionsReqs.Load()) != tc.wantReqs {
				t.Fatalf("actions/runs requests = %d, want %d", actionsReqs.Load(), tc.wantReqs)
			}
		})
	}
}

func TestReadGitHubChecksWorkflowLookupFailureAndNonActionsKeepCancelledRun(t *testing.T) {
	const noStatus = `{"state":"success","total_count":0}`
	cancelled := checkRunJSON(100, "Go Tests", "completed", "cancelled", "2026-12-17T10:00:00Z", "2026-12-17T10:00:01Z", 10, 1000)
	passed := checkRunJSON(200, "Go Tests", "completed", "success", "2026-12-17T10:01:00Z", "2026-12-17T10:02:00Z", 20, 2000)

	t.Run("actions runs 500 keeps cancelled run without failing status read", func(t *testing.T) {
		var actionsReqs atomic.Int32
		got := readCheckRunsFixtureWithWorkflows(t, noStatus, func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "server error", http.StatusInternalServerError)
		}, &actionsReqs, checkRunsPageJSON(2, passed, cancelled))
		if actionsReqs.Load() != 1 {
			t.Fatalf("actions/runs requests = %d, want 1", actionsReqs.Load())
		}
		if got.Checks() != "failure" || got.FailingCheck().ID() != 100 {
			t.Fatalf("Checks()=%q failing=%+v, want failure id=100", got.Checks(), got.FailingCheck())
		}
	})

	t.Run("missing workflow_id for one suite keeps cancelled run", func(t *testing.T) {
		var actionsReqs atomic.Int32
		got := readCheckRunsFixtureWithWorkflows(t, noStatus, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = fmt.Fprint(w, `{"total_count":1,"workflow_runs":[{"id":2000,"workflow_id":1001,"check_suite_id":20}]}`)
		}, &actionsReqs, checkRunsPageJSON(2, passed, cancelled))
		if actionsReqs.Load() != 1 {
			t.Fatalf("actions/runs requests = %d, want 1", actionsReqs.Load())
		}
		if got.Checks() != "failure" || got.FailingCheck().ID() != 100 {
			t.Fatalf("Checks()=%q failing=%+v, want failure id=100", got.Checks(), got.FailingCheck())
		}
	})

	t.Run("non-Actions app cancelled run is never dropped and skips workflow lookup", func(t *testing.T) {
		var actionsReqs atomic.Int32
		thirdCancelled := `{"id":100,"name":"build","status":"completed","conclusion":"cancelled","app":{"id":999,"slug":"thirdparty-ci"},"check_suite":{"id":10}}`
		thirdPassed := `{"id":200,"name":"build","status":"completed","conclusion":"success","app":{"id":999,"slug":"thirdparty-ci"},"check_suite":{"id":20}}`
		got := readCheckRunsFixtureWithWorkflows(t, noStatus, nil, &actionsReqs, checkRunsPageJSON(2, thirdPassed, thirdCancelled))
		if actionsReqs.Load() != 0 {
			t.Fatalf("actions/runs requests = %d, want 0", actionsReqs.Load())
		}
		if got.Checks() != "failure" || got.FailingCheck().ID() != 100 {
			t.Fatalf("Checks()=%q failing=%+v, want failure id=100", got.Checks(), got.FailingCheck())
		}
	})

	t.Run("no cancelled runs makes no workflow lookup", func(t *testing.T) {
		var actionsReqs atomic.Int32
		fail := checkRunJSON(100, "Go Tests", "completed", "failure", "2026-12-17T10:00:00Z", "2026-12-17T10:00:30Z", 10, 1000)
		got := readCheckRunsFixtureWithWorkflows(t, noStatus, nil, &actionsReqs, checkRunsPageJSON(2, passed, fail))
		if actionsReqs.Load() != 0 {
			t.Fatalf("actions/runs requests = %d, want 0", actionsReqs.Load())
		}
		if got.Checks() != "failure" || got.FailingCheck().ID() != 100 {
			t.Fatalf("Checks()=%q failing=%+v, want failure id=100", got.Checks(), got.FailingCheck())
		}
	})

	t.Run("paginated actions runs resolves workflow identity across pages", func(t *testing.T) {
		var actionsReqs atomic.Int32
		got := readCheckRunsFixtureWithWorkflows(t, noStatus, func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.RequestURI(), "&page=2") {
				_, _ = fmt.Fprint(w, `{"total_count":2,"workflow_runs":[{"id":2000,"workflow_id":1001,"check_suite_id":20}]}`)
				return
			}
			_, _ = fmt.Fprint(w, `{"total_count":2,"workflow_runs":[{"id":1000,"workflow_id":1001,"check_suite_id":10}]}`)
		}, &actionsReqs, checkRunsPageJSON(2, passed, cancelled))
		if actionsReqs.Load() != 2 {
			t.Fatalf("actions/runs requests = %d, want 2", actionsReqs.Load())
		}
		if got.Checks() != "success" {
			t.Fatalf("Checks()=%q, want success", got.Checks())
		}
	})
}

func TestReadGitHubChecksCommitStatusFailureBesideSameNamedCheckRun(t *testing.T) {
	status := `{"state":"failure","total_count":1,"statuses":[{"id":9,"context":"build","state":"failure","description":"ci/legacy failed"}]}`
	pass := checkRunJSON(201, "build", "completed", "success", "2026-12-17T10:01:00Z", "2026-12-17T10:05:00Z", 20, 2000)
	got := readCheckRunsFixture(t, status, checkRunsPageJSON(1, pass))
	if got.Checks() != "failure" || got.FailingCheck().Digest() != "build" {
		t.Fatalf("Checks()=%q digest=%q, want failure/build", got.Checks(), got.FailingCheck().Digest())
	}
	if n := got.FailingCheck().Count(); n != 1 {
		t.Fatalf("Count()=%d, want 1 for a legacy status plus the same-named check run", n)
	}
}

func TestReadGitHubChecksRealEditRetriggerWithSkippedReleaseJob(t *testing.T) {
	const noStatus = `{"state":"pending","total_count":0,"statuses":[]}`
	const realChecks = `{"total_count":24,"check_runs":[` +
		`{"id":154924574113,"name":"Go archguard Delta Gate","status":"completed","conclusion":"success","started_at":"2026-12-18T05:26:03Z","completed_at":"2026-12-18T05:33:39Z","check_suite":{"id":135757644581},"app":{"id":15368,"slug":"github-actions"},"details_url":"https://github.com/example/app/actions/runs/50232124316/job/154924574113"},` +
		`{"id":154924452267,"name":"Android release Kotlin compile","status":"completed","conclusion":"skipped","started_at":"2026-12-18T05:25:38Z","completed_at":"2026-12-18T05:25:38Z","check_suite":{"id":135757642811},"app":{"id":15368,"slug":"github-actions"},"details_url":"https://github.com/example/app/actions/runs/50232123515/job/154924452267"},` +
		`{"id":154924446625,"name":"Run the complete Android suite in the standard shards","status":"completed","conclusion":"skipped","started_at":"2026-12-18T05:25:38Z","completed_at":"2026-12-18T05:25:28Z","check_suite":{"id":135757642733},"app":{"id":15368,"slug":"github-actions"},"details_url":"https://github.com/example/app/actions/runs/50232123481/job/154924446625"},` +
		`{"id":154924393395,"name":"Merge the verified release PR for post-merge verification","status":"completed","conclusion":"skipped","started_at":"2026-12-18T05:25:30Z","completed_at":"2026-12-18T05:25:30Z","check_suite":{"id":135757644533},"app":{"id":15368,"slug":"github-actions"},"details_url":"https://github.com/example/app/actions/runs/50232124291/job/154924393395"},` +
		`{"id":154924392906,"name":"All available release-PR checks passed","status":"completed","conclusion":"skipped","started_at":"2026-12-18T05:25:30Z","completed_at":"2026-12-18T05:25:29Z","check_suite":{"id":135757644533},"app":{"id":15368,"slug":"github-actions"},"details_url":"https://github.com/example/app/actions/runs/50232124291/job/154924392906"},` +
		`{"id":154924392553,"name":"Verify Windows programs natively and sign the desktop package","status":"completed","conclusion":"skipped","started_at":"2026-12-18T05:25:30Z","completed_at":"2026-12-18T05:25:29Z","check_suite":{"id":135757644533},"app":{"id":15368,"slug":"github-actions"},"details_url":"https://github.com/example/app/actions/runs/50232124291/job/154924392553"},` +
		`{"id":154924392289,"name":"Archive and verify iPhone and Watch TestFlight","status":"completed","conclusion":"skipped","started_at":"2026-12-18T05:25:30Z","completed_at":"2026-12-18T05:25:29Z","check_suite":{"id":135757644533},"app":{"id":15368,"slug":"github-actions"},"details_url":"https://github.com/example/app/actions/runs/50232124291/job/154924392289"},` +
		`{"id":154924391351,"name":"Run the complete Android suite in the standard shards","status":"completed","conclusion":"skipped","started_at":"2026-12-18T05:25:30Z","completed_at":"2026-12-18T05:25:29Z","check_suite":{"id":135757644533},"app":{"id":15368,"slug":"github-actions"},"details_url":"https://github.com/example/app/actions/runs/50232124291/job/154924391351"},` +
		`{"id":154924391341,"name":"Build and sign Android for the exact merge result","status":"completed","conclusion":"skipped","started_at":"2026-12-18T05:25:30Z","completed_at":"2026-12-18T05:25:29Z","check_suite":{"id":135757644533},"app":{"id":15368,"slug":"github-actions"},"details_url":"https://github.com/example/app/actions/runs/50232124291/job/154924391341"},` +
		`{"id":154924391257,"name":"Build and verify CLI and Web without publishing","status":"completed","conclusion":"skipped","started_at":"2026-12-18T05:25:30Z","completed_at":"2026-12-18T05:25:29Z","check_suite":{"id":135757644533},"app":{"id":15368,"slug":"github-actions"},"details_url":"https://github.com/example/app/actions/runs/50232124291/job/154924391257"},` +
		`{"id":154924389637,"name":"Verify release PR and pin its merge result","status":"completed","conclusion":"skipped","started_at":"2026-12-18T05:25:29Z","completed_at":"2026-12-18T05:25:29Z","check_suite":{"id":135757644533},"app":{"id":15368,"slug":"github-actions"},"details_url":"https://github.com/example/app/actions/runs/50232124291/job/154924389637"},` +
		`{"id":154924389277,"name":"Python Static Delta Guards","status":"completed","conclusion":"success","started_at":"2026-12-18T05:25:36Z","completed_at":"2026-12-18T05:25:56Z","check_suite":{"id":135757644581},"app":{"id":15368,"slug":"github-actions"},"details_url":"https://github.com/example/app/actions/runs/50232124316/job/154924389277"},` +
		`{"id":154924388706,"name":"Go archguard Delta Gate","status":"completed","conclusion":"cancelled","started_at":"2026-12-18T05:25:29Z","completed_at":"2026-12-18T05:25:29Z","check_suite":{"id":135757642772},"app":{"id":15368,"slug":"github-actions"},"details_url":"https://github.com/example/app/actions/runs/50232123496/job/154924388706"},` +
		`{"id":154924386541,"name":"Merge the verified release PR for post-merge verification","status":"completed","conclusion":"cancelled","started_at":"2026-12-18T05:25:29Z","completed_at":"2026-12-18T05:25:29Z","check_suite":{"id":135757642733},"app":{"id":15368,"slug":"github-actions"},"details_url":"https://github.com/example/app/actions/runs/50232123481/job/154924386541"},` +
		`{"id":154924385708,"name":"Verify Windows programs natively and sign the desktop package","status":"completed","conclusion":"skipped","started_at":"2026-12-18T05:25:29Z","completed_at":"2026-12-18T05:25:28Z","check_suite":{"id":135757642733},"app":{"id":15368,"slug":"github-actions"},"details_url":"https://github.com/example/app/actions/runs/50232123481/job/154924385708"},` +
		`{"id":154924385590,"name":"All available release-PR checks passed","status":"completed","conclusion":"skipped","started_at":"2026-12-18T05:25:29Z","completed_at":"2026-12-18T05:25:29Z","check_suite":{"id":135757642733},"app":{"id":15368,"slug":"github-actions"},"details_url":"https://github.com/example/app/actions/runs/50232123481/job/154924385590"},` +
		`{"id":154924384523,"name":"Build and verify CLI and Web without publishing","status":"completed","conclusion":"skipped","started_at":"2026-12-18T05:25:29Z","completed_at":"2026-12-18T05:25:28Z","check_suite":{"id":135757642733},"app":{"id":15368,"slug":"github-actions"},"details_url":"https://github.com/example/app/actions/runs/50232123481/job/154924384523"},` +
		`{"id":154924384513,"name":"Archive and verify iPhone and Watch TestFlight","status":"completed","conclusion":"skipped","started_at":"2026-12-18T05:25:29Z","completed_at":"2026-12-18T05:25:28Z","check_suite":{"id":135757642733},"app":{"id":15368,"slug":"github-actions"},"details_url":"https://github.com/example/app/actions/runs/50232123481/job/154924384513"},` +
		`{"id":154924384384,"name":"Build and sign Android for the exact merge result","status":"completed","conclusion":"skipped","started_at":"2026-12-18T05:25:29Z","completed_at":"2026-12-18T05:25:28Z","check_suite":{"id":135757642733},"app":{"id":15368,"slug":"github-actions"},"details_url":"https://github.com/example/app/actions/runs/50232123481/job/154924384384"},` +
		`{"id":154924383458,"name":"Verify release PR and pin its merge result","status":"completed","conclusion":"skipped","started_at":"2026-12-18T05:25:29Z","completed_at":"2026-12-18T05:25:28Z","check_suite":{"id":135757642733},"app":{"id":15368,"slug":"github-actions"},"details_url":"https://github.com/example/app/actions/runs/50232123481/job/154924383458"},` +
		`{"id":154924382848,"name":"HarmonyOS native, ArkTS & HAP verification","status":"completed","conclusion":"skipped","started_at":"2026-12-18T05:25:29Z","completed_at":"2026-12-18T05:25:28Z","check_suite":{"id":135757642571},"app":{"id":15368,"slug":"github-actions"},"details_url":"https://github.com/example/app/actions/runs/50232123412/job/154924382848"},` +
		`{"id":154924381024,"name":"Python Static Delta Guards","status":"completed","conclusion":"cancelled","started_at":"2026-12-18T05:25:28Z","completed_at":"2026-12-18T05:25:29Z","check_suite":{"id":135757642772},"app":{"id":15368,"slug":"github-actions"},"details_url":"https://github.com/example/app/actions/runs/50232123496/job/154924381024"},` +
		`{"id":154924380977,"name":"Android release compile selection","status":"completed","conclusion":"success","started_at":"2026-12-18T05:25:34Z","completed_at":"2026-12-18T05:25:38Z","check_suite":{"id":135757642811},"app":{"id":15368,"slug":"github-actions"},"details_url":"https://github.com/example/app/actions/runs/50232123515/job/154924380977"},` +
		`{"id":154924380135,"name":"Core UI Governance","status":"completed","conclusion":"success","started_at":"2026-12-18T05:25:46Z","completed_at":"2026-12-18T05:25:54Z","check_suite":{"id":135757642608},"app":{"id":15368,"slug":"github-actions"},"details_url":"https://github.com/example/app/actions/runs/50232123425/job/154924380135"}]}`
	const realRuns = `{"total_count":7,"workflow_runs":[` +
		`{"id":50232123425,"workflow_id":452584667,"check_suite_id":135757642608},` +
		`{"id":50232123515,"workflow_id":455319301,"check_suite_id":135757642811},` +
		`{"id":50232123496,"workflow_id":453312575,"check_suite_id":135757642772},` +
		`{"id":50232123481,"workflow_id":423773866,"check_suite_id":135757642733},` +
		`{"id":50232123412,"workflow_id":441487691,"check_suite_id":135757642571},` +
		`{"id":50232124291,"workflow_id":423773866,"check_suite_id":135757644533},` +
		`{"id":50232124316,"workflow_id":453312575,"check_suite_id":135757644581}]}`

	var lookups atomic.Int32
	got := readCheckRunsFixtureWithWorkflows(t, noStatus, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, realRuns)
	}, &lookups, realChecks)
	if lookups.Load() != 1 {
		t.Fatalf("actions/runs requests = %d, want 1", lookups.Load())
	}
	if got.Checks() != "success" || got.FailingCheck().Count() != 0 {
		t.Fatalf("Checks()=%q failing=%+v, want success with 0 failures", got.Checks(), got.FailingCheck())
	}
}

func TestReadGitHubChecksNewerSkippedSameWorkflowGuardsTimeouts(t *testing.T) {
	const noStatus = `{"state":"success","total_count":0}`
	const realTimeout = `{"id":154892122400,"name":"iOS and Watch / Unsigned iOS and Watch build (Xcode 26.0)","status":"completed","conclusion":"cancelled","started_at":"2026-12-18T04:06:53Z","completed_at":"2026-12-18T05:07:41Z","check_suite":{"id":135731544438},"app":{"id":15368,"slug":"github-actions"},"details_url":"https://github.com/example/app/actions/runs/50222027041/job/154892122400"}`
	const realNoRunner = `{"id":154782977487,"name":"desktop / Update from a local feed (macOS)","status":"completed","conclusion":"cancelled","started_at":"2026-12-18T00:08:21Z","completed_at":"2026-12-18T00:23:23Z","check_suite":{"id":135646494235},"app":{"id":15368,"slug":"github-actions"},"details_url":"https://github.com/example/app/actions/runs/50189087561/job/154782977487"}`
	never := func(started, completed string) string {
		return checkRunJSON(154924386541, "Merge the verified release PR", "completed", "cancelled", started, completed, 135757642733, 50232123481)
	}
	cases := []struct {
		name        string
		cancelled   string
		cancelledID int64
		checkName   string
		suite       int64
		wantGreen   bool
	}{
		{"real 60.8m job timeout stays failure", realTimeout, 154892122400, "iOS and Watch / Unsigned iOS and Watch build (Xcode 26.0)", 135731544438, false},
		{"real 15m runner never acquired stays failure", realNoRunner, 154782977487, "desktop / Update from a local feed (macOS)", 135646494235, false},
		{"extreme negative skew -1h stays failure", never("2026-12-18T06:25:29Z", "2026-12-18T05:25:29Z"), 154924386541, "Merge the verified release PR", 135757642733, false},
		{"never ran, completed == started", never("2026-12-18T05:25:29Z", "2026-12-18T05:25:29Z"), 154924386541, "Merge the verified release PR", 135757642733, true},
		{"never ran, completed 1s before started", never("2026-12-18T05:25:29Z", "2026-12-18T05:25:28Z"), 154924386541, "Merge the verified release PR", 135757642733, true},
		{"never ran, completed 1s after started", never("2026-12-18T05:25:28Z", "2026-12-18T05:25:29Z"), 154924386541, "Merge the verified release PR", 135757642733, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			skipped := checkRunJSON(tc.cancelledID+7000, tc.checkName, "completed", "skipped", "2026-12-18T05:25:30Z", "2026-12-18T05:25:30Z", 135999999999, 59999999999)
			wfRuns := fmt.Sprintf(`{"total_count":2,"workflow_runs":[{"id":59999999999,"workflow_id":4242,"check_suite_id":135999999999},{"id":50000000001,"workflow_id":4242,"check_suite_id":%d}]}`, tc.suite)
			var lookups atomic.Int32
			got := readCheckRunsFixtureWithWorkflows(t, noStatus, func(w http.ResponseWriter, _ *http.Request) {
				_, _ = fmt.Fprint(w, wfRuns)
			}, &lookups, checkRunsPageJSON(2, skipped, tc.cancelled))
			if tc.wantGreen {
				if got.Checks() != "success" || lookups.Load() != 1 {
					t.Fatalf("Checks()=%q lookups=%d failing=%+v, want success with 1 lookup", got.Checks(), lookups.Load(), got.FailingCheck())
				}
				return
			}
			fc := got.FailingCheck()
			if got.Checks() != "failure" || fc.ID() != tc.cancelledID || fc.Conclusion() != "cancelled" || lookups.Load() != 0 {
				t.Fatalf("Checks()=%q id=%d conclusion=%q lookups=%d, want failure id=%d cancelled lookups=0",
					got.Checks(), fc.ID(), fc.Conclusion(), lookups.Load(), tc.cancelledID)
			}
		})
	}

	// Chained cancellation guard: a completed cancelled run never supersedes an earlier real
	// timeout or runner-acquisition cancellation, so inserting a never-ran cancellation before a
	// skipped run cannot hide the real failure.
	chainWF := `{"total_count":3,"workflow_runs":[{"id":50222027041,"workflow_id":4242,"check_suite_id":135731544438},{"id":50232123481,"workflow_id":4242,"check_suite_id":135757642733},{"id":59999999999,"workflow_id":4242,"check_suite_id":135999999999}]}`
	for _, tc := range []struct {
		name      string
		runs      []string
		wantGreen bool
	}{
		{
			name: "timeout -> never-ran 0s -> skipped stays failure",
			runs: []string{
				checkRunJSON(154924393395, "iOS and Watch / Unsigned iOS and Watch build (Xcode 26.0)", "completed", "skipped", "2026-12-18T05:25:30Z", "2026-12-18T05:25:30Z", 135999999999, 59999999999),
				checkRunJSON(154924386541, "iOS and Watch / Unsigned iOS and Watch build (Xcode 26.0)", "completed", "cancelled", "2026-12-18T05:25:29Z", "2026-12-18T05:25:29Z", 135757642733, 50232123481),
				realTimeout,
			},
		},
		{
			name: "runner never acquired -> never-ran -1s -> skipped stays failure",
			runs: []string{
				checkRunJSON(154924393395, "desktop / Update from a local feed (macOS)", "completed", "skipped", "2026-12-18T05:25:30Z", "2026-12-18T05:25:30Z", 135999999999, 59999999999),
				checkRunJSON(154924386541, "desktop / Update from a local feed (macOS)", "completed", "cancelled", "2026-12-18T05:25:29Z", "2026-12-18T05:25:28Z", 135757642733, 50232123481),
				strings.Replace(realNoRunner, "135646494235", "135731544438", 1),
			},
		},
		{
			name: "timeout -> never-ran -> passed is success",
			runs: []string{
				checkRunJSON(154924393395, "iOS and Watch / Unsigned iOS and Watch build (Xcode 26.0)", "completed", "success", "2026-12-18T05:25:30Z", "2026-12-18T05:30:00Z", 135999999999, 59999999999),
				checkRunJSON(154924386541, "iOS and Watch / Unsigned iOS and Watch build (Xcode 26.0)", "completed", "cancelled", "2026-12-18T05:25:29Z", "2026-12-18T05:25:29Z", 135757642733, 50232123481),
				realTimeout,
			},
			wantGreen: true,
		},
		{
			name: "two never-ran -> skipped is success",
			runs: []string{
				checkRunJSON(154924393395, "Merge the verified release PR", "completed", " skipped ", "2026-12-18T05:25:30Z", "2026-12-18T05:25:30Z", 135999999999, 59999999999),
				checkRunJSON(154924386541, "Merge the verified release PR", "completed", "cancelled", "2026-12-18T05:25:29Z", "2026-12-18T05:25:29Z", 135757642733, 50232123481),
				checkRunJSON(154924380000, "Merge the verified release PR", "completed", "cancelled", "2026-12-18T05:25:28Z", "2026-12-18T05:25:28Z", 135731544438, 50222027041),
			},
			wantGreen: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := readCheckRunsFixtureWithWorkflows(t, noStatus, func(w http.ResponseWriter, _ *http.Request) {
				_, _ = fmt.Fprint(w, chainWF)
			}, nil, checkRunsPageJSON(len(tc.runs), tc.runs...))
			want := "failure"
			if tc.wantGreen {
				want = "success"
			}
			if got.Checks() != want {
				t.Fatalf("Checks()=%q failing=%+v, want %q", got.Checks(), got.FailingCheck(), want)
			}
		})
	}
}

// TestReadGitHubChecksCancelledToRerunFailureReplay replays one head through the same GitHub snapshots an
// Agent sees over time: a lone cancelled run, its in-flight re-run, then the failed re-run. The #34709
// supersession filter drops the cancelled run only once a newer executed/in-flight run exists, and the final
// failure keeps one distinct identity (the same check name) so routing can recognize a new failure episode.
func TestReadGitHubChecksCancelledToRerunFailureReplay(t *testing.T) {
	const head = "c0ffee1234567890"
	noStatus := `{"state":"success","total_count":0}`
	cancelled := checkRunJSON(100, "Go Tests", "completed", "cancelled", "2026-12-26T10:00:00Z", "2026-12-26T10:00:01Z", 10, 1000)
	running := checkRunJSON(200, "Go Tests", "in_progress", "", "2026-12-26T10:05:00Z", "", 20, 2000)
	failed := checkRunJSON(200, "Go Tests", "completed", "failure", "2026-12-26T10:05:00Z", "2026-12-26T10:12:00Z", 20, 2000)
	passed := checkRunJSON(300, "Go Tests", "completed", "success", "2026-12-26T10:15:00Z", "2026-12-26T10:20:00Z", 20, 3000)
	pages := []string{
		checkRunsPageJSON(1, cancelled),
		checkRunsPageJSON(2, cancelled, running),
		checkRunsPageJSON(2, cancelled, failed),
		checkRunsPageJSON(2, cancelled, passed),
	}
	workflows := `{"total_count":2,"workflow_runs":[` +
		`{"id":1000,"workflow_id":1001,"check_suite_id":10},` +
		`{"id":2000,"workflow_id":1001,"check_suite_id":20}]}`
	var phase atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		base := "/repos/example/app/commits/" + head
		switch uri := r.URL.RequestURI(); {
		case uri == "/repos/example/app/pulls/12":
			_, _ = fmt.Fprintf(w, `{"state":"open","head":{"sha":%q}}`, head)
		case uri == "/repos/example/app/pulls/12/reviews?per_page=100":
			_, _ = fmt.Fprint(w, `[]`)
		case uri == base+"/status":
			_, _ = fmt.Fprint(w, noStatus)
		case uri == base+"/check-runs?per_page=100&filter=latest":
			_, _ = fmt.Fprint(w, pages[phase.Load()])
		case strings.HasPrefix(uri, "/repos/example/app/actions/runs?head_sha="+head):
			_, _ = fmt.Fprint(w, workflows)
		default:
			http.Error(w, "unexpected: "+uri, http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cases := []struct {
		checks, digest, conclusion string
		count                      int
	}{
		{"failure", "go tests:cancelled", "cancelled", 1}, // first snapshot: only the cancelled run
		{"pending", "", "", 0},                            // re-run in flight supersedes it; no failing check
		{"failure", "go tests", "failure", 1},             // the re-run fails: real failure identity, new episode
		{"success", "", "", 0},                            // a later re-run passes in the same suite: green again
	}
	for i, want := range cases {
		phase.Store(int32(i))
		got, _, err := prfacts.ReadGitHubPRStatus(context.Background(), httpGetter(srv), "example/app", 12, false)
		if err != nil {
			t.Fatalf("phase %d: ReadGitHubPRStatus: %v", i, err)
		}
		fc := got.FailingCheck()
		if got.Checks() != want.checks || fc.Digest() != want.digest || fc.Count() != want.count || fc.Conclusion() != want.conclusion {
			t.Fatalf("phase %d: Checks=%q Digest=%q Count=%d Conclusion=%q, want %+v",
				i, got.Checks(), fc.Digest(), fc.Count(), fc.Conclusion(), want)
		}
	}
}

// TestCIFailureEventIDEpisodeReplay locks the durable event identity across the same time series: a failure
// without an armed episode keeps the historical base key, while an armed episode (a failure after a non-failure
// pass) carries a stable time suffix across every later poll, and different episodes get different keys.
func TestCIFailureEventIDEpisodeReplay(t *testing.T) {
	episode := time.Date(2026, 12, 26, 10, 12, 0, 0, time.UTC)
	suffix := episode.Format(time.RFC3339Nano)
	base := "checks:go tests"
	cases := []struct {
		name, digest, want string
		id                 int64
		checkName          string
		episodeAt          time.Time
	}{
		{"first observation keeps base", "go tests", base, 0, "", time.Time{}},
		{"cancelled digest is distinct from real failure", "go tests:cancelled", "checks:go tests:cancelled", 0, "", time.Time{}},
		{"real failure digest stays historical base", "go tests", base, 0, "", time.Time{}},
		{"armed episode is stable across polls", "go tests", base + "#" + suffix, 0, "", episode},
		{"numeric id fallback keeps prefix", "", "check:9001#" + suffix, 9001, "", episode},
		{"name fallback keeps prefix", "", "check:lint#" + suffix, 0, "lint", episode},
		{"generic fallback without episode", "", "checks:failure", 0, "", time.Time{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := prfacts.CIFailureEventID(tc.digest, tc.id, tc.checkName, tc.episodeAt)
			if got != tc.want {
				t.Fatalf("CIFailureEventID = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestFailureEpisodeAtReplay pins the episode boundaries the router relies on: first observation and legacy
// failures stay unarmed, a non-failure -> failure pass starts a stable episode, and later failure polls carry it.
func TestFailureEpisodeAtReplay(t *testing.T) {
	at := time.Date(2026, 12, 26, 10, 12, 0, 0, time.UTC)
	prev := at.Add(-10 * time.Minute)
	cases := []struct {
		name, current, previous string
		prevEpisode             time.Time
		want                    time.Time
	}{
		{"first observation unarmed", "failure", "", time.Time{}, time.Time{}},
		{"failure after pending arms", "failure", "pending", time.Time{}, at},
		{"failure after success arms", "failure", "success", time.Time{}, at},
		{"continuing failure carries episode", "failure", "failure", prev, prev},
		{"legacy failure without episode stays unarmed", "failure", "failure", time.Time{}, time.Time{}},
		{"pending clears episode", "pending", "failure", prev, time.Time{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := prfacts.FailureEpisodeAt(tc.current, tc.previous, tc.prevEpisode, at)
			if !got.Equal(tc.want) {
				t.Fatalf("FailureEpisodeAt = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestReadGitHubChecksCancelledAndFailedRerunConsecutiveDigests locks the P1 identity split when the 10-minute
// poll misses the in-flight pending state or the workflow lookup fails to supersede the cancelled run: the
// cancelled snapshot carries the ":cancelled" digest and the genuine failed re-run the plain name digest, so the
// routed event id changes without any non-failure aggregate snapshot in between.
func TestReadGitHubChecksCancelledAndFailedRerunConsecutiveDigests(t *testing.T) {
	const noStatus = `{"state":"success","total_count":0}`
	workflowFailure := func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "workflow lookup unavailable", http.StatusInternalServerError)
	}
	cancelled := checkRunJSON(100, "Go Tests", "completed", "cancelled", "2026-12-26T10:00:00Z", "2026-12-26T10:00:01Z", 10, 1000)
	failedRerun := checkRunJSON(200, "Go Tests", "completed", "failure", "2026-12-26T10:05:00Z", "2026-12-26T10:12:00Z", 20, 2000)

	first := readCheckRunsFixtureWithWorkflows(t, noStatus, workflowFailure, nil, checkRunsPageJSON(1, cancelled))
	if got := first.FailingCheck().Digest(); got != "go tests:cancelled" {
		t.Fatalf("cancelled-only digest=%q, want go tests:cancelled", got)
	}
	second := readCheckRunsFixtureWithWorkflows(t, noStatus, workflowFailure, nil, checkRunsPageJSON(1, failedRerun))
	if got := second.FailingCheck().Digest(); got != "go tests" {
		t.Fatalf("failed re-run digest=%q, want go tests", got)
	}
	if first.FailingCheck().Digest() == second.FailingCheck().Digest() {
		t.Fatal("cancelled and genuine failure must not share a digest identity")
	}
}

// TestReadGitHubChecksMixedCancelledAndFailedChecksReissueIdentity covers another way the aggregate Checks stays
// "failure" continuously: A stays red while B is first cancelled and later really fails. The mixed digest changes.
func TestReadGitHubChecksMixedCancelledAndFailedChecksReissueIdentity(t *testing.T) {
	const noStatus = `{"state":"success","total_count":0}`
	workflowFailure := func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "workflow lookup unavailable", http.StatusInternalServerError)
	}
	lintFailure := checkRunJSON(100, "lint", "completed", "failure", "2026-12-26T10:00:00Z", "2026-12-26T10:01:00Z", 10, 1000)
	testCancelled := checkRunJSON(101, "test", "completed", "cancelled", "2026-12-26T10:00:00Z", "2026-12-26T10:00:01Z", 10, 1000)
	testFailed := checkRunJSON(201, "test", "completed", "failure", "2026-12-26T10:05:00Z", "2026-12-26T10:12:00Z", 20, 2000)

	cancelledPhase := readCheckRunsFixtureWithWorkflows(t, noStatus, workflowFailure, nil,
		checkRunsPageJSON(2, lintFailure, testCancelled))
	if got := cancelledPhase.FailingCheck().Digest(); got != "lint,test:cancelled" {
		t.Fatalf("mixed cancelled digest=%q, want lint,test:cancelled", got)
	}
	failedPhase := readCheckRunsFixtureWithWorkflows(t, noStatus, workflowFailure, nil,
		checkRunsPageJSON(2, lintFailure, testFailed))
	if got := failedPhase.FailingCheck().Digest(); got != "lint,test" {
		t.Fatalf("mixed real-failure digest=%q, want lint,test", got)
	}
}

// TestReadGitHubChecksSameNamedFailuresFromDistinctProvidersCountedSeparately locks P2: two same-named failing runs
// from different apps/workflows are two checks even though the name-only digest stays one stable key; a legacy
// status with the same name is merged away without merging the two runs.
func TestReadGitHubChecksSameNamedFailuresFromDistinctProvidersCountedSeparately(t *testing.T) {
	const noStatus = `{"state":"success","total_count":0}`
	runA := `{"id":100,"name":"build","status":"completed","conclusion":"failure","app":{"id":1,"slug":"app-a"}}`
	runB := `{"id":200,"name":"build","status":"completed","conclusion":"failure","app":{"id":2,"slug":"app-b"}}`
	got := readCheckRunsFixture(t, noStatus, checkRunsPageJSON(2, runA, runB))
	if fc := got.FailingCheck(); fc.Count() != 2 || fc.Digest() != "build" {
		t.Fatalf("count=%d digest=%q, want 2 / build", fc.Count(), fc.Digest())
	}

	status := `{"state":"failure","total_count":1,"statuses":[{"id":9,"context":"build","state":"failure"}]}`
	withStatus := readCheckRunsFixture(t, status, checkRunsPageJSON(2, runA, runB))
	if fc := withStatus.FailingCheck(); fc.Count() != 2 || fc.Digest() != "build" {
		t.Fatalf("with legacy status count=%d digest=%q, want 2 / build (status merged, runs kept)", fc.Count(), fc.Digest())
	}
}

// TestReadGitHubChecksTruncatedCancelledDigest distinguishes an all-cancelled truncated page from a mixed one so a
// later genuine failure after truncation still re-announces.
func TestReadGitHubChecksTruncatedCancelledDigest(t *testing.T) {
	const noStatus = `{"state":"success","total_count":0}`
	cancelled := checkRunJSON(100, "Go Tests", "completed", "cancelled", "2026-12-26T10:00:00Z", "2026-12-26T10:00:01Z", 10, 1000)
	failure := checkRunJSON(200, "Lint", "completed", "failure", "2026-12-26T10:01:00Z", "2026-12-26T10:02:00Z", 10, 1000)

	allCancelled := readCheckRunsFixtureWithWorkflows(t, noStatus, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "workflow lookup unavailable", http.StatusInternalServerError)
	}, nil, checkRunsPageJSON(3, cancelled))
	if fc := allCancelled.FailingCheck(); fc.Digest() != "truncated:cancelled" || fc.Count() != 1 {
		t.Fatalf("all-cancelled truncated: digest=%q count=%d, want truncated:cancelled / 1", fc.Digest(), fc.Count())
	}
	mixed := readCheckRunsFixtureWithWorkflows(t, noStatus, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "workflow lookup unavailable", http.StatusInternalServerError)
	}, nil, checkRunsPageJSON(3, failure, cancelled))
	if fc := mixed.FailingCheck(); fc.Digest() != "truncated" || fc.Count() != 2 {
		t.Fatalf("mixed truncated: digest=%q count=%d, want truncated / 2", fc.Digest(), fc.Count())
	}
}

func TestReadGitHubPRStatusReviewerBotCaseDeletedAndOrder(t *testing.T) {
	const head = "deadbeef"
	serve := func(t *testing.T, reviewsJSON string) prfacts.GitHubPRStatus {
		t.Helper()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == "/repos/org/repo/pulls/7":
				_, _ = fmt.Fprintf(w, `{"number":7,"state":"open","head":{"sha":%q},"user":{"login":"Author"}}`, head)
			case r.URL.Path == "/repos/org/repo/pulls/7/reviews":
				_, _ = fmt.Fprint(w, reviewsJSON)
			case r.URL.Path == "/repos/org/repo/commits/"+head+"/status":
				_, _ = fmt.Fprint(w, `{"state":"success","total_count":0}`)
			case r.URL.Path == "/repos/org/repo/commits/"+head+"/check-runs":
				_, _ = fmt.Fprint(w, `{"total_count":0,"check_runs":[]}`)
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(srv.Close)
		got, _, err := prfacts.ReadGitHubPRStatus(context.Background(), httpGetter(srv), "org/repo", 7, false)
		if err != nil {
			t.Fatalf("ReadGitHubPRStatus: %v", err)
		}
		return got
	}

	t.Run("bot suffix login and lowercase bot type do not satisfy currentHeadReviewed", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			reviews string
		}{
			{
				name:    "bot suffix with empty user type",
				reviews: `[{"id":11,"state":"COMMENTED","commit_id":"deadbeef","submitted_at":"2026-12-27T10:00:00Z","user":{"login":"copilot-reviewer[bot]","type":""}}]`,
			},
			{
				name:    "lowercase bot user type",
				reviews: `[{"id":12,"state":"APPROVED","commit_id":"deadbeef","submitted_at":"2026-12-27T10:00:00Z","user":{"login":"ci-helper","type":"bot"}}]`,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				got := serve(t, tc.reviews)
				if got.CurrentHeadReviewed() == nil || *got.CurrentHeadReviewed() {
					t.Fatalf("CurrentHeadReviewed() = %v, want false for bot review", got.CurrentHeadReviewed())
				}
			})
		}
	})

	t.Run("case-differing login approval clears earlier changes_requested", func(t *testing.T) {
		reviews := `[
			{"id":10,"state":"CHANGES_REQUESTED","commit_id":"deadbeef","submitted_at":"2026-12-27T10:00:00Z","user":{"login":"Alice","type":"User"}},
			{"id":20,"state":"APPROVED","commit_id":"deadbeef","submitted_at":"2026-12-27T10:05:00Z","user":{"login":"alice","type":"User"}}
		]`
		got := serve(t, reviews)
		if got.Review() != "approved" {
			t.Fatalf("Review() = %q, want approved", got.Review())
		}
		if got.ChangesRequestedAt() != nil {
			t.Fatalf("ChangesRequestedAt() = %v, want nil", got.ChangesRequestedAt())
		}
	})

	t.Run("out-of-order dated reviews keep newer decision", func(t *testing.T) {
		reviews := `[
			{"id":20,"state":"APPROVED","commit_id":"deadbeef","submitted_at":"2026-12-27T10:05:00Z","user":{"login":"alice","type":"User"}},
			{"id":10,"state":"CHANGES_REQUESTED","commit_id":"deadbeef","submitted_at":"2026-12-27T10:00:00Z","user":{"login":"Alice","type":"User"}}
		]`
		got := serve(t, reviews)
		if got.Review() != "approved" {
			t.Fatalf("Review() = %q, want approved", got.Review())
		}
	})

	t.Run("distinct deleted-account reviews do not overwrite each other", func(t *testing.T) {
		reviews := `[
			{"id":10,"state":"CHANGES_REQUESTED","commit_id":"deadbeef","submitted_at":"2026-12-27T10:00:00Z","user":{}},
			{"id":20,"state":"DISMISSED","commit_id":"deadbeef","submitted_at":"2026-12-27T10:05:00Z","user":{}}
		]`
		got := serve(t, reviews)
		if got.Review() != "changes_requested" {
			t.Fatalf("Review() = %q, want changes_requested", got.Review())
		}
	})
}

func TestReadGitHubChecksWorkflowRunIDFromQueryFragmentAndPathCollisionURLs(t *testing.T) {
	const noStatus = `{"state":"success","total_count":0}`
	for _, tc := range []struct {
		name       string
		cancelURL  string
		passURL    string
		conclusion string
	}{
		{
			name:       "query string on run url without check_suite id",
			cancelURL:  "https://github.com/org/repo/actions/runs/1000?check_suite_focus=true",
			passURL:    "https://github.com/org/repo/actions/runs/2000?check_suite_focus=true",
			conclusion: "cancelled",
		},
		{
			name:       "fragment on run url without check_suite id",
			cancelURL:  "https://github.com/org/repo/actions/runs/1000#step:1:1",
			passURL:    "https://github.com/org/repo/actions/runs/2000#step:2:1",
			conclusion: "cancelled",
		},
		{
			name:       "repo path collision containing actions/runs prefix",
			cancelURL:  "https://github.com/actions/runs/actions/runs/1000/job/100",
			passURL:    "https://github.com/actions/runs/actions/runs/2000/job/200",
			conclusion: " cancelled ",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cancelled := fmt.Sprintf(
				`{"id":100,"name":"Go Tests","status":"completed","conclusion":%q,"started_at":"2026-12-27T10:00:00Z","completed_at":"2026-12-27T10:00:01Z","app":{"id":15368,"slug":"github-actions"},"details_url":%q}`,
				tc.conclusion, tc.cancelURL,
			)
			passed := fmt.Sprintf(
				`{"id":200,"name":"Go Tests","status":"completed","conclusion":"success","started_at":"2026-12-27T10:01:00Z","completed_at":"2026-12-27T10:02:00Z","app":{"id":15368,"slug":"github-actions"},"details_url":%q}`,
				tc.passURL,
			)
			var actionsReqs atomic.Int32
			got := readCheckRunsFixtureWithWorkflows(t, noStatus, func(w http.ResponseWriter, _ *http.Request) {
				_, _ = fmt.Fprint(w, `{"total_count":2,"workflow_runs":[{"id":1000,"workflow_id":1001,"check_suite_id":10},{"id":2000,"workflow_id":1001,"check_suite_id":20}]}`)
			}, &actionsReqs, checkRunsPageJSON(2, passed, cancelled))
			if actionsReqs.Load() != 1 {
				t.Fatalf("actions/runs requests = %d, want 1", actionsReqs.Load())
			}
			if got.Checks() != "success" {
				t.Fatalf("Checks() = %q, want success (failing=%+v)", got.Checks(), got.FailingCheck())
			}
		})
	}
}

func TestRapidReadGitHubPRStatusReviewPermutationInvariance(t *testing.T) {
	type reviewRow struct {
		ID          int64  `json:"id"`
		State       string `json:"state"`
		CommitID    string `json:"commit_id"`
		SubmittedAt string `json:"submitted_at"`
		User        struct {
			Login string `json:"login"`
			Type  string `json:"type"`
		} `json:"user"`
	}
	const head = "abc1234"
	baseTime := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)

	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, 8).Draw(rt, "n")
		rows := make([]reviewRow, n)
		for i := range rows {
			loginBase := rapid.SampledFrom([]string{"alice", "ALICE", "bob", "Bob", "helper[bot]", ""}).Draw(rt, "login")
			state := rapid.SampledFrom([]string{"APPROVED", "CHANGES_REQUESTED", "DISMISSED", "COMMENTED"}).Draw(rt, "state")
			userType := rapid.SampledFrom([]string{"User", "Bot", "bot", ""}).Draw(rt, "type")
			offsetSec := rapid.IntRange(0, 60).Draw(rt, "offsetSec")
			r := reviewRow{
				ID:          int64(i + 1),
				State:       state,
				CommitID:    head,
				SubmittedAt: baseTime.Add(time.Duration(offsetSec) * time.Second).Format(time.RFC3339),
			}
			r.User.Login = loginBase
			r.User.Type = userType
			rows[i] = r
		}
		reversed := slices.Clone(rows)
		slices.Reverse(reversed)

		eval := func(list []reviewRow) prfacts.GitHubPRStatus {
			raw, err := json.Marshal(list)
			if err != nil {
				rt.Fatal(err)
			}
			get := func(_ context.Context, path string, out any) error {
				switch {
				case path == "/repos/org/repo/pulls/1":
					return json.Unmarshal([]byte(`{"number":1,"state":"open","head":{"sha":"abc1234"},"user":{"login":"author"}}`), out)
				case strings.HasPrefix(path, "/repos/org/repo/pulls/1/reviews"):
					return json.Unmarshal(raw, out)
				case strings.HasSuffix(path, "/status"):
					return json.Unmarshal([]byte(`{"state":"success","total_count":0}`), out)
				default:
					return json.Unmarshal([]byte(`{"total_count":0,"check_runs":[]}`), out)
				}
			}
			got, _, err := prfacts.ReadGitHubPRStatus(context.Background(), get, "org/repo", 1, false)
			if err != nil {
				rt.Fatal(err)
			}
			return got
		}

		a := eval(rows)
		b := eval(reversed)
		if a.Review() != b.Review() {
			rt.Fatalf("Review() depended on order: forward=%q reverse=%q", a.Review(), b.Review())
		}
		if *a.CurrentHeadReviewed() != *b.CurrentHeadReviewed() {
			rt.Fatalf("CurrentHeadReviewed() depended on order: forward=%v reverse=%v", *a.CurrentHeadReviewed(), *b.CurrentHeadReviewed())
		}
		if a.ActionableReview() != b.ActionableReview() {
			rt.Fatalf("ActionableReview() depended on order: forward=%+v reverse=%+v", a.ActionableReview(), b.ActionableReview())
		}
	})
}
