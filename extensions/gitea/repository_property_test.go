package main

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"

	"github.com/nwverse/persona/sdk/go/wire"
)

type repoAddressBase struct {
	config  string
	origin  string
	root    string
	host    string
	hostLit string
	port    string
	ipv6    bool
}

var repoAddressBases = []repoAddressBase{
	{config: "https://git.example.test", origin: "https://git.example.test", host: "git.example.test", hostLit: "git.example.test"},
	{config: "https://Git.Example.Test/", origin: "https://git.example.test", host: "git.example.test", hostLit: "git.example.test"},
	{config: "https://git.example.test:8443", origin: "https://git.example.test:8443", host: "git.example.test", hostLit: "git.example.test", port: "8443"},
	{config: "https://git.example.test/code", origin: "https://git.example.test", root: "code", host: "git.example.test", hostLit: "git.example.test"},
	{config: "https://git.example.test:8443/Code/Sub", origin: "https://git.example.test:8443", root: "code/sub", host: "git.example.test", hostLit: "git.example.test", port: "8443"},
	{config: "https://[::1]:3000", origin: "https://[::1]:3000", host: "::1", hostLit: "[::1]", port: "3000", ipv6: true},
	{config: "https://[::1]", origin: "https://[::1]", host: "::1", hostLit: "[::1]", ipv6: true},
}

var (
	repoSafeOwners = []string{"team", "my.org", "a_b", "Org1", "x-y", "z.9", "dev", "ops"}
	repoOwnPages   = []string{"explore", "user", "repo", "api"}
	repoNames      = []string{"app", "my.repo", "a.b.c", "x_y-z", "v2.0", "lib"}
	repoSuffixes   = []string{"", ".git", ".GIT", ".Git", ".gIt"}
	repoWebPages   = []string{"", "/issues/3", "/pulls/7/files", "/pulls/7", "/src/branch/main/中文.md"}
	repoDotSegs    = []string{".", "..", "%2e", "%2E%2e", ".%2E", "%2e%2e"}
)

func randomCase(rng *rand.Rand, s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsLetter(r) {
			if rng.IntN(2) == 0 {
				r = unicode.ToUpper(r)
			} else {
				r = unicode.ToLower(r)
			}
		}
		b.WriteRune(r)
	}
	return b.String()
}

func flipHostCase(s string) string {
	if strings.EqualFold(s, strings.ToLower(s)) && s == strings.ToLower(s) {
		return strings.ToUpper(s)
	}
	return strings.ToLower(s)
}

func flipSuffixCase(s string) string {
	if s == "" {
		return ""
	}
	if s == strings.ToLower(s) {
		return strings.ToUpper(s)
	}
	return strings.ToLower(s)
}

func repoPathFor(root, owner, name string) string {
	if root != "" {
		return root + "/" + owner + "/" + name
	}
	return owner + "/" + name
}

