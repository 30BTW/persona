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

const connectorID = "homebox"
const pageUI = "inventory"

type app struct {
	mu       sync.RWMutex
	client   *client
	hub      hubNotifier
	receipts *writeStore
	lastOK   time.Time
	lastErr  error
}

type hubNotifier interface{ Invalidate(string) error }

func newApp() *app {
	return &app{client: newClient("", ""), receipts: newWriteStore("")}
}

// hubNotifierFrom normalizes a typed-nil *ext.Hub before storing it in the
// interface: a typed-nil pointer would otherwise make a.hub non-nil and panic
// on the first Invalidate call.
func hubNotifierFrom(hub *ext.Hub) hubNotifier {
	if hub == nil {
		return nil
	}
	return hub
}

// snapshot publishes the current collaborators under the read lock so a
// request never reads a field while init replaces it.
func (a *app) snapshot() (*client, hubNotifier, *writeStore) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.client, a.hub, a.receipts
}

// install atomically swaps runtime state and closes the previous client's idle
// connections so replaced, failed or cleared credentials cannot linger.
func (a *app) install(next *client, hub hubNotifier, store *writeStore) {
	a.mu.Lock()
	old := a.client
	a.client = next
	a.hub = hub
	if store != nil {
		a.receipts = store
	}
	a.lastOK, a.lastErr = time.Time{}, nil
	a.mu.Unlock()
	if old != nil && old.http != nil {
		old.http.CloseIdleConnections()
	}
}

func (a *app) installWithStore(dir string, next *client, hub hubNotifier) error {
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
	a.hub = hub
	a.lastOK, a.lastErr = time.Time{}, nil
	a.mu.Unlock()
	if old != nil && old.http != nil {
		old.http.CloseIdleConnections()
	}
	return nil
}

func (a *app) init(_ context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
	if a == nil || in == nil {
		return nil, errors.New("missing Homebox initialization parameters")
	}
	var cfg struct {
		InstanceURL string `json:"instance_url"`
	}
	if err := in.Config(&cfg); err != nil {
		a.install(newClient("", ""), hubNotifierFrom(hub), nil)
		return nil, err
	}
	token := ""
	if in.Secrets != nil {
		token = in.Secrets["api_token"]
	}
	token = strings.TrimSpace(token)
	urlProvided := strings.TrimSpace(cfg.InstanceURL) != ""

	// Both empty means disabled: drop the previous client so a removed token or
	// URL cannot keep serving reads or writes.
	if !urlProvided && token == "" {
		a.install(newClient("", ""), hubNotifierFrom(hub), nil)
		return nil, nil
	}
	// Half configuration (an instance URL but no token) must be a visible error,
	// not a silent disabled state: clear the previous credentials first.
	if token == "" {
		a.install(newClient("", ""), hubNotifierFrom(hub), nil)
		return nil, errTokenMissing
	}
	if err := validateToken(token); err != nil {
		a.install(newClient("", ""), hubNotifierFrom(hub), nil)
		return nil, err
	}
	base, err := instanceURL(cfg.InstanceURL)
	if err != nil {
		a.install(newClient("", ""), hubNotifierFrom(hub), nil)
		return nil, err
	}
	if err := a.installWithStore(in.Info().DataDir, newClient(base, token), hubNotifierFrom(hub)); err != nil {
		return nil, err
	}
	return nil, nil
}

// record stores an outcome only when it belongs to the client that made the
// call, so a result arriving after credential rotation cannot overwrite the
// new client's status. Cancellation is not an operational error.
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
	// Read every status field in one critical section so an init swap cannot
	// pair the old client's token/configuration with the new client's error.
	a.mu.RLock()
	c := a.client
	lastOK, lastErr := a.lastOK, a.lastErr
	a.mu.RUnlock()

	var token string
	configured := false
	if c != nil {
		token = c.token
		configured = c.base != "" && token != ""
	}

	state := "ok"
	if !configured {
		state = "not_configured"
	}
	out := map[string]any{"state": state, "account": "Homebox 家庭物品库"}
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
	if err := decodeEnvelopeObject(raw, &in); err != nil {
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
		callCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		text, err := a.callTool(callCtx, in.Name, in.Args)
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
			return nil, errInvalidRequestID
		}
		callCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		return a.doAction(callCtx, in.RequestID, in.Name, in.Args)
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
