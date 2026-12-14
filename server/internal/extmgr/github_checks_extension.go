package extmgr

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
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connector/serve"
	"github.com/nwverse/persona/server/internal/githubwire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/netproxy"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func githubChecksPublicHost(c connector.Connector) bool {
	hosts := c.Manifest().Hosts
	return len(hosts) == 1 && strings.EqualFold(hosts[0], "github.com")
}

// publicGitHub matches the watched github.com URL before any request.
func (h *Manager) publicGitHub(ctx context.Context) connector.Connector {
	if !h.ready(ctx) || h.connectors == nil || !h.connectors.Enabled("github") {
		return nil
	}
	c := h.connectors.Get("github")
	if c == nil || !githubChecksPublicHost(c) {
		return nil
	}
	return c
}

// A distinct read tool opts an extension into the snapshot contract. The old
// github_checks tool returns human prose and logs and is never interpreted here.
const githubSnapshotTool = "github_ci_snapshot_v1"

var githubSnapshotHead = lazyre.New(`^[0-9a-fA-F]{40,64}$`)

type githubSnapshotV1 struct {
	Version   int    `json:"version"`
	Host      string `json:"host"`
	Repo      string `json:"repo"`
	Number    int    `json:"number"`
	Head      string `json:"head"`
	HeadAfter string `json:"head_after"`
	Complete  bool   `json:"complete"`
	CheckRuns []struct {
		ID         int64  `json:"id"`
		Name       string `json:"name"`
		Status     string `json:"status"`
		Conclusion string `json:"conclusion"`
	} `json:"check_runs"`
	Statuses []struct {
		Context string `json:"context"`
		State   string `json:"state"`
	} `json:"statuses"`
}

// PRChecks accepts only the versioned snapshot, with the same validation and
// fingerprint for an in-process reader and an installed connector.
func (h *Manager) PRChecks(ctx context.Context, repo string, number int) (githubwire.PRCheckSnapshot, time.Time, bool, error) {
	c := h.publicGitHub(ctx)
	if c == nil || number <= 0 || !githubwire.ValidRepo(repo) {
		return githubwire.PRCheckSnapshot{}, time.Time{}, false, nil
	}
	if _, ok := connector.As[connector.Accounts](c); !ok {
		return githubwire.PRCheckSnapshot{}, time.Time{}, false, nil
	}
	status := connector.StatusOf(ctx, c)
	if status.State == connector.StateRateLimited {
		return githubwire.PRCheckSnapshot{}, cmp.Or(status.RateLimitReset, time.Now().Add(time.Hour)), true, nil
	}
	if status.State != connector.StateOK {
		return githubwire.PRCheckSnapshot{}, time.Time{}, false, nil
	}
	tools, ok := connector.As[connector.ReadTools](c)
	if !ok {
		return githubwire.PRCheckSnapshot{}, time.Time{}, false, nil
	}
	args, _ := json.Marshal(map[string]any{"repo": repo, "number": number})
	text, available, err := callSnapshot(ctx, tools, args)
	if !available {
		return githubwire.PRCheckSnapshot{}, time.Time{}, false, nil
	}
	reset := connector.StatusOf(ctx, c).RateLimitReset
	if err != nil {
		if !reset.IsZero() {
			return githubwire.PRCheckSnapshot{}, reset, true, nil
		}
		var re *rpc.Error
		if errors.As(err, &re) && re.Code == proto.ToolErrorRateLimited {
			var data struct {
				RetryAfter float64 `json:"retry_after"`
			}
			_ = json.Unmarshal(re.Data, &data)
			delay := time.Hour
			if data.RetryAfter > 0 && data.RetryAfter < 1e9 {
				delay = time.Duration(data.RetryAfter * float64(time.Second))
			}
			return githubwire.PRCheckSnapshot{}, time.Now().Add(delay), true, nil
		}
		message := strings.ToLower(err.Error())
		if strings.Contains(message, "rate limit") || strings.Contains(message, "429") {
			return githubwire.PRCheckSnapshot{}, time.Now().Add(time.Hour), true, nil
		}
		return githubwire.PRCheckSnapshot{}, time.Time{}, true, err
	}
	result, ok := parseGitHubSnapshot(text, repo, number)
	if !ok {
		return githubwire.PRCheckSnapshot{}, time.Time{}, false, nil
	}
	return result, reset, true, nil
}

// ReadJSON opts in by handling the exact versioned name. A remote read
// tool must advertise that name explicitly. Never parse github_checks prose.
func callSnapshot(ctx context.Context, tools connector.ReadTools, args json.RawMessage) (string, bool, error) {
	if reader, ok := tools.(connector.ReadJSON); ok {
		if raw, handled, err := reader.CallJSON(ctx, githubSnapshotTool, args); handled || err != nil {
			return string(raw), true, err
		}
	}
	for _, tool := range tools.Tools() {
		if tool.Name == githubSnapshotTool {
			text, err := tools.Call(ctx, githubSnapshotTool, args)
			return text, true, err
		}
	}
	return "", false, nil
}

