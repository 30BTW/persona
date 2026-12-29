package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
)

const connectorID = "plane"
const pageUI = "plane"

type app struct {
	mu        sync.RWMutex
	client    *client
	workspace string
	hub       hubNotifier
	receipts  *writeStore
	gen       uint64
	lastOK    time.Time
	lastErr   error
	now       func() time.Time
}

type hubNotifier interface{ Invalidate(string) error }

func newApp() *app { return &app{client: newClient("", ""), receipts: newWriteStore("")} }

func toHubNotifier(hub *ext.Hub) hubNotifier {
	if hub == nil {
		return nil
	}
	return hub
}

func (a *app) snapshot() (*client, string, hubNotifier, *writeStore, uint64) {
	if a == nil {
		return nil, "", nil, nil, 0
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.client, a.workspace, a.hub, a.receipts, a.gen
}

func (a *app) install(cli *client, workspace string, hub *ext.Hub, receipts *writeStore) {
	if a == nil {
		return
	}
	if cli == nil {
		cli = newClient("", "")
	}
	if receipts == nil {
		receipts = newWriteStore("")
	}
	a.mu.Lock()
	prev := a.client
	a.gen++
	a.client = cli
	a.workspace = workspace
	a.hub = toHubNotifier(hub)
	a.receipts = receipts
	a.lastOK, a.lastErr = time.Time{}, nil
	a.mu.Unlock()
	if prev != nil && prev != cli && prev.http != nil {
		prev.http.CloseIdleConnections()
	}
}

func (a *app) init(_ context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
	if a == nil {
		return nil, errors.New("missing application state")
	}
	clearState := func() {
		a.install(newClient("", ""), "", nil, newWriteStore(""))
	}
	if in == nil {
		clearState()
		return nil, errors.New("missing initialization parameters")
	}
	var cfg struct {
		InstanceURL   string `json:"instance_url"`
		WorkspaceSlug string `json:"workspace_slug"`
	}
	if rawCfg := bytes.TrimSpace(in.InitializeParams.Config); len(rawCfg) > 0 && !bytes.Equal(rawCfg, []byte("null")) {
		if err := checkStrictJSONObject(rawCfg, maxArgsBytes, true, false); err != nil {
			clearState()
			return nil, errors.New("invalid Plane configuration JSON")
		}
	}
	if err := in.Config(&cfg); err != nil {
		clearState()
		return nil, err
	}
	apiKey, err := parseAPIKey(in.Secrets["api_key"])
	if err != nil {
		clearState()
		return nil, err
	}
	rawURL := strings.TrimSpace(cfg.InstanceURL)
	if rawURL != "" {
		if _, err := instanceURL(rawURL); err != nil {
			clearState()
			return nil, err
		}
	}
	if apiKey == "" && strings.TrimSpace(cfg.WorkspaceSlug) == "" {
		a.install(newClient("", ""), "", hub, newWriteStore(""))
		return nil, nil
	}
	if rawURL == "" {
		rawURL = "https://api.plane.so"
	}
	base, err := instanceURL(rawURL)
	if err != nil {
		clearState()
		return nil, err
	}
	if err := validSlug(cfg.WorkspaceSlug); err != nil {
		clearState()
		return nil, err
	}
	store, err := openWriteStore(in.Info().DataDir)
	if err != nil {
		clearState()
		return nil, err
	}
	a.install(newClient(base, apiKey), cfg.WorkspaceSlug, hub, store)
	return nil, nil
}

func instanceURL(raw string) (string, error) {
	u, err := cleanURL(raw)
	if err != nil {
		return "", errors.New("Plane API URL must be a clean absolute HTTPS address (HTTP is allowed only on loopback)")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	if !strings.HasSuffix(u.Path, "/api/v1") {
		u.Path += "/api/v1"
	}
	return strings.TrimRight(u.String(), "/"), nil
}

func cleanURL(raw string) (*url.URL, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > maxURLLen || !utf8.ValidString(trimmed) {
		return nil, errors.New("invalid URL")
	}
	if strings.ContainsAny(trimmed, "?#\\") {
		return nil, errors.New("invalid URL")
	}
	for _, r := range trimmed {
		if unicode.IsControl(r) || unicode.IsSpace(r) || isBiDiControl(r) {
			return nil, errors.New("invalid URL")
		}
	}
	u, err := url.Parse(trimmed)
	if err != nil || u == nil || u.Opaque != "" || u.Host == "" || u.User != nil ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.HasSuffix(u.Host, ":") {
		return nil, errors.New("invalid URL")
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return nil, errors.New("invalid URL")
	}
	if port := u.Port(); port != "" {
		p, perr := strconv.Atoi(port)
		if perr != nil || p < 1 || p > 65535 {
			return nil, errors.New("invalid port")
		}
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() {
			return nil, errors.New("disallowed network address")
		}
	}
	isLoopback := host == "127.0.0.1" || host == "localhost" || host == "::1"
	if u.Scheme != "https" && !(u.Scheme == "http" && isLoopback) {
		return nil, errors.New("HTTPS is required")
	}
	escapedLower := strings.ToLower(u.EscapedPath())
	if strings.Contains(escapedLower, "%2f") || strings.Contains(escapedLower, "%5c") || strings.Contains(escapedLower, "%2e") {
		return nil, errors.New("invalid URL path")
	}
	for _, seg := range strings.Split(u.Path, "/") {
		if seg == "." || seg == ".." {
			return nil, errors.New("invalid URL path")
		}
	}
	return u, nil
}

func (a *app) record(gen uint64, err error) {
	if a == nil || errors.Is(err, context.Canceled) {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if gen != a.gen {
		return
	}
	if err == nil {
		a.lastOK, a.lastErr = time.Now(), nil
	} else {
		a.lastErr = err
	}
}

func (a *app) status() map[string]any {
	state := "ok"
	workspace := ""
	token := ""
	var lastOK time.Time
	var lastErr error
	if a == nil {
		state = "not_configured"
	} else {
		a.mu.RLock()
		workspace, lastOK, lastErr = a.workspace, a.lastOK, a.lastErr
		switch {
		case a.client == nil:
			state = "not_configured"
		case a.client.tokenInvalid:
			state = "not_signed_in"
		case a.client.token == "" || a.workspace == "":
			state = "not_configured"
		default:
			token = a.client.token
		}
		a.mu.RUnlock()
	}
	out := map[string]any{"state": state, "account": "Plane 工作区 " + workspace}
	if lastErr != nil {
		out["error"] = clipText(redactSecrets(lastErr.Error(), token), 200)
		switch {
		case errors.Is(lastErr, errToken) || errors.Is(lastErr, errInvalidToken):
			out["state"] = "not_signed_in"
		case errors.Is(lastErr, errRateLimited):
			out["state"] = "rate_limited"
		case state == "ok":
			out["state"] = "error"
		}
	} else if state == "not_signed_in" {
		out["error"] = errInvalidToken.Error()
	}
	if !lastOK.IsZero() {
		out["last_sync"] = lastOK
	}
	return out
}

type toolsListResult struct {
	Tools []tool `json:"tools"`
}

type toolCallResult struct {
	Text string `json:"text"`
}

func (a *app) connector(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var in struct {
		Contribution string          `json:"contribution"`
		Name         string          `json:"name"`
		Args         json.RawMessage `json:"args"`
		RequestID    string          `json:"request_id"`
	}
	if len(raw) > maxConnectorParamBytes {
		return nil, &ext.Error{Code: "invalid", Message: "connector parameters exceed limit"}
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		if err := checkStrictJSONObject(trimmed, maxConnectorParamBytes, true, false); err != nil {
			return nil, &ext.Error{Code: "invalid", Message: "invalid connector parameters"}
		}
		if err := json.Unmarshal(trimmed, &in); err != nil {
			return nil, &ext.Error{Code: "invalid", Message: "invalid connector parameters"}
		}
	}
	if in.Contribution != "" && in.Contribution != connectorID {
		return nil, ext.NoContribution(in.Contribution)
	}
	switch method {
	case "status":
		return a.status(), nil
	case "tools.list":
		return toolsListResult{Tools: readTools}, nil
	case "tools.call":
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		text, err := a.callTool(ctx, in.Name, in.Args)
		if err != nil {
			return nil, err
		}
		return toolCallResult{Text: text}, nil
	case "actions.list":
		return toolsListResult{Tools: actionTools}, nil
	case "actions.describe":
		res, err := describeAction(in.Name, in.Args)
		if err != nil {
			return nil, err
		}
		c, _, _, _, _ := a.snapshot()
		if c != nil {
			res.Summary = redactSecretsMultiline(res.Summary, c.token)
		}
		return res, nil
	case "actions.do":
		if err := validRequestID(in.RequestID); err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		return a.doAction(ctx, in.RequestID, in.Name, in.Args)
	}
	return nil, ext.UnknownMethod("connector." + method)
}

func main() {
	log.SetFlags(0)
	ext.Main(program(newApp()))
}

var about = func() (out struct{ ID, Version string }) {
	if err := json.Unmarshal(manifest, &out); err != nil {
		panic(err)
	}
	if out.ID == "" || out.Version == "" {
		panic("invalid embedded extension manifest: missing id or version")
	}
	return out
}()

func program(a *app) ext.Program {
	return ext.Program{ID: about.ID, Version: about.Version, Manifest: manifest, Init: a.init,
		UI:         map[string]ext.Page{pageUI: {Render: a.render, Action: a.action}},
		Namespaces: map[string]ext.Handler{"connector": a.connector}}
}
