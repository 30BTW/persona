package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
)

const connectorID = "paperless"
const pageUI = "documents"

type app struct {
	mu      sync.RWMutex
	gen     uint64
	client  *client
	lastOK  time.Time
	lastErr error
}

func newApp() *app { return &app{client: newClient("", "")} }

func (a *app) snapshot() (*client, uint64) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.client == nil {
		return unconfiguredClient, a.gen
	}
	return a.client, a.gen
}

func (a *app) init(_ context.Context, in *ext.Init, _ *ext.Hub) (map[string]any, error) {
	if in == nil {
		return nil, errors.New("missing init parameters")
	}
	var cfg struct {
		InstanceURL string `json:"instance_url"`
	}
	if err := decodeStrictEnvelope(in.InitializeParams.Config, &cfg, maxInitConfigBytes, true); err != nil {
		return nil, errors.New("invalid Paperless-ngx configuration")
	}
	rawSecret := in.Secrets["api_token"]
	if hasForbiddenTokenControl(rawSecret) {
		return nil, errors.New("Paperless-ngx API token contains unsupported characters")
	}
	rawURL := strings.TrimSpace(cfg.InstanceURL)
	rawToken := strings.TrimSpace(rawSecret)
	if rawURL == "" && rawToken == "" {
		a.mu.Lock()
		a.gen++
		a.client = newClient("", "")
		a.lastOK, a.lastErr = time.Time{}, nil
		a.mu.Unlock()
		return nil, nil
	}
	base, err := instanceURL(rawURL)
	if err != nil {
		return nil, err
	}
	if rawToken != "" && !validToken(rawToken) {
		return nil, errors.New("Paperless-ngx API token contains unsupported characters")
	}
	a.mu.Lock()
	a.gen++
	a.client = newClient(base, rawToken)
	a.lastOK, a.lastErr = time.Time{}, nil
	a.mu.Unlock()
	return nil, nil
}

func instanceURL(raw string) (string, error) {
	if hasForbiddenTokenControl(raw) {
		return "", errors.New("Paperless-ngx instance URL must be a clean absolute address")
	}
	s := strings.TrimSpace(raw)
	if s == "" || !utf8.ValidString(s) || strings.ContainsAny(s, "?#\\") {
		return "", errors.New("Paperless-ngx instance URL must be a clean absolute address")
	}
	for _, r := range s {
		if unicode.IsSpace(r) || isUnsafeControl(r) {
			return "", errors.New("Paperless-ngx instance URL must be a clean absolute address")
		}
	}
	u, err := url.Parse(s)
	if err != nil || u.Opaque != "" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "" {
		return "", errors.New("Paperless-ngx instance URL must be a clean absolute address")
	}
	host := u.Hostname()
	if host == "" || strings.HasSuffix(u.Host, ":") || strings.ContainsAny(host, "%\\") {
		return "", errors.New("Paperless-ngx instance URL must be a clean absolute address")
	}
	if port := u.Port(); port != "" {
		p, err := strconv.Atoi(port)
		if err != nil || p < 1 || p > 65535 {
			return "", errors.New("Paperless-ngx instance URL must be a clean absolute address")
		}
	}
	for _, seg := range strings.Split(u.Path, "/") {
		if seg == "." || seg == ".." {
			return "", errors.New("Paperless-ngx instance URL must be a clean absolute address")
		}
	}
	scheme := strings.ToLower(u.Scheme)
	lowerHost := strings.ToLower(host)
	if scheme != "https" && !(scheme == "http" && (lowerHost == "127.0.0.1" || lowerHost == "localhost" || lowerHost == "::1")) {
		return "", errors.New("Paperless-ngx requires HTTPS except on the local machine")
	}
	u.Scheme = scheme
	return strings.TrimRight(u.String(), "/"), nil
}

func shouldIgnoreHealthError(ctx context.Context, err error, allowNotFound bool) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || (ctx != nil && ctx.Err() != nil) {
		return true
	}
	if allowNotFound && errors.Is(err, errNotFound) {
		return true
	}
	return errors.Is(err, errInvalidInput) || errors.Is(err, errNotConfigured) || errors.Is(err, errPageNotFound)
}

func (a *app) recordResult(ctx context.Context, gen uint64, err error, allowNotFound bool) {
	if shouldIgnoreHealthError(ctx, err, allowNotFound) {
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

func (a *app) record(ctx context.Context, gen uint64, err error) {
	a.recordResult(ctx, gen, err, false)
}

func (a *app) recordDocument(ctx context.Context, gen uint64, err error) {
	a.recordResult(ctx, gen, err, true)
}

func (a *app) status() map[string]any {
	a.mu.RLock()
	defer a.mu.RUnlock()
	state := "ok"
	token := ""
	if a.client == nil || a.client.base == "" || a.client.token == "" {
		state = "not_configured"
	} else {
		token = a.client.token
		if !validToken(token) {
			state = "not_signed_in"
		}
	}
	out := map[string]any{"state": state, "account": "Paperless-ngx 个人档案"}
	if a.lastErr != nil {
		out["error"] = clipText(redactText(a.lastErr.Error(), token), 200)
		switch {
		case errors.Is(a.lastErr, errToken):
			out["state"] = "not_signed_in"
		case errors.Is(a.lastErr, errRateLimited):
			out["state"] = "rate_limited"
		case state == "ok":
			out["state"] = "error"
		}
	} else if state == "not_signed_in" {
		out["error"] = errToken.Error()
	}
	if !a.lastOK.IsZero() {
		out["last_sync"] = a.lastOK
	}
	return out
}

func (a *app) connector(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	var in struct {
		Contribution string          `json:"contribution"`
		Name         string          `json:"name"`
		Args         json.RawMessage `json:"args"`
	}
	if err := decodeStrictEnvelope(raw, &in, maxConnectorParamBytes, true); err != nil {
		return nil, &ext.Error{Code: "invalid", Message: "invalid connector parameters"}
	}
	if in.Contribution != "" && in.Contribution != connectorID {
		return nil, ext.NoContribution(in.Contribution)
	}
	switch method {
	case "status":
		return a.status(), nil
	case "tools.list":
		return map[string]any{"tools": readTools}, nil
	case "tools.call":
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		text, err := a.callTool(ctx, in.Name, in.Args)
		if err != nil {
			return nil, err
		}
		return map[string]any{"text": text}, nil
	case "actions.list":
		return map[string]any{"tools": []tool{}}, nil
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
