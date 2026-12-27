package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type testNotificationPayload struct {
	ID         string                    `json:"id"`
	Reason     string                    `json:"reason"`
	UpdatedAt  string                    `json:"updated_at"`
	Subject    testNotificationSubject   `json:"subject"`
	Repository testNotificationRepoEntry `json:"repository"`
}

type testNotificationSubject struct {
	Title string `json:"title"`
	URL   string `json:"url"`
	Type  string `json:"type"`
}

type testNotificationRepoEntry struct {
	FullName string `json:"full_name"`
	HTMLURL  string `json:"html_url"`
}

type detailOutcome int

const (
	detailOK detailOutcome = iota
	detailPerm404
	detailPerm403
	detailRateLimit403Body
	detailRateLimit403RetryAfter
	detailRateLimit403RemainingZero
	detailLowQuota404
	detail429
	detail401
	detail407
	detail408
	detail502
)

type detailEndpointBehavior struct {
	outcome detailOutcome
	title   string
	isPR    bool
	isCI    bool
}

type inboxErrorFixture struct {
	mu           sync.Mutex
	notes        []testNotificationPayload
	endpoints    map[string]detailEndpointBehavior // path -> behavior
	hits         map[string]int                    // path -> GET count
	notModified  bool
	lastModified string
	listPolls    int
	blockPath    string
	blockEntered chan struct{}
	blockRelease chan struct{}
	blockOnce    sync.Once
}

func newInboxErrorFixture() *inboxErrorFixture {
	return &inboxErrorFixture{
		endpoints:    map[string]detailEndpointBehavior{},
		hits:         map[string]int{},
		lastModified: "Mon, 02 Nov 2026 10:00:00 GMT",
	}
}

func (f *inboxErrorFixture) addPR(id, repo string, number int, updatedAt string, outcome detailOutcome) string {
	path := fmt.Sprintf("/repos/%s/pulls/%d", repo, number)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.notes = append(f.notes, testNotificationPayload{
		ID:        id,
		Reason:    "review_requested",
		UpdatedAt: updatedAt,
		Subject: testNotificationSubject{
			Title: fmt.Sprintf("PR %d", number),
			URL:   "https://api.github.com" + path,
			Type:  "PullRequest",
		},
		Repository: testNotificationRepoEntry{
			FullName: repo,
			HTMLURL:  "https://github.com/" + repo,
		},
	})
	f.endpoints[path] = detailEndpointBehavior{
		outcome: outcome,
		title:   fmt.Sprintf("Readable PR %d", number),
		isPR:    true,
	}
	return path
}

func (f *inboxErrorFixture) addIssue(id, repo string, number int, updatedAt string, outcome detailOutcome) string {
	path := fmt.Sprintf("/repos/%s/issues/%d", repo, number)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.notes = append(f.notes, testNotificationPayload{
		ID:        id,
		Reason:    "assign",
		UpdatedAt: updatedAt,
		Subject: testNotificationSubject{
			Title: fmt.Sprintf("Issue %d", number),
			URL:   "https://api.github.com" + path,
			Type:  "Issue",
		},
		Repository: testNotificationRepoEntry{
			FullName: repo,
			HTMLURL:  "https://github.com/" + repo,
		},
	})
	f.endpoints[path] = detailEndpointBehavior{
		outcome: outcome,
		title:   fmt.Sprintf("Readable Issue %d", number),
	}
	return path
}

func (f *inboxErrorFixture) addCI(id, repo, branch, updatedAt string, outcome detailOutcome) string {
	path := "/repos/" + repo
	f.mu.Lock()
	defer f.mu.Unlock()
	f.notes = append(f.notes, testNotificationPayload{
		ID:        id,
		Reason:    "ci_activity",
		UpdatedAt: updatedAt,
		Subject: testNotificationSubject{
			Title: fmt.Sprintf("CI workflow run failed for %s branch", branch),
			URL:   "",
			Type:  "CheckSuite",
		},
		Repository: testNotificationRepoEntry{
			FullName: repo,
			HTMLURL:  "https://github.com/" + repo,
		},
	})
	f.endpoints[path] = detailEndpointBehavior{
		outcome: outcome,
		isCI:    true,
	}
	return path
}

func (f *inboxErrorFixture) hitCount(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hits[path]
}

func (f *inboxErrorFixture) resetHits() {
	f.mu.Lock()
	f.hits = map[string]int{}
	f.mu.Unlock()
}

