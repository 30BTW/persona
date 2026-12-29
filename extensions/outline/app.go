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

	"github.com/nwverse/persona/sdk/go/ext"
)

const connectorID = "outline"
const pageUI = "outline"

type app struct {
	mu       sync.RWMutex
	client   *client
	hub      hubNotifier
	receipts *writeStore
	lastOK   time.Time
	lastErr  error
}

type hubNotifier interface{ Invalidate(string) error }

func newApp() *app { return &app{client: newClient("", ""), receipts: newWriteStore("")} }

func (a *app) snapshot() (*client, hubNotifier, *writeStore) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.client, a.hub, a.receipts
}

func (a *app) init(_ context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
	c, store, err := initState(in)
	var notifier hubNotifier
	if err == nil && hub != nil {
		notifier = hub
	}

	// Publish one snapshot even on failure, so a rejected configuration
	// cannot leave the previous account active.
	a.mu.Lock()
	old := a.client
	a.client, a.hub, a.receipts = c, notifier, store
	a.lastOK, a.lastErr = time.Time{}, nil
	a.mu.Unlock()
	if old != nil && old.http != nil {
		old.http.CloseIdleConnections()
	}
	return nil, err
}

func initState(in *ext.Init) (*client, *writeStore, error) {
	if in == nil {
		return nil, nil, errors.New("missing Outline initialization parameters")
	}
	var cfg struct {
		InstanceURL string `json:"instance_url"`
	}
	// A network permission tied to a user-provided URL cannot have a schema default.
	cfg.InstanceURL = "https://app.getoutline.com"
	if err := decodeStrictJSONObject(in.InitializeParams.Config, &cfg, strictJSONOptions{
		allowEmpty:       true,
		allowNullAsEmpty: true,
		allowUnknown:     true,
	}); err != nil {
		return nil, nil, err
	}
	token, err := parseToken(in.Secrets["api_token"])
	if err != nil {
		return nil, nil, err
	}
	var base string
	if strings.TrimSpace(cfg.InstanceURL) != "" || token != "" {
		base, err = instanceURL(cfg.InstanceURL)
		if err != nil {
			return nil, nil, err
		}
	}
	store, err := openWriteStore(in.Info().DataDir)
	if err != nil {
		return nil, nil, err
	}
	return newClient(base, token), store, nil
}

func instanceURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.ContainsAny(trimmed, "?#\\") || strings.ContainsFunc(trimmed, func(r rune) bool {
		return unicode.IsControl(r) || unicode.IsSpace(r) || isBidiControl(r)
	}) {
		return "", errors.New("Outline instance URL must be a clean absolute address")
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Opaque != "" || u.Host == "" || u.Hostname() == "" || strings.HasSuffix(u.Host, ":") ||
		u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "" || u.RawPath != "" {
		return "", errors.New("Outline instance URL must be a clean absolute address")
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return "", errors.New("Outline instance URL port is invalid")
		}
	}
	for _, seg := range strings.Split(u.Path, "/") {
		if seg == "." || seg == ".." {
			return "", errors.New("Outline instance URL must not contain path traversal segments")
		}
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	if strings.Contains(host, "%") {
		return "", errors.New("Outline instance URL must be a clean absolute address")
	}
	if scheme != "https" && !(scheme == "http" && (host == "127.0.0.1" || host == "localhost" || host == "::1")) {
		return "", errors.New("Outline requires HTTPS except on the local machine")
	}
	u.Scheme = scheme
	return strings.TrimRight(u.String(), "/"), nil
}

func (a *app) record(c *client, err error) {
	if errors.Is(err, context.Canceled) {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.client != c {
		return
	}
	if err == nil {
		a.lastOK, a.lastErr = time.Now(), nil
	} else {
		a.lastErr = err
	}
}

func (a *app) status() map[string]any {
	a.mu.RLock()
	defer a.mu.RUnlock()
	state := "ok"
	var tok string
	if a.client == nil || a.client.base == "" || a.client.token == "" {
		state = "not_configured"
	} else {
		tok = a.client.token
	}
	out := map[string]any{"state": state, "account": "Outline 知识库"}
	if a.client != nil && a.client.tokenInvalid {
		out["state"] = "not_signed_in"
		out["error"] = errInvalidToken.Error()
		return out
	}
	if a.lastErr != nil {
		msg := a.lastErr.Error()
		if tok != "" {
			msg = strings.ReplaceAll(msg, tok, "[redacted]")
		}
		out["error"] = clipText(sanitizeSingleLine(msg), 200)
		switch {
		case errors.Is(a.lastErr, errToken), errors.Is(a.lastErr, errInvalidToken):
			out["state"] = "not_signed_in"
		case errors.Is(a.lastErr, errRateLimited):
			out["state"] = "rate_limited"
		case state == "ok":
			out["state"] = "error"
		}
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
		RequestID    string          `json:"request_id"`
	}
	if len(raw) > 0 {
		if err := decodeStrictJSONObject(raw, &in, strictJSONOptions{
			allowEmpty:   true,
			allowUnknown: true,
		}); err != nil {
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
		return map[string]any{"tools": actionTools}, nil
	case "actions.describe":
		return describeAction(in.Name, in.Args)
	case "actions.do":
		if !validRequestID(in.RequestID) {
			return nil, errors.New("actions.do needs a nonempty request_id of at most 128 characters")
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
	return out
}()

func program(a *app) ext.Program {
	return ext.Program{ID: about.ID, Version: about.Version, Manifest: manifest, Init: a.init,
		UI:         map[string]ext.Page{pageUI: {Render: a.render, Action: a.action}},
		Namespaces: map[string]ext.Handler{"connector": a.connector}}
}
