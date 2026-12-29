package main

import (
	"encoding/json"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type repositoryProtocolCounters struct {
	parseWeb             int
	parseSSH             int
	parseSSHNormalized   int
	parseDotRefused      int
	parseSSHBadRefused   int
	parseInstanceRefused int
	linkURL              int
	linkLegacy           int
	linkByKind           int
	linkRefused          int
	checkOK              int
	checkMoved           int
	describeOK           int
	describeMismatch     int
	prOpenDraft          int
	prOpenReady          int
	prOpenUnknown        int
	prClosed             int
	prMerged             int
	prLocked             int
	prUnknownState       int
	localHTTPRefused     int
	staleErrorFenced     int
	staleSuccessFenced   int
}

type propertyInstance struct {
	base    string
	api     string
	origin  string
	webHost string
	root    string
	sshPort string
	public  bool
	local   bool
}

type propertyGitLab struct {
	answers map[string]string
	asked   []string
	a       *app
}

func newPropertyGitLab(t *testing.T, base string) (*propertyGitLab, propertyInstance) {
	t.Helper()
	api, err := instanceURL(base)
	if err != nil {
		t.Fatal(err)
	}
	apiURL, err := url.Parse(api)
	if err != nil {
		t.Fatal(err)
	}
	p := &propertyGitLab{answers: map[string]string{}}
	c := newClient(api, testToken)
	apiPrefix := apiURL.EscapedPath()
	c.http.Transport = roundTrip(func(r *http.Request) *http.Response {
		p.asked = append(p.asked, r.URL.Scheme+"://"+r.URL.Host+r.URL.EscapedPath())
		w := httptest.NewRecorder()
		switch {
		case r.Method != http.MethodGet:
			w.WriteHeader(http.StatusMethodNotAllowed)
		case r.Header.Get("PRIVATE-TOKEN") != testToken:
			w.WriteHeader(http.StatusUnauthorized)
		default:
			key := strings.TrimPrefix(r.URL.EscapedPath(), apiPrefix)
			if body, ok := p.answers[key]; ok {
				_, _ = w.WriteString(body)
			} else {
				w.WriteHeader(http.StatusNotFound)
			}
		}
		return w.Result()
	})
	p.a = &app{client: c, receipts: newWriteStore("")}
	return p, propertyInstanceForBase(base)
}

func propertyInstanceForBase(base string) propertyInstance {
	switch base {
	case "https://gitlab.com":
		return propertyInstance{base: base, api: base + "/api/v4", origin: "https://gitlab.com", webHost: "gitlab.com", public: true}
	case "https://git.example.test:8443/code":
		return propertyInstance{base: base, api: base + "/api/v4", origin: "https://git.example.test:8443", webHost: "git.example.test", root: "code", sshPort: ":2222"}
	default:
		return propertyInstance{base: base, api: base + "/api/v4", local: true}
	}
}

func propertyBaseForSeed(seed uint64) string {
	switch seed % 3 {
	case 0:
		return "https://gitlab.com"
	case 1:
		return "https://git.example.test:8443/code"
	default:
		return "http://127.0.0.1:8080"
	}
}

func propertyProjectPath(rng *rand.Rand) (original, lower string) {
	pool := []string{"app", "web", "api", "core", "v1.2", "team_1", "Sub", "Group"}
	segments := make([]string, rng.IntN(3)+2)
	for i := range segments {
		segments[i] = pool[rng.IntN(len(pool))]
	}
	original = strings.Join(segments, "/")
	return original, strings.ToLower(original)
}

func propertyWebPath(inst propertyInstance, lower string) string {
	if inst.root == "" {
		return lower
	}
	return inst.root + "/" + lower
}

func propertyCanonical(inst propertyInstance, lower string) string {
	return inst.origin + "/" + propertyWebPath(inst, lower)
}

func propertyAddress(inst propertyInstance, rng *rand.Rand, original, lower string, step int) (raw, wantClone string, ssh bool) {
	suffixes := []string{"", ".git", ".GIT", ".Git", ".gIt"}
	suffix := suffixes[rng.IntN(len(suffixes))]
	host := inst.webHost
	if step%3 == 0 || step%3 == 1 {
		host = strings.ToUpper(host)
	}
	if rng.IntN(2) == 0 {
		page := []string{"", "/-/issues/3", "/-/merge_requests/7", "/-/merge_requests/7/diffs", "/-/tree/main/docs%20and?x=1", "/issues/3", "/merge_requests/7"}[rng.IntN(7)]
		scheme := "https"
		if rng.IntN(2) == 0 {
			scheme = "http"
		}
		authority := host
		if inst.root != "" {
			authority += ":8443"
		}
		root := ""
		if inst.root != "" {
			root = inst.root
			if rng.IntN(2) == 0 {
				root = strings.ToUpper(root)
			}
		}
		raw = scheme + "://" + authority
		if root != "" {
			raw += "/" + root
		}
		raw += "/" + original + suffix + page
		return raw, "", false
	}
	style := rng.IntN(2)
	pathPart := original + suffix
	if step%3 == 1 {
		pathPart = "/" + pathPart + "/"
	}
	port := ""
	if style == 1 {
		port = inst.sshPort
		if port == "" && inst.public && rng.IntN(2) == 0 {
			port = ":443"
		}
	}
	lowerHost := strings.ToLower(host)
	if style == 0 {
		raw = "git@" + host + ":" + pathPart
		wantClone = "git@" + lowerHost + ":" + strings.Trim(pathPart, "/")
	} else {
		raw = "ssh://git@" + host + port + "/" + pathPart
		wantClone = "ssh://git@" + lowerHost + port + "/" + strings.Trim(pathPart, "/")
	}
	return raw, wantClone, true
}

func propertyRepoParse(t *testing.T, p *propertyGitLab, rawURL string) (wire.RepoParseResult, string) {
	t.Helper()
	params := map[string]any{"contribution": repositoryID, "url": rawURL}
	data, _ := json.Marshal(params)
	got, err := program(p.a).Namespaces[ext.RepositoryNamespace](t.Context(), "parse", data)
	if err != nil {
		e, ok := err.(*ext.Error)
		if !ok {
			t.Fatalf("repo.parse: error without a code: %v", err)
		}
		return wire.RepoParseResult{}, e.Code
	}
	return got.(wire.RepoParseResult), ""
}

func propertyRepoLink(t *testing.T, p *propertyGitLab, repo map[string]any, params map[string]any) (wire.RepoLinkResult, string) {
	t.Helper()
	params["contribution"] = repositoryID
	params["repo"] = repo
	data, _ := json.Marshal(params)
	got, err := program(p.a).Namespaces[ext.RepositoryNamespace](t.Context(), "link", data)
	if err != nil {
		e, ok := err.(*ext.Error)
		if !ok {
			t.Fatalf("repo.link: error without a code: %v", err)
		}
		return wire.RepoLinkResult{}, e.Code
	}
	return got.(wire.RepoLinkResult), ""
}

func propertyRepoDescribe(t *testing.T, p *propertyGitLab, canonical string) (wire.RepoDescribeResult, string) {
	t.Helper()
	params := map[string]any{"contribution": repositoryID, "canonical_url": canonical}
	data, _ := json.Marshal(params)
	got, err := program(p.a).Namespaces[ext.RepositoryNamespace](t.Context(), "describe", data)
	if err != nil {
		e, ok := err.(*ext.Error)
		if !ok {
			t.Fatalf("repo.describe: error without a code: %v", err)
		}
		return wire.RepoDescribeResult{}, e.Code
	}
	return got.(wire.RepoDescribeResult), ""
}

func propertyRepoPRStatus(t *testing.T, p *propertyGitLab, canonical string) (wire.RepoPRStatusResult, string) {
	t.Helper()
	params := map[string]any{"contribution": repositoryID, "canonical_url": canonical}
	data, _ := json.Marshal(params)
	got, err := program(p.a).Namespaces[ext.RepositoryNamespace](t.Context(), "pr_status", data)
	if err != nil {
		e, ok := err.(*ext.Error)
		if !ok {
			t.Fatalf("repo.pr_status: error without a code: %v", err)
		}
		return wire.RepoPRStatusResult{}, e.Code
	}
	return got.(wire.RepoPRStatusResult), ""
}

func propertyRepoCheck(t *testing.T, p *propertyGitLab, canonical string) (wire.Empty, string) {
	t.Helper()
	params := map[string]any{"contribution": repositoryID, "canonical_url": canonical}
	data, _ := json.Marshal(params)
	if _, err := program(p.a).Namespaces[ext.RepositoryNamespace](t.Context(), "check", data); err != nil {
		e, ok := err.(*ext.Error)
		if !ok {
			t.Fatalf("repo.check: error without a code: %v", err)
		}
		return wire.Empty{}, e.Code
	}
	return wire.Empty{}, ""
}

// The repository protocol holds its address, link, check, describe, status and status-fence rules across 16 seeded
// bounded state-machine runs. Every branch counted below must run at least once.
func TestRepositoryProtocolStateMachineProperty(t *testing.T) {
	var c repositoryProtocolCounters
	for seed := uint64(1); seed <= 16; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*257+19))
		base := propertyBaseForSeed(seed)
		p, inst := newPropertyGitLab(t, base)

		// Valid web and ssh addresses keep one identity and an ssh clone address Persona accepts.
		for step := range 8 {
			original, lower := propertyProjectPath(rng)
			raw, wantClone, ssh := propertyAddress(inst, rng, original, lower, step)
			if inst.local {
				raw = "https://gitlab.com/" + original + ".git"
				wantClone = ""
				ssh = false
				got, code := propertyRepoParse(t, p, raw)
				want := propertyCanonical(propertyInstanceForBase("https://gitlab.com"), lower)
				if code != "" || got.CanonicalURL != want || got.Path != strings.ToLower(original) || got.InstanceURL != "https://gitlab.com" {
					t.Fatalf("seed %d local parse %s: %+v %q", seed, raw, got, code)
				}
				c.parseWeb++
				continue
			}
			got, code := propertyRepoParse(t, p, raw)
			wantPath := propertyWebPath(inst, lower)
			wantCanonical := propertyCanonical(inst, lower)
			if code != "" || got.InstanceURL != inst.origin || got.Path != wantPath || got.CanonicalURL != wantCanonical {
				t.Fatalf("seed %d step %d parse %s: %+v %q, want %s %s", seed, step, raw, got, code, inst.origin, wantCanonical)
			}
			if ssh {
				if got.CloneURL != wantClone {
					t.Fatalf("seed %d step %d clone of %s = %q, want %q", seed, step, raw, got.CloneURL, wantClone)
				}
				if problem := cloneAddressProblem(got.CloneURL); problem != "" {
					t.Fatalf("seed %d step %d clone %q: %s", seed, step, got.CloneURL, problem)
				}
				c.parseSSH++
				if raw != got.CloneURL {
					c.parseSSHNormalized++
				}
			} else {
				if got.CloneURL != "" {
					t.Fatalf("seed %d web address %s has clone %q", seed, raw, got.CloneURL)
				}
				c.parseWeb++
			}
			encoded, _ := json.Marshal(got)
			if err := wire.ValidateJSON("RepoParseResult", encoded); err != nil {
				t.Fatalf("seed %d parse answer breaks schema: %v", seed, err)
			}
		}
		if len(p.asked) != 0 {
			t.Fatalf("seed %d reading addresses asked GitLab: %v", seed, p.asked)
		}

		if inst.local {
			if _, code := propertyRepoParse(t, p, "https://127.0.0.1:8080/group/app"); code != "refused" {
				t.Fatalf("seed %d local instance address: %q, want refused", seed, code)
			}
			c.localHTTPRefused++
			for _, canonical := range []string{
				"https://gitlab.com/group/app",
				"https://gitlab.com/group/app/-/issues/3",
				"https://gitlab.com/group/app/-/merge_requests/7",
			} {
				var code string
				switch {
				case strings.HasSuffix(canonical, "/issues/3"):
					_, code = propertyRepoDescribe(t, p, canonical)
				case strings.Contains(canonical, "merge_requests"):
					_, code = propertyRepoPRStatus(t, p, canonical)
				default:
					_, code = propertyRepoCheck(t, p, canonical)
				}
				if code != "refused" {
					t.Fatalf("seed %d local instance answered %s with %q, want refused", seed, canonical, code)
				}
				c.localHTTPRefused++
			}
			if len(p.asked) != 0 {
				t.Fatalf("seed %d local instance sent requests for gitlab.com: %v", seed, p.asked)
			}
		} else {
			_, lower := propertyProjectPath(rng)
			canonicalRepo := propertyCanonical(inst, lower)
			apiPath := url.PathEscape(lower)
			webPath := propertyWebPath(inst, lower)

			// Dot segments, foreign ssh users and addresses on another instance are refused.
			for _, bad := range []string{
				canonicalRepo + "/-/issues/3/../merge_requests/7",
				canonicalRepo + "/-/issues/3/%2e%2e/merge_requests/7",
			} {
				if _, code := propertyRepoParse(t, p, bad); code != "refused" {
					t.Fatalf("seed %d dot segment %s: %q, want refused", seed, bad, code)
				}
				c.parseDotRefused++
			}
			for _, bad := range []string{
				"ssh://alice@" + inst.webHost + "/" + lower + ".git",
				"ssh://git@" + inst.webHost + "/" + lower + ".git?x=1",
				"ssh://git@" + inst.webHost + "/" + lower + ".git#frag",
			} {
				if _, code := propertyRepoParse(t, p, bad); code != "refused" {
					t.Fatalf("seed %d bad ssh %s: %q, want refused", seed, bad, code)
				}
				c.parseSSHBadRefused++
			}
			other := "https://gitlab.example.test/" + lower
			if inst.root != "" {
				other = "https://" + inst.webHost + "/" + lower
			}
			if _, code := propertyRepoParse(t, p, other); code != "refused" {
				t.Fatalf("seed %d address on another instance %s: %q, want refused", seed, other, code)
			}
			c.parseInstanceRefused++

			repoIdentity := map[string]any{"instance_url": inst.origin, "path": webPath, "canonical_url": canonicalRepo}
			for _, kind := range []string{"issues", "merge_requests"} {
				wantKind := "issue"
				if kind == "merge_requests" {
					wantKind = "pull_request"
				}
				wantURL := canonicalRepo + "/-/" + kind + "/7"
				for _, legacy := range []bool{false, true} {
					linkURL := canonicalRepo + "/" + kind + "/7"
					if !legacy {
						linkURL = canonicalRepo + "/-/" + kind + "/7"
					}
					if kind == "merge_requests" && !legacy {
						linkURL += "/diffs"
					}
					got, code := propertyRepoLink(t, p, repoIdentity, map[string]any{"url": linkURL})
					if code != "" || got.Kind != wantKind || got.Number != "7" || got.CanonicalURL != wantURL {
						t.Fatalf("seed %d link %s: %+v %q, want %s %s", seed, linkURL, got, code, wantKind, wantURL)
					}
					encoded, _ := json.Marshal(got)
					if err := wire.ValidateJSON("RepoLinkResult", encoded); err != nil {
						t.Fatalf("seed %d link answer breaks schema: %v", seed, err)
					}
					c.linkURL++
					if legacy {
						c.linkLegacy++
					}
				}
				got, code := propertyRepoLink(t, p, repoIdentity, map[string]any{"kind": wantKind, "number": "7"})
				if code != "" || got.Kind != wantKind || got.Number != "7" || got.CanonicalURL != wantURL {
					t.Fatalf("seed %d link by kind %s: %+v %q", seed, wantKind, got, code)
				}
				c.linkByKind++
			}
			for _, bad := range []map[string]any{
				{"kind": "commit", "number": "7"},
				{"kind": "issue", "number": "0"},
				{"url": canonicalRepo},
				{"url": canonicalRepo + "/-/pipelines/7"},
			} {
				if _, code := propertyRepoLink(t, p, repoIdentity, bad); code != "refused" {
					t.Fatalf("seed %d bad link %v: %q, want refused", seed, bad, code)
				}
				c.linkRefused++
			}
			if len(p.asked) != 0 {
				t.Fatalf("seed %d reading links asked GitLab: %v", seed, p.asked)
			}

			// Check answers for this project and for a project that moved.
			p.answers["/projects/"+apiPath] = `{"id": 17, "path_with_namespace": "` + strings.ToUpper(lower) + `"}`
			if _, code := propertyRepoCheck(t, p, canonicalRepo); code != "" {
				t.Fatalf("seed %d check %s: %q", seed, canonicalRepo, code)
			}
			c.checkOK++
			p.answers["/projects/"+apiPath] = `{"id": 18, "path_with_namespace": "moved/` + lower + `"}`
			if _, code := propertyRepoCheck(t, p, canonicalRepo); code != "not_found" {
				t.Fatalf("seed %d moved check %s: %q, want not_found", seed, canonicalRepo, code)
			}
			c.checkMoved++

			// Describe reads titles and states, and refuses an answer for another IID.
			p.answers["/projects/"+apiPath+"/issues/3"] = `{"iid": 3, "title": "It breaks", "state": "opened"}`
			got, code := propertyRepoDescribe(t, p, canonicalRepo+"/-/issues/3")
			if code != "" || got.Title != "It breaks" || got.State != "open" {
				t.Fatalf("seed %d describe issue: %+v %q", seed, got, code)
			}
			c.describeOK++
			p.answers["/projects/"+apiPath+"/merge_requests/8"] = `{"iid": 8, "title": "Done", "state": "merged"}`
			got, code = propertyRepoDescribe(t, p, canonicalRepo+"/-/merge_requests/8")
			if code != "" || got.Title != "Done" || got.State != "merged" {
				t.Fatalf("seed %d describe merged: %+v %q", seed, got, code)
			}
			c.describeOK++
			p.answers["/projects/"+apiPath+"/merge_requests/9"] = `{"iid": 10, "title": "Other", "state": "opened"}`
			if _, code := propertyRepoDescribe(t, p, canonicalRepo+"/-/merge_requests/9"); code != "failed" {
				t.Fatalf("seed %d describe mismatched iid: %q, want failed", seed, code)
			}
			c.describeMismatch++

			// Pull request states, draft readiness and merge data.
			sha := "0123456789abcdef0123456789abcdef01234567"
			merge := "89abcdef0123456789abcdef0123456789abcdef"
			rest := `, "sha": "` + sha + `", "source_branch": "fix/build", "target_branch": "main", "author": {"username": "author"}`
			baseStatus := wire.RepoPRStatusResult{HeadSha: sha, HeadRef: "fix/build", BaseRef: "main", Author: "author"}
			withStatus := func(change func(*wire.RepoPRStatusResult)) wire.RepoPRStatusResult {
				out := baseStatus
				change(&out)
				return out
			}
			mrKey := "/projects/" + apiPath + "/merge_requests/7"
			for _, tc := range []struct {
				answer string
				want   wire.RepoPRStatusResult
				code   string
			}{
				{`"state": "opened", "draft": true`, withStatus(func(r *wire.RepoPRStatusResult) { r.State, r.Readiness = "open", "draft" }), ""},
				{`"state": "opened", "draft": false`, withStatus(func(r *wire.RepoPRStatusResult) { r.State, r.Readiness = "open", "ready" }), ""},
				{`"state": "opened"`, withStatus(func(r *wire.RepoPRStatusResult) { r.State = "open" }), ""},
				{`"state": "opened", "work_in_progress": true`, withStatus(func(r *wire.RepoPRStatusResult) { r.State, r.Readiness = "open", "draft" }), ""},
				{`"state": "locked", "draft": false`, withStatus(func(r *wire.RepoPRStatusResult) { r.State = "open" }), ""},
				{`"state": "closed", "draft": true`, withStatus(func(r *wire.RepoPRStatusResult) { r.State = "closed" }), ""},
				{`"state": "merged", "merge_commit_sha": "` + merge + `", "squash_commit_sha": "` + sha + `", "merged_at": "2026-12-01T08:00:00.500Z"`,
					withStatus(func(r *wire.RepoPRStatusResult) {
						r.State, r.MergeCommit, r.MergedAt = "merged", merge, "2026-12-01T08:00:00.5Z"
					}), ""},
				{`"state": "merged", "merge_commit_sha": null, "squash_commit_sha": "` + merge + `", "merged_at": null`,
					withStatus(func(r *wire.RepoPRStatusResult) { r.State, r.MergeCommit = "merged", merge }), ""},
				{`"state": "paused"`, wire.RepoPRStatusResult{}, "failed"},
			} {
				p.answers[mrKey] = `{"iid": 7, ` + tc.answer + rest + `}`
				got, code := propertyRepoPRStatus(t, p, canonicalRepo+"/-/merge_requests/7")
				gotJSON, _ := json.Marshal(got)
				wantJSON, _ := json.Marshal(tc.want)
				if code != tc.code || string(gotJSON) != string(wantJSON) {
					t.Fatalf("seed %d pr_status %s: %s %q, want %s %q", seed, tc.answer, gotJSON, code, wantJSON, tc.code)
				}
				if code == "" {
					if err := wire.ValidateJSON("RepoPRStatusResult", gotJSON); err != nil {
						t.Fatalf("seed %d pr_status answer breaks schema: %v", seed, err)
					}
					switch {
					case tc.want.State == "open" && tc.want.Readiness == "draft":
						c.prOpenDraft++
					case tc.want.State == "open" && tc.want.Readiness == "ready":
						c.prOpenReady++
					case tc.want.State == "open":
						c.prLocked++
					case tc.want.State == "closed":
						c.prClosed++
					case tc.want.State == "merged":
						c.prMerged++
					}
					if strings.Contains(tc.answer, `"state": "opened"`) && tc.want.Readiness == "" {
						c.prOpenUnknown++
					}
				} else {
					c.prUnknownState++
				}
			}
			if _, code := propertyRepoPRStatus(t, p, canonicalRepo+"/-/issues/3"); code != "refused" {
				t.Fatalf("seed %d pr_status on issue: %q, want refused", seed, code)
			}
			c.linkRefused++
			if len(p.asked) == 0 {
				t.Fatalf("seed %d API calls sent no request", seed)
			}
			for _, asked := range p.asked {
				if !strings.HasPrefix(asked, inst.api+"/") {
					t.Fatalf("seed %d request went elsewhere: %s, want prefix %s", seed, asked, inst.api)
				}
			}
		}

		// A repository call that finishes after credential rotation leaves the new client's status alone.
		runRepositoryStatusFence(t, seed)
		if seed%2 == 0 {
			c.staleSuccessFenced++
		} else {
			c.staleErrorFenced++
		}
	}

	checks := []struct {
		name  string
		count int
	}{
		{"parseWeb", c.parseWeb},
		{"parseSSH", c.parseSSH},
		{"parseSSHNormalized", c.parseSSHNormalized},
		{"parseDotRefused", c.parseDotRefused},
		{"parseSSHBadRefused", c.parseSSHBadRefused},
		{"parseInstanceRefused", c.parseInstanceRefused},
		{"linkURL", c.linkURL},
		{"linkLegacy", c.linkLegacy},
		{"linkByKind", c.linkByKind},
		{"linkRefused", c.linkRefused},
		{"checkOK", c.checkOK},
		{"checkMoved", c.checkMoved},
		{"describeOK", c.describeOK},
		{"describeMismatch", c.describeMismatch},
		{"prOpenDraft", c.prOpenDraft},
		{"prOpenReady", c.prOpenReady},
		{"prOpenUnknown", c.prOpenUnknown},
		{"prClosed", c.prClosed},
		{"prMerged", c.prMerged},
		{"prLocked", c.prLocked},
		{"prUnknownState", c.prUnknownState},
		{"localHTTPRefused", c.localHTTPRefused},
		{"staleErrorFenced", c.staleErrorFenced},
		{"staleSuccessFenced", c.staleSuccessFenced},
	}
	for _, check := range checks {
		if check.count == 0 {
			t.Fatalf("anti-vacuity failure: branch %q was never exercised", check.name)
		}
	}
}