func parseGitHubSnapshot(text, repo string, number int) (githubwire.PRCheckSnapshot, bool) {
	var snapshot githubSnapshotV1
	if len(text) > 256*1024 {
		return githubwire.PRCheckSnapshot{}, false
	}
	decoder := json.NewDecoder(bytes.NewBufferString(text))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&snapshot) != nil || decoder.Decode(new(any)) != io.EOF || snapshot.Version != 1 ||
		!strings.EqualFold(snapshot.Host, "github.com") || !strings.EqualFold(snapshot.Repo, repo) || snapshot.Number != number ||
		!snapshot.Complete || !githubSnapshotHead.MatchString(snapshot.Head) || snapshot.Head != snapshot.HeadAfter ||
		snapshot.CheckRuns == nil || snapshot.Statuses == nil || len(snapshot.CheckRuns)+len(snapshot.Statuses) > 1000 {
		return githubwire.PRCheckSnapshot{}, false
	}
	result := githubwire.PRCheckSnapshot{Head: snapshot.Head}
	seenRuns, seenStatuses := map[int64]bool{}, map[string]bool{}
	for _, check := range snapshot.CheckRuns {
		if check.ID <= 0 || seenRuns[check.ID] || check.Name == "" || len(check.Name) > 500 {
			return githubwire.PRCheckSnapshot{}, false
		}
		seenRuns[check.ID] = true
		result.AddRun(check.ID, check.Name, check.Status, check.Conclusion)
	}
	for _, status := range snapshot.Statuses {
		if status.Context == "" || len(status.Context) > 500 || seenStatuses[status.Context] {
			return githubwire.PRCheckSnapshot{}, false
		}
		seenStatuses[status.Context] = true
		result.AddStatus(status.Context, status.State)
	}
	result.Finish()
	return result, true
}

// GitHubConnected reports whether the active GitHub connector (built-in or standalone extension) is enabled, signed in,
// and targeting github.com, using local cached state only (zero remote calls).
func (h *Manager) GitHubConnected(ctx context.Context) bool {
	registered := h.publicGitHub(ctx)
	if registered == nil {
		return false
	}
	if c, builtin := registered.(githubwire.Connector); builtin {
		return c.Status(ctx).State == connector.StateOK
	}
	if !h.githubExtensionPublicHost(registered) {
		return false
	}
	if _, ok := connector.As[connector.Accounts](registered); !ok {
		return false
	}
	state := connector.StatusOf(ctx, registered).State
	return state == connector.StateOK || state == connector.StateRateLimited
}

// GitHubGet reads path (a GitHub REST path) into out with the active GitHub connector (built-in or standalone
// extension), when it is enabled, signed in and on github.com; ok false when there is none to read with (the caller
// reads some other way). The assistant's deploy check uses it (assistant deploy_check.go, #3205).
func (h *Manager) GitHubGet(ctx context.Context, path string, out any) (bool, error) {
	registered := h.publicGitHub(ctx)
	if registered == nil {
		return false, nil
	}
	if c, builtin := registered.(githubwire.Connector); builtin {
		if c.Status(ctx).State != connector.StateOK {
			return false, nil
		}
		_, err := c.Get(ctx, path, out)
		return true, err
	}
	return h.githubExtensionGet(ctx, registered, path, out)
}

// githubExtREST holds the hub-side REST read state for a standalone GitHub extension (*proc.Conn).
// Standalone GitHub extensions (e.g. github 0.5.3) expose human-readable read tools only, while their credentials
// are hub-managed (machine gh_login via h.ghToken or device flow in h.secretsFor("github")) and their proxy/host
// settings live in the extension registry. Keeping a per-Manager memory cache avoids fetching gh_token on every
// REST call and invalidates immediately on 401, auth-source changes, secret writes, or connector handoffs.
type githubExtREST struct {
	mu         sync.Mutex
	auth       githubAuth
	revision   uint64
	token      string
	proxy      string
	targetHost string
	client     *http.Client
	apiRoot    string // empty => "https://api.github.com"; tests override
}

// githubAuthReader is implemented by *proc.Conn (and test doubles) to report the extension's live auth source.
type githubAuthReader interface {
	Auth(ctx context.Context) (serve.AuthView, error)
}

func (h *Manager) clearGitHubExtToken() {
	h.githubExt.mu.Lock()
	h.githubExt.auth, h.githubExt.token = githubAuth{}, ""
	h.githubExt.revision++
	h.githubExt.mu.Unlock()
}

