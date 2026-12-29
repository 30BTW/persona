package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
)

const connectorID = "redmine"
const pageUI = "redmine"

type app struct {
	mu       sync.RWMutex
	client   *client
	hub      hubNotifier
	receipts *writeStore
	gen      uint64
	lastOK   time.Time
	lastErr  error
	now      func() time.Time
}

type hubNotifier interface{ Invalidate(string) error }

type toolsListResult struct {
	Tools []tool `json:"tools"`
}

type toolCallResult struct {
	Text string `json:"text"`
}

func newApp() *app { return &app{client: newClient("", ""), receipts: newWriteStore("")} }

func toHubNotifier(hub *ext.Hub) hubNotifier {
	if hub == nil {
		return nil
	}
	return hub
}

func (a *app) snapshot() (*client, hubNotifier, *writeStore, uint64) {
	if a == nil {
		return nil, nil, nil, 0
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.client, a.hub, a.receipts, a.gen
}

func (a *app) init(_ context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
	if a == nil {
		return nil, errors.New("missing application state")
	}
	if in == nil {
		return nil, errors.New("missing initialization parameters")
	}
	var cfg struct {
		InstanceURL string `json:"instance_url"`
	}
	if rawCfg := bytes.TrimSpace(in.InitializeParams.Config); len(rawCfg) > 0 && !bytes.Equal(rawCfg, []byte("null")) {
		if err := checkStrictJSONObject(rawCfg, maxArgsBytes, true, false); err != nil {
			return nil, errors.New("invalid Redmine configuration JSON")
		}
	}
	if err := in.Config(&cfg); err != nil {
		return nil, err
	}
	apiKey, err := parseAPIKey(in.Secrets["api_key"])
	if err != nil {
		return nil, err
	}
	rawURL := strings.TrimSpace(cfg.InstanceURL)
	if rawURL == "" && apiKey == "" {
		a.mu.Lock()
		a.gen++
		a.client = newClient("", "")
		a.hub = toHubNotifier(hub)
		a.receipts = newWriteStore("")
		a.lastOK, a.lastErr = time.Time{}, nil
		a.mu.Unlock()
		return nil, nil
	}
	base, err := instanceURL(rawURL)
	if err != nil {
		return nil, err
	}
	store, err := openWriteStore(in.Info().DataDir)
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.gen++
	a.client = newClient(base, apiKey)
	a.hub = toHubNotifier(hub)
	a.receipts = store
	a.lastOK, a.lastErr = time.Time{}, nil
	return nil, nil
}

func instanceURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > maxURLLen || !utf8.ValidString(trimmed) {
		return "", errors.New("Redmine instance URL must be a clean absolute address")
	}
	if strings.ContainsAny(trimmed, "?#\\") {
		return "", errors.New("Redmine instance URL must be a clean absolute address")
	}
	for _, r := range trimmed {
		if unicode.IsControl(r) || unicode.IsSpace(r) || isBiDiControl(r) || isLineSeparator(r) {
			return "", errors.New("Redmine instance URL must be a clean absolute address")
		}
	}
	u, err := url.Parse(trimmed)
	if err != nil || u == nil || u.Opaque != "" || u.Host == "" || u.User != nil ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.HasSuffix(u.Host, ":") {
		return "", errors.New("Redmine instance URL must be a clean absolute address")
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return "", errors.New("Redmine instance URL must be a clean absolute address")
	}
	if port := u.Port(); port != "" {
		p, perr := strconv.Atoi(port)
		if perr != nil || p < 1 || p > 65535 {
			return "", errors.New("Redmine instance URL has an invalid port")
		}
	}
	isLoopback := host == "localhost"
	if addr, aerr := netip.ParseAddr(host); aerr == nil {
		if addr.Zone() != "" {
			return "", errors.New("Redmine instance URL points to a disallowed network address")
		}
		unmapped := addr.Unmap()
		if unmapped.IsUnspecified() || unmapped.IsLinkLocalUnicast() || unmapped.IsLinkLocalMulticast() || unmapped.IsMulticast() {
			return "", errors.New("Redmine instance URL points to a disallowed network address")
		}
		if addr.IsLoopback() {
			isLoopback = true
		}
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && isLoopback) {
		return "", errors.New("Redmine requires HTTPS except on the local machine")
	}
	escaped := u.EscapedPath()
	if containsASCIIFold(escaped, "%2f") || containsASCIIFold(escaped, "%5c") || containsASCIIFold(escaped, "%2e") {
		return "", errors.New("Redmine instance URL must not contain path traversal segments")
	}
	for _, seg := range strings.Split(u.Path, "/") {
		if seg == "." || seg == ".." {
			return "", errors.New("Redmine instance URL must not contain path traversal segments")
		}
	}
	return strings.TrimRight(u.String(), "/"), nil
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
	token := ""
	var lastOK time.Time
	var lastErr error
	if a == nil {
		state = "not_configured"
	} else {
		a.mu.RLock()
		lastOK, lastErr = a.lastOK, a.lastErr
		switch {
		case a.client == nil:
			state = "not_configured"
		case a.client.tokenInvalid:
			state = "not_signed_in"
		case !a.client.configured():
			state = "not_configured"
		default:
			token = a.client.token
		}
		a.mu.RUnlock()
	}
	out := map[string]any{"state": state, "account": "Redmine 分配给我的开放工作项"}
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
		cl, _, _, _ := a.snapshot()
		return describeActionWithToken(in.Name, in.Args, clientToken(cl))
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
