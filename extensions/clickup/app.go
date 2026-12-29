package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const connectorID = "clickup"
const pageUI = "clickup"

type app struct {
	mu       sync.RWMutex
	client   *client
	hub      hubNotifier
	receipts *writeStore
	lastOK   time.Time
	lastErr  error
	timezone string // the user's time zone at start, for tool output when the hub cannot be asked
	now      func() time.Time
}

type hubNotifier interface{ Invalidate(string) error }

func newApp() *app { return &app{client: newClient("", ""), receipts: newWriteStore("")} }

func (a *app) init(_ context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
	if a == nil {
		return nil, errors.New("missing ClickUp initialization parameters")
	}
	if in == nil {
		err := errors.New("missing ClickUp initialization parameters")
		a.reset(err)
		return nil, err
	}
	store, err := openWriteStore(in.Info().DataDir)
	if err != nil {
		a.reset(err)
		return nil, err
	}
	next := newClient("https://api.clickup.com/api/v2", in.Secrets["api_token"])
	var notifier hubNotifier
	if hub != nil {
		notifier = hub
	}
	a.mu.Lock()
	prev := a.client
	a.client, a.hub, a.receipts = next, notifier, store
	a.lastOK, a.lastErr = time.Time{}, next.err
	a.timezone = strings.TrimSpace(in.Hub.Timezone)
	a.mu.Unlock()
	closeClientIdle(prev, next)
	return nil, nil
}

func (a *app) reset(err error) {
	next := newClient("", "")
	a.mu.Lock()
	prev := a.client
	a.client, a.hub, a.receipts = next, nil, nil
	a.lastOK, a.lastErr = time.Time{}, err
	a.timezone = ""
	a.mu.Unlock()
	closeClientIdle(prev, next)
}

func closeClientIdle(prev, next *client) {
	if prev != nil && prev != next && prev.http != nil {
		prev.http.CloseIdleConnections()
	}
}

func (a *app) snapshot() (*client, hubNotifier, *writeStore) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.client, a.hub, a.receipts
}

func (a *app) api() *client {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.client
}

// zoneSource is the hub call that names the user's current time zone (hub.context).
type zoneSource interface {
	RuntimeInfo(context.Context) (wire.HubInfo, error)
}

// zone is the user's time zone for one tool call: the hub's current one, so a change made after this program started
// is picked up, or the one given at start when the hub cannot be asked.
func (a *app) zone(ctx context.Context) string {
	a.mu.RLock()
	hub, zone := a.hub, a.timezone
	a.mu.RUnlock()
	if h, ok := hub.(*ext.Hub); ok && h == nil {
		return zone
	}
	if src, ok := hub.(zoneSource); ok {
		if info, err := src.RuntimeInfo(ctx); err == nil {
			if tz := strings.TrimSpace(info.Timezone); tz != "" {
				return tz
			}
		}
	}
	return zone
}

func (a *app) record(err error) {
	a.recordFor(a.api(), err)
}

func (a *app) recordFor(c *client, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.client != c {
		return
	}
	if err == nil {
		a.lastOK, a.lastErr = time.Now(), nil
	} else if !errors.Is(err, context.Canceled) {
		a.lastErr = err
	}
}

func (a *app) status() map[string]any {
	a.mu.RLock()
	defer a.mu.RUnlock()
	c := a.client
	state := "ok"
	if c == nil || c.token == "" {
		state = "not_configured"
	}
	out := map[string]any{"state": state, "account": "ClickUp 分配给我的任务"}
	lastErr := a.lastErr
	if lastErr == nil && c != nil {
		lastErr = c.err
	}
	if lastErr != nil {
		token := ""
		if c != nil {
			token = c.token
		}
		message := redactSecrets(lastErr.Error(), token)
		out["error"] = clipText(message, 200)
		switch {
		case errors.Is(lastErr, errToken), errors.Is(lastErr, errBadToken):
			out["state"] = "not_signed_in"
		case errors.Is(lastErr, errRateLimited):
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
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := decodeStrictEnvelope(raw, &in); err != nil {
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
		token := ""
		if c := a.api(); c != nil {
			token = c.token
		}
		return describeActionWithToken(in.Name, in.Args, token)
	case "actions.do":
		if !validRequestID(in.RequestID) {
			return nil, errInvalidReceiptID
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
