package prfacts_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/prfacts"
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