func runRepositoryStatusFence(t *testing.T, seed uint64) {
	t.Helper()
	fa := newApp()
	old := newClient("https://gitlab.com/api/v4", "old-token")
	status := http.StatusUnauthorized
	body := ""
	if seed%2 == 0 {
		status, body = http.StatusOK, `{"id": 17, "path_with_namespace": "group/app"}`
	}
	old.http.Transport = roundTrip(func(*http.Request) *http.Response {
		if _, err := fa.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
			Config:    json.RawMessage(`{"instance_url":"https://gitlab.com"}`),
			Secrets:   map[string]string{"access_token": "new-token"},
			Extension: &wire.ExtensionInfo{DataDir: t.TempDir()},
		}}, nil); err != nil {
			t.Fatalf("seed %d re-init during repository call: %v", seed, err)
		}
		w := httptest.NewRecorder()
		w.WriteHeader(status)
		_, _ = w.WriteString(body)
		return w.Result()
	})
	fa.mu.Lock()
	fa.client = old
	fa.mu.Unlock()
	_, code := propertyRepoCheck(t, &propertyGitLab{a: fa}, "https://gitlab.com/group/app")
	if status == http.StatusUnauthorized {
		if code != "not_signed_in" {
			t.Fatalf("seed %d stale error check code = %q, want not_signed_in", seed, code)
		}
	} else if code != "" {
		t.Fatalf("seed %d stale success check code = %q, want success", seed, code)
	}
	st := fa.status()
	if st["state"] != "ok" {
		t.Fatalf("seed %d stale repository result poisoned status: %v", seed, st)
	}
	if _, ok := st["last_sync"]; ok {
		t.Fatalf("seed %d stale repository success set last_sync: %v", seed, st)
	}
}
