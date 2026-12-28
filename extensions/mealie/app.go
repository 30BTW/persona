package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
)

const connectorID = "mealie"
const pageUI = "recipes"

type app struct {
	mu       sync.RWMutex
	client   *client
	hub      hubNotifier
	receipts *writeStore
	gen      uint64
	lastOK   time.Time
	lastErr  error
}

type hubNotifier interface{ Invalidate(string) error }

func newApp() *app {
	return &app{client: newClient("", ""), receipts: newWriteStore("")}
}

func closeIdleClient(c *client) {
	if c != nil && c.http != nil {
		c.http.CloseIdleConnections()
	}
}

// clearCredentials fences asynchronous work and removes the usable client
// after an init failure or credential clear. The caller closes the old client.
func (a *app) clearCredentials() *client {
	a.mu.Lock()
	defer a.mu.Unlock()
	oldClient := a.client
	a.gen++
	a.client = newClient("", "")
	a.lastOK = time.Time{}
	a.lastErr = nil
	return oldClient
}

func (a *app) snapshot() (*client, hubNotifier, *writeStore, uint64) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.client, a.hub, a.receipts, a.gen
}

func (a *app) init(_ context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
	if a == nil || in == nil {
		return nil, errors.New("Mealie initialization parameters are missing")
	}
	var cfg struct {
		InstanceURL string `json:"instance_url"`
	}
	if err := in.Config(&cfg); err != nil {
		closeIdleClient(a.clearCredentials())
		return nil, err
	}
	instance := strings.TrimSpace(cfg.InstanceURL)
	token := strings.TrimSpace(in.Secrets["api_token"])

	if instance == "" && token == "" {
		closeIdleClient(a.clearCredentials())
		return nil, nil
	}
	if token == "" {
		closeIdleClient(a.clearCredentials())
		return nil, errors.New("Mealie API token is required; add it in extension settings")
	}
	if err := validToken(token); err != nil {
		closeIdleClient(a.clearCredentials())
		return nil, err
	}
	base, err := instanceURL(cfg.InstanceURL)
	if err != nil {
		closeIdleClient(a.clearCredentials())
		return nil, err
	}
	store, err := openWriteStore(in.Info().DataDir)
	if err != nil {
		closeIdleClient(a.clearCredentials())
		return nil, err
	}

	var notifier hubNotifier
	if hub != nil {
		notifier = hub
	}

	a.mu.Lock()
	oldClient := a.client
	a.gen++
	a.client = newClient(base, token)
	a.hub = notifier
	a.receipts = store
	a.lastOK = time.Time{}
	a.lastErr = nil
	a.mu.Unlock()

	closeIdleClient(oldClient)
	return nil, nil
}

func instanceURL(raw string) (string, error) {
	trimmed, err := validateURLText(raw, 2048)
	if err != nil {
		return "", errors.New("Mealie instance URL must be a clean absolute address")
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Opaque != "" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("Mealie instance URL must be a clean absolute address")
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost" || u.Hostname() == "::1")) {
		return "", errors.New("Mealie requires HTTPS except on the local machine")
	}
	return strings.TrimRight(u.String(), "/"), nil
}

func (a *app) record(gen uint64, err error) {
	var ie inputError
	if errors.Is(err, context.Canceled) || errors.Is(err, errNotFound) || errors.As(err, &ie) {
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
	a.mu.RLock()
	defer a.mu.RUnlock()
	token := ""
	if a.client != nil {
		token = a.client.token
	}
	state := "ok"
	if token == "" {
		state = "not_configured"
	}
	out := map[string]any{"state": state, "account": "Mealie 菜谱库"}
	if a.lastErr != nil {
		out["error"] = clipText(redactSecrets(a.lastErr.Error(), token), 200)
		switch {
		case errors.Is(a.lastErr, errToken):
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
	if err := decodeEnvelopeObject(raw, maxEnvelopeBytes, &in); err != nil {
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
		return map[string]any{"tools": actionTools}, nil
	case "actions.describe":
		return describeAction(in.Name, in.Args)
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
	return out
}()

func program(a *app) ext.Program {
	return ext.Program{ID: about.ID, Version: about.Version, Manifest: manifest, Init: a.init,
		UI:         map[string]ext.Page{pageUI: {Render: a.render, Action: a.action}},
		Namespaces: map[string]ext.Handler{"connector": a.connector}}
}