func TestRepositoryAddressProperty(t *testing.T) {
	const (
		seeds        = 16
		stepsPerSeed = 80
	)
	type coverage struct {
		webAccepted, httpAccepted, scpAccepted, sshAccepted, rootAccepted, ipv6Accepted int
		dottedName, suffixNonEmpty, suffixCaseNormalized, hostCaseNormalized            int
		ownPageRefused, dotSegmentRefused, wrongHostPortRefused, sshInvalidRefused      int
		sshIPv6Refused, linkIssue, linkPull, linkMismatchRefused, linkInvalidRefused    int
		cloneChecked                                                                    int
	}
	var cov coverage

	for seed := uint64(1); seed <= seeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*0x9e3779b97f4a7c15+1))
		apps := make(map[string]*app, len(repoAddressBases))
		asked := make(map[string]*[]string, len(repoAddressBases))
		for _, b := range repoAddressBases {
			a, q := giteaAt(t, b.config, testToken, nil)
			apps[b.config], asked[b.config] = a, q
		}
		drawOwner := func() (display, lower string) {
			if rng.IntN(100) < 12 {
				o := repoOwnPages[rng.IntN(len(repoOwnPages))]
				return o, strings.ToLower(o)
			}
			o := repoSafeOwners[rng.IntN(len(repoSafeOwners))]
			return randomCase(rng, o), strings.ToLower(o)
		}
		drawName := func() (display, lower string) {
			n := repoNames[rng.IntN(len(repoNames))]
			return randomCase(rng, n), strings.ToLower(n)
		}

		for step := 0; step < stepsPerSeed; step++ {
			b := repoAddressBases[rng.IntN(len(repoAddressBases))]
			a := apps[b.config]
			kind := rng.IntN(10)
			ownerDisp, ownerLower := drawOwner()
			nameDisp, nameLower := drawName()
			suffix := repoSuffixes[rng.IntN(len(repoSuffixes))]
			ownPage := slices.Contains(repoOwnPages, ownerLower)
			expectedPath := repoPathFor(b.root, ownerLower, nameLower)
			expectedCanonical := b.origin + "/" + expectedPath
			rootPrefix := func() string {
				if b.root == "" {
					return ""
				}
				return randomCase(rng, b.root) + "/"
			}()

			switch kind {
			case 0, 1, 2, 3: // web https or http
				scheme := "https"
				portPart := ""
				if b.port != "" {
					portPart = ":" + b.port
				} else if scheme == "https" {
					portPart = []string{"", ":443"}[rng.IntN(2)]
				}
				if kind == 3 {
					scheme = "http"
					if b.port != "" {
						portPart = ":" + b.port
					} else {
						portPart = []string{"", ":80"}[rng.IntN(2)]
					}
				}
				hostPart := b.hostLit
				if !b.ipv6 {
					hostPart = randomCase(rng, b.hostLit)
				}
				page := repoWebPages[rng.IntN(len(repoWebPages))]
				raw := scheme + "://" + hostPart + portPart + "/" + rootPrefix + ownerDisp + "/" + nameDisp + suffix + page
				got, code := repo[wire.RepoParseResult](t, a, "parse", map[string]any{"url": raw})
				if ownPage {
					if code != "refused" {
						t.Fatalf("seed %d step %d: own page owner %q accepted for %s: %+v", seed, step, ownerLower, raw, got)
					}
					cov.ownPageRefused++
					continue
				}
				if code != "" {
					t.Fatalf("seed %d step %d: %s refused: %q", seed, step, raw, code)
				}
				if got.InstanceURL != b.origin || got.Path != expectedPath || got.CanonicalURL != expectedCanonical || got.DisplayName != nameLower || got.CloneURL != "" {
					t.Fatalf("seed %d step %d: %s => %+v, want origin=%s path=%s", seed, step, raw, got, b.origin, expectedPath)
				}
				u, err := url.Parse(got.CanonicalURL)
				if err != nil || u.Host != strings.TrimPrefix(b.origin, "https://") || u.Path != "/"+expectedPath {
					t.Fatalf("seed %d step %d: canonical %q parses as %+v, %v", seed, step, got.CanonicalURL, u, err)
				}
				if kind == 3 {
					cov.httpAccepted++
				} else {
					cov.webAccepted++
				}
				if b.root != "" {
					cov.rootAccepted++
				}
				if b.ipv6 {
					cov.ipv6Accepted++
				}
				if strings.Contains(nameLower, ".") {
					cov.dottedName++
				}
				if suffix != "" {
					cov.suffixNonEmpty++
				}
				// Changing the case of the host and of the .git suffix never changes the repository.
				variantHost := hostPart
				if !b.ipv6 {
					variantHost = flipHostCase(hostPart)
				}
				variantSuffix := flipSuffixCase(suffix)
				variant := scheme + "://" + variantHost + portPart + "/" + rootPrefix + ownerDisp + "/" + nameDisp + variantSuffix + page
				vgot, vcode := repo[wire.RepoParseResult](t, a, "parse", map[string]any{"url": variant})
				if vcode != "" || vgot != got {
					t.Fatalf("seed %d step %d: case variant %s => %+v %q, want %+v", seed, step, variant, vgot, vcode, got)
				}
				if variantSuffix != suffix {
					cov.suffixCaseNormalized++
				}
				if variantHost != hostPart {
					cov.hostCaseNormalized++
				}

			case 4, 5: // scp ssh (no IPv6 host form)
				if b.ipv6 {
					raw := "ssh://git@" + b.hostLit + ":2222/" + ownerDisp + "/" + nameDisp + suffix
					if got, code := repo[wire.RepoParseResult](t, a, "parse", map[string]any{"url": raw}); code != "refused" {
						t.Fatalf("seed %d step %d: ipv6 ssh %s accepted: %+v", seed, step, raw, got)
					}
					cov.sshIPv6Refused++
					continue
				}
				hostPart := randomCase(rng, b.hostLit)
				lead := []string{"", "/"}[rng.IntN(2)]
				raw := "git@" + hostPart + ":" + lead + ownerDisp + "/" + nameDisp + suffix
				got, code := repo[wire.RepoParseResult](t, a, "parse", map[string]any{"url": raw})
				if ownPage {
					if code != "refused" {
						t.Fatalf("seed %d step %d: own page scp %q accepted: %+v", seed, step, raw, got)
					}
					cov.ownPageRefused++
					continue
				}
				if code != "" {
					t.Fatalf("seed %d step %d: scp %s refused: %q", seed, step, raw, code)
				}
				wantClone := "git@" + b.host + ":" + ownerLower + "/" + nameLower + ".git"
				if got.InstanceURL != b.origin || got.Path != expectedPath || got.CanonicalURL != expectedCanonical || got.CloneURL != wantClone {
					t.Fatalf("seed %d step %d: scp %s => %+v, want clone %q", seed, step, raw, got, wantClone)
				}
				if !cloneAddressOK(got.CloneURL) {
					t.Fatalf("seed %d step %d: clone_url %q breaks the provider clone rules", seed, step, got.CloneURL)
				}
				cov.scpAccepted++
				cov.cloneChecked++
				if b.root != "" {
					cov.rootAccepted++
				}
				if strings.Contains(nameLower, ".") {
					cov.dottedName++
				}
				if suffix != "" {
					cov.suffixNonEmpty++
				}
				variantHost := flipHostCase(hostPart)
				variantSuffix := flipSuffixCase(suffix)
				variant := "git@" + variantHost + ":" + lead + ownerDisp + "/" + nameDisp + variantSuffix
				vgot, vcode := repo[wire.RepoParseResult](t, a, "parse", map[string]any{"url": variant})
				if vcode != "" || vgot != got {
					t.Fatalf("seed %d step %d: scp variant %s => %+v %q, want %+v", seed, step, variant, vgot, vcode, got)
				}
				if variantSuffix != suffix {
					cov.suffixCaseNormalized++
				}
				if variantHost != hostPart {
					cov.hostCaseNormalized++
				}

			case 6, 7: // ssh://
				if b.ipv6 {
					raw := "ssh://git@" + b.hostLit + ":2222/" + ownerDisp + "/" + nameDisp + suffix
					if got, code := repo[wire.RepoParseResult](t, a, "parse", map[string]any{"url": raw}); code != "refused" {
						t.Fatalf("seed %d step %d: ipv6 ssh %s accepted: %+v", seed, step, raw, got)
					}
					cov.sshIPv6Refused++
					continue
				}
				hostPart := randomCase(rng, b.hostLit)
				portPart := []string{"", ":2222"}[rng.IntN(2)]
				raw := "ssh://git@" + hostPart + portPart + "/" + ownerDisp + "/" + nameDisp + suffix
				got, code := repo[wire.RepoParseResult](t, a, "parse", map[string]any{"url": raw})
				if ownPage {
					if code != "refused" {
						t.Fatalf("seed %d step %d: own page ssh %q accepted: %+v", seed, step, raw, got)
					}
					cov.ownPageRefused++
					continue
				}
				if code != "" {
					t.Fatalf("seed %d step %d: ssh %s refused: %q", seed, step, raw, code)
				}
				wantClone := "ssh://git@" + b.hostLit + portPart + "/" + ownerLower + "/" + nameLower + ".git"
				if got.InstanceURL != b.origin || got.Path != expectedPath || got.CanonicalURL != expectedCanonical || got.CloneURL != wantClone {
					t.Fatalf("seed %d step %d: ssh %s => %+v, want clone %q", seed, step, raw, got, wantClone)
				}
				if !cloneAddressOK(got.CloneURL) {
					t.Fatalf("seed %d step %d: clone_url %q breaks the provider clone rules", seed, step, got.CloneURL)
				}
				cov.sshAccepted++
				cov.cloneChecked++
				if b.root != "" {
					cov.rootAccepted++
				}
				if strings.Contains(nameLower, ".") {
					cov.dottedName++
				}
				if suffix != "" {
					cov.suffixNonEmpty++
				}
				variantHost := flipHostCase(hostPart)
				variantSuffix := flipSuffixCase(suffix)
				variant := "ssh://git@" + variantHost + portPart + "/" + ownerDisp + "/" + nameDisp + variantSuffix
				vgot, vcode := repo[wire.RepoParseResult](t, a, "parse", map[string]any{"url": variant})
				if vcode != "" || vgot != got {
					t.Fatalf("seed %d step %d: ssh variant %s => %+v %q, want %+v", seed, step, variant, vgot, vcode, got)
				}
				if variantSuffix != suffix {
					cov.suffixCaseNormalized++
				}
				if variantHost != hostPart {
					cov.hostCaseNormalized++
				}

			case 8: // invalid address mutations
				portPart := ""
				if b.port != "" {
					portPart = ":" + b.port
				}
				switch rng.IntN(3) {
				case 0: // a dot segment anywhere is refused
					segs := []string{}
					if b.root != "" {
						segs = append(segs, strings.Split(b.root, "/")...)
					}
					segs = append(segs, ownerLower, nameLower)
					if rng.IntN(2) == 0 {
						segs = append(segs, "issues", "3")
					}
					pos := rng.IntN(len(segs) + 1)
					dot := repoDotSegs[rng.IntN(len(repoDotSegs))]
					segs = append(segs[:pos], append([]string{dot}, segs[pos:]...)...)
					raw := "https://" + b.hostLit + portPart + "/" + strings.Join(segs, "/")
					if got, code := repo[wire.RepoParseResult](t, a, "parse", map[string]any{"url": raw}); code != "refused" {
						t.Fatalf("seed %d step %d: dot segment %s accepted: %+v", seed, step, raw, got)
					}
					cov.dotSegmentRefused++
				case 1: // another host or port is refused
					raw := "https://other.example.test/team/app"
					if rng.IntN(2) == 0 {
						raw = "https://" + b.hostLit + ":9443/team/app"
					}
					if got, code := repo[wire.RepoParseResult](t, a, "parse", map[string]any{"url": raw}); code != "refused" {
						t.Fatalf("seed %d step %d: wrong host/port %s accepted: %+v", seed, step, raw, got)
					}
					cov.wrongHostPortRefused++
				default: // ssh addresses that break the clone rules are refused
					hostPart := b.hostLit
					if !b.ipv6 {
						hostPart = randomCase(rng, b.hostLit)
					}
					bad := []string{
						"ssh://alice@" + hostPart + "/team/app.git",
						"ssh://git:pw@" + hostPart + "/team/app.git",
						"ssh://git@" + hostPart + ":99999/team/app.git",
						"ssh://git@" + hostPart + ":0/team/app.git",
						"ssh://git@" + hostPart + "/team/app.git?x=1",
						"ssh://git@" + hostPart + "/team/app.git?",
						"ssh://git@" + hostPart + "/team/app.git#frag",
					}
					if !b.ipv6 {
						bad = append(bad, "git@"+hostPart+":team/app.git?x=1", "git@"+hostPart+":team/app.git#frag")
					}
					raw := bad[rng.IntN(len(bad))]
					if got, code := repo[wire.RepoParseResult](t, a, "parse", map[string]any{"url": raw}); code != "refused" {
						t.Fatalf("seed %d step %d: invalid ssh %s accepted: %+v", seed, step, raw, got)
					}
					cov.sshInvalidRefused++
				}

			default: // link resolution
				safeOwner := repoSafeOwners[rng.IntN(len(repoSafeOwners))]
				linkOwner := strings.ToLower(safeOwner)
				linkPath := repoPathFor(b.root, linkOwner, nameLower)
				canonical := b.origin + "/" + linkPath
				repoID := map[string]any{"instance_url": b.origin, "path": linkPath, "canonical_url": canonical}
				seg := "issues"
				wantKind := wire.RepositoryLinkKindIssue
				if rng.IntN(2) == 0 {
					seg = "pulls"
					wantKind = wire.RepositoryLinkKindPullRequest
				}
				number := int64(1 + rng.IntN(1_000_000))
				numStr := strconv.FormatInt(number, 10)
				wantURL := canonical + "/" + seg + "/" + numStr
				switch rng.IntN(4) {
				case 0, 1:
					page := []string{"", "/files", "/comments"}[rng.IntN(3)]
					params := map[string]any{"repo": repoID, "url": canonical + "/" + seg + "/" + numStr + page}
					got, code := repo[wire.RepoLinkResult](t, a, "link", params)
					if code != "" || got.Kind != wantKind || got.Number != numStr || got.CanonicalURL != wantURL {
						t.Fatalf("seed %d step %d: link %v => %+v %q, want %s", seed, step, params, got, code, wantURL)
					}
					if seg == "issues" {
						cov.linkIssue++
					} else {
						cov.linkPull++
					}
				case 2:
					params := map[string]any{"repo": repoID, "kind": wantKind, "number": numStr}
					got, code := repo[wire.RepoLinkResult](t, a, "link", params)
					if code != "" || got.Kind != wantKind || got.Number != numStr || got.CanonicalURL != wantURL {
						t.Fatalf("seed %d step %d: link by kind %v => %+v %q, want %s", seed, step, params, got, code, wantURL)
					}
					if seg == "issues" {
						cov.linkIssue++
					} else {
						cov.linkPull++
					}
				case 3:
					if rng.IntN(2) == 0 {
						other := b.origin + "/" + repoPathFor(b.root, "other", "app") + "/issues/3"
						if _, code := repo[wire.RepoLinkResult](t, a, "link", map[string]any{"repo": repoID, "url": other}); code != "refused" {
							t.Fatalf("seed %d step %d: link in another repository %s code %q", seed, step, other, code)
						}
						cov.linkMismatchRefused++
					} else {
						badNumber := []string{"0", "03", "3x", ""}[rng.IntN(4)]
						if _, code := repo[wire.RepoLinkResult](t, a, "link", map[string]any{"repo": repoID, "kind": "issue", "number": badNumber}); code != "refused" {
							t.Fatalf("seed %d step %d: bad link number %q code %q", seed, step, badNumber, code)
						}
						cov.linkInvalidRefused++
					}
				}
			}
		}
		for _, b := range repoAddressBases {
			if len(*asked[b.config]) != 0 {
				t.Fatalf("seed %d: address or link parsing asked Gitea on %s: %v", seed, b.config, *asked[b.config])
			}
		}
	}

	checks := []struct {
		name string
		got  int
		min  int
	}{
		{"webAccepted", cov.webAccepted, 60},
		{"httpAccepted", cov.httpAccepted, 20},
		{"scpAccepted", cov.scpAccepted, 40},
		{"sshAccepted", cov.sshAccepted, 40},
		{"rootAccepted", cov.rootAccepted, 40},
		{"ipv6Accepted", cov.ipv6Accepted, 20},
		{"dottedName", cov.dottedName, 30},
		{"suffixNonEmpty", cov.suffixNonEmpty, 60},
		{"suffixCaseNormalized", cov.suffixCaseNormalized, 40},
		{"hostCaseNormalized", cov.hostCaseNormalized, 40},
		{"ownPageRefused", cov.ownPageRefused, 15},
		{"dotSegmentRefused", cov.dotSegmentRefused, 25},
		{"wrongHostPortRefused", cov.wrongHostPortRefused, 25},
		{"sshInvalidRefused", cov.sshInvalidRefused, 25},
		{"sshIPv6Refused", cov.sshIPv6Refused, 10},
		{"linkIssue", cov.linkIssue, 15},
		{"linkPull", cov.linkPull, 15},
		{"linkMismatchRefused", cov.linkMismatchRefused, 10},
		{"linkInvalidRefused", cov.linkInvalidRefused, 10},
		{"cloneChecked", cov.cloneChecked, 60},
	}
	for _, c := range checks {
		if c.got < c.min {
			t.Fatalf("anti-vacuity failure: %s hit %d times, want >= %d", c.name, c.got, c.min)
		}
	}
}