func (f *inboxErrorFixture) server(t *testing.T) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		block := f.blockPath != "" && r.URL.Path == f.blockPath
		entered, release := f.blockEntered, f.blockRelease
		f.mu.Unlock()
		if block {
			f.blockOnce.Do(func() { close(entered) })
			<-release
		}

		f.mu.Lock()
		defer f.mu.Unlock()
		w.Header().Set("X-RateLimit-Resource", "core")
		w.Header().Set("X-RateLimit-Limit", "5000")
		w.Header().Set("X-RateLimit-Remaining", "4000")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))

		switch r.URL.Path {
		case "/user":
			_, _ = w.Write([]byte(`{"login":"me","id":1}`))
			return
		case "/notifications":
			f.listPolls++
			w.Header().Set("X-Poll-Interval", "60")
			if f.notModified && r.Header.Get("If-Modified-Since") != "" {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			all := append([]testNotificationPayload(nil), f.notes...)
			if since := r.URL.Query().Get("since"); since != "" {
				if at, err := time.Parse(time.RFC3339, since); err == nil {
					filtered := all[:0]
					for _, n := range all {
						if nt, parseErr := time.Parse(time.RFC3339, n.UpdatedAt); parseErr == nil && nt.After(at) {
							filtered = append(filtered, n)
						}
					}
					all = filtered
				}
			}
			per, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
			if per <= 0 || per > 50 {
				per = 50
			}
			page, _ := strconv.Atoi(r.URL.Query().Get("page"))
			page = max(page, 1)
			from, to := min((page-1)*per, len(all)), min(page*per, len(all))
			if to < len(all) {
				q := r.URL.Query()
				q.Set("per_page", strconv.Itoa(per))
				q.Set("page", strconv.Itoa(page+1))
				w.Header().Set("Link", fmt.Sprintf(`<%s/notifications?%s>; rel="next"`, srv.URL, q.Encode()))
			}
			w.Header().Set("Last-Modified", f.lastModified)
			raw, _ := json.Marshal(all[from:to])
			_, _ = w.Write(raw)
			return
		}

		f.hits[r.URL.Path]++

		if beh, ok := f.endpoints[r.URL.Path]; ok {
			switch beh.outcome {
			case detailPerm404:
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"message":"Not Found"}`))
				return
			case detailPerm403:
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"message":"Repository access blocked"}`))
				return
			case detailRateLimit403Body:
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
				return
			case detailRateLimit403RetryAfter:
				w.Header().Set("Retry-After", "60")
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"message":"Forbidden"}`))
				return
			case detailRateLimit403RemainingZero:
				w.Header().Set("X-RateLimit-Remaining", "0")
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"message":"Forbidden"}`))
				return
			case detailLowQuota404:
				w.Header().Set("X-RateLimit-Remaining", "100")
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"message":"Not Found"}`))
				return
			case detail429:
				w.Header().Set("Retry-After", "60")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"message":"Too Many Requests"}`))
				return
			case detail401:
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"message":"Bad credentials"}`))
				return
			case detail407:
				w.WriteHeader(http.StatusProxyAuthRequired)
				_, _ = w.Write([]byte(`{"message":"Proxy Authentication Required"}`))
				return
			case detail408:
				w.WriteHeader(http.StatusRequestTimeout)
				_, _ = w.Write([]byte(`{"message":"Request Timeout"}`))
				return
			case detail502:
				w.WriteHeader(http.StatusBadGateway)
				_, _ = w.Write([]byte(`{"message":"Bad Gateway"}`))
				return
			case detailOK:
				if beh.isCI {
					_, _ = w.Write([]byte(`{"default_branch":"main"}`))
					return
				}
				if beh.isPR {
					_, _ = fmt.Fprintf(w, `{"title":%q,"state":"open","merged":false,"user":{"login":"alice"},"body":"body","html_url":"https://github.com/example-org/example-repo/pull/1","requested_reviewers":[{"login":"me"}]}`, beh.title)
					return
				}
				_, _ = fmt.Fprintf(w, `{"title":%q,"state":"open","user":{"login":"bob"},"body":"body","html_url":"https://github.com/example-org/example-repo/issues/1","comments":0}`, beh.title)
				return
			}
		}

		// Companion endpoints for readable PRs, issues, and CI repos.
		switch {
		case strings.HasSuffix(r.URL.Path, "/comments") || strings.HasSuffix(r.URL.Path, "/reviews") || strings.HasSuffix(r.URL.Path, "/pulls"):
			_, _ = w.Write([]byte(`[]`))
		case strings.Contains(r.URL.Path, "/issues/"):
			_, _ = w.Write([]byte(`{"comments":0}`))
		case strings.HasSuffix(r.URL.Path, "/actions/runs"):
			_, _ = w.Write([]byte(`{"workflow_runs":[]}`))
		case strings.Contains(r.URL.Path, "/branches/"):
			_, _ = w.Write([]byte(`{}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func newTestConnectorForServer(t *testing.T, srv *httptest.Server, now func() time.Time) *Connector {
	t.Helper()
	c := New(Config{Auth: AuthConfig{FromMachine: "mac"}}, "Mac", (&machine{tokens: []string{oldToken}}).fetch)
	c.api = srv.URL
	c.now = now
	c.check(context.Background())
	return c
}