func (h *Manager) invalidateGitHubExtToken(tok string) {
	h.githubExt.mu.Lock()
	if h.githubExt.token == tok {
		h.githubExt.auth, h.githubExt.token = githubAuth{}, ""
		h.githubExt.revision++
	}
	h.githubExt.mu.Unlock()
}

// githubExtensionSettings reads the standalone GitHub extension's host and proxy configuration. When the extension
// is registered in h.extensions.reg, its own saved config is authoritative (even when proxy was explicitly cleared).
func (h *Manager) githubExtensionSettings(c connector.Connector) (host, proxy string) {
	extID := "github"
	if idConn, ok := c.(connector.IdentifiedConnector); ok {
		if ident, ok := idConn.ExtensionIdentity(); ok && ident.Extension != "" {
			extID = ident.Extension
		}
	}
	if h.extensions != nil && h.extensions.reg != nil {
		if p := h.extensions.reg.Snapshot(extID); p != nil {
			saved, _ := h.extensions.reg.ConfigSnapshot(p)
			var cfg struct {
				Host  string `json:"host"`
				Proxy string `json:"proxy"`
			}
			if len(saved) > 0 && json.Unmarshal(saved, &cfg) == nil {
				return strings.TrimSpace(cfg.Host), strings.TrimSpace(cfg.Proxy)
			}
			return "", ""
		}
	}
	if h.cfg != nil && h.cfg.GitHub != nil {
		return strings.TrimSpace(h.cfg.GitHub.Auth.Host), strings.TrimSpace(h.cfg.GitHub.Proxy)
	}
	return "", ""
}

func (h *Manager) githubExtensionPublicHost(c connector.Connector) bool {
	if !githubChecksPublicHost(c) {
		return false
	}
	host, _ := h.githubExtensionSettings(c)
	return host == "" || strings.EqualFold(host, "github.com")
}

func (h *Manager) githubExtensionAuth(ctx context.Context, c connector.Connector) (githubAuth, error) {
	if ar, ok := c.(githubAuthReader); ok {
		av, err := ar.Auth(ctx)
		if err == nil && av.Source != "" {
			return githubAuth{Source: av.Source, Machine: av.Machine}, nil
		}
		if ctx.Err() != nil {
			return githubAuth{}, ctx.Err()
		}
	}
	a, _ := h.githubChoice(ctx)
	return a, nil
}

func (h *Manager) githubExtToken(ctx context.Context, auth githubAuth, forceRefresh bool) (tok string, cached, hasCred bool, err error) {
	for {
		h.githubExt.mu.Lock()
		revision := h.githubExt.revision
		if !forceRefresh && h.githubExt.token != "" && h.githubExt.auth == auth {
			tok = h.githubExt.token
			h.githubExt.mu.Unlock()
			return tok, true, true, nil
		}
		h.githubExt.mu.Unlock()

		tok, err = h.readGitHubExtToken(ctx, auth)
		if err != nil || tok == "" {
			return "", false, err != nil, err
		}
		h.githubExt.mu.Lock()
		if revision == h.githubExt.revision {
			h.githubExt.auth, h.githubExt.token = auth, tok
			h.githubExt.mu.Unlock()
			return tok, false, true, nil
		}
		h.githubExt.mu.Unlock()
		// A concurrent secret write invalidated this read. Reopen the sealed
		// row, but never request another credential from a deselected machine.
		if auth.Source != githubwire.SourceDevice {
			return "", false, false, nil
		}
	}
}

func (h *Manager) readGitHubExtToken(ctx context.Context, auth githubAuth) (string, error) {
	switch {
	case auth.Source == githubwire.SourceMachine && auth.Machine != "":
		tok, err := h.ghTokenFor(ctx, auth.Machine, "github.com")
		var denied *rpc.Error
		if errors.As(err, &denied) && denied.Code == serve.CodeNotPermitted {
			return "", nil
		}
		return tok, err
	case auth.Source == githubwire.SourceDevice:
		// A live extension can lag the owner's saved choice while SetAuth is in flight.
		if selected, _ := h.githubChoice(ctx); selected.Source != githubwire.SourceDevice {
			return "", nil
		}
		raw, err := h.secretsFor("github").Load(ctx)
		if err != nil {
			if errors.Is(err, errNoDatabase) {
				return "", nil
			}
			return "", err
		}
		if len(raw) == 0 {
			return "", nil
		}
		var sec struct {
			Host  string `json:"host"`
			Token string `json:"token"`
		}
		if err := json.Unmarshal(raw, &sec); err != nil {
			return "", fmt.Errorf("invalid stored GitHub credential: %w", err)
		}
		if sec.Host != "" && !strings.EqualFold(sec.Host, "github.com") {
			return "", nil
		}
		return strings.TrimSpace(sec.Token), nil
	default:
		return "", nil
	}
}