// repoStubTransport answers every request with the response currently set on it.
type repoStubTransport struct {
	mu     sync.Mutex
	status int
	body   string
	err    error
}

func (s *repoStubTransport) set(status int, body string, err error) {
	s.mu.Lock()
	s.status, s.body, s.err = status, body, err
	s.mu.Unlock()
}

func (s *repoStubTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method != http.MethodGet {
		return repoHTTPResponse(http.StatusMethodNotAllowed, "method not allowed"), nil
	}
	s.mu.Lock()
	status, body, err := s.status, s.body, s.err
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return repoHTTPResponse(status, body), nil
}

func stubClient(token string, tr *repoStubTransport) *client {
	c := newClient("https://git.example.test", token)
	c.http.Transport = tr
	return c
}

// TestRepositoryStatusAndFenceProperty drives bounded seeded sequences of repository protocol calls, client reloads
// and in-flight responses from a replaced client, checking protocol error codes, connector status state, and that a
// replaced client never changes the active status.
func TestRepositoryStatusAndFenceProperty(t *testing.T) {
	const (
		seeds        = 16
		stepsPerSeed = 48
	)
	type propCall struct {
		name         string
		method       string
		params       map[string]any
		okBody       string
		mismatchBody string
		mismatchCode string
	}
	calls := []propCall{
		{"check", "check", map[string]any{"canonical_url": "https://git.example.test/team/app"},
			`{"id":5,"full_name":"team/app"}`, `{"id":5,"full_name":"other/app"}`, "not_found"},
		{"describe issue", "describe", map[string]any{"canonical_url": "https://git.example.test/team/app/issues/3"},
			`{"number":3,"title":"Fix the build","state":"open"}`, `{"number":9,"title":"Fix the build","state":"open"}`, "failed"},
		{"describe pull", "describe", map[string]any{"canonical_url": "https://git.example.test/team/app/pulls/7"},
			`{"number":7,"title":"Fix the build","state":"open"}`, `{"number":9,"title":"Fix the build","state":"open"}`, "failed"},
		{"pr status", "pr_status", map[string]any{"canonical_url": "https://git.example.test/team/app/pulls/7"},
			`{"number":7,"state":"open","head":{"ref":"fix/build","sha":"0123456789abcdef0123456789abcdef01234567"},"base":{"ref":"main"},"user":{"login":"author"}}`,
			`{"number":9,"state":"open"}`, "failed"},
	}
	type coverage struct {
		checkCalls, describeIssueCalls, describePullCalls, prStatusCalls int
		okResponses, notFound, auth, rateLimited, serverError            int
		badRequest, invalidJSON, empty, canceled, mismatch               int
		reloads, stale401, stale200                                      int
		stateOk, stateNotSignedIn, stateRateLimited, stateError          int
	}
	var cov coverage

	for seed := uint64(1); seed <= seeds; seed++ {
		rng := rand.New(rand.NewPCG(seed+1000, seed*0x9e3779b97f4a7c15+7))
		stub := &repoStubTransport{status: http.StatusOK, body: `{}`}
		tokenSeq := 0
		nextToken := func() string {
			tokenSeq++
			return fmt.Sprintf("gitea-secret-token-%d", tokenSeq)
		}
		activeToken := nextToken()
		a := &app{client: stubClient(activeToken, stub), receipts: newWriteStore("")}
		errKind := 0 // 0 ok, 1 token, 2 rate limited, 3 other error
		hasSync := false

		assertStatus := func(step int) {
			t.Helper()
			st := a.status()
			wantState := []string{"ok", "not_signed_in", "rate_limited", "error"}[errKind]
			if st["state"] != wantState {
				t.Fatalf("seed %d step %d: status state = %v, want %q (status=%v, errKind=%d)", seed, step, st["state"], wantState, st, errKind)
			}
			msg, hasErr := st["error"].(string)
			if hasErr != (errKind != 0) {
				t.Fatalf("seed %d step %d: status error present = %v, want %v (status=%v)", seed, step, hasErr, errKind != 0, st)
			}
			if hasErr && (msg == "" || strings.Contains(msg, activeToken)) {
				t.Fatalf("seed %d step %d: status error %q leaks the token or is empty", seed, step, msg)
			}
			_, syncPresent := st["last_sync"]
			if syncPresent != hasSync {
				t.Fatalf("seed %d step %d: status last_sync present = %v, want %v (status=%v)", seed, step, syncPresent, hasSync, st)
			}
		}

		for step := 0; step < stepsPerSeed; step++ {
			op := rng.IntN(100)
			switch {
			case op < 12: // reload to a fresh client and clear status
				activeToken = nextToken()
				newCli := stubClient(activeToken, stub)
				a.mu.Lock()
				a.client = newCli
				a.lastOK, a.lastErr = time.Time{}, nil
				a.mu.Unlock()
				errKind, hasSync = 0, false
				cov.reloads++

			case op < 30: // an answer from a replaced client while the request is in flight
				tc := calls[rng.IntN(len(calls))]
				staleStatus := http.StatusUnauthorized
				staleBody := "unauthorized"
				wantCode := wire.RepoErrorCodeNotSignedIn
				if rng.IntN(2) == 0 {
					staleStatus = http.StatusOK
					staleBody = tc.okBody
					wantCode = ""
					cov.stale200++
				} else {
					cov.stale401++
				}
				tr := &repoBlockingTransport{
					entered: make(chan struct{}),
					release: make(chan struct{}),
					status:  staleStatus,
					body:    staleBody,
				}
				staleToken := nextToken()
				a.mu.Lock()
				a.client = blockingClient(staleToken, tr)
				a.lastOK, a.lastErr = time.Time{}, nil
				a.mu.Unlock()
				errKind, hasSync = 0, false
				done := make(chan error, 1)
				go func() {
					_, err := callRepositoryMethod(a, tc.method, tc.params)
					done <- err
				}()
				select {
				case <-tr.entered:
				case <-time.After(2 * time.Second):
					t.Fatalf("seed %d step %d: stale call never reached transport", seed, step)
				}
				activeToken = nextToken()
				a.mu.Lock()
				a.client = stubClient(activeToken, stub)
				a.lastOK, a.lastErr = time.Time{}, nil
				a.mu.Unlock()
				errKind, hasSync = 0, false
				close(tr.release)
				select {
				case err := <-done:
					if got := repoErrorCode(err); got != wantCode {
						t.Fatalf("seed %d step %d: stale %s code = %q, want %q (err=%v)", seed, step, tc.name, got, wantCode, err)
					}
					if err != nil && strings.Contains(err.Error(), staleToken) {
						t.Fatalf("seed %d step %d: stale error leaks token: %v", seed, step, err)
					}
				case <-time.After(2 * time.Second):
					t.Fatalf("seed %d step %d: stale call did not return", seed, step)
				}

			default: // a call on the active client with a chosen response
				tc := calls[rng.IntN(len(calls))]
				switch tc.name {
				case "check":
					cov.checkCalls++
				case "describe issue":
					cov.describeIssueCalls++
				case "describe pull":
					cov.describePullCalls++
				case "pr status":
					cov.prStatusCalls++
				}
				kind := rng.IntN(11)
				status, body, transportErr := http.StatusOK, tc.okBody, error(nil)
				wantCode := ""
				nextErrKind := errKind
				nextSync := hasSync
				success := false
				switch kind {
				case 0:
					cov.okResponses++
					success = true
				case 1:
					status, body = http.StatusNotFound, "missing"
					wantCode = wire.RepoErrorCodeNotFound
					cov.notFound++
				case 2:
					status, body = http.StatusUnauthorized, "unauthorized"
					wantCode, nextErrKind = wire.RepoErrorCodeNotSignedIn, 1
					cov.auth++
				case 3:
					status, body = http.StatusForbidden, "forbidden"
					wantCode, nextErrKind = wire.RepoErrorCodeNotSignedIn, 1
					cov.auth++
				case 4:
					status, body = http.StatusTooManyRequests, "slow down"
					wantCode, nextErrKind = "failed", 2
					cov.rateLimited++
				case 5:
					status, body = http.StatusInternalServerError, "boom"
					wantCode, nextErrKind = "failed", 3
					cov.serverError++
				case 6:
					status, body = http.StatusBadRequest, "bad"
					wantCode, nextErrKind = "failed", 3
					cov.badRequest++
				case 7:
					status, body = http.StatusOK, "{not json"
					wantCode, nextErrKind = "failed", 3
					cov.invalidJSON++
				case 8:
					status, body = http.StatusOK, "   "
					wantCode, nextErrKind = "failed", 3
					cov.empty++
				case 9:
					transportErr = context.Canceled
					wantCode = "failed"
					cov.canceled++
				case 10:
					status, body = http.StatusOK, tc.mismatchBody
					wantCode = tc.mismatchCode
					success = true
					cov.mismatch++
				}
				stub.set(status, body, transportErr)
				_, err := callRepositoryMethod(a, tc.method, tc.params)
				if got := repoErrorCode(err); got != wantCode {
					t.Fatalf("seed %d step %d: %s kind %d code = %q, want %q (err=%v)", seed, step, tc.name, kind, got, wantCode, err)
				}
				if err != nil && (strings.Contains(err.Error(), activeToken) || strings.Contains(err.Error(), testToken)) {
					t.Fatalf("seed %d step %d: error leaks token: %v", seed, step, err)
				}
				if success {
					nextErrKind, nextSync = 0, true
				}
				errKind, hasSync = nextErrKind, nextSync
			}
			assertStatus(step)
			switch a.status()["state"] {
			case "ok":
				cov.stateOk++
			case "not_signed_in":
				cov.stateNotSignedIn++
			case "rate_limited":
				cov.stateRateLimited++
			case "error":
				cov.stateError++
			}
		}
	}

	checks := []struct {
		name string
		got  int
		min  int
	}{
		{"checkCalls", cov.checkCalls, 40},
		{"describeIssueCalls", cov.describeIssueCalls, 40},
		{"describePullCalls", cov.describePullCalls, 40},
		{"prStatusCalls", cov.prStatusCalls, 40},
		{"okResponses", cov.okResponses, 25},
		{"notFound", cov.notFound, 20},
		{"auth", cov.auth, 20},
		{"rateLimited", cov.rateLimited, 20},
		{"serverError", cov.serverError, 20},
		{"badRequest", cov.badRequest, 15},
		{"invalidJSON", cov.invalidJSON, 15},
		{"empty", cov.empty, 15},
		{"canceled", cov.canceled, 15},
		{"mismatch", cov.mismatch, 15},
		{"reloads", cov.reloads, 30},
		{"stale401", cov.stale401, 20},
		{"stale200", cov.stale200, 20},
		{"stateOk", cov.stateOk, 40},
		{"stateNotSignedIn", cov.stateNotSignedIn, 20},
		{"stateRateLimited", cov.stateRateLimited, 15},
		{"stateError", cov.stateError, 20},
	}
	for _, c := range checks {
		if c.got < c.min {
			t.Fatalf("anti-vacuity failure: %s hit %d times, want >= %d", c.name, c.got, c.min)
		}
	}
}