func TestPermanentDetailErrorsDoNotStarveReadableNotifications(t *testing.T) {
	for _, incremental := range []bool{false, true} {
		name := "full_poll"
		if incremental {
			name = "incremental_poll"
		}
		t.Run(name, func(t *testing.T) {
			f := newInboxErrorFixture()
			const totalPermanent = 35 // strictly exceeds default maxDetails (30)
			noteStamp := t1
			if incremental {
				noteStamp = t2
			}
			permPaths := make([]string, 0, totalPermanent)
			for i := range totalPermanent {
				id := fmt.Sprintf("perm-%02d", i)
				switch i % 3 {
				case 0:
					permPaths = append(permPaths, f.addPR(id, "example-org/gone-pr", 100+i, noteStamp, detailPerm404))
				case 1:
					permPaths = append(permPaths, f.addIssue(id, "example-org/blocked-issue", 200+i, noteStamp, detailPerm403))
				default:
					outcome := detailPerm404
					if i%2 == 0 {
						outcome = detailPerm403
					}
					permPaths = append(permPaths, f.addCI(id, fmt.Sprintf("example-org/gone-ci-%02d", i), "main", noteStamp, outcome))
				}
			}
			f.addPR("ok-pr", "example-org/good-repo", 1, noteStamp, detailOK)
			f.addIssue("ok-issue", "example-org/good-repo", 2, noteStamp, detailOK)
			f.addCI("ok-ci", "example-org/good-ci", "main", noteStamp, detailOK)

			srv := f.server(t)
			now, _ := time.Parse(time.RFC3339, t1)
			c := newTestConnectorForServer(t, srv, func() time.Time { return now })

			if incremental {
				// Seed an initial empty poll so the backlog arrives on an incremental poll.
				f.mu.Lock()
				saved := f.notes
				f.notes = nil
				f.mu.Unlock()
				pollInbox(t, c)
				f.mu.Lock()
				f.notes = saved
				f.mu.Unlock()
			}

			// Poll 1 consumes the full default 30-item detail budget on the first 30 permanent failures.
			now = now.Add(time.Minute)
			pollInbox(t, c)
			if got := things(t, c); len(got) != 0 {
				t.Fatalf("poll 1 published %d items while first %d notifications failed, want 0", len(got), maxDetails)
			}
			c.inbox.mu.Lock()
			lmAfterPoll1 := c.inbox.lastModified
			c.inbox.mu.Unlock()
			if lmAfterPoll1 != "" {
				t.Fatalf("poll 1 advanced lastModified (%q) despite buffered unread notifications past budget", lmAfterPoll1)
			}

			// Poll 2 must skip the 30 already-seen permanent errors, record the remaining 5, and reach all 3 readable items.
			f.mu.Lock()
			f.notModified = true
			f.mu.Unlock()
			now = now.Add(time.Minute)
			pollInbox(t, c)

			got := things(t, c)
			for _, wantThread := range []string{
				"example-org/good-repo#1",
				"example-org/good-repo#2",
				"ci:example-org/good-ci@main",
			} {
				if _, ok := got[wantThread]; !ok {
					t.Fatalf("poll 2 starved readable thread %q behind %d permanent errors; got %v", wantThread, totalPermanent, keys(got))
				}
			}
			for i, path := range permPaths {
				if hits := f.hitCount(path); hits != 1 {
					t.Fatalf("permanent failure %d (%s) was fetched %d times across 2 polls, want 1", i, path, hits)
				}
			}
			c.inbox.mu.Lock()
			lmAfterPoll2 := c.inbox.lastModified
			c.inbox.mu.Unlock()
			if lmAfterPoll2 == "" {
				t.Fatal("poll 2 failed to advance lastModified after draining all remaining notifications")
			}

			// Poll 3 (forced full poll) must not re-fetch any of the 35 permanent-error details.
			f.resetHits()
			now = now.Add(fullEvery)
			pollInbox(t, c)
			for i, path := range permPaths {
				if hits := f.hitCount(path); hits != 0 {
					t.Fatalf("full poll re-fetched already-seen permanent error %d (%s) %d times", i, path, hits)
				}
			}
		})
	}
}

func TestPermanentDetailErrorsPersistSeenAcrossRestart(t *testing.T) {
	f := newInboxErrorFixture()
	const totalPermanent = 32
	permPaths := make([]string, 0, totalPermanent)
	for i := range totalPermanent {
		outcome := detailPerm404
		if i%2 == 1 {
			outcome = detailPerm403
		}
		permPaths = append(permPaths, f.addPR(fmt.Sprintf("perm-%02d", i), "example-org/gone-repo", 10+i, t1, outcome))
	}
	f.addPR("ok-1", "example-org/good-repo", 1, t1, detailOK)
	f.addIssue("ok-2", "example-org/good-repo", 2, t1, detailOK)

	srv := f.server(t)
	now, _ := time.Parse(time.RFC3339, t1)
	now = now.Add(time.Minute)
	dir := t.TempDir()

	c1 := newTestConnectorForServer(t, srv, func() time.Time { return now }).WithDataDir(dir)
	pollInbox(t, c1)
	if got := things(t, c1); len(got) != 0 {
		t.Fatalf("initial poll before restart published %d items, want 0", len(got))
	}

	// Restart into a fresh Connector with the same dataDir; the 30 persisted permanent failures must not be re-read.
	c2 := newTestConnectorForServer(t, srv, func() time.Time { return now.Add(time.Minute) }).WithDataDir(dir)
	pollInbox(t, c2)
	got := things(t, c2)
	if len(got) != 2 {
		t.Fatalf("restarted poll got %d readable items, want 2: %v", len(got), keys(got))
	}
	for i, path := range permPaths {
		if hits := f.hitCount(path); hits != 1 {
			t.Fatalf("permanent path %d (%s) fetched %d times across restart, want 1", i, path, hits)
		}
	}
}