func (h *Manager) githubExtClient(proxy, apiRoot string) (*http.Client, error) {
	parsed, err := url.Parse(apiRoot)
	if err != nil || parsed.Host == "" {
		return nil, fmt.Errorf("invalid GitHub API root")
	}
	targetHost := parsed.Host

	h.githubExt.mu.Lock()
	if h.githubExt.client != nil && h.githubExt.proxy == proxy && h.githubExt.targetHost == targetHost {
		cl := h.githubExt.client
		h.githubExt.mu.Unlock()
		return cl, nil
	}
	h.githubExt.mu.Unlock()

	cl, err := netproxy.Egress{Proxy: proxy}.HTTPClient(30 * time.Second)
	if err != nil {
		return nil, err
	}
	cl.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 || req.URL.Scheme != parsed.Scheme || !strings.EqualFold(req.URL.Host, targetHost) {
			return http.ErrUseLastResponse
		}
		return nil
	}

	h.githubExt.mu.Lock()
	h.githubExt.proxy, h.githubExt.targetHost, h.githubExt.client = proxy, targetHost, cl
	h.githubExt.mu.Unlock()
	return cl, nil
}

func (h *Manager) githubExtAPIRoot() string {
	h.githubExt.mu.Lock()
	root := h.githubExt.apiRoot
	h.githubExt.mu.Unlock()
	if root != "" {
		return strings.TrimRight(root, "/")
	}
	return "https://api.github.com"
}

func (h *Manager) githubExtensionGet(ctx context.Context, registered connector.Connector, path string, out any) (bool, error) {
	if !h.githubExtensionPublicHost(registered) {
		return false, nil
	}
	if _, ok := connector.As[connector.Accounts](registered); !ok {
		return false, nil
	}
	status := connector.StatusOf(ctx, registered)
	if status.State == connector.StateRateLimited {
		detail := githubwire.Scrub(cmp.Or(strings.TrimSpace(status.Error), "rate limit"))
		return true, fmt.Errorf("GitHub GET %s: 429 rate limited (%s)", path, detail)
	}
	if status.State != connector.StateOK {
		return false, nil
	}
	if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") || strings.ContainsAny(path, "\r\n") {
		return true, fmt.Errorf("GitHub GET: invalid path %q", path)
	}
	auth, err := h.githubExtensionAuth(ctx, registered)
	if err != nil {
		return true, fmt.Errorf("GitHub GET %s: %s", path, githubwire.Scrub(err.Error()))
	}
	_, proxy := h.githubExtensionSettings(registered)
	apiRoot := h.githubExtAPIRoot()
	client, err := h.githubExtClient(proxy, apiRoot)
	if err != nil {
		return true, fmt.Errorf("GitHub GET %s: invalid proxy: %v", path, err)
	}
	for attempt := 0; attempt < 2; attempt++ {
		tok, cached, hasCred, err := h.githubExtToken(ctx, auth, attempt > 0)
		if err != nil {
			return true, fmt.Errorf("GitHub GET %s: %s", path, githubwire.Scrub(err.Error()))
		}
		if !hasCred {
			return false, nil
		}
		code, err := h.githubExtDoGet(ctx, client, apiRoot, path, tok, out)
		if code == http.StatusUnauthorized {
			h.invalidateGitHubExtToken(tok)
			if attempt == 0 && cached {
				continue
			}
		}
		return true, err
	}
	return true, fmt.Errorf("GitHub GET %s: 401 token is not valid", path)
}

func (h *Manager) githubExtDoGet(ctx context.Context, client *http.Client, apiRoot, path, tok string, out any) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiRoot+path, nil)
	if err != nil {
		return 0, fmt.Errorf("GitHub GET %s: %s", path, githubwire.Scrub(err.Error()))
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "persona-hub")
	resp, err := client.Do(req)
	if err != nil {
		return 0, fmt.Errorf("GitHub GET %s: %s", path, githubwire.Scrub(err.Error()))
	}
	defer resp.Body.Close()
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode == http.StatusUnauthorized {
		var e struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(raw, &e)
		return resp.StatusCode, fmt.Errorf("GitHub GET %s: 401 %s", path, githubwire.Scrub(cmp.Or(strings.TrimSpace(e.Message), "token is not valid")))
	}
	if resp.StatusCode >= 300 {
		var e struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(raw, &e)
		return resp.StatusCode, fmt.Errorf("GitHub GET %s: %d %s", path, resp.StatusCode, githubwire.Scrub(strings.TrimSpace(e.Message)))
	}
	if readErr != nil {
		return resp.StatusCode, fmt.Errorf("GitHub GET %s: read response: %s", path, githubwire.Scrub(readErr.Error()))
	}
	if b, ok := out.(*[]byte); ok {
		*b = raw
	} else if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return resp.StatusCode, fmt.Errorf("GitHub GET %s: %v", path, err)
		}
	}
	return resp.StatusCode, nil
}
