package platformtest

import (
	"cmp"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
)

func CheckRunsServer(t *testing.T, head, reviews string, checkRuns func(page int) string, workflowRuns ...string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.RequestURI() {
		case "/repos/example/app/pulls/12":
			_, _ = fmt.Fprintf(w, `{"state":"open","head":{"sha":%q},"user":{"login":"author"}}`, head)
		case "/repos/example/app/pulls/12/reviews?per_page=100":
			_, _ = fmt.Fprint(w, cmp.Or(reviews, `[]`))
		case "/repos/example/app/issues/12/comments?per_page=100":
			_, _ = fmt.Fprint(w, `[]`)
		case "/repos/example/app/commits/" + head + "/status":
			_, _ = fmt.Fprint(w, `{"state":"success","total_count":0}`)
		case "/repos/example/app/commits/" + head + "/check-runs?per_page=100&filter=latest":
			_, _ = fmt.Fprint(w, checkRuns(1))
		case "/repos/example/app/commits/" + head + "/check-runs?per_page=100&filter=latest&page=2":
			_, _ = fmt.Fprint(w, checkRuns(2))
		case "/repos/example/app/actions/runs?head_sha=" + head + "&per_page=100":
			if len(workflowRuns) > 0 && workflowRuns[0] == "ERR" {
				http.Error(w, "actions unavailable", http.StatusInternalServerError)
			} else if len(workflowRuns) > 0 && workflowRuns[0] != "" {
				_, _ = fmt.Fprint(w, workflowRuns[0])
			} else {
				http.Error(w, "unexpected: "+r.URL.RequestURI(), http.StatusNotFound)
			}
		default:
			http.Error(w, "unexpected: "+r.URL.RequestURI(), http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func PaginatedChecks(phase *int) func(int) string {
	return func(page int) string {
		if page == 1 && *phase == 0 {
			return `{"total_count":3,"check_runs":[{"id":1001,"name":"Go  Test","status":"completed","conclusion":"failure"},{"id":1002,"name":"ok-1","status":"completed","conclusion":"success"}]}`
		}
		if page == 1 {
			return `{"total_count":3,"check_runs":[{"id":2001,"name":"Lint","status":"completed","conclusion":"failure"},{"id":1002,"name":"ok-1","status":"completed","conclusion":"success"}]}`
		}
		if *phase == 0 {
			return `{"total_count":3,"check_runs":[{"id":2001,"name":"Lint","status":"completed","conclusion":"failure"}]}`
		}
		return `{"total_count":3,"check_runs":[{"id":3001,"name":"go test","status":"completed","conclusion":"failure"}]}`
	}
}

func TruncatedChecks(phase *int) func(int) string {
	return func(page int) string {
		if page > 1 {
			return `{"total_count":1500,"check_runs":[]}`
		}
		if *phase == 0 {
			return `{"total_count":1500,"check_runs":[{"id":101,"name":"check-a","status":"completed","conclusion":"failure"}]}`
		}
		return `{"total_count":1500,"check_runs":[{"id":202,"name":"check-b","status":"completed","conclusion":"failure"}]}`
	}
}

func ConflictServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/repos/example/repo/pulls/304":
			fmt.Fprint(w, `{"state":"open","mergeable":false,"mergeable_state":"dirty","user":{"login":"owner"},"head":{"sha":"head"},"base":{"sha":"base"}}`)
		case "/user":
			fmt.Fprint(w, `{"login":"owner"}`)
		case "/repos/example/repo/pulls/304/reviews":
			fmt.Fprint(w, `[]`)
		case "/repos/example/repo/commits/head/status":
			fmt.Fprint(w, `{"total_count":0}`)
		case "/repos/example/repo/commits/head/check-runs":
			fmt.Fprint(w, `{"check_runs":[]}`)
		default:
			t.Errorf("unexpected request %s", r.URL)
			http.Error(w, "unexpected", 404)
		}
	}))
	return srv
}

// CINotification mirrors a failed-run notification of the given source with an explicit PR tag.
func CINotification(source, url string, at time.Time) assistantwire.InboxRound {
	thing := connector.InboxThing{
		Thread: "ci:example/app@feature", Last: at.Format(time.RFC3339Nano), At: at,
		Kind: "ci_failed", Label: "CI failed", Sender: "GitHub Actions", Tier: connector.TierAction,
		Title: "CI failed on feature", URL: "https://github.com/example/app/actions?query=branch%3Afeature",
		Tags: []connector.Tag{
			{Key: connector.TagRepo, Value: "example/app"},
			{Key: connector.TagBranch, Value: "feature"},
			{Key: connector.TagExternalObject, Value: url},
		},
	}
	return assistantwire.InboxRound{Epoch: "test", Seq: 1, Round: assistantwire.RoundPoll, Sources: []assistantwire.InboxSource{
		{ID: source, Name: "GitHub", Things: []connector.InboxThing{thing}},
	}}
}