func TestPermanentDetailErrorRetriesWhenNotificationStampChanges(t *testing.T) {
	for _, tc := range []struct {
		name    string
		outcome detailOutcome
		isCI    bool
	}{
		{name: "pr_404_recovers_on_new_stamp", outcome: detailPerm404},
		{name: "pr_403_recovers_on_new_stamp", outcome: detailPerm403},
		{name: "ci_404_recovers_on_new_stamp", outcome: detailPerm404, isCI: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newInboxErrorFixture()
			var path, wantThread string
			if tc.isCI {
				path = f.addCI("n1", "example-org/recoverable-ci", "main", t1, tc.outcome)
				wantThread = "ci:example-org/recoverable-ci@main"
			} else {
				path = f.addPR("n1", "example-org/recoverable-pr", 12, t1, tc.outcome)
				wantThread = "example-org/recoverable-pr#12"
			}
			srv := f.server(t)
			now, _ := time.Parse(time.RFC3339, t1)
			now = now.Add(time.Minute)
			c := newTestConnectorForServer(t, srv, func() time.Time { return now })

			// Poll 1 records seen["n1"] = t1 without stalling watermark.
			pollInbox(t, c)
			if len(things(t, c)) != 0 {
				t.Fatalf("unexpected item published on permanent error: %+v", things(t, c))
			}
			c.inbox.mu.Lock()
			seenStamp, lm := c.inbox.seen["n1"], c.inbox.lastModified
			c.inbox.mu.Unlock()
			if seenStamp != t1 || lm == "" {
				t.Fatalf("after permanent error: seen=%q lastModified=%q, want %q and non-empty", seenStamp, lm, t1)
			}

			// Poll 2 (full poll, unchanged stamp): must skip with 0 detail requests.
			f.resetHits()
			now = now.Add(fullEvery)
			pollInbox(t, c)
			if hits := f.hitCount(path); hits != 0 {
				t.Fatalf("unchanged stamp re-fetched detail %d times, want 0", hits)
			}

			// Notification receives a newer stamp and the resource becomes readable.
			f.mu.Lock()
			beh := f.endpoints[path]
			beh.outcome = detailOK
			f.endpoints[path] = beh
			f.notes[0].UpdatedAt = t2
			f.mu.Unlock()

			now = now.Add(fullEvery)
			pollInbox(t, c)
			if _, ok := things(t, c)[wantThread]; !ok {
				t.Fatalf("updated notification stamp did not retry and publish %q: %+v", wantThread, things(t, c))
			}
			if hits := f.hitCount(path); hits != 1 {
				t.Fatalf("updated notification stamp hit detail %d times, want 1", hits)
			}
		})
	}
}

func TestRateLimited403AndLowQuotaNeverRecordSeen(t *testing.T) {
	for _, tc := range []struct {
		name    string
		outcome detailOutcome
	}{
		{name: "403_rate_limit_body", outcome: detailRateLimit403Body},
		{name: "403_retry_after_header", outcome: detailRateLimit403RetryAfter},
		{name: "403_remaining_zero_header", outcome: detailRateLimit403RemainingZero},
		{name: "404_while_core_quota_drops_low", outcome: detailLowQuota404},
		{name: "429_too_many_requests", outcome: detail429},
		{name: "401_unauthorized", outcome: detail401},
		{name: "407_proxy_auth_required", outcome: detail407},
		{name: "408_request_timeout", outcome: detail408},
		{name: "502_bad_gateway", outcome: detail502},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newInboxErrorFixture()
			path := f.addPR("rl-1", "example-org/example-repo", 12, t2, tc.outcome)
			srv := f.server(t)
			now, _ := time.Parse(time.RFC3339, t1)
			c := newTestConnectorForServer(t, srv, func() time.Time { return now })

			// Seed an initial empty poll at t1 so the next poll at t1+1m is incremental (since=t1-5s)
			// and returns rl-1 (updated_at=t2).
			f.mu.Lock()
			savedNotes := f.notes
			f.notes = nil
			f.mu.Unlock()
			pollInbox(t, c)

			f.mu.Lock()
			f.notes = savedNotes
			f.mu.Unlock()
			now = now.Add(time.Minute)
			pollInbox(t, c)

			wantHits := 1
			if tc.outcome == detail401 {
				// Read requests retry once after refreshing the token on 401.
				wantHits = 2
			}
			if hits := f.hitCount(path); hits != wantHits {
				t.Fatalf("%s expected %d detail attempt(s), got %d", tc.name, wantHits, hits)
			}
			c.inbox.mu.Lock()
			_, recordedSeen := c.inbox.seen["rl-1"]
			lm := c.inbox.lastModified
			c.inbox.mu.Unlock()
			if recordedSeen {
				t.Fatalf("%s unexpectedly recorded seen[rl-1]", tc.name)
			}
			if lm != "" {
				t.Fatalf("%s failed to clear lastModified for retry (got %q)", tc.name, lm)
			}

			// Clear rate limit / pause and restore 200 OK with the EXACT SAME stamp; next poll must retry and publish.
			c.mu.Lock()
			c.clearRateStateLocked()
			c.mu.Unlock()
			f.mu.Lock()
			beh := f.endpoints[path]
			beh.outcome = detailOK
			f.endpoints[path] = beh
			f.notModified = true
			f.mu.Unlock()

			now = now.Add(time.Minute)
			pollInbox(t, c)
			if _, ok := things(t, c)["example-org/example-repo#12"]; !ok {
				t.Fatalf("%s was not retried on the next poll after recovery", tc.name)
			}
		})
	}
}

