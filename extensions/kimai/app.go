package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
)

const connectorID = "kimai"
const pageUI = "time"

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

func toHubNotifier(hub *ext.Hub) hubNotifier {
	if hub == nil {
		return nil
	}
	return hub
}

// install atomically swaps the runtime state and closes the previous client's
// idle connections so replaced or cleared credentials cannot linger.
func (a *app) install(next *client, hub *ext.Hub, store *writeStore) {
	a.mu.Lock()
	old := a.client
	a.client = next
	a.hub = toHubNotifier(hub)
	if store != nil {
		a.receipts = store
	}
	a.lastOK, a.lastErr = time.Time{}, nil
	a.mu.Unlock()
	if old != nil && old.http != nil {
		old.http.CloseIdleConnections()
	}
}

func (a *app) installWithStore(dir string, next *client, hub *ext.Hub) error {
	targetPath, err := resolveWriteStorePath(dir)
	if err != nil {
		a.install(newClient("", ""), hub, nil)
		return err
	}
	a.mu.RLock()
	existing := a.receipts
	a.mu.RUnlock()

	var opened *writeStore
	if existing == nil || existing.path != targetPath {
		opened, err = openWriteStore(dir)
		if err != nil {
			a.install(newClient("", ""), hub, nil)
			return err
		}
	}

	a.mu.Lock()
	old := a.client
	if a.receipts == nil || a.receipts.path != targetPath {
		if opened == nil {
			a.mu.Unlock()
			opened, err = openWriteStore(dir)
			if err != nil {
				a.install(newClient("", ""), hub, nil)
				return err
			}
			a.mu.Lock()
			old = a.client
		}
		if a.receipts == nil || a.receipts.path != targetPath {
			a.receipts = opened
		}
	}
	a.client = next
	a.hub = toHubNotifier(hub)
	a.lastOK, a.lastErr = time.Time{}, nil
	a.mu.Unlock()
	if old != nil && old.http != nil {
		old.http.CloseIdleConnections()
	}
	return nil
}

func (a *app) init(_ context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
	if a == nil || in == nil {
		return nil, errors.New("Kimai initialization parameters are missing")
	}
	var cfg struct {
		InstanceURL string `json:"instance_url"`
	}
	if err := in.Config(&cfg); err != nil {
		// A failed config read must still drop the previous client and its
		// connections instead of leaving credentials reachable.
		a.install(newClient("", ""), hub, nil)
		return nil, err
	}
	rawURL := strings.TrimSpace(cfg.InstanceURL)
	token := strings.TrimSpace(in.Secrets["api_token"])
	if err := validToken(token); err != nil {
		// A malformed secret must not leave the previous client reachable.
		a.install(newClient("", ""), hub, nil)
		return nil, err
	}
	if rawURL == "" && token == "" {
		// Neither half is configured: the extension is disabled; drop any client.
		a.install(newClient("", ""), hub, nil)
		return nil, nil
	}
	if rawURL == "" {
		// A token without an instance URL is an incomplete configuration, not a
		// disabled extension. Clear stale credentials and report it.
		a.install(newClient("", ""), hub, nil)
		return nil, errors.New("Kimai instance URL is required when an API token is set")
	}
	if token == "" {
		// An instance URL without a token is likewise incomplete; never install
		// a tokenless client that reports a successful configuration.
		a.install(newClient("", ""), hub, nil)
		return nil, errors.New("Kimai API token is required for the configured instance URL")
	}
	base, err := instanceURL(rawURL)
	if err != nil {
		// A rejected half-configuration must not keep old credentials usable.
		a.install(newClient("", ""), hub, nil)
		return nil, err
	}
	if err := a.installWithStore(in.Info().DataDir, newClient(base, token), hub); err != nil {
		return nil, err
	}
	return nil, nil
}

func (a *app) snapshot() (*client, hubNotifier, *writeStore) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.client, a.hub, a.receipts
}

// record stores a result only when it belongs to the current client generation
// and the caller was not canceled.
func (a *app) record(c *client, err error) {
	if a == nil || c == nil || errors.Is(err, context.Canceled) {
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
	var token string
	var configured bool
	lastOK, lastErr := a.lastOK, a.lastErr
	if a.client != nil {
		token = a.client.token
		configured = a.client.token != ""
	}
	a.mu.RUnlock()

	state := "ok"
	if !configured {
		state = "not_configured"
	}
	out := map[string]any{"state": state, "account": "Kimai 我的时间记录"}
	if lastErr != nil {
		out["error"] = clipText(redactSecrets(lastErr.Error(), token), 200)
		switch {
		case errors.Is(lastErr, errToken):
			out["state"] = "not_signed_in"
		case errors.Is(lastErr, errRateLimited):
			out["state"] = "rate_limited"
		case state == "ok":
			out["state"] = "error"
		}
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
	if err := decodeConnectorObject(raw, &in); err != nil {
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