func TestPermanentDetailErrorClassification(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil", err: nil, want: false},
		{name: "400_bad_request", err: errors.New("GitHub GET /repos/o/r/pulls/1: 400 Bad Request"), want: true},
		{name: "403_permanent_forbidden", err: errors.New("GitHub GET /repos/o/r/pulls/1: 403 Repository access blocked"), want: true},
		{name: "404_not_found", err: errors.New("GitHub GET /repos/o/r/pulls/1: 404 Not Found"), want: true},
		{name: "410_gone", err: errors.New("GitHub GET /repos/o/r/pulls/1: 410 Gone"), want: true},
		{name: "422_unprocessable", err: errors.New("GitHub GET /repos/o/r/pulls/1: 422 Unprocessable Entity"), want: true},
		{name: "451_legal", err: errors.New("GitHub GET /repos/o/r/pulls/1: 451 Unavailable For Legal Reasons"), want: true},
		{name: "401_unauthorized", err: errors.New("GitHub GET /repos/o/r/pulls/1: 401 Bad credentials"), want: false},
		{name: "403_rate_limit", err: errors.New("GitHub GET /repos/o/r/pulls/1: 403 API rate limit exceeded"), want: false},
		{name: "403_abuse_detection", err: errors.New("GitHub GET /repos/o/r/pulls/1: 403 You have triggered an abuse detection mechanism"), want: false},
		{name: "407_proxy_auth", err: errors.New("GitHub GET /repos/o/r/pulls/1: 407 Proxy Authentication Required"), want: false},
		{name: "408_timeout", err: errors.New("GitHub GET /repos/o/r/pulls/1: 408 Request Timeout"), want: false},
		{name: "429_too_many_requests", err: errors.New("GitHub GET /repos/o/r/pulls/1: 429 Too Many Requests"), want: false},
		{name: "500_internal", err: errors.New("GitHub GET /repos/o/r/pulls/1: 500 Internal Server Error"), want: false},
		{name: "502_bad_gateway", err: errors.New("GitHub GET /repos/o/r/pulls/1: 502 Bad Gateway"), want: false},
		{name: "account_changed", err: ErrAccountChanged, want: false},
		{name: "non_github_error_with_404", err: errors.New("proxy dial failed: 404 not found"), want: false},
		{name: "malformed_json_error", err: errors.New("GitHub GET /repos/o/r/pulls/1: unexpected end of JSON input"), want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isPermanentDetailError(tc.err); got != tc.want {
				t.Fatalf("isPermanentDetailError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestConcurrentAuthResetAndOptionsChangeFencePermanentSeen(t *testing.T) {
	for _, action := range []string{"auth_reset", "options_change"} {
		t.Run(action, func(t *testing.T) {
			f := newInboxErrorFixture()
			path := f.addPR("perm-in-flight", "example-org/gone-repo", 9, t1, detailPerm404)
			f.blockPath = path
			f.blockEntered = make(chan struct{})
			f.blockRelease = make(chan struct{})
			var releaseOnce sync.Once
			release := func() { releaseOnce.Do(func() { close(f.blockRelease) }) }
			srv := f.server(t)
			t.Cleanup(release)

			now, _ := time.Parse(time.RFC3339, t1)
			c := newTestConnectorForServer(t, srv, func() time.Time { return now })

			done := make(chan struct{})
			go func() {
				defer close(done)
				_, _, _ = c.poll(context.Background())
			}()

			<-f.blockEntered
			if action == "auth_reset" {
				c.resetAuthState()
			} else {
				if err := c.SetOptions(json.RawMessage(`{"ci":"off"}`)); err != nil {
					release()
					t.Fatal(err)
				}
			}
			release()
			<-done

			c.inbox.mu.Lock()
			_, leaked := c.inbox.seen["perm-in-flight"]
			c.inbox.mu.Unlock()
			if leaked {
				t.Fatalf("%s allowed in-flight permanent error to pollute st.seen", action)
			}
		})
	}
}

type inboxModelEntry struct {
	id      string
	repo    string
	number  int
	branch  string
	isCI    bool
	isPR    bool
	path    string
	thread  string
	stamp   time.Time
	outcome detailOutcome
}

type inboxModelStats struct {
	perm404Seen       int
	perm403Seen       int
	ciPermSeen        int
	stampRetries      int
	rateLimitNoSeen   int
	transientNoSeen   int
	restarts          int
	optionsResets     int
	budgetDrainsMulti int
}

func TestInboxPermanentErrorBudgetStateMachineModel(t *testing.T) {
	oldDetails := maxDetails
	maxDetails = 3
	t.Cleanup(func() { maxDetails = oldDetails })

	var stats inboxModelStats
	const numSeeds = 16
	const stepsPerSeed = 45

	for seed := uint64(1); seed <= numSeeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
		f := newInboxErrorFixture()
		srv := f.server(t)
		dir := t.TempDir()

		now := time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)
		c := newTestConnectorForServer(t, srv, func() time.Time { return now }).WithDataDir(dir)
		currentCI := CIMine

		var entries []*inboxModelEntry
		nextID := 1
		// Track which (id -> stamp) is guaranteed to have been permanently seen without subsequent clear.
		knownPermSeen := map[string]string{}
		// Track which (id -> stamp) has ONLY ever experienced rate-limit/transient failures since last seen/stamp.
		mustNotBeSeen := map[string]string{}

		syncFixture := func() {
			f.mu.Lock()
			f.notes = make([]testNotificationPayload, 0, len(entries))
			f.endpoints = make(map[string]detailEndpointBehavior, len(entries))
			for _, e := range entries {
				stamp := e.stamp.UTC().Format(time.RFC3339)
				if e.isCI {
					f.notes = append(f.notes, testNotificationPayload{
						ID:        e.id,
						Reason:    "ci_activity",
						UpdatedAt: stamp,
						Subject: testNotificationSubject{
							Title: fmt.Sprintf("CI workflow run failed for %s branch", e.branch),
							Type:  "CheckSuite",
						},
						Repository: testNotificationRepoEntry{
							FullName: e.repo,
							HTMLURL:  "https://github.com/" + e.repo,
						},
					})
					f.endpoints[e.path] = detailEndpointBehavior{outcome: e.outcome, isCI: true}
				} else if e.isPR {
					f.notes = append(f.notes, testNotificationPayload{
						ID:        e.id,
						Reason:    "review_requested",
						UpdatedAt: stamp,
						Subject: testNotificationSubject{
							Title: fmt.Sprintf("PR %d", e.number),
							URL:   "https://api.github.com" + e.path,
							Type:  "PullRequest",
						},
						Repository: testNotificationRepoEntry{
							FullName: e.repo,
							HTMLURL:  "https://github.com/" + e.repo,
						},
					})
					f.endpoints[e.path] = detailEndpointBehavior{outcome: e.outcome, title: fmt.Sprintf("PR %d", e.number), isPR: true}
				} else {
					f.notes = append(f.notes, testNotificationPayload{
						ID:        e.id,
						Reason:    "assign",
						UpdatedAt: stamp,
						Subject: testNotificationSubject{
							Title: fmt.Sprintf("Issue %d", e.number),
							URL:   "https://api.github.com" + e.path,
							Type:  "Issue",
						},
						Repository: testNotificationRepoEntry{
							FullName: e.repo,
							HTMLURL:  "https://github.com/" + e.repo,
						},
					})
					f.endpoints[e.path] = detailEndpointBehavior{outcome: e.outcome, title: fmt.Sprintf("Issue %d", e.number)}
				}
			}
			f.mu.Unlock()
		}

		pickOutcome := func() detailOutcome {
			switch rng.IntN(9) {
			case 0, 1:
				return detailOK
			case 2:
				return detailPerm404
			case 3:
				return detailPerm403
			case 4:
				return detailRateLimit403RetryAfter
			case 5:
				return detailRateLimit403Body
			case 6:
				return detailRateLimit403RemainingZero
			case 7:
				return detailLowQuota404
			default:
				return detail502
			}
		}

		addEntry := func(prepend bool) {
			id := fmt.Sprintf("n-%d", nextID)
			num := nextID
			nextID++
			var e *inboxModelEntry
			switch rng.IntN(3) {
			case 0:
				repo := fmt.Sprintf("example-org/ci-%d", num)
				e = &inboxModelEntry{
					id: id, repo: repo, branch: "main", isCI: true,
					path: "/repos/" + repo, thread: ciThread(repo, "main"),
					stamp: now, outcome: pickOutcome(),
				}
			case 1:
				repo := fmt.Sprintf("example-org/pr-%d", num)
				e = &inboxModelEntry{
					id: id, repo: repo, number: num, isPR: true,
					path:   fmt.Sprintf("/repos/%s/pulls/%d", repo, num),
					thread: fmt.Sprintf("%s#%d", repo, num),
					stamp:  now, outcome: pickOutcome(),
				}
			default:
				repo := fmt.Sprintf("example-org/iss-%d", num)
				e = &inboxModelEntry{
					id: id, repo: repo, number: num,
					path:   fmt.Sprintf("/repos/%s/issues/%d", repo, num),
					thread: fmt.Sprintf("%s#%d", repo, num),
					stamp:  now, outcome: pickOutcome(),
				}
			}
			if prepend {
				entries = append([]*inboxModelEntry{e}, entries...)
			} else {
				entries = append(entries, e)
			}
		}

		// Seed initial backlog exceeding maxDetails so budget draining triggers immediately.
		for range 8 {
			addEntry(false)
		}
		syncFixture()

		for step := range stepsPerSeed {
			now = now.Add(time.Minute)
			op := rng.IntN(100)
			switch {
			case op < 45:
				// Poll (force full occasionally so unchanged permanent seen entries are re-exposed in /notifications).
				if rng.IntN(3) == 0 {
					now = now.Add(fullEvery)
				}
				// Clear any synthetic rate-limit pause before polling so the poll actually exercises notifications.
				c.mu.Lock()
				c.clearRateStateLocked()
				c.mu.Unlock()

				f.resetHits()
				f.mu.Lock()
				f.notModified = rng.IntN(2) == 0
				f.mu.Unlock()

				pollInbox(t, c)

				// Invariant 1: entries already permanently seen at the same stamp must receive 0 detail hits.
				for _, e := range entries {
					stamp := e.stamp.UTC().Format(time.RFC3339)
					if knownPermSeen[e.id] == stamp {
						if hits := f.hitCount(e.path); hits != 0 {
							t.Fatalf("seed=%d step=%d: permanently seen %s (%s) at %s was re-fetched %d times",
								seed, step, e.id, e.path, stamp, hits)
						}
					}
				}

				// Inspect actual st.seen and update reference expectations.
				c.inbox.mu.Lock()
				seenSnap := make(map[string]string, len(c.inbox.seen))
				for k, v := range c.inbox.seen {
					seenSnap[k] = v
				}
				c.inbox.mu.Unlock()

				for _, e := range entries {
					stamp := e.stamp.UTC().Format(time.RFC3339)
					hits := f.hitCount(e.path)
					if hits == 0 {
						continue
					}
					switch e.outcome {
					case detailPerm404, detailPerm403:
						if !c.ratesLow() && seenSnap[e.id] != stamp {
							t.Fatalf("seed=%d step=%d: permanent detail error on %s (%s) did not record st.seen[%s]=%s",
								seed, step, e.id, e.path, e.id, stamp)
						}
						if seenSnap[e.id] == stamp {
							knownPermSeen[e.id] = stamp
							delete(mustNotBeSeen, e.id)
							if e.outcome == detailPerm404 {
								stats.perm404Seen++
							} else {
								stats.perm403Seen++
							}
							if e.isCI {
								stats.ciPermSeen++
							}
						}
					case detailRateLimit403RetryAfter, detailRateLimit403Body, detailRateLimit403RemainingZero, detailLowQuota404, detail429:
						mustNotBeSeen[e.id] = stamp
						stats.rateLimitNoSeen++
					case detail502, detail401, detail407, detail408:
						mustNotBeSeen[e.id] = stamp
						stats.transientNoSeen++
					case detailOK:
						delete(mustNotBeSeen, e.id)
					}
				}

				// Invariant 2: rate-limited or transient failures must never poison st.seen at that stamp.
				for id, badStamp := range mustNotBeSeen {
					if seenSnap[id] == badStamp {
						t.Fatalf("seed=%d step=%d: transient/rate-limit failure poisoned st.seen[%s]=%s",
							seed, step, id, badStamp)
					}
				}

			case op < 60 && len(entries) < 14:
				addEntry(rng.IntN(2) == 0)
				syncFixture()

			case op < 75 && len(entries) > 0:
				// Bump an existing entry's stamp and possibly recover it to detailOK.
				e := entries[rng.IntN(len(entries))]
				wasPermSeen := knownPermSeen[e.id] == e.stamp.UTC().Format(time.RFC3339)
				e.stamp = now
				delete(knownPermSeen, e.id)
				delete(mustNotBeSeen, e.id)
				if wasPermSeen {
					e.outcome = detailOK
					stats.stampRetries++
				} else {
					e.outcome = pickOutcome()
				}
				syncFixture()

			case op < 85 && len(entries) > 0:
				// Mutate server outcome without changing stamp (e.g., transient error recovers).
				e := entries[rng.IntN(len(entries))]
				if knownPermSeen[e.id] != e.stamp.UTC().Format(time.RFC3339) {
					e.outcome = pickOutcome()
					if e.outcome == detailOK {
						delete(mustNotBeSeen, e.id)
					}
					syncFixture()
				}

			case op < 93:
				// Simulate restart from persisted dataDir, replaying the hub's saved options.
				c = newTestConnectorForServer(t, srv, func() time.Time { return now }).WithDataDir(dir)
				if err := c.SetOptions(json.RawMessage(fmt.Sprintf(`{"ci":%q}`, currentCI))); err != nil {
					t.Fatalf("seed=%d step=%d: replay SetOptions on restart: %v", seed, step, err)
				}
				stats.restarts++

			default:
				// Flip inbox CI option to exercise optionsGen/seen reset.
				ciMode := CIMine
				if currentCI == CIMine {
					ciMode = CIAll
				}
				if err := c.SetOptions(json.RawMessage(fmt.Sprintf(`{"ci":%q}`, ciMode))); err != nil {
					t.Fatalf("seed=%d step=%d: SetOptions: %v", seed, step, err)
				}
				currentCI = ciMode
				knownPermSeen = map[string]string{}
				mustNotBeSeen = map[string]string{}
				stats.optionsResets++
			}
		}

		// Final liveness / bounded-drain verification for this seed:
		// Replace every transient/rate-limit error with either permanent 404/403 or OK, ensure at least
		// maxDetails+1 permanent errors sit ahead of at least one OK entry, and verify bounded convergence.
		c.mu.Lock()
		c.clearRateStateLocked()
		c.mu.Unlock()

		var permFront, okBack []*inboxModelEntry
		for _, e := range entries {
			switch e.outcome {
			case detailOK:
				okBack = append(okBack, e)
			case detailPerm404, detailPerm403:
				permFront = append(permFront, e)
			default:
				if rng.IntN(2) == 0 {
					e.outcome = detailPerm404
					permFront = append(permFront, e)
				} else {
					e.outcome = detailOK
					okBack = append(okBack, e)
				}
			}
		}
		for len(permFront) < maxDetails+2 {
			id := fmt.Sprintf("drain-perm-%d", nextID)
			num := nextID
			nextID++
			repo := fmt.Sprintf("example-org/drain-gone-%d", num)
			outcome := detailPerm404
			if num%2 == 0 {
				outcome = detailPerm403
			}
			permFront = append(permFront, &inboxModelEntry{
				id: id, repo: repo, number: num, isPR: true,
				path:   fmt.Sprintf("/repos/%s/pulls/%d", repo, num),
				thread: fmt.Sprintf("%s#%d", repo, num),
				stamp:  now, outcome: outcome,
			})
		}
		if len(okBack) == 0 {
			id := fmt.Sprintf("drain-ok-%d", nextID)
			num := nextID
			nextID++
			repo := fmt.Sprintf("example-org/drain-good-%d", num)
			okBack = append(okBack, &inboxModelEntry{
				id: id, repo: repo, number: num, isPR: true,
				path:   fmt.Sprintf("/repos/%s/pulls/%d", repo, num),
				thread: fmt.Sprintf("%s#%d", repo, num),
				stamp:  now, outcome: detailOK,
			})
		}
		entries = append(permFront, okBack...)
		syncFixture()

		f.mu.Lock()
		f.notModified = true
		f.mu.Unlock()

		maxPolls := (len(entries)+maxDetails-1)/maxDetails + 2
		now = now.Add(fullEvery)
		pollsTaken := 0
		for range maxPolls {
			pollsTaken++
			now = now.Add(time.Minute)
			pollInbox(t, c)
			c.inbox.mu.Lock()
			lm := c.inbox.lastModified
			c.inbox.mu.Unlock()
			if lm != "" {
				break
			}
		}
		if pollsTaken > 1 {
			stats.budgetDrainsMulti++
		}
		got := things(t, c)
		for _, e := range okBack {
			if _, ok := got[e.thread]; !ok {
				t.Fatalf("seed=%d: bounded drain (%d polls for %d entries) starved readable thread %q",
					seed, pollsTaken, len(entries), e.thread)
			}
		}

		// A follow-up full poll after convergence must perform 0 detail requests.
		f.resetHits()
		now = now.Add(fullEvery)
		pollInbox(t, c)
		for _, e := range entries {
			if hits := f.hitCount(e.path); hits != 0 {
				t.Fatalf("seed=%d: post-convergence full poll re-fetched %s (%d times)", seed, e.path, hits)
			}
		}
	}

	// Anti-vacuity assertions: ensure every critical state-machine path was actually exercised.
	if stats.perm404Seen == 0 || stats.perm403Seen == 0 || stats.ciPermSeen == 0 ||
		stats.stampRetries == 0 || stats.rateLimitNoSeen == 0 || stats.transientNoSeen == 0 ||
		stats.restarts == 0 || stats.optionsResets == 0 || stats.budgetDrainsMulti == 0 {
		t.Fatalf("model test did not exercise all required transitions: %+v", stats)
	}
}
